package main

import (
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/dbraley/gh-triage/internal/classify"
	"github.com/dbraley/gh-triage/internal/fetch"
)

// withTeamMembers returns o with TeamMembers filled in for the viewer's teams
// whose requests on prs a teammate's review could cover (see
// fetch.RequestedTeams). lookup is Client.TeamMembers.
func withTeamMembers(o classify.Options, lookup func(org, slug string) ([]string, error), stderr io.Writer, prs ...fetch.PR) classify.Options {
	o.TeamMembers = teamMembers(lookup, fetch.RequestedTeams(o.Me, o.Teams, prs...), stderr)
	return o
}

// teamMembers looks up each team ("org/slug") once, a few at a time. A team
// that cannot be read is warned about and left out of the map, which the
// classifier treats as unknown membership; the report carries on.
func teamMembers(lookup func(org, slug string) ([]string, error), teams []string, stderr io.Writer) map[string][]string {
	if len(teams) == 0 {
		return nil
	}
	found := make([][]string, len(teams))
	errs := make([]error, len(teams))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, t := range teams {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			org, slug, _ := strings.Cut(t, "/")
			found[i], errs[i] = lookup(org, slug)
		}()
	}
	wg.Wait()
	members := map[string][]string{}
	for i, t := range teams {
		if errs[i] != nil {
			fmt.Fprintf(stderr, "warning: could not list members of team %s (%v); its requests stay in your report even if a teammate reviewed\n  run `gh auth refresh -s read:org`\n", t, errs[i])
			continue
		}
		members[t] = found[i]
	}
	return members
}
