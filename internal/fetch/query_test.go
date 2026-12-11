package fetch

import (
	"regexp"
	"strings"
	"testing"
)

// block returns the text of the {...} that follows the first occurrence of
// prefix in q.
func block(t *testing.T, q, prefix string) string {
	t.Helper()
	i := strings.Index(q, prefix)
	if i < 0 {
		t.Fatalf("query has no %q", prefix)
	}
	j := strings.Index(q[i:], "{")
	if j < 0 {
		t.Fatalf("no selection after %q", prefix)
	}
	depth, start := 0, i+j
	for k := start; k < len(q); k++ {
		switch q[k] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return q[start : k+1]
			}
		}
	}
	t.Fatalf("unbalanced braces after %q", prefix)
	return ""
}

// Snooze wakes on conversation comments and reviews by someone else, which
// needs their timestamps; no free text may be requested (it is private).
func TestPRQueryRequestsWakeFields(t *testing.T) {
	if got := block(t, prQuery, "comments(last:"); !strings.Contains(got, "createdAt") {
		t.Errorf("comments(last:...) does not request createdAt: %s", got)
	}
	if got := block(t, prQuery, "reviews(last:"); !strings.Contains(got, "submittedAt") {
		t.Errorf("reviews(last:...) does not request submittedAt: %s", got)
	}
	if re := regexp.MustCompile(`\bbody\b`); re.MatchString(prQuery) {
		t.Error("the PR query must not request any body field")
	}
}

// Member lists are private: request logins only.
func TestTeamMembersQueryRequestsLoginsOnly(t *testing.T) {
	got := block(t, teamMembersQuery, "nodes")
	if fields := strings.Fields(strings.Trim(got, "{}")); len(fields) != 1 || fields[0] != "login" {
		t.Errorf("member nodes request %v, want only login", fields)
	}
	for _, banned := range []string{"name", "email", "bio", "company", "location", "url"} {
		if regexp.MustCompile(`\b` + banned + `\b`).MatchString(strings.ReplaceAll(teamMembersQuery, "$slug", "")) {
			t.Errorf("members query mentions %q", banned)
		}
	}
	if !strings.Contains(teamMembersQuery, "after: $after") || !strings.Contains(teamMembersQuery, "hasNextPage") {
		t.Error("members query is not paginated")
	}
}

func teamReq(org, slug string) Reviewer {
	return Reviewer{Typename: "Team", Slug: slug, Organization: &Actor{Login: org}}
}

// prWith builds a PR by author with the given requested reviewers and, when
// reviewed, one review (so that a teammate's review could cover a request).
func prWith(author string, reviewed bool, reqs ...Reviewer) PR {
	var pr PR
	pr.Author = Actor{Typename: "User", Login: author}
	if reviewed {
		pr.LatestReviews.Nodes = []Review{{Author: Actor{Typename: "User", Login: "user-4"}, State: "APPROVED"}}
	}
	for _, r := range reqs {
		pr.ReviewRequests.Nodes = append(pr.ReviewRequests.Nodes, struct {
			RequestedReviewer Reviewer `json:"requestedReviewer"`
		}{r})
	}
	return pr
}

func TestRequestedTeams(t *testing.T) {
	mine := []string{"org-1/team-1", "org-1/team-2", "org-1/team-4"}
	for _, tc := range []struct {
		name   string
		viewer string
		mine   []string
		prs    []PR
		want   []string
	}{
		{"viewer's spelling, once, in the viewer's order", "me", mine, []PR{
			prWith("user-5", true, teamReq("ORG-1", "Team-1"), Reviewer{Typename: "User", Login: "team-2"}),
			prWith("user-5", true, teamReq("org-1", "team-4"), teamReq("org-1", "team-1"), teamReq("org-1", "team-3"), teamReq("org-2", "team-1")),
		}, []string{"org-1/team-1", "org-1/team-4"}},
		{"only a differently cased request", "me", []string{"Org-1/Team-2"}, []PR{prWith("user-5", true, teamReq("ORG-1", "TEAM-2"))}, []string{"Org-1/Team-2"}},
		{"duplicate in the viewer's list", "me", []string{"org-1/team-1", "ORG-1/TEAM-1"}, []PR{prWith("user-5", true, teamReq("org-1", "team-1"))}, []string{"org-1/team-1"}},
		{"a user request named like a team is ignored", "me", mine, []PR{prWith("user-5", true, Reviewer{Typename: "User", Login: "org-1/team-1"})}, nil},
		{"the viewer's own PR is skipped", "Me", mine, []PR{prWith("me", true, teamReq("org-1", "team-1"))}, nil},
		{"a PR nobody reviewed is skipped", "me", mine, []PR{prWith("user-5", false, teamReq("org-1", "team-1"))}, nil},
		{"skipped PRs do not hide the others", "me", mine, []PR{
			prWith("me", true, teamReq("org-1", "team-1")), prWith("user-5", true, teamReq("org-1", "team-2")),
		}, []string{"org-1/team-2"}},
		{"no requests", "me", mine, []PR{{}}, nil},
		{"no viewer teams", "me", nil, []PR{prWith("user-5", true, teamReq("org-1", "team-1"))}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RequestedTeams(tc.viewer, tc.mine, tc.prs...)
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("RequestedTeams = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRequestedMembers(t *testing.T) {
	pr := prWith("user-5", true, teamReq("org-1", "team-1"))
	members := map[string][]string{"org-1/team-1": {"user-1"}, "org-1/team-2": {"user-2"}}
	got := requestedMembers("me", []string{"org-1/team-1", "org-1/team-2"}, members, pr)
	if len(got) != 1 || len(got["org-1/team-1"]) != 1 {
		t.Errorf("requestedMembers = %v", got)
	}
	if got := requestedMembers("me", []string{"org-1/team-2"}, members, pr); got != nil {
		t.Errorf("unrequested team leaked: %v", got)
	}
	// Keys that differ only by case merge, in sorted key order, under the
	// viewer's spelling.
	mixed := map[string][]string{"ORG-1/team-1": {"user-2"}, "org-1/Team-1": {"user-1"}}
	for range 20 {
		got := requestedMembers("me", []string{"Org-1/TEAM-1"}, mixed, pr)
		if len(got) != 1 || strings.Join(got["Org-1/TEAM-1"], ",") != "user-2,user-1" {
			t.Fatalf("requestedMembers = %v, want one key with user-2,user-1", got)
		}
	}
	// A PR the viewer wrote, or nobody reviewed, carries no members.
	if got := requestedMembers("me", []string{"org-1/team-1"}, members, prWith("me", true, teamReq("org-1", "team-1"))); got != nil {
		t.Errorf("own PR: %v", got)
	}
	if got := requestedMembers("me", []string{"org-1/team-1"}, members, prWith("user-5", false, teamReq("org-1", "team-1"))); got != nil {
		t.Errorf("unreviewed PR: %v", got)
	}
}
