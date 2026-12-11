# AGENTS.md

`gh-triage` is a Go CLI and `gh` extension that sorts open PRs into buckets
(act now, ready to enqueue, poke, ...) computed from GitHub's raw data. See
`README.md` for the buckets and usage.

## This repo is public; real PR data is private

- Real dumps live only in `testdata/local/` (gitignored), as does `config.toml`.
  Never commit, paste into a commit message, or quote from either.
- A fixture may be committed only after `gh triage --scrub`, and only after
  reading the scrubbed file for leftover org, repo, login, branch, team, team
  member or check names. The scrubber keeps only team members who reviewed that
  PR; every login under `teamMembers` must still be a placeholder.
- If the query gains a field that carries private text, extend
  `internal/fetch/scrub.go` and `scrub_test.go` in the same change.
- Use placeholders (`org-1/repo-1`, `user-3`) in tests, docs and examples.

## Commands

```bash
go test ./...                          # no network; runs against testdata/*.json
go build && gh extension install .     # local install (a link to this checkout)
gh triage --from testdata              # classify the committed fixtures offline
gh triage --explain testdata/<case>.json   # decision trail for one fixture
gh triage --state /tmp/s.json snooze testdata/<case>.json   # --state is required for fixtures
```

Release: push a `v*` tag; `.github/workflows/release.yml` builds the binaries.
Commits to `main` alone do not reach installed users.

## Layout and invariants

- `internal/fetch`: the GraphQL queries, the types they decode into, and the
  only code that talks to GitHub. Also the scrubber.
- `internal/classify`: pure functions of a `fetch.PR` plus `Options`. No
  network and no clock; "now" comes from `Options.Now`, which fixtures supply
  via `fetchedAt`.
- `internal/snooze`: wake rules (`Evaluate`) and the snooze state file
  (`Store`). Hiding a PR is applied in `main`; `render` only displays what
  `render.Item` carries.
- `internal/render`: terminal, markdown and explain output.
- `main.go`, `config.go`: flags, config loading, wiring.

Rules that are easy to break:

- Checks are judged on the head commit only, and only required ones count
  (per-PR `isRequired`, which is why each PR is fetched individually).
  Reruns are deduped by check name, latest wins.
- Authored buckets are first match wins; `AuthoredOrder` in `types.go` is
  display order, not evaluation order.
- Every decision appends to `Result.Trail` so `--explain` shows why.
- Thread state is decided by the latest *human* comment; bot comments are
  ignored.
- Idle time is business time (weekends excluded).
- `snooze.Evaluate` is pure: PR, classification and `Options.Now`, no clock
  or file access. The state file is private and lives outside the repo by
  default. Never commit one or quote from it in tests or docs.
- `Result.Causes` keys (ACT NOW causes) must stay stable: they are persisted
  in the state file, and a new key wakes older snoozes.
- `--from` (and fixture `--explain`) ignore the state file unless `--state` is
  given, so fixture runs and tests never read the user's real snoozes. With
  `--state`, a `--from` run still removes entries that woke, but never prunes
  entries for PRs it did not load. `--explain` never writes. `snooze` and
  `unsnooze` on a fixture file require `--state`.
- A live report prunes snoozes only when every PR fetch succeeded and the
  team list was complete (`canPrune`). A state
  file that cannot be read or written is a warning for the report, an error
  for `snooze`/`unsnooze`.
- Team membership enters classification only as `Options.TeamMembers` (the
  fixture's `teamMembers`, "org/slug" to logins); `classify` stays pure. A team
  absent from the map has unknown membership and must fail visible: its request
  stays in TEAM REVIEW, never covered. Member logins are private, so the
  scrubber must cover them, and a team member never keeps a real-looking bot
  name.
- Dependencies: `go-gh/v2` and one TOML library. Otherwise stdlib.

## Changing classification

Tests first. For a misclassified PR:

1. `gh triage --explain <PR url> --dump testdata/local`
2. `gh triage --scrub testdata/local/<file>.json > testdata/<case>.json`
3. Add a row to the table in `internal/classify/classify_test.go` with the
   expected bucket, then change `classify.go` until it passes.

A new fixture changes the counts asserted in `main_test.go`
(`TestRunFromFixtures`); update them. If behaviour changes, update the bucket
table in `README.md` and `config.example.toml` when a config key is involved.
