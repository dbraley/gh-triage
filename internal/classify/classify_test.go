package classify

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the DST-gap test must not depend on system tzdata

	"github.com/dbraley/gh-triage/internal/fetch"
)

// load classifies a fixture using the context stored in the fixture itself
// (viewer, teams, fetch time), so results never depend on the wall clock.
func load(t *testing.T, name string, tweak func(*Options)) (fetch.PR, Result, Options) {
	t.Helper()
	f, err := fetch.LoadFixture(filepath.Join("..", "..", "testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	o := Options{Me: f.Viewer, Teams: f.ViewerTeams, TeamMembers: f.TeamMembers, Now: f.FetchedAt, PokeAfter: 24 * time.Hour, AllChecksWhenNoneRequired: true}
	if tweak != nil {
		tweak(&o)
	}
	return f.Node, Classify(f.Node, o), o
}

func holders(r Result) string {
	var s []string
	for _, h := range r.Holders {
		w := h.Who
		if h.ReReview {
			w = "re-review:" + w
		}
		s = append(s, w)
	}
	return strings.Join(s, ",")
}

func TestClassifyFixtures(t *testing.T) {
	cases := []struct {
		fixture string
		bucket  Bucket
		reason  string // substring of Result.Reason
		holders string // comma-joined, "re-review:" prefix where applicable
		poked   string // comma-joined poke-list logins for this PR
	}{
		// Known bug: "waiting on CI" while nothing required is pending.
		{"authored_optional_check_pending", Poke, "user-2", "user-2", "user-2"},
		// Carries a conversation comment and a review for the snooze wake tests.
		{"authored_snooze_activity", Poke, "user-2", "user-2", "user-2"},
		{"authored_rerun_superseded", ReadyToEnqueue, "add to the merge queue", "", ""},
		// Known bug: "waiting on other reviewers" while nobody is.
		{"authored_no_reviewers", ActNow, "request a review", "", ""},

		{"authored_rereview", Poke, "re-review", "re-review:user-2", "user-2"},
		{"authored_changes_requested", ActNow, "changes requested by user-2", "", ""},
		{"authored_required_failed", ActNow, "required check failed: test", "", ""},
		{"authored_conflict", ActNow, "merge conflict", "", ""},
		{"authored_thread_activity", ActNow, "1 unresolved thread", "", ""},
		{"authored_ci_pending", WaitingOnCI, "test", "", ""},
		{"authored_draft", Draft, "draft", "", ""},

		{"queue_queued", InMergeQueue, "position 2", "", ""},
		{"queue_kicked", ActNow, "removed from the merge queue", "", ""},
		{"queue_ready", ReadyToEnqueue, "add to the merge queue", "", ""},

		{"review_direct", ReviewRequested, "requested 3d 2h ago", "", ""}, // Fri -> Wed, weekend skipped
		{"review_rereview", ReReview, "pushed since", "", ""},
		{"review_reply_owed", ReplyOwed, "user-5 replied", "", ""},
		{"review_team_only", TeamOnly, "org-1/team-1", "", ""},
		{"review_team_covered", Nothing, "org-1/team-1 request covered by user-4 (approved, 26h ago)", "", ""},
		{"review_nothing_owed", Nothing, "", "", ""},

		// Scrubbed real PRs. Stacked on another PR's branch, with unresolved
		// threads whose only post-push comments are from a bot.
		{"real_stacked_bot_threads", Stacked, "land the PR below it first", "", ""},
		{"real_bot_only_approval", ReadyToEnqueue, "approved only by a bot: github-actions", "", ""},

		// Bots: same rules; never poked themselves, but their human reviewer is.
		{"bot_dependabot", TeamOnly, "org-1/team-1", "user-3", "user-3"},
		{"bot_approved_ready", ReadyToEnqueue, "merge it (this repo has no merge queue)", "", ""},
	}
	for _, c := range cases {
		t.Run(c.fixture, func(t *testing.T) {
			pr, r, o := load(t, c.fixture, nil)
			if r.Bucket != c.bucket {
				t.Errorf("bucket = %q, want %q\nreason: %s\ntrail:\n  %s", r.Bucket, c.bucket, r.Reason, strings.Join(r.Trail, "\n  "))
			}
			if !strings.Contains(r.Reason, c.reason) {
				t.Errorf("reason = %q, want it to contain %q", r.Reason, c.reason)
			}
			if got := holders(r); got != c.holders {
				t.Errorf("holders = %q, want %q", got, c.holders)
			}
			var poked []string
			for _, p := range PokeList([]fetch.PR{pr}, []Result{r}, o) {
				poked = append(poked, p.Holder.Who)
			}
			if got := strings.Join(poked, ","); got != c.poked {
				t.Errorf("poke list = %q, want %q", got, c.poked)
			}
			if len(r.Trail) == 0 {
				t.Error("empty decision trail")
			}
			if (r.Bucket == ActNow) != (len(r.Causes) > 0) {
				t.Errorf("causes = %v for bucket %q: set exactly for ACT NOW", r.Causes, r.Bucket)
			}
		})
	}
}

// Causes are persisted in the snooze state file: the keys must stay stable and
// carry no volatile text.
func TestActNowCauses(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		tweak   func(*fetch.PR)
		want    []string
	}{
		{"authored_required_failed", nil, []string{CauseChecksFailed}},
		{"authored_conflict", nil, []string{CauseConflict}},
		{"authored_changes_requested", nil, []string{CauseChangesRequested}},
		{"authored_thread_activity", nil, []string{CauseThreads}},
		{"queue_kicked", nil, []string{CauseEjected}},
		{"authored_no_reviewers", nil, []string{CauseNoReviewer}},
		{"queue_ready", func(pr *fetch.PR) { pr.IsDraft = true }, []string{CauseDraftReady}},
		{"authored_required_failed", func(pr *fetch.PR) { pr.Mergeable = "CONFLICTING" }, []string{CauseChecksFailed, CauseConflict}},
		{"authored_ci_pending", nil, nil},
		{"review_direct", nil, nil},
	} {
		t.Run(tc.fixture+"/"+strings.Join(tc.want, "+"), func(t *testing.T) {
			f, err := fetch.LoadFixture(filepath.Join("..", "..", "testdata", tc.fixture+".json"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.tweak != nil {
				tc.tweak(&f.Node)
			}
			o := Options{Me: f.Viewer, Teams: f.ViewerTeams, Now: f.FetchedAt, PokeAfter: 24 * time.Hour, AllChecksWhenNoneRequired: true}
			r := Classify(f.Node, o)
			if !slices.Equal(r.Causes, tc.want) {
				t.Errorf("causes = %v, want %v (bucket %q: %s)", r.Causes, tc.want, r.Bucket, r.Reason)
			}
		})
	}
	// The wire values are persisted; a rename is a breaking change.
	for _, k := range []string{CauseChecksFailed, CauseConflict, CauseChangesRequested, CauseThreads, CauseEjected, CauseDraftReady, CauseNoReviewer} {
		if strings.ToLower(k) != k || strings.ContainsAny(k, " :/") {
			t.Errorf("cause key %q is not a short stable key", k)
		}
	}
	if CauseChecksFailed != "checks-failed" || CauseConflict != "conflict" || CauseChangesRequested != "changes-requested" ||
		CauseThreads != "threads" || CauseEjected != "ejected" || CauseDraftReady != "draft-ready" || CauseNoReviewer != "no-reviewer" {
		t.Error("a persisted cause key changed")
	}
}

func TestBots(t *testing.T) {
	_, r, _ := load(t, "bot_dependabot", nil)
	if !r.Bot || r.BotLabel != "Dependabot" || r.Mine {
		t.Errorf("bot=%v label=%q mine=%v", r.Bot, r.BotLabel, r.Mine)
	}
	_, r, _ = load(t, "bot_dependabot", func(o *Options) {
		o.Bots = []BotPattern{{Pattern: "depend*", Label: "Deps"}}
	})
	if r.BotLabel != "Deps" {
		t.Errorf("configured label not used: %q", r.BotLabel)
	}
	// A human whose login matches a configured pattern counts as a bot.
	_, r, _ = load(t, "review_direct", func(o *Options) {
		o.Bots = []BotPattern{{Pattern: "user-5", Label: "Release robot"}}
	})
	if !r.Bot || r.BotLabel != "Release robot" || r.Bucket != ReviewRequested {
		t.Errorf("bot=%v label=%q bucket=%q", r.Bot, r.BotLabel, r.Bucket)
	}
}

func TestTeamRequestsAreMine(t *testing.T) {
	_, r, _ := load(t, "review_team_only", func(o *Options) { o.TeamRequestsAreMine = true })
	if r.Bucket != ReviewRequested {
		t.Errorf("bucket = %q", r.Bucket)
	}
}

// loadCovered classifies review_team_covered after mutating it: the PR first,
// then the options (viewer teams and members come from the fixture).
func loadCovered(t *testing.T, pr func(*fetch.PR), opts func(*Options)) Result {
	t.Helper()
	f, err := fetch.LoadFixture(filepath.Join("..", "..", "testdata", "review_team_covered.json"))
	if err != nil {
		t.Fatal(err)
	}
	if pr != nil {
		pr(&f.Node)
	}
	o := Options{Me: f.Viewer, Teams: f.ViewerTeams, TeamMembers: f.TeamMembers, Now: f.FetchedAt, PokeAfter: 24 * time.Hour, AllChecksWhenNoneRequired: true}
	if opts != nil {
		opts(&o)
	}
	return Classify(f.Node, o)
}

func review(login, state, at string) fetch.Review {
	var rv fetch.Review
	rv.Author = fetch.Actor{Typename: "User", Login: login}
	rv.State = state
	rv.SubmittedAt, _ = time.Parse(time.RFC3339, at)
	return rv
}

// A team request is covered when a team member (not me, the author or a bot)
// reviewed after the team was requested and since the last push.
func TestTeamRequestCovered(t *testing.T) {
	const after = "2026-11-17T15:00:00Z" // request and head commit are 2026-11-16T15:00
	// team2At requests org-1/team-2 at the given time ("" = when team-1 was).
	team2At := func(at string) func(*fetch.PR) {
		return func(pr *fetch.PR) {
			rv := fetch.Reviewer{Typename: "Team", Slug: "team-2"}
			rv.Organization = &fetch.Actor{Login: "org-1"}
			created := pr.TimelineItems.Nodes[0].CreatedAt
			if at != "" {
				created, _ = time.Parse(time.RFC3339, at)
			}
			pr.ReviewRequests.Nodes = append(pr.ReviewRequests.Nodes, struct {
				RequestedReviewer fetch.Reviewer `json:"requestedReviewer"`
			}{rv})
			pr.TimelineItems.Nodes = append(pr.TimelineItems.Nodes, fetch.TimelineItem{
				Typename: "ReviewRequestedEvent", CreatedAt: created, RequestedReviewer: &rv})
		}
	}
	team2 := team2At("")
	// onCommit pins a review to a commit; without it a review is judged by time.
	onCommit := func(rv fetch.Review, oid string) fetch.Review {
		rv.Commit = &struct {
			OID string `json:"oid"`
		}{oid}
		return rv
	}
	noRequestEvent := func(pr *fetch.PR) { pr.TimelineItems.Nodes = nil }
	botPR := func(pr *fetch.PR) {
		pr.Author = fetch.Actor{Typename: "Bot", Login: "dependabot[bot]"}
		pr.ReviewDecision = "APPROVED"
	}
	only := func(rvs ...fetch.Review) func(*fetch.PR) {
		return func(pr *fetch.PR) { pr.LatestReviews.Nodes = rvs }
	}
	// Both teams are mine from here on; members is what the fetcher found.
	members := func(m map[string][]string) func(*Options) {
		return func(o *Options) { o.TeamMembers = m; o.Teams = append(o.Teams, "org-1/team-2") }
	}
	mine := func(o *Options) { o.TeamRequestsAreMine = true }
	t1 := map[string][]string{"org-1/team-1": {"user-4", "me", "user-5", "dependabot[bot]"}}
	for _, tc := range []struct {
		name   string
		pr     func(*fetch.PR)
		opts   func(*Options)
		bucket Bucket
		reason string
		trail  string
	}{
		{"approved by a teammate", nil, nil, Nothing, "covered by user-4", ""},
		{"comment-only review", only(review("user-4", "COMMENTED", after)), nil, Nothing, "(commented, 26h ago)", ""},
		{"changes requested", only(review("user-4", "CHANGES_REQUESTED", after)), nil, Nothing, "(changes requested", ""},
		{"not a member", only(review("user-9", "APPROVED", after)), nil, TeamOnly, "", "no review by a member of org-1/team-1"},
		{"reviewed before the request", only(review("user-4", "APPROVED", "2026-11-16T14:00:00Z")), nil, TeamOnly, "", "review by user-4 (org-1/team-1) does not count: submitted before the team was requested"},
		{"head replaced: review is on an older commit", func(pr *fetch.PR) { pr.Commits.Nodes[0].Commit.OID = "bbb222" }, nil, TeamOnly, "", "reviewed an earlier commit"},
		// committedDate is not the push time: the review (11-17 15:00) is
		// later than the head's committedDate (11-16 15:00), yet is of another commit.
		{"review commit != head, committedDate earlier than review", only(onCommit(review("user-4", "APPROVED", after), "old111")), nil, TeamOnly, "", "reviewed an earlier commit"},
		{"pushed after the review", func(pr *fetch.PR) {
			pr.Commits.Nodes[0].Commit.OID = "bbb222"
			pr.Commits.Nodes[0].Commit.CommittedDate = time.Date(2026, 11, 17, 16, 0, 0, 0, time.UTC)
		}, nil, TeamOnly, "", "reviewed an earlier commit"},
		{"review on the head commit counts whatever committedDate says", func(pr *fetch.PR) {
			pr.Commits.Nodes[0].Commit.CommittedDate = time.Date(2026, 11, 17, 16, 0, 0, 0, time.UTC)
		}, nil, Nothing, "covered by user-4", ""},
		{"no commit on the review: judged by time, before the push", func(pr *fetch.PR) {
			pr.LatestReviews.Nodes = []fetch.Review{review("user-4", "APPROVED", after)}
			pr.Commits.Nodes[0].Commit.CommittedDate = time.Date(2026, 11, 17, 16, 0, 0, 0, time.UTC)
		}, nil, TeamOnly, "", "reviewed an earlier commit"},
		{"review exactly at the request time", only(review("user-4", "APPROVED", "2026-11-16T15:00:00Z")), nil, TeamOnly, "", "submitted before the team was requested"},
		{"no request event: falls back to the last push, review after it", noRequestEvent, nil, Nothing, "covered by user-4", ""},
		{"no request event: review at the last push is not after it", func(pr *fetch.PR) {
			noRequestEvent(pr)
			pr.LatestReviews.Nodes = []fetch.Review{review("user-4", "APPROVED", "2026-11-16T15:00:00Z")}
		}, nil, TeamOnly, "", "submitted before the team was requested"},
		{"request time is per team", team2At("2026-11-17T16:00:00Z"), members(map[string][]string{"org-1/team-1": {"user-4"}, "org-1/team-2": {"user-4"}}), TeamOnly, "", "review by user-4 (org-1/team-2) does not count: submitted before the team was requested"},
		{"same teammate covers both teams requested before the review", team2At("2026-11-17T14:00:00Z"), members(map[string][]string{"org-1/team-1": {"user-4"}, "org-1/team-2": {"user-4"}}), Nothing, "org-1/team-2 request covered by user-4", ""},
		{"bot PR, teammate approved: handled as the bot PR's author rules", botPR, nil, ReadyToEnqueue, "", "this bot PR is handled as yours"},
		{"bot PR, members unknown: stays in team review", botPR, members(nil), TeamOnly, "", "members of org-1/team-1 unknown"},
		{"dismissed", only(review("user-4", "DISMISSED", after)), nil, TeamOnly, "", "does not count: it is dismissed"},
		{"pending", only(review("user-4", "PENDING", after)), nil, TeamOnly, "", "does not count: it is pending"},
		{"members unknown", nil, members(nil), TeamOnly, "", "members of org-1/team-1 unknown (lookup failed, or the fixture has no teamMembers)"},
		{"other team's members only", nil, members(map[string][]string{"org-1/team-9": {"user-4"}}), TeamOnly, "", "members of org-1/team-1 unknown"},
		{"case-insensitive", only(review("USER-4", "APPROVED", after)), members(map[string][]string{"ORG-1/Team-1": {"user-4"}}), Nothing, "covered by USER-4", ""},
		{"only review is mine", only(review("me", "APPROVED", after)), members(t1), TeamOnly, "", "does not count"},
		{"only review is the author's", only(review("user-5", "COMMENTED", after)), members(t1), TeamOnly, "", "does not count"},
		{"only review is a listed bot", only(review("dependabot[bot]", "APPROVED", after)), members(t1), TeamOnly, "", "does not count"},
		{"a bot then a teammate", only(review("dependabot[bot]", "APPROVED", after), review("user-4", "APPROVED", after)), members(t1), Nothing, "covered by user-4", ""},
		{"two teams, one covered", team2, members(map[string][]string{"org-1/team-1": {"user-4"}, "org-1/team-2": {"user-6"}}), TeamOnly, "", "no review by a member of org-1/team-2"},
		{"two teams, members of one unknown", team2, members(map[string][]string{"org-1/team-1": {"user-4"}}), TeamOnly, "", "members of org-1/team-2 unknown"},
		{"two teams, both covered", func(pr *fetch.PR) {
			team2(pr)
			pr.LatestReviews.Nodes = []fetch.Review{review("user-4", "APPROVED", after), review("user-6", "COMMENTED", after)}
		}, members(map[string][]string{"org-1/team-1": {"user-4"}, "org-1/team-2": {"user-6"}}), Nothing, "org-1/team-2 request covered by user-6", ""},
		{"team-requests-are-mine, covered", nil, mine, Nothing, "covered by user-4", "1 REVIEW REQUESTED: no (team request covered: org-1/team-1 request covered by user-4"},
		{"team-requests-are-mine, not covered", only(review("user-9", "APPROVED", after)), mine, ReviewRequested, "via your team", ""},
		{"team-requests-are-mine, unknown", nil, func(o *Options) { mine(o); o.TeamMembers = nil }, ReviewRequested, "via your team", ""},
		{"direct request is never covered", func(pr *fetch.PR) {
			rv := fetch.Reviewer{Typename: "User", Login: "me"}
			pr.ReviewRequests.Nodes = append(pr.ReviewRequests.Nodes, struct {
				RequestedReviewer fetch.Reviewer `json:"requestedReviewer"`
			}{rv})
		}, nil, ReviewRequested, "your review was requested", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := loadCovered(t, tc.pr, tc.opts)
			if r.Bucket != tc.bucket {
				t.Errorf("bucket = %q, want %q\nreason: %s\ntrail:\n  %s", r.Bucket, tc.bucket, r.Reason, strings.Join(r.Trail, "\n  "))
			}
			if !strings.Contains(r.Reason, tc.reason) {
				t.Errorf("reason = %q, want it to contain %q", r.Reason, tc.reason)
			}
			if !strings.Contains(strings.Join(r.Trail, "\n"), tc.trail) {
				t.Errorf("trail lacks %q:\n  %s", tc.trail, strings.Join(r.Trail, "\n  "))
			}
		})
	}
}

// Keys that differ only by case are merged, so the outcome never depends on
// map order.
func TestTeamMembersCaseDuplicateKeysMerge(t *testing.T) {
	for range 30 {
		r := loadCovered(t, nil, func(o *Options) {
			o.TeamMembers = map[string][]string{"ORG-1/team-1": {"user-8"}, "org-1/Team-1": {"user-4"}}
		})
		if r.Bucket != Nothing || !strings.Contains(r.Reason, "covered by user-4") {
			t.Fatalf("bucket = %q (%s), want the member from either key to count", r.Bucket, r.Reason)
		}
	}
}

// The coverage notes are about the team request, not rule 4, and say why a
// teammate's review does not count.
func TestTeamCoverageTrailWording(t *testing.T) {
	r := loadCovered(t, func(pr *fetch.PR) {
		pr.LatestReviews.Nodes = []fetch.Review{review("user-4", "APPROVED", "2026-11-16T14:00:00Z")}
	}, nil)
	trail := strings.Join(r.Trail, "\n")
	if !strings.Contains(trail, "team request: review by user-4 (org-1/team-1) does not count: submitted before the team was requested") {
		t.Errorf("trail:\n%s", trail)
	}
	for _, line := range r.Trail {
		if strings.HasPrefix(line, "4 TEAM REVIEW:") && !strings.HasPrefix(line, "4 TEAM REVIEW: no") {
			t.Errorf("coverage note carries the rule-4 prefix: %q", line)
		}
	}
}

// Scrubbing a fixture must not change how it classifies, whatever the roster
// held: only members who reviewed survive, and the key keeps membership known.
func TestScrubKeepsTeamCoverage(t *testing.T) {
	for _, tc := range []struct {
		name    string
		members map[string][]string
		want    Bucket
	}{
		{"as committed", nil, Nothing},
		{"large roster", map[string][]string{"org-1/team-1": {"user-1", "user-2", "user-4", "user-6", "me"}}, Nothing},
		{"reviewer is not a member", map[string][]string{"org-1/team-1": {"user-1", "user-6"}}, TeamOnly},
		{"empty roster", map[string][]string{"org-1/team-1": {}}, TeamOnly},
		{"membership unknown", map[string][]string{"org-1/team-9": {"user-4"}}, TeamOnly},
		{"key in another case", map[string][]string{"ORG-1/Team-1": {"USER-4"}}, Nothing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			load := func() fetch.Fixture {
				f, err := fetch.LoadFixture(filepath.Join("..", "..", "testdata", "review_team_covered.json"))
				if err != nil {
					t.Fatal(err)
				}
				if tc.members != nil {
					f.TeamMembers = tc.members
				}
				return f
			}
			classify := func(f fetch.Fixture) Bucket {
				return Classify(f.Node, Options{Me: f.Viewer, Teams: f.ViewerTeams, TeamMembers: f.TeamMembers, Now: f.FetchedAt, PokeAfter: 24 * time.Hour, AllChecksWhenNoneRequired: true}).Bucket
			}
			if before := classify(load()); before != tc.want {
				t.Fatalf("unscrubbed bucket = %q, want %q", before, tc.want)
			}
			scrubbed := fetch.Scrub(load()) // Scrub edits shared slices: classify a fresh copy above
			if after := classify(scrubbed); after != tc.want {
				t.Errorf("scrubbed bucket = %q, want %q (members %v)", after, tc.want, scrubbed.TeamMembers)
			}
			for key, ms := range scrubbed.TeamMembers {
				for _, m := range ms {
					if m != "me" && m != scrubbed.Node.LatestReviews.Nodes[0].Author.Login {
						t.Errorf("%s lists %q, who did not review", key, m)
					}
				}
			}
		})
	}
}

func TestPokeThreshold(t *testing.T) {
	// user-2 has been holding for 2d 1h of business time.
	pr, r, o := load(t, "authored_optional_check_pending", func(o *Options) { o.PokeAfter = 72 * time.Hour })
	if r.Bucket != Poke {
		t.Fatalf("bucket = %q", r.Bucket)
	}
	if got := FormatIdle(r.Holders[0].Idle); got != "2d 1h" {
		t.Errorf("idle = %s", got)
	}
	if p := PokeList([]fetch.PR{pr}, []Result{r}, o); len(p) != 0 {
		t.Errorf("poked below threshold: %+v", p)
	}
}

func TestNoRequiredChecks(t *testing.T) {
	// Strip isRequired everywhere: with the fallback on, a failure still counts.
	strip := func(pr *fetch.PR) {
		ctx := pr.Commits.Nodes[0].Commit.StatusCheckRollup.Contexts.Nodes
		for i := range ctx {
			ctx[i].IsRequired = false
		}
	}
	f, err := fetch.LoadFixture(filepath.Join("..", "..", "testdata", "authored_required_failed.json"))
	if err != nil {
		t.Fatal(err)
	}
	strip(&f.Node)
	o := Options{Me: f.Viewer, Now: f.FetchedAt, AllChecksWhenNoneRequired: true}
	if r := Classify(f.Node, o); r.Bucket != ActNow {
		t.Errorf("fallback on: bucket = %q", r.Bucket)
	}
	o.AllChecksWhenNoneRequired = false
	if r := Classify(f.Node, o); r.Bucket != Poke {
		t.Errorf("fallback off: bucket = %q", r.Bucket)
	}
}

func TestBusinessDuration(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		from, to string
		want     time.Duration
	}{
		{"2026-11-16T16:00:00Z", "2026-11-18T17:00:00Z", 49 * time.Hour}, // Mon -> Wed
		{"2026-11-13T15:00:00Z", "2026-11-16T15:00:00Z", 24 * time.Hour}, // Fri -> Mon skips the weekend
		{"2026-11-14T10:00:00Z", "2026-11-15T10:00:00Z", 0},              // Sat -> Sun
		{"2026-11-18T17:00:00Z", "2026-11-18T12:00:00Z", 0},              // negative
	}
	for _, c := range cases {
		if got := BusinessDuration(at(c.from), at(c.to)); got != c.want {
			t.Errorf("%s -> %s = %v, want %v", c.from, c.to, got, c.want)
		}
	}
}

// Local midnight can be skipped by a DST change (Santiago springs forward at
// midnight); the walk must still advance.
func TestBusinessDurationSkippedMidnight(t *testing.T) {
	santiago, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 9, 3, 6, 0, 0, 0, santiago) // Thursday
	to := time.Date(2026, 9, 7, 12, 0, 0, 0, santiago)  // Monday
	done := make(chan time.Duration, 1)
	go func() { done <- BusinessDuration(from, to) }()
	select {
	case got := <-done:
		// Thu 06:00 -> Sat 00:00 is 42h; Mon 00:00 -> 12:00 is 12h.
		if got != 54*time.Hour {
			t.Errorf("BusinessDuration = %v, want 54h", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("BusinessDuration did not return: infinite loop")
	}
}

func TestGlob(t *testing.T) {
	for _, c := range []struct {
		pat, s string
		want   bool
	}{
		{"Org-1/archived-*", "org-1/archived-thing", true},
		{"Org-1/archived-*", "Org-1/repo-1", false},
		{"*[bot]", "renovate[bot]", true},
		{"*[bot]", "robot", false},
		{"dependabot*", "dependabot", true},
	} {
		if got := Glob(c.pat, c.s); got != c.want {
			t.Errorf("Glob(%q, %q) = %v", c.pat, c.s, got)
		}
	}
}
