# CI for the private repository

The GitHub Actions [CI workflow](../.github/workflows/ci.yml) runs on every pull request, every push to `main`, and manual dispatch. A weekly schedule runs the security job to catch newly disclosed vulnerabilities without a code change. It uses pinned action commits, `contents: read`, checkout without persisted credentials, and no live Google Workspace secrets or write calls. Runner labels are explicit. Only the main-branch quality job writes the shared Linux Go cache; PR and matrix jobs restore it read-only.

| Job | Gate |
|---|---|
| Go quality and race | `gofmt`, `go mod verify`, `go mod tidy -diff`, `go vet`, build, uncached race test run, coverage artifact. |
| Official Go client / directory | Directory group, member, user, alias, photo, org-unit, pagination, and error tests. |
| Official Go client / groups-settings | Groups Settings lifecycle, permission mapping, validation, and field behavior. |
| Official Go client / reports-and-watches | Reports activities/channels plus Directory user/alias watch delivery and negative cases. |
| Official Go client / data-transfer | Drive/Calendar selection, status/failure, pagination, and ownership readback. |
| Official Go client / organization | Configured single-organization boundary and health routing. |
| Go tests / macOS, Windows | Full Go test suite on both hosted operating systems. |
| Dependency and workflow security | Pinned `actionlint` and reachable-code `govulncheck`; weekly as well as PR/main. |
| Hardened standalone container | Build with patched Go, start healthy, inspect non-root/read-only/capability settings, run the official-client workflow from host and disposable app container, then verify exit code 0 after SIGTERM. Logs appear on failure. |
| PR title and commits | Conventional Commit format, including the PR title used for squash merges. |

The API suite matrix is intentionally one suite per implemented Workspace surface. When adding an API, add its official-client tests and a named matrix entry. The full race job still runs every package. Container jobs use only the standalone emulator; floci-gcp integration is milestone 2 and needs its own gate when implemented. Neither SDK tests nor the container job claim live Google parity.

Run the local equivalents with Go 1.27.3 or later:

```sh
gofmt -l cmd internal
go mod verify
go mod tidy -diff
go vet ./...
go test -race -count=1 ./...
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
go run golang.org/x/vuln/cmd/govulncheck@v1.3.0 ./...
```

Follow [standalone verification](STANDALONE_VERIFICATION.md) for the Docker checks. Go 1.27.2 is affected by `GO-2026-6809` in `crypto/x509`; the module minimum and pinned builder image use 1.27.3. The private repository has GitHub Actions enabled. GitHub currently returns `403` with “Upgrade to GitHub Pro or make this repository public” for branch protection and rulesets, so the workflow cannot be made a required status check on this plan. Do not treat a green local run or an unrequired workflow as a protected merge gate. No release or publishing workflow is configured.
