package fetch

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// publicBots keep their login when scrubbed: they are not private, and the
// name is what bot detection keys on.
var publicBots = []string{"dependabot", "renovate", "github-actions", "github-merge-queue"}

// Scrub returns a copy of a fixture that is safe to commit: logins, orgs,
// repos, teams, titles, URLs, check names and commit ids are replaced with
// stable placeholders. The viewer becomes "me". States, flags and timestamps
// (everything classification depends on) are kept. Because the fixture has
// been decoded into typed structs, any field this tool does not read is
// already gone.
func Scrub(f Fixture) Fixture {
	s := &scrubber{maps: map[string]map[string]string{}, viewer: f.Viewer}
	pr := f.Node
	reviewed := map[string]bool{} // lowercased original logins of review authors
	for _, reviews := range [][]Review{pr.LatestReviews.Nodes, pr.Reviews.Nodes} {
		for _, rv := range reviews {
			reviewed[strings.ToLower(rv.Author.Login)] = true
		}
	}

	org := s.org(pr.Repository.Owner.Login)
	repo := org + "/" + s.name("repo", pr.Repository.NameWithOwner)
	pr.ID, pr.Number = "PR_scrubbed", 1
	pr.Title = "Scrubbed pull request"
	pr.URL = "https://github.com/" + repo + "/pull/1"
	pr.Repository.NameWithOwner = repo
	pr.Repository.Owner.Login = org
	if pr.StackedOn() != "" { // default branch names are not private
		pr.BaseRefName = s.name("branch", pr.BaseRefName)
	}
	s.actor(&pr.Author)

	for i := range pr.Commits.Nodes {
		c := &pr.Commits.Nodes[i].Commit
		c.OID = s.name("oid", c.OID)
		if c.StatusCheckRollup == nil {
			continue
		}
		for j := range c.StatusCheckRollup.Contexts.Nodes {
			ch := &c.StatusCheckRollup.Contexts.Nodes[j]
			if ch.Name != "" {
				ch.Name = s.name("check", ch.Name)
			}
			if ch.Context != "" {
				ch.Context = s.name("check", ch.Context)
			}
		}
	}
	for _, reviews := range [][]Review{pr.LatestOpinionatedReviews.Nodes, pr.LatestReviews.Nodes, pr.Reviews.Nodes} {
		for i := range reviews {
			s.actor(&reviews[i].Author)
			if reviews[i].Commit != nil {
				reviews[i].Commit.OID = s.name("oid", reviews[i].Commit.OID)
			}
		}
	}
	for i := range pr.Comments.Nodes {
		s.actor(&pr.Comments.Nodes[i].Author)
	}
	for i := range pr.ReviewRequests.Nodes {
		s.reviewer(&pr.ReviewRequests.Nodes[i].RequestedReviewer)
	}
	for i := range pr.ReviewThreads.Nodes {
		cs := pr.ReviewThreads.Nodes[i].Comments.Nodes
		for j := range cs {
			s.actor(&cs[j].Author)
		}
	}
	for i := range pr.TimelineItems.Nodes {
		ev := &pr.TimelineItems.Nodes[i]
		if ev.RequestedReviewer != nil {
			s.reviewer(ev.RequestedReviewer)
		}
		if ev.Actor != nil {
			s.actor(ev.Actor)
		}
	}

	out := Fixture{FetchedAt: f.FetchedAt, Viewer: "me", Node: pr}
	for _, t := range f.ViewerTeams {
		o, slug, _ := strings.Cut(t, "/")
		out.ViewerTeams = append(out.ViewerTeams, s.team(o, slug))
	}
	// A roster is data about people who did nothing here, so keep only the
	// members who reviewed this PR, under the viewer's teams. The key stays
	// (an empty list still means "membership known"). Keys are scrubbed with
	// the shared maps, so they still match the scrubbed viewer team and
	// request, and a member is the same placeholder as their review. Case-only
	// duplicate keys merge; sorted keys keep the output deterministic.
	teams := make([]string, 0, len(f.TeamMembers))
	for team := range f.TeamMembers {
		teams = append(teams, team)
	}
	sort.Strings(teams)
	for _, team := range teams {
		if !slices.ContainsFunc(f.ViewerTeams, func(t string) bool { return EqualFold(t, team) }) {
			continue
		}
		o, slug, _ := strings.Cut(team, "/")
		if out.TeamMembers == nil {
			out.TeamMembers = map[string][]string{}
		}
		key := s.team(o, slug)
		logins := out.TeamMembers[key]
		if logins == nil {
			logins = []string{}
		}
		for _, l := range f.TeamMembers[team] {
			if !reviewed[strings.ToLower(l)] {
				continue
			}
			if p := s.member(l); !slices.Contains(logins, p) {
				logins = append(logins, p)
			}
		}
		out.TeamMembers[key] = logins
	}
	return out
}

type scrubber struct {
	maps   map[string]map[string]string // kind -> lowercased original -> placeholder
	viewer string
}

// name returns a stable placeholder such as "user-3" for an original value.
func (s *scrubber) name(kind, orig string) string {
	if orig == "" {
		return ""
	}
	m := s.maps[kind]
	if m == nil {
		m = map[string]string{}
		s.maps[kind] = m
	}
	k := strings.ToLower(orig)
	if _, ok := m[k]; !ok {
		m[k] = fmt.Sprintf("%s-%d", kind, len(m)+1)
	}
	return m[k]
}

func (s *scrubber) org(login string) string { return s.name("org", login) }

func (s *scrubber) team(org, slug string) string {
	return s.org(org) + "/" + s.name("team", org+"/"+slug)
}

func (s *scrubber) login(typename, login string) string {
	if EqualFold(login, s.viewer) {
		return "me"
	}
	if isPublicBot(login) {
		return login
	}
	if typename == "Bot" {
		return s.name("bot", login)
	}
	return s.name("user", login)
}

// member is a team member's placeholder: the viewer, or user-N. The public bot
// exemption never applies here, so no member keeps a real name.
func (s *scrubber) member(login string) string {
	if EqualFold(login, s.viewer) {
		return "me"
	}
	return s.name("user", login)
}

// isPublicBot is exact: the login, lowercased and without a trailing "[bot]",
// is one of publicBots. A person called "renovate-rita" is not.
func isPublicBot(login string) bool {
	return slices.Contains(publicBots, strings.TrimSuffix(strings.ToLower(login), "[bot]"))
}

func (s *scrubber) actor(a *Actor) { a.Login = s.login(a.Typename, a.Login) }

func (s *scrubber) reviewer(r *Reviewer) {
	if !r.IsTeam() {
		r.Login = s.login(r.Typename, r.Login)
		return
	}
	org := ""
	if r.Organization != nil {
		org = r.Organization.Login
		r.Organization.Login = s.org(org)
	}
	r.Slug = s.name("team", org+"/"+r.Slug)
}
