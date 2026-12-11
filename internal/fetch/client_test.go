package fetch

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeGQL answers each Do with the next canned JSON response (or error) and
// records the variables it was called with.
type fakeGQL struct {
	replies []string
	err     error
	vars    []map[string]any
}

func (g *fakeGQL) Do(query string, variables map[string]any, response any) error {
	cp := map[string]any{}
	for k, v := range variables {
		cp[k] = v
	}
	g.vars = append(g.vars, cp)
	if g.err != nil {
		return g.err
	}
	if len(g.vars) > len(g.replies) {
		return errors.New("unexpected extra request")
	}
	return json.Unmarshal([]byte(g.replies[len(g.vars)-1]), response)
}

func TestClientTeamMembersPaginates(t *testing.T) {
	g := &fakeGQL{replies: []string{
		`{"organization": {"team": {"members": {"pageInfo": {"hasNextPage": true, "endCursor": "c1"}, "nodes": [{"login": "user-1"}, {"login": ""}, {"login": "user-2"}]}}}}`,
		`{"organization": {"team": {"members": {"pageInfo": {"hasNextPage": false, "endCursor": "c2"}, "nodes": [{"login": "user-3"}]}}}}`,
	}}
	got, err := (&Client{gql: g}).TeamMembers("org-1", "team-1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "user-1,user-2,user-3" {
		t.Errorf("members = %v, want both pages without the empty login", got)
	}
	if len(g.vars) != 2 {
		t.Fatalf("%d requests, want 2", len(g.vars))
	}
	if g.vars[0]["org"] != "org-1" || g.vars[0]["slug"] != "team-1" || g.vars[0]["after"] != nil {
		t.Errorf("first request vars = %v", g.vars[0])
	}
	if g.vars[1]["after"] != "c1" {
		t.Errorf("second request vars = %v, want the first page's cursor", g.vars[1])
	}
}

func TestClientTeamMembersErrors(t *testing.T) {
	for name, g := range map[string]*fakeGQL{
		"null team":      {replies: []string{`{"organization": {"team": null}}`}},
		"null org":       {replies: []string{`{"organization": null}`}},
		"empty response": {replies: []string{`{}`}},
		"request error":  {err: errors.New("forbidden")},
		"second page":    {replies: []string{`{"organization": {"team": {"members": {"pageInfo": {"hasNextPage": true, "endCursor": "c1"}, "nodes": [{"login": "user-1"}]}}}}`}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := (&Client{gql: g}).TeamMembers("org-1", "team-1")
			if err == nil || !strings.Contains(err.Error(), "org-1/team-1") {
				t.Errorf("err = %v, want one naming the team", err)
			}
			if got != nil {
				t.Errorf("members = %v, want none on error: a partial roster must not look known", got)
			}
		})
	}
}

// A dump holds the members of the viewer's teams requested on its PR and
// nothing else, and replays through LoadFixture.
func TestDumpWritesRequestedTeamMembersOnly(t *testing.T) {
	pr := prWith("user-5", true, teamReq("ORG-1", "Team-1"), teamReq("org-1", "team-3"))
	pr.Repository.NameWithOwner = "org-1/repo-1"
	pr.Number = 7
	f := Fetched{PR: pr, Raw: json.RawMessage(`{"number": 7}`)}
	members := map[string][]string{
		"org-1/team-1": {"user-1", "user-2"},
		"org-1/team-2": {"user-9"}, // mine, but not requested here
		"org-1/team-3": {"user-8"}, // requested here, but not mine
	}
	at := time.Date(2026, 11, 18, 17, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	path, err := Dump(dir, "me", []string{"org-1/team-1", "org-1/team-2"}, members, at, f)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path) != dir {
		t.Errorf("path = %s", path)
	}
	got, err := LoadFixture(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.TeamMembers) != 1 || strings.Join(got.TeamMembers["org-1/team-1"], ",") != "user-1,user-2" {
		t.Errorf("teamMembers = %v, want only org-1/team-1", got.TeamMembers)
	}
	if got.Viewer != "me" || !got.FetchedAt.Equal(at) || got.Node.Number != 7 {
		t.Errorf("round trip = %+v", got)
	}

	// Members keyed in a different case still match, under the viewer's spelling.
	path, err = Dump(t.TempDir(), "me", []string{"Org-1/TEAM-1"}, map[string][]string{"ORG-1/team-1": {"user-1"}}, at, f)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := LoadFixture(path); len(got.TeamMembers["Org-1/TEAM-1"]) != 1 {
		t.Errorf("case-insensitive teamMembers = %v", got.TeamMembers)
	}

	// Nothing requested, nothing written.
	path, err = Dump(t.TempDir(), "me", []string{"org-1/team-2"}, members, at, f)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := LoadFixture(path); got.TeamMembers != nil {
		t.Errorf("unrequested members written: %v", got.TeamMembers)
	}
}
