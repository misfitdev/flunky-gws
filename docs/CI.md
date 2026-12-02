# CI for the private repository

The [GitHub Actions workflow](../.github/workflows/ci.yml) runs for pull requests, pushes to `main`, merge queues, and manual dispatch. The weekly schedule runs the dependency and workflow security job. CI uses pinned actions, read-only repository permissions, and checkout without persisted credentials. It runs without live Google Workspace credentials or writes.

The main-branch quality job writes the shared Linux Go cache. The SDK, security, standalone container, and joint E2E jobs restore it. macOS and Windows jobs restore separate runner and architecture caches, which their main-branch runs populate. Cache changes should be evaluated with timings from hosted runs.

Module cache keys follow the dependency manifests. Build cache keys also include source and embedded files, with fallback to an earlier build cache on the same platform.

| Job | Gate |
|---|---|
| Go quality and race | `gofmt`, `go mod verify`, `go mod tidy -diff`, `go vet`, build, uncached race test run, coverage artifact. |
| Official Go client / directory | Directory group, member, user, alias, photo, org-unit, pagination, and error tests. |
| Official Go client / directory-server | Directory tests through the full server handler: partial responses, nested org units, imported roots, email-only memberships, and user contract. |
| Official Go client / groups-settings | Groups Settings lifecycle, permission mapping, validation, and field behavior. |
| Official Go client / reports-and-watches | Reports activities/channels plus Directory user/alias watch delivery and negative cases. |
| Official Go client / data-transfer | Drive/Calendar selection, status/failure, pagination, and ownership readback. |
| Official Go client / cloud-identity | Group lookup, label patch, readback, and rejected mutation. |
| Official Go client / sheets | Spreadsheet values, org chart, clear, readback, and unsupported operation. |
| Official Go client / persistence | SQLite restart, JSON fixtures, failed-write rollback, organization isolation, and pending-notice replay. |
| Official Go client / recorded-live-contracts | Replays normalized Directory, Groups Settings and Cloud Identity live fixtures without credentials. |
| Official Go client / dwd | Delegated subjects, method scopes, roles, grant lifecycle, and denial cases. |
| Official Go client / oidc | Discovery, authorization code exchange, ID tokens, UserInfo, and persistent client configuration. |
| Official Go client / organization | Configured single-organization boundary and health routing. |
| Go tests / macOS, Windows | Full Go test suite on both hosted operating systems. |
| Dependency and workflow security | Pinned `actionlint` and reachable-code `govulncheck`; weekly as well as PR/main. |
| Hardened standalone container | Build with patched Go, start healthy, inspect non-root/read-only/capability settings, run the official-client workflow from host and disposable app container, then verify exit code 0 after SIGTERM. Logs appear on failure. |
| Workspace E2E gate | Disposable joint SDK workflow and a Chromium sign-in, callback, session, and Pub/Sub round trip. |
| PR title and commits | Conventional Commit format, including the PR title used for squash merges. |

Add official-client coverage and update [the SDK matrix](../.github/sdk-suites.json) when adding an API surface. The matrix patterns match top-level test names. `TestSDKSuiteAssignment` checks that every server test matches exactly one suite. A named suite fails when it runs zero tests. Combined Reports and recorded-live suites require a passing result from each required test family. The quality job runs all packages and publishes the Go statement coverage profile. [Coverage guide](COVERAGE.md)

## Local commands

Run the local equivalents with Go 1.27.4 or later. [CONTRIBUTING](../CONTRIBUTING.md#checks-for-each-kind-of-change) lists which apply to each kind of change.

```sh
gofmt -l cmd internal
go mod verify
go mod tidy -diff
go vet ./...
go test -race -count=1 ./...
go test ./cmd/... -run '^TestOfficial.*RecordedLive' -count=1
docker build .
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
go run golang.org/x/vuln/cmd/govulncheck@v1.3.0 ./...
```

`gofmt -l` must print nothing. Each command must exit 0.

The [standalone verification guide](STANDALONE_VERIFICATION.md) covers the host and app-container smoke checks. The hosted container job also runs `python3 scripts/sqlite-restart-e2e`, which kills a disposable SQLite-backed container and reads the group back by its returned ID, then runs `python3 scripts/dwd-e2e` to verify delegated authorization, grant durability, and token behavior after restart. [DWD verification](DWD_SUPPORT.md#verification)

Run `python3 scripts/e2e` for the [joint SDK check](JOINT_VERIFICATION.md). It starts an isolated floci-gws and floci-gcp stack, verifies Workspace readback, and tests clean and forced restarts. The same hosted job runs a separate [Chromium check](OIDC_SUPPORT.md#verification) for the application sign-in and Pub/Sub flow. Both use a digest-pinned floci-gcp image.

The private repository's current GitHub plan does not allow branch protection or rulesets. Use the workflow result for the commit being reviewed to verify hosted CI. Release and image publication are outside this workflow.
