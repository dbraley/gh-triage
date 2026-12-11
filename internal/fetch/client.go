package fetch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"
)

// gqlDoer is the one method of the GraphQL client the Client uses, so tests
// can stand in for GitHub.
type gqlDoer interface {
	Do(query string, variables map[string]interface{}, response interface{}) error
}

// Client talks to GitHub's GraphQL API using the gh CLI's stored login.
type Client struct{ gql gqlDoer }

func NewClient() (*Client, error) {
	gql, err := api.DefaultGraphQLClient()
	if err != nil {
		return nil, fmt.Errorf("no GitHub login found (run `gh auth login`): %w", err)
	}
	return &Client{gql}, nil
}

// Ref identifies a PR found by search, before its details are fetched.
type Ref struct {
	ID         string `json:"id"`
	Number     int    `json:"number"`
	URL        string `json:"url"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
		IsArchived    bool   `json:"isArchived"`
		Owner         Actor  `json:"owner"`
	} `json:"repository"`
}

func (c *Client) Viewer() (string, error) {
	var resp struct{ Viewer Actor }
	err := c.gql.Do(viewerQuery, nil, &resp)
	return resp.Viewer.Login, err
}

// Teams lists the "org/slug" teams the viewer is a member of. It needs the
// read:org scope and SSO authorisation for each org.
func (c *Client) Teams(login string) ([]string, error) {
	var teams []string
	vars := map[string]any{"login": login}
	for {
		var resp struct {
			Viewer struct {
				Organizations struct {
					PageInfo pageInfo
					Nodes    []struct {
						Login string
						Teams struct{ Nodes []struct{ Slug string } }
					}
				}
			}
		}
		// Partial data is still useful when one org blocks the token.
		err := c.gql.Do(teamsQuery, vars, &resp)
		orgs := resp.Viewer.Organizations
		for _, org := range orgs.Nodes {
			for _, t := range org.Teams.Nodes {
				teams = append(teams, org.Login+"/"+t.Slug)
			}
		}
		if err != nil {
			return teams, err
		}
		if !orgs.PageInfo.HasNextPage {
			return teams, nil
		}
		vars["after"] = orgs.PageInfo.EndCursor
	}
}

type pageInfo struct {
	HasNextPage bool
	EndCursor   string
}

// TeamMembers lists the logins of a team's members. A team that does not
// exist, or that the token cannot read, is an error.
func (c *Client) TeamMembers(org, slug string) ([]string, error) {
	var logins []string
	vars := map[string]any{"org": org, "slug": slug}
	for {
		var resp struct {
			Organization *struct {
				Team *struct {
					Members struct {
						PageInfo pageInfo
						Nodes    []struct{ Login string }
					}
				}
			}
		}
		if err := c.gql.Do(teamMembersQuery, vars, &resp); err != nil {
			return nil, fmt.Errorf("members of %s/%s: %w", org, slug, err)
		}
		if resp.Organization == nil || resp.Organization.Team == nil {
			return nil, fmt.Errorf("members of %s/%s: team not found or not visible", org, slug)
		}
		m := resp.Organization.Team.Members
		for _, n := range m.Nodes {
			if n.Login != "" {
				logins = append(logins, n.Login)
			}
		}
		if !m.PageInfo.HasNextPage {
			return logins, nil
		}
		vars["after"] = m.PageInfo.EndCursor
	}
}

// RequestedTeams returns those of the viewer's teams ("org/slug", spelled as
// in viewerTeams) whose membership is worth looking up: teams with a pending
// review request on one of prs, in the order of viewerTeams. PRs the viewer
// authored, and PRs nobody has reviewed yet, are skipped: no teammate's review
// can cover a request on them.
func RequestedTeams(viewer string, viewerTeams []string, prs ...PR) []string {
	requested := map[string]bool{}
	for _, pr := range prs {
		if EqualFold(pr.Author.Login, viewer) || len(pr.LatestReviews.Nodes) == 0 {
			continue
		}
		for _, n := range pr.ReviewRequests.Nodes {
			if r := n.RequestedReviewer; r.IsTeam() {
				requested[strings.ToLower(r.Name())] = true
			}
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, t := range viewerTeams {
		k := strings.ToLower(t)
		if requested[k] && !seen[k] {
			seen[k] = true
			out = append(out, t)
		}
	}
	return out
}

// Search returns every PR matching a GitHub search query.
func (c *Client) Search(q string) ([]Ref, error) {
	var refs []Ref
	vars := map[string]any{"q": q}
	for {
		var resp struct {
			Search struct {
				PageInfo pageInfo
				Nodes    []Ref
			}
		}
		if err := c.gql.Do(searchQuery, vars, &resp); err != nil {
			return nil, fmt.Errorf("search %q: %w", q, err)
		}
		for _, r := range resp.Search.Nodes {
			if r.ID != "" { // non-PR results decode to empty
				refs = append(refs, r)
			}
		}
		if !resp.Search.PageInfo.HasNextPage {
			return refs, nil
		}
		vars["after"] = resp.Search.PageInfo.EndCursor
	}
}

// Resolve turns a PR URL into a Ref.
func (c *Client) Resolve(url string) (Ref, error) {
	var resp struct{ Resource Ref }
	if err := c.gql.Do(resolveQuery, map[string]any{"url": url}, &resp); err != nil {
		return Ref{}, err
	}
	if resp.Resource.ID == "" {
		return Ref{}, fmt.Errorf("%s is not a pull request you can see", url)
	}
	return resp.Resource, nil
}

// Fetched is a PR with the raw GraphQL node it was decoded from.
type Fetched struct {
	PR  PR
	Raw json.RawMessage
}

func (c *Client) PR(id string) (Fetched, error) {
	var resp struct {
		Node json.RawMessage `json:"node"`
	}
	if err := c.gql.Do(prQuery, map[string]any{"id": id}, &resp); err != nil {
		return Fetched{}, err
	}
	f := Fetched{Raw: resp.Node}
	return f, json.Unmarshal(resp.Node, &f.PR)
}

// PRs fetches details for all refs with a few requests in flight. PRs that
// fail are skipped and reported in errs.
func (c *Client) PRs(refs []Ref) (out []Fetched, errs []error) {
	results := make([]Fetched, len(refs))
	failures := make([]error, len(refs))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i, r := range refs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i], failures[i] = c.PR(r.ID)
		}()
	}
	wg.Wait()
	for i := range refs {
		if failures[i] != nil {
			errs = append(errs, fmt.Errorf("%s: %w", refs[i].URL, failures[i]))
			continue
		}
		out = append(out, results[i])
	}
	return out, errs
}

// Dump writes a fixture holding the raw response to dir and returns its path.
// These contain private data: keep them in testdata/local (gitignored) and
// run them through Scrub before committing.
//
// members holds team members as fetched for the report; only those of the
// viewer's teams requested on this PR are written, so the fixture replays
// offline exactly as it was classified.
func Dump(dir, viewer string, teams []string, members map[string][]string, at time.Time, f Fetched) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	doc := struct {
		FetchedAt   time.Time           `json:"fetchedAt"`
		Viewer      string              `json:"viewer"`
		ViewerTeams []string            `json:"viewerTeams"`
		TeamMembers map[string][]string `json:"teamMembers,omitempty"`
		Node        json.RawMessage     `json:"node"`
	}{at.UTC().Truncate(time.Second), viewer, teams, requestedMembers(viewer, teams, members, f.PR), f.Raw}
	b, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, b, "", "  "); err != nil {
		return "", err
	}
	pretty.WriteByte('\n')
	name := strings.NewReplacer("/", "_", "#", "_").Replace(f.PR.Ref()) + ".json"
	path := filepath.Join(dir, name)
	return path, os.WriteFile(path, pretty.Bytes(), 0o644)
}

// requestedMembers picks the entries of members for the viewer's teams that
// are requested on pr, keyed in the viewer's spelling. Keys differing only by
// case are merged in sorted order. It returns nil when there are none.
func requestedMembers(viewer string, teams []string, members map[string][]string, pr PR) map[string][]string {
	keys := make([]string, 0, len(members))
	for k := range members {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out map[string][]string
	for _, t := range RequestedTeams(viewer, teams, pr) {
		for _, k := range keys {
			if strings.EqualFold(k, t) {
				if out == nil {
					out = map[string][]string{}
				}
				out[t] = append(out[t], members[k]...)
			}
		}
	}
	return out
}
