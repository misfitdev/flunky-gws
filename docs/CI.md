# CI for the private repository

The GitHub Actions [CI workflow](../.github/workflows/ci.yml) runs on every pull request, every push to `main`, and manual dispatch. A weekly schedule runs the security job to catch newly disclosed vulnerabilities without a code change. It uses pinned action commits, `contents: read`, checkout without persisted credentials, and no live Google Workspace secrets or write calls. Runner labels are explicit. Only the main-branch quality job writes the shared Linux Go cache; PR and matrix jobs restore it read-only.

| Job | Gate |
|---|---|
| Go quality and race | `gofmt`, `go mod verify`, `go mod tidy -diff`, `go vet`, build, uncached race test run, coverage artifact. |
| Official Go client / directory | Directory group, member, user, alias, photo, org-unit, pagination, and error tests. |
| Official Go client / groups-settings | Groups Settings lifecycle, permission mapping, validation, and field behavior. |
| Official Go client / reports-and-watches | Reports activities/channels plus Directory user/alias watch delivery and negative cases. |
| Official Go client / data-transfer | Drive/Calendar selection, status/failure, pagination, and ownership readback. |
| Official Go client / cloud-identity | Group lookup, label patch, readback, and rejected mutation. |
| Official Go client / sheets | Spreadsheet values, org chart, clear, readback, and unsupported operation. |
| Official Go client / persistence | SQLite restart, JSON fixtures, failed-write rollback, organization isolation, and pending-notice replay. |
| Official Go client / recorded-live-contracts | Replays normalized Directory, Groups Settings and Cloud Identity live fixtures without credentials. |
| Official Go client / organization | Configured single-organization boundary and health routing. |
| Go tests / macOS, Windows | Full Go test suite on both hosted operating systems. |
| Dependency and workflow security | Pinned `actionlint` and reachable-code `govulncheck`; weekly as well as PR/main. |
| Hardened standalone container | Build with patched Go, start healthy, inspect non-root/read-only/capability settings, run the official-client workflow from host and disposable app container, then verify exit code 0 after SIGTERM. Logs appear on failure. |
| PR title and commits | Conventional Commit format, including the PR title used for squash merges. |

The API suite matrix is intentionally one suite per implemented Workspace surface, plus a persistence suite. When adding an API, add its official-client tests and a named matrix entry. The full race job still runs every package. The container job exercises the standalone emulator in memory and SQLite modes, including a forced stop and volume readback. Repository-owned persistent API verification belongs to milestone 2, and floci-gcp integration belongs to milestone 3. Neither SDK tests nor the container job claim live Google parity.

Run the local equivalents with Go 1.27.4 or later:

```sh
gofmt -l cmd internal
go mod verify
go mod tidy -diff
go vet ./...
go test -race -count=1 ./...
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
go run golang.org/x/vuln/cmd/govulncheck@v1.3.0 ./...
```

Follow [standalone verification](STANDALONE_VERIFICATION.md) for the Docker checks. Compose maps `host.docker.internal` to Docker's host gateway so the emulator can deliver notices to the host smoke app on Linux runners. The module minimum and pinned builder image use Go 1.27.4, which fixes `GO-2026-6859` in `net/http`. The private repository has GitHub Actions enabled. GitHub currently returns `403` with “Upgrade to GitHub Pro or make this repository public” for branch protection and rulesets, so the workflow cannot be made a required status check on this plan. Do not treat a green local run or an unrequired workflow as a protected merge gate. No release or publishing workflow is configured.

## Merge-to-main E2E check

`Workspace E2E gate` runs `python3 scripts/e2e` for pull requests, merge queues and main pushes. It uses only this repository and the pinned floci-gcp image. Any failed assertion or timeout fails the check, prints service logs and cleans up disposable resources. The [manual guide](E2E_MANUAL.md) follows the same scenario. Configure this exact check as required when branch protection is available. GitHub currently returns HTTP 403 requiring Pro or public visibility for branch protection on this private repository, so enforced merge blocking is not yet available; a workflow file alone does not enforce it.

The OIDC suite uses `go-oidc` and `oauth2` against the emulator. The Workspace E2E gate also verifies an in-network OIDC login and Directory group lookup, then runs a separate Chromium check against the joint dev topology. See [OIDC verification](OIDC_SUPPORT.md#verification).


The DWD suite uses official Workspace clients and the service-account JWT token source. The standalone container job runs `python3 scripts/dwd-e2e` to verify enforcement, grant durability, and token behavior after a forced restart. See the [DWD support matrix](DWD_SUPPORT.md#verification).
