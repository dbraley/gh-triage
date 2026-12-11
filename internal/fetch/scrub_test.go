package fetch

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestScrubRemovesPrivateNames(t *testing.T) {
	raw := `{
	  "fetchedAt": "2026-11-18T17:00:00Z", "viewer": "RealMe", "viewerTeams": ["SecretOrg/platform"],
		  "teamMembers": {"secretorg/Platform": ["Alice", "RealMe", "Carol-Secret", "dependabot", "Zed"], "SecretOrg/other-team": ["Dave-Secret"]},
	  "node": {
	    "id": "PR_kwDOsecret", "number": 4242, "title": "Rotate the secret-sauce keys",
	    "url": "https://github.com/SecretOrg/hush/pull/4242", "bodyText": "never fetched, never kept",
	    "repository": {"nameWithOwner": "SecretOrg/hush", "owner": {"login": "SecretOrg"}},
	    "author": {"__typename": "User", "login": "realme"},
	    "commits": {"nodes": [{"commit": {"oid": "deadbeefcafe", "statusCheckRollup": {"contexts": {"nodes": [
	      {"__typename": "CheckRun", "name": "hush-build", "status": "COMPLETED", "conclusion": "SUCCESS", "isRequired": true}]}}}}]},
	    "latestReviews": {"nodes": [{"author": {"login": "alice"}, "state": "COMMENTED", "commit": {"oid": "deadbeefcafe"}}]},
	    "comments": {"nodes": [
	      {"author": {"__typename": "User", "login": "RealMe"}, "createdAt": "2026-11-17T10:00:00Z"},
	      {"author": {"__typename": "User", "login": "zed"}, "createdAt": "2026-11-17T11:00:00Z"},
	      {"author": {"__typename": "Bot", "login": "github-actions"}, "createdAt": "2026-11-17T12:00:00Z"}]},
	    "reviews": {"nodes": [
	      {"author": {"__typename": "User", "login": "Zed"}, "state": "APPROVED", "submittedAt": "2026-11-17T13:00:00Z", "commit": {"oid": "feedfacebabe"}},
	      {"author": {"__typename": "User", "login": "alice"}, "state": "COMMENTED", "submittedAt": "2026-11-17T14:00:00Z", "commit": {"oid": "deadbeefcafe"}}]},
	    "reviewRequests": {"nodes": [
	      {"requestedReviewer": {"__typename": "Team", "slug": "platform", "organization": {"login": "SecretOrg"}}},
	      {"requestedReviewer": {"__typename": "User", "login": "alice"}},
	      {"requestedReviewer": {"__typename": "Bot", "login": "dependabot"}}]},
	    "reviewThreads": {"nodes": [{"comments": {"nodes": [{"author": {"login": "Alice"}}]}}]},
	    "timelineItems": {"nodes": [{"__typename": "ReviewRequestedEvent", "requestedReviewer": {"__typename": "User", "login": "alice"}}]}
	  }
	}`
	var f Fixture
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		t.Fatal(err)
	}
	s := Scrub(f)
	out, _ := json.Marshal(s)
	for _, private := range []string{"realme", "secretorg", "hush", "platform", "alice", "secret-sauce", "4242", "deadbeef", "feedface", "zed", "never", "carol"} {
		if strings.Contains(strings.ToLower(string(out)), private) {
			t.Errorf("scrubbed output still contains %q:\n%s", private, out)
		}
	}

	// What classification depends on survives, consistently renamed.
	n := s.Node
	if s.Viewer != "me" || n.Author.Login != "me" {
		t.Errorf("viewer/author = %q/%q", s.Viewer, n.Author.Login)
	}
	if got := n.ReviewRequests.Nodes[0].RequestedReviewer.Name(); len(s.ViewerTeams) != 1 || got != s.ViewerTeams[0] {
		t.Errorf("team request %q does not match viewer teams %v", got, s.ViewerTeams)
	}
	// Team members: the key is the scrubbed team, and only members who
	// reviewed this PR survive (Zed's review is in "reviews" and counts). A
	// team that is not one of the viewer's is dropped.
	tm := s.TeamMembers[s.ViewerTeams[0]]
	if len(s.TeamMembers) != 1 || len(tm) != 2 {
		t.Fatalf("teamMembers = %v, viewer teams %v", s.TeamMembers, s.ViewerTeams)
	}
	if tm[0] != n.LatestReviews.Nodes[0].Author.Login || tm[1] != n.Reviews.Nodes[0].Author.Login || tm[0] == tm[1] {
		t.Errorf("member placeholders = %v, reviewers = %q, %q", tm, n.LatestReviews.Nodes[0].Author.Login, n.Reviews.Nodes[0].Author.Login)
	}
	if key := n.ReviewRequests.Nodes[0].RequestedReviewer.Name(); len(s.TeamMembers[key]) != 2 {
		t.Errorf("teamMembers key does not match the requested team %q: %v", key, s.TeamMembers)
	}
	alice := n.ReviewRequests.Nodes[1].RequestedReviewer.Login
	if alice != n.LatestReviews.Nodes[0].Author.Login || alice != n.ReviewThreads.Nodes[0].Comments.Nodes[0].Author.Login {
		t.Error("one login mapped to different placeholders")
	}
	if n.ReviewRequests.Nodes[2].RequestedReviewer.Login != "dependabot" {
		t.Error("public bot login should be kept")
	}
	if cs := n.Comments.Nodes; cs[0].Author.Login != "me" || cs[1].Author.Login == "zed" || cs[2].Author.Login != "github-actions" {
		t.Errorf("comment authors = %q, %q, %q", cs[0].Author.Login, cs[1].Author.Login, cs[2].Author.Login)
	}
	rv := n.Reviews.Nodes
	if rv[0].Author.Login != n.Comments.Nodes[1].Author.Login {
		t.Error("one login mapped to different placeholders across comments and reviews")
	}
	if rv[1].Author.Login != alice || rv[1].CommitOID() != n.Head().OID || rv[0].CommitOID() == n.Head().OID {
		t.Errorf("review authors/oids not consistently scrubbed: %+v", rv)
	}
	if n.Head().OID != n.LatestReviews.Nodes[0].CommitOID() {
		t.Error("commit ids no longer line up")
	}
	if ch := n.Head().StatusCheckRollup.Contexts.Nodes[0]; !ch.IsRequired || ch.Conclusion != "SUCCESS" {
		t.Errorf("check state lost: %+v", ch)
	}
	if !s.FetchedAt.Equal(time.Date(2026, 11, 18, 17, 0, 0, 0, time.UTC)) {
		t.Errorf("fetchedAt = %v", s.FetchedAt)
	}
}

// Only an exact public bot keeps its name; a person whose login merely starts
// with one is scrubbed, as actor or as team member. A member never uses the
// bot exemption at all.
func TestScrubBotExemptionIsExact(t *testing.T) {
	raw := `{
	  "fetchedAt": "2026-11-18T17:00:00Z", "viewer": "RealMe", "viewerTeams": ["SecretOrg/platform"],
	  "teamMembers": {"SecretOrg/platform": ["Renovate-Rick-Secret", "dependabot-dave", "dependabot", "dependabot[bot]", "Github-Actions-Gail", "RealMe"]},
	  "node": {
	    "repository": {"nameWithOwner": "SecretOrg/hush", "owner": {"login": "SecretOrg"}},
	    "author": {"__typename": "User", "login": "renovate-rita"},
	    "latestReviews": {"nodes": [
	      {"author": {"__typename": "User", "login": "Renovate-Rick-Secret"}, "state": "APPROVED"},
	      {"author": {"__typename": "User", "login": "dependabot-dave"}, "state": "APPROVED"},
	      {"author": {"__typename": "User", "login": "dependabot"}, "state": "COMMENTED"},
	      {"author": {"__typename": "Bot", "login": "dependabot[bot]"}, "state": "COMMENTED"},
	      {"author": {"__typename": "User", "login": "Github-Actions-Gail"}, "state": "APPROVED"},
	      {"author": {"__typename": "User", "login": "RealMe"}, "state": "APPROVED"}]},
	    "comments": {"nodes": [
	      {"author": {"__typename": "Bot", "login": "GitHub-Actions"}},
	      {"author": {"__typename": "Bot", "login": "renovate[bot]"}},
	      {"author": {"__typename": "Bot", "login": "github-merge-queue[bot]"}},
	      {"author": {"__typename": "User", "login": "renovate-rita"}}]}
	  }
	}`
	var f Fixture
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		t.Fatal(err)
	}
	s := Scrub(f)
	out, _ := json.Marshal(s)
	for _, private := range []string{"renovate-rick", "rick", "dependabot-dave", "dave", "gail", "renovate-rita", "rita", "realme", "secretorg"} {
		if strings.Contains(strings.ToLower(string(out)), private) {
			t.Errorf("scrubbed output still contains %q:\n%s", private, out)
		}
	}
	// Exact bots, with or without [bot] and in any case, are kept as actors.
	cs := s.Node.Comments.Nodes
	if cs[0].Author.Login != "GitHub-Actions" || cs[1].Author.Login != "renovate[bot]" || cs[2].Author.Login != "github-merge-queue[bot]" {
		t.Errorf("public bots lost their names: %q %q %q", cs[0].Author.Login, cs[1].Author.Login, cs[2].Author.Login)
	}
	rv := s.Node.LatestReviews.Nodes
	if rv[2].Author.Login != "dependabot" || rv[3].Author.Login != "dependabot[bot]" {
		t.Errorf("exact bot reviewers = %q, %q", rv[2].Author.Login, rv[3].Author.Login)
	}
	// Members are "me" or user-N, never a bot name: bots do not cover a team.
	for _, m := range s.TeamMembers[s.ViewerTeams[0]] {
		if m != "me" && !strings.HasPrefix(m, "user-") {
			t.Errorf("member %q is neither me nor a user placeholder", m)
		}
	}
	if len(s.TeamMembers[s.ViewerTeams[0]]) != 6 {
		t.Errorf("members = %v, want the six who reviewed", s.TeamMembers)
	}
}

// Two team keys, and keys that differ only by case: the output is the same on
// every run and the keys merge under one placeholder.
func TestScrubTeamKeysDeterministic(t *testing.T) {
	build := func() Fixture {
		raw := `{
		  "viewer": "RealMe", "viewerTeams": ["SecretOrg/zeta", "SecretOrg/alpha"],
		  "teamMembers": {
		    "SecretOrg/zeta": ["Zoe-Secret", "Yan-Secret"], "secretorg/ZETA": ["Xia-Secret", "Zoe-Secret"],
		    "SecretOrg/alpha": ["Yan-Secret", "Ann-Secret"], "SecretOrg/unrelated": ["Bob-Secret"]},
		  "node": {
		    "repository": {"nameWithOwner": "SecretOrg/hush", "owner": {"login": "SecretOrg"}},
		    "author": {"__typename": "User", "login": "Author-Secret"},
		    "latestReviews": {"nodes": [
		      {"author": {"login": "Yan-Secret"}, "state": "APPROVED"},
		      {"author": {"login": "Ann-Secret"}, "state": "APPROVED"},
		      {"author": {"login": "Zoe-Secret"}, "state": "APPROVED"},
		      {"author": {"login": "Xia-Secret"}, "state": "APPROVED"}]}
		  }
		}`
		var f Fixture
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	first, _ := json.Marshal(Scrub(build()))
	for range 20 {
		if again, _ := json.Marshal(Scrub(build())); string(again) != string(first) {
			t.Fatalf("scrub output varies:\n%s\n%s", first, again)
		}
	}
	s := Scrub(build())
	if len(s.ViewerTeams) != 2 || len(s.TeamMembers) != 2 {
		t.Fatalf("viewer teams %v, members %v", s.ViewerTeams, s.TeamMembers)
	}
	zeta, alpha := s.TeamMembers[s.ViewerTeams[0]], s.TeamMembers[s.ViewerTeams[1]]
	if len(zeta) != 3 || len(alpha) != 2 { // zeta: Zoe, Yan, Xia merged without a repeat; alpha: Yan, Ann
		t.Errorf("zeta = %v, alpha = %v", zeta, alpha)
	}
	if strings.Contains(strings.ToLower(string(first)), "bob") || strings.Contains(strings.ToLower(string(first)), "unrelated") {
		t.Errorf("a team that is not the viewer's survived: %s", first)
	}
}
