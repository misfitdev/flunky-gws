# Contributing to floci-gws

Use the [README](README.md) to start the emulator and find the service support matrices. Check the [implementation plan](docs/PLAN.md) when proposing an expansion of scope.

## Ways to contribute

- Report a Workspace API or event behavior needed by a real application, including the API version, official client call, and expected delivery path.
- Add an official Google Go client compatibility case for a supported method.
- Implement a focused service method, container workflow, or documentation improvement.

Describe planned changes and their acceptance criteria in the relevant issue. Never put credentials or real Workspace customer data in an issue.

## Getting started

For local source and container checks, install Go 1.27.4 or later and Docker with Compose. The Python verification scripts need Python 3.9 or later. The DWD and Chromium checks use Compose's `!override` syntax, available in Compose 2.24.4 and later. See the [README](README.md) for standalone startup and the [CI guide](docs/CI.md) for verification commands.

## Checks for each kind of change

Every change runs the baseline for its kind. Add each conditional check whose trigger applies. Commands are in the [CI guide](docs/CI.md#local-commands); hosted CI runs all of them except the live comparison.

| Kind of change | Required | Conditional |
| --- | --- | --- |
| Documentation only (`*.md`, no code, workflow, or fixture changes) | Check every changed link, path, command, and environment variable against the repository. Run each changed command, or say in the PR why you could not. | None. |
| Go code under `cmd/` or `internal/` | `gofmt -l cmd internal` prints nothing, `go mod verify`, `go mod tidy -diff`, `go vet ./...`, `go test -race -count=1 ./...`, `docker build .` | `govulncheck` when `go.mod` or `go.sum` changes. |
| Workspace API behavior (routes, fields, selectors, pagination, statuses, errors) | Go code checks, plus an official Go client test with readback and a [method evidence record](docs/EVIDENCE.md) in the PR. Raw HTTP tests for inputs the client cannot send. Update the service support guide. | Recorded-live replay when the method has fixtures. Callback test for Reports activity or Directory watches. Drive and Calendar ownership readback for transfers. |
| Storage, locking, or persistence | Go code checks, plus rollback, retry, and restart tests; migration tests for schema changes. See [concurrency and storage invariants](#concurrency-and-storage-invariants). | Forced-restart container check (`python3 scripts/sqlite-restart-e2e`, `python3 scripts/dwd-e2e`, or `python3 scripts/e2e`). |
| Authentication (local bypass, DWD, OIDC) | Go code checks and the matching `TestDWD` or `TestOIDC` suite. | `python3 scripts/dwd-e2e` for DWD; `scripts/oidc-browser-e2e` for OIDC sign-in, run with the virtual-environment Python from the [OIDC guide](docs/OIDC_SUPPORT.md#verification). |
| Dockerfile, Compose, or `scripts/` | `docker build .`, the [standalone verification](docs/STANDALONE_VERIFICATION.md) from the host and the app container, and the container inspection in CI. | `python3 scripts/e2e` for joint or floci-gcp changes; rootless-engine startup where available, reported separately from in-container non-root execution. |
| `.github/workflows` | `actionlint`. | The affected job's hosted result. |

For image changes, also verify that the runtime base is distroless and pinned by digest, the binary runs as a fixed non-root UID/GID, the health check works without a shell, and webhook delivery works under the hardened Compose settings. Build for the platform BuildKit selects, check health directly without a proxy or redirects, and inspect the container exit code before counting a restart as graceful.

Keep disposable stacks isolated by project and image tag. Ask Docker to assign host ports and discover the bindings after startup. Preserve the primary test failure if diagnostics or teardown also fail.

### Evidence in the pull request

State which checks ran and their results under four separate headings, and write `not run` with the reason for any that did not:

- **Local**: commands and exit status.
- **Hosted CI**: the workflow run for the head commit.
- **Recorded live**: fixture replays run, by file and case.
- **Fresh live**: only with authorization for a disposable test tenant; method, scenario, and readback.

For an API behavior change, include the [method evidence record](docs/EVIDENCE.md). Explain any behavior change that lacks a test.

## Commit and pull request conventions

Use [Conventional Commits](https://www.conventionalcommits.org/) for commit messages and PR titles: `<type>[optional scope]: <imperative summary>`. Prefer `feat`, `fix`, `test`, `docs`, `build`, `ci`, `refactor`, `perf`, or `chore`. Examples:

```text
feat(directory): implement user list pagination
fix(groups): reject duplicate member inserts
test(directory): exercise official Go client patch call
docs: clarify Workspace customer isolation
```

Keep PRs focused. Link related issues and list the API methods changed. Report evidence as described in [evidence in the pull request](#evidence-in-the-pull-request). Do not add AI tool `Co-Authored-By` trailers; human contributors own attribution.

The [CI workflow](docs/CI.md) runs on pull requests and pushes to `main`, with a weekly vulnerability scan. It has named official-client suites, a full race gate, portable Go tests, and a hardened standalone container workflow. CI uses no live Workspace credentials. The repository is private, and the current GitHub plan does not permit branch protection or rulesets, so checks run but cannot yet be required for merges. There is no automated release workflow. Do not copy floci-gcp's Java build, release schedule, or image tags into this repository.

## Architecture and adding an API method

HTTP handlers translate the wire request into service operations. The service owns state changes and relationship invariants. Storage code owns durability. Use this sequence to add a method:

1. Identify the exact REST route, discovery method ID, and version. Start a [method evidence record](docs/EVIDENCE.md).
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

When these sources disagree, or none specifies the behavior, apply the rules in [method evidence records](docs/EVIDENCE.md#when-sources-disagree). Verify reviewer findings against current code and upstream evidence. Search snippets, third-party articles, and other emulators can point to evidence. Use the official references, generated client, or observed live results to establish the contract. Document unknown error text and unverified transitions in the service support guide.

### Running live probes

Run live comparisons only with authorization for a disposable Workspace test tenant. Use OAuth scopes for live Admin API calls and synthetic identities. Track the IDs returned by the current run and verify the ID and expected identity before cleanup. Use a separate bounded cleanup context so an expired test deadline cannot prevent cleanup. Keep the primary failure visible if cleanup also fails.

If a create may have succeeded but returned no confirmed identity, report the exact fixture address for manual verification. Record the observed HTTP status and inspect the terminal outcome of any long-running operation. Check that fixture setup has propagated before using it as a prerequisite. Retry only expected transient responses within the probe deadline.

For absence checks, require the response documented or observed for the specific API method. If a probe receives a transport error or an unrelated authorization error, report the failure. Keep credentials, bearer tokens, and real customer data out of output and checked-in fixtures. The existing recorded-live test suites run locally without credentials. [Coverage and evidence](docs/COVERAGE.md)

### Verifying API changes

For SDK tests, configure endpoint and authentication for each generated service explicitly. Check base paths and media upload URLs. A passing raw HTTP request is insufficient proof that the generated client works.

For event tests, exercise `activities.list` and `activities.watch` with Google's Reports Go client and user/alias watches with the Directory client. Verify notification headers, payload choice, matching filters, stop and expiry, and retries with a deterministic local callback. Link each emitted event name to its documented Admin Reports activity; do not assume every Directory change maps to a Workspace Events API subscription.

For offboarding tests, use the Data Transfer client for both Drive and Calendar. Verify status and the resulting owner for representative eligible resources through the emulator's documented fixture/readback surface. Keep the transfer independent of `users.delete` and never send real notification email.

## Concurrency and storage invariants

When changing parent deletion, group membership, uniqueness, paging snapshots, storage keys, or any request that mutates state:

1. State the invariant, list the operations that can change it, and define the lock order. Keep handlers thin; enforce lifecycle and relationship invariants in the domain service. Scope state to the one configured Workspace organization, and keep the Workspace customer distinct from any GCP project.
2. In enforcing mode, authorize protected uploads before reading the bounded body. Read outside shared locks, then recheck authorization under the request lock before mutation and commit.
3. Validate field types and response selectors before mutating state. Treat IDs and email-like keys as opaque: split the escaped path before decoding segments, and prove that any delimiter-based encoding preserves them.
4. Snapshot or encode response data under the lock that protects it, then release shared state and request locks before writing headers or body.
5. Commit modeled state, audit events, and pending notices together. On an error or panic before commit, restore state and discard that request's notices. Advance committed-state indexes only after a successful transaction.
6. Use deterministic interleaving tests and verify both the response and stored state. For persistent changes, test a failed commit followed by retry, and read back durable state after restart. For schema changes, also cover migration from older data. Validate storage invariants at fixture import and migration as well as on API writes.
7. Keep outbound delivery and retry outside the transaction. Apply webhook destination policy at connection time, disable redirects, and configure local callback exceptions explicitly. Use Reports watches for group changes and Directory watches for user and alias changes; do not model them as Workspace Events, Pub/Sub, or CloudEvents.
8. On shutdown, drain requests before closing storage, stop watch timers, cancel in-memory delivery, and wait for workers outside the state lock. Pass the startup context through SQLite initialization.
9. Keep OIDC authorization-code redemption atomic with token allocation, and apply the current callback policy to stored registrations.
10. Model user archive and suspension as updates, separate from deletion, restore, and ownership transfer.

## Testing policy

New behavior needs tests that validate observable results. Use the official SDK for supported calls and raw HTTP for malformed inputs the client cannot express. A named CI suite must fail when zero tests run. For documentation-only changes, check paths, commands, and links against the repository. Measure a representative workload before adding performance complexity, and record the latency and the work avoided (for example SQLite rows written) with the workload and method. [Coverage and evidence](docs/COVERAGE.md)

## Security and conduct

Do not file public issues containing vulnerabilities, tokens, or real customer data. Use the repository's private vulnerability reporting channel when available, or contact the repository owner privately. Follow the [Code of Conduct](CODE_OF_CONDUCT.md).

Acceptance, merge and release checks are owned by this repository. Run `python3 scripts/e2e` for the official-client container scenario and follow [the manual curl guide](docs/E2E_MANUAL.md) for the human equivalent. Downstream application tests belong to their repositories and are not a dependency of floci-gws validation.
