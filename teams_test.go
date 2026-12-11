package main

import (
	"bytes"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbraley/gh-triage/internal/classify"
	"github.com/dbraley/gh-triage/internal/fetch"
)

// fakeLookup records which teams were looked up; a team in fail errors.
type fakeLookup struct {
	mu      sync.Mutex
	calls   []string
	members map[string][]string
	fail    map[string]bool
}

func (f *fakeLookup) lookup(org, slug string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	team := org + "/" + slug
	f.calls = append(f.calls, team)
	if f.fail[team] {
		return nil, errors.New("forbidden")
	}
	return f.members[team], nil
}

func (f *fakeLookup) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Clone(f.calls)
	sort.Strings(out)
	return out
}

func teamPR(author string, reviewed bool, teams ...string) fetch.PR {
	var pr fetch.PR
	pr.Author = fetch.Actor{Typename: "User", Login: author}
	if reviewed {
		pr.LatestReviews.Nodes = []fetch.Review{{Author: fetch.Actor{Login: "user-4"}, State: "APPROVED"}}
	}
	for _, t := range teams {
		org, slug, _ := strings.Cut(t, "/")
		rv := fetch.Reviewer{Typename: "Team", Slug: slug, Organization: &fetch.Actor{Login: org}}
		pr.ReviewRequests.Nodes = append(pr.ReviewRequests.Nodes, struct {
			RequestedReviewer fetch.Reviewer `json:"requestedReviewer"`
		}{rv})
	}
	return pr
}

func TestTeamMembersWarnsAndOmitsFailedTeam(t *testing.T) {
	fl := &fakeLookup{
		members: map[string][]string{"org-1/team-1": {"user-1"}, "org-1/team-3": {"user-3", "user-4"}},
		fail:    map[string]bool{"org-1/team-2": true},
	}
	var stderr bytes.Buffer
	got := teamMembers(fl.lookup, []string{"org-1/team-1", "org-1/team-2", "org-1/team-3"}, &stderr)
	// Results are keyed to the right team, not to a neighbour.
	if len(got) != 2 || strings.Join(got["org-1/team-1"], ",") != "user-1" || strings.Join(got["org-1/team-3"], ",") != "user-3,user-4" {
		t.Errorf("members = %v, want team-1 and team-3 with their own members", got)
	}
	if _, ok := got["org-1/team-2"]; ok {
		t.Error("a team whose lookup failed must be absent (unknown), not empty")
	}
	w := stderr.String()
	if !strings.Contains(w, "could not list members of team org-1/team-2 (forbidden)") || !strings.Contains(w, "gh auth refresh -s read:org") || strings.Contains(w, "team-1") || strings.Contains(w, "team-3") {
		t.Errorf("warning = %q", w)
	}
	if teamMembers(fl.lookup, nil, &stderr) != nil {
		t.Error("no teams should give no map")
	}
}

// The live path: fetched PRs, then which teams are looked up, then options.
func TestWithTeamMembers(t *testing.T) {
	base := classify.Options{
		Me: "me", Teams: []string{"org-1/team-1", "org-1/team-2", "org-1/team-3", "org-1/team-4"},
		PokeAfter: 36 * time.Hour, TeamRequestsAreMine: true,
	}
	prs := []fetch.PR{
		teamPR("user-5", true, "org-1/team-1", "org-1/team-2"),
		teamPR("user-6", true, "ORG-1/Team-1"),            // team-1 again, differently cased
		teamPR("me", true, "org-1/team-3"),                // mine: can never be covered
		teamPR("user-7", false, "org-1/team-3"),           // nobody reviewed: nothing to cover it
		teamPR("user-8", true, "org-9/team-9", "org-1/x"), // not the viewer's teams
	}
	fl := &fakeLookup{
		members: map[string][]string{"org-1/team-1": {"user-1"}, "org-1/team-2": {"user-2"}},
		fail:    map[string]bool{"org-1/team-4": true},
	}
	var stderr bytes.Buffer
	got := withTeamMembers(base, fl.lookup, &stderr, prs...)
	if c := fl.called(); strings.Join(c, ",") != "org-1/team-1,org-1/team-2" {
		t.Errorf("looked up %v, want team-1 and team-2 once each", c)
	}
	if len(got.TeamMembers) != 2 || got.TeamMembers["org-1/team-1"][0] != "user-1" || got.TeamMembers["org-1/team-2"][0] != "user-2" {
		t.Errorf("options carry %v", got.TeamMembers)
	}
	if got.Me != "me" || len(got.Teams) != 4 || got.PokeAfter != 36*time.Hour || !got.TeamRequestsAreMine {
		t.Errorf("other options changed: %+v", got)
	}
	if base.TeamMembers != nil {
		t.Error("the options passed in were modified")
	}
	if stderr.Len() != 0 {
		t.Errorf("unexpected warning: %q", stderr.String())
	}

	// A failed team is absent from the map and warned about, once.
	fl = &fakeLookup{fail: map[string]bool{"org-1/team-4": true}}
	stderr.Reset()
	got = withTeamMembers(base, fl.lookup, &stderr, teamPR("user-5", true, "org-1/team-4"), teamPR("user-6", true, "org-1/team-4"))
	if _, ok := got.TeamMembers["org-1/team-4"]; ok || len(fl.called()) != 1 || strings.Count(stderr.String(), "org-1/team-4") != 1 {
		t.Errorf("members %v, calls %v, warning %q", got.TeamMembers, fl.called(), stderr.String())
	}

	// Nothing to look up: no calls, no map.
	fl = &fakeLookup{}
	if got := withTeamMembers(base, fl.lookup, &stderr, teamPR("me", true, "org-1/team-1"), teamPR("user-5", false, "org-1/team-1")); got.TeamMembers != nil || len(fl.called()) != 0 {
		t.Errorf("members %v, calls %v", got.TeamMembers, fl.called())
	}
	if got := withTeamMembers(base, fl.lookup, &stderr); got.TeamMembers != nil || len(fl.called()) != 0 {
		t.Errorf("no PRs: members %v, calls %v", got.TeamMembers, fl.called())
	}
}

// What the live report does end to end, without the network: the committed
// fixture's PR is covered when the lookup finds its reviewer in the team, and
// stays in TEAM REVIEW when the lookup fails.
func TestWithTeamMembersDecidesClassification(t *testing.T) {
	f, err := fetch.LoadFixture("testdata/review_team_covered.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	opts := cfg.classifyOptions(f.Viewer, f.ViewerTeams, f.FetchedAt) // no members, as before the lookup
	var stderr bytes.Buffer

	if r := classify.Classify(f.Node, opts); r.Bucket != classify.TeamOnly {
		t.Fatalf("without members: %s", r.Bucket)
	}
	fl := &fakeLookup{members: map[string][]string{"org-1/team-1": {"user-4"}}}
	if r := classify.Classify(f.Node, withTeamMembers(opts, fl.lookup, &stderr, f.Node)); r.Bucket != classify.Nothing {
		t.Errorf("with the lookup: %s (%s)", r.Bucket, r.Reason)
	}
	fl = &fakeLookup{fail: map[string]bool{"org-1/team-1": true}}
	if r := classify.Classify(f.Node, withTeamMembers(opts, fl.lookup, &stderr, f.Node)); r.Bucket != classify.TeamOnly {
		t.Errorf("with a failed lookup: %s (%s)", r.Bucket, r.Reason)
	}
}
