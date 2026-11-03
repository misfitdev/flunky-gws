# Contributing to floci-gws

This guide is adapted from floci-gcp's contributor guide for a Go-based Google Workspace emulator. The standalone Directory, Groups Settings, Reports, and Data Transfer slices exist. See [the plan](docs/PLAN.md) and [support matrices](docs/DIRECTORY_SUPPORT.md) for their current contracts.

## Ways to contribute

- Report a Workspace API or event behavior needed by a real application, including the API version, official client call, and expected delivery path.
- Add an official Google Go client compatibility case for a supported method.
- Implement a focused service method, container workflow, or documentation improvement.

Use [Beads](https://github.com/steveyegge/beads) for local project work tracking. Run `bd ready` to find work, `bd show <id>` for its acceptance criteria, and update the issue as work progresses. The project database is synchronized with `misfitdev/fgws` on DoltHub. Never put credentials or real Workspace customer data in an issue.

## Getting started

Initial setup requires Go 1.27.3 or later, Docker with Compose, and the Beads CLI for contributors using the shared work tracker. The standalone container commands are in the README. Go 1.27.3 includes the standard-library security fix required by CI.

The intended developer checks are:

```sh
gofmt -w path/to/changed.go
go mod verify
go mod tidy -diff
go test -race ./...
go vet ./...
docker build -t floci-gws:local .
```

Run focused packages while developing, then the full relevant gates before a PR. Protocol changes need a black-box test using the official generated Go client. Event changes need a callback test that checks Reports activity or Directory watch delivery as applicable. Transfer changes need Drive and Calendar ownership readback. Joint-container changes need a Compose test with floci-gcp.

For image changes, verify the distroless base is pinned by digest, the binary runs as a fixed non-root UID/GID, and the health check needs no shell. Run the Compose smoke test with a read-only root filesystem, dropped capabilities, and `no-new-privileges`; verify writable mounts and outbound HTTPS webhook delivery. Test startup under a rootless engine where available and report that result separately from non-root execution inside the container.

Complete milestone 1 with standalone floci-gws and local test credentials. Milestone 2 proves full application workflows, including persistent state and restart readback. Milestone 3 adds opt-in integration beside floci-gcp. The same Workspace workflow should pass in each. In the integrated mode, a disposable simulated app obtains a bearer through floci-gcp's service-account JWT bearer `/token` endpoint and configures official Workspace clients with that token source and explicit emulator endpoints. Check the exchange and transmitted bearer separately from authorization: floci-gcp's current opaque token does not prove Workspace scopes, delegated subject, or permissions.

## Commit and pull request conventions

Use [Conventional Commits](https://www.conventionalcommits.org/) for commit messages and PR titles: `<type>[optional scope]: <imperative summary>`. Prefer `feat`, `fix`, `test`, `docs`, `build`, `ci`, `refactor`, `perf`, or `chore`. Examples:

```text
feat(directory): implement user list pagination
fix(groups): reject duplicate member inserts
test(directory): exercise official Go client patch call
docs: clarify Workspace customer isolation
```

Keep PRs focused. Link the Beads issue, list supported API methods, explain the upstream evidence, and distinguish unit tests, official-client tests, container tests, and live-service comparisons. Explain missing tests for behavior changes. Do not add AI tool `Co-Authored-By` trailers; human contributors own attribution.

The [CI workflow](docs/CI.md) runs on pull requests and pushes to `main`, with a weekly vulnerability scan. It has named official-client suites, a full race gate, portable Go tests, and a hardened standalone container workflow. CI uses no live Workspace credentials. The repository is private, and the current GitHub plan does not permit branch protection or rulesets, so checks run but cannot yet be required for merges. There is no automated release workflow. Do not copy floci-gcp's Java build, release schedule, or image tags into this repository.

## Architecture and adding an API method

Read [AGENTS.md](AGENTS.md) for the handler, service, and repository split. The initial targets are Directory v1, Groups Settings v1, Admin Reports v1, and Data Transfer v1. To add a method:

1. Identify the exact REST route and discovery version.
2. Write the observable contract: request fields, query options, response fields, errors, pagination, and state transition.
3. Implement the route in the appropriate versioned package, with state changes in the service and storage behind a repository.
4. Add official Go client coverage and targeted malformed-request tests.
5. Update the support matrix and configuration or container documentation if needed.

## Protocol compatibility and upstream evidence

Use the source for the specific API and version, in this order:

| Question | Primary source |
|---|---|
| REST routes, JSON fields, and method behavior | [Google Workspace developer documentation](https://developers.google.com/workspace) and the service's discovery document |
| Group and user audit events and webhook delivery | [Admin Reports group](https://developers.google.com/workspace/admin/reports/v1/appendix/activity/admin-group-settings) and [user](https://developers.google.com/workspace/admin/reports/v1/appendix/activity/admin-user-settings) event names, [Reports REST reference](https://developers.google.com/workspace/admin/reports/reference/rest), and [push notification guide](https://developers.google.com/workspace/admin/reports/v1/guides/push) |
| Group settings and account ownership transfer | [Groups Settings reference](https://developers.google.com/workspace/admin/groups-settings/v1/reference) and [Data Transfer reference](https://developers.google.com/workspace/admin/data-transfer/reference/rest) |
| Go client URL, headers, serialization, and decoding | Source for the generated service package in [`google-api-go-client`](https://github.com/googleapis/google-api-go-client) |
| OAuth scopes and permissions | The method's official authorization reference |
| Unspecified observable behavior | A controlled comparison against the live Workspace API, if a disposable test tenant is available |

Search snippets, third-party articles, and another emulator are leads, not protocol authorities. Do not infer exact error text or reason values. When live verification is unavailable, document the limit and test the contract supported by official references and client behavior. Use synthetic identities and disposable resources in any live comparison.

For SDK tests, configure endpoint and authentication for each generated service explicitly. Check base paths and media upload URLs. A passing raw HTTP request is insufficient proof that the generated client works.

For event tests, exercise `activities.list` and `activities.watch` with Google's Reports Go client and user/alias watches with the Directory client. Verify notification headers, payload choice, matching filters, stop and expiry, and retries with a deterministic local callback. Link each emitted event name to its documented Admin Reports activity; do not assume every Directory change maps to a Workspace Events API subscription.

For offboarding tests, use the Data Transfer client for both Drive and Calendar. Verify status and the resulting owner for representative eligible resources through the emulator's documented fixture/readback surface. Keep the transfer independent of `users.delete` and never send real notification email.

## Concurrency and storage invariants

When changing parent deletion, group membership, uniqueness, paging snapshots, or storage keys:

1. State the invariant and list every operation that can change it.
2. Serialize the check and mutation with all competing paths; define one lock order.
3. Keep authoritative checks in the service, not in an unlocked HTTP precheck.
4. Treat IDs and email-like keys as opaque. Prove any delimiter-based encoding unambiguous.
5. Add deterministic interleaving tests for competing operations and verify both the response and stored state.
6. For persistent schema changes, cover legacy data, migrations, interrupted writes, and restart behavior.

## Testing policy

New behavior needs tests that validate it. Fixes should have regression coverage when practical. Documentation, formatting, and low-risk internal changes may not need new tests, but existing checks should still pass once implemented. For a protocol change, prefer the official Go client and keep direct HTTP tests for invalid inputs the client cannot produce. Report what each test proves.

## Security and conduct

Do not file public issues containing vulnerabilities, tokens, or real customer data. Use the repository's private vulnerability reporting channel when available, or contact the repository owner privately. Follow the [Code of Conduct](CODE_OF_CONDUCT.md).

Acceptance, merge and release checks are owned by this repository. Run `python3 scripts/e2e` for the official-client container scenario and follow [the manual curl guide](docs/E2E_MANUAL.md) for the human equivalent. Downstream application tests belong to their repositories and are not a dependency of floci-gws validation.
