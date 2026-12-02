# Test coverage and compatibility evidence

Use this guide to find the test that answers your question. The [CI guide](CI.md) lists the jobs and how to run them. The service guides linked from the [README](../README.md#supported-api-surfaces) list implemented methods and limits.

| Question | Where to look |
| --- | --- |
| Can my app use this Workspace method? | The service support matrix and official-client tests in `internal/directory` or `internal/server`. Look for response fields, status and error details, and follow-up readback. |
| Has the behavior been observed against Google? | The [API compatibility audit](API_PARITY_AUDIT.md), service-specific validation notes, and normalized traces in `docs/fixtures`. Compare the exact scenario and API version. |
| Will a failed write or restart preserve state? | The persistence, fixture validation, watch delivery, and restart tests in `internal/server`, plus the [joint container workflow](JOINT_VERIFICATION.md). |
| Can my app sign in and call GCP? | The [OIDC browser check](OIDC_SUPPORT.md#verification) exercises account selection, callback, session, and Pub/Sub publish/readback. The joint SDK check also exercises Directory group lookup. |
| Does OIDC capacity recover after a state import? | The tests in `internal/oidc/capacity_test.go` cover retired codes at the per-client limit, retired tokens at the global limit, and credentials issued during cleanup. |
| Will delegated Workspace permissions be enforced? | The [DWD verification guide](DWD_SUPPORT.md#verification) covers method scopes, delegated subjects, administrator checks, grant revocation, and forced restart. |
| Will a Sheets clear shrink the stored grid? | `TestSheetsClearTrimsStoredGrid` reads the backing grid after a clear. The official-client tests separately verify the returned grid, oversized readback, and atomic rejection of oversized batch responses. |
| Does the hardened image work in practice? | The [standalone workflow](STANDALONE_VERIFICATION.md) uses official Go clients from the host and a non-root app container. [Container security](CONTAINER_SECURITY.md) lists each image, its runtime settings, and what they do not isolate. |

## Read the Go coverage report

The quality job runs the race suite with Go statement coverage and uploads `coverage.out` as the `go-coverage` artifact for seven days. Download the artifact for the commit you are reviewing, or reproduce it locally:

```sh
coverage_dir=$(mktemp -d)
go test -race -count=1 -coverprofile="$coverage_dir/coverage.out" ./...
go tool cover -func="$coverage_dir/coverage.out"
go tool cover -html="$coverage_dir/coverage.out" -o "$coverage_dir/coverage.html"
```

Open the HTML file to see which statements ran. This is the Go test suite's default package instrumentation. Separate processes exercised by Compose and Chromium are outside that report. CI currently publishes the profile and summary without a percentage threshold.

For a broader local view, add `-coverpkg=./...` to the test command. This attributes execution to imported repository packages, including Directory code reached by server and SDK tests. Compare percentages only when the instrumentation and test selection match.

Use statement coverage to find code paths that need assertions. Check behavior with a regression test that would fail before the fix. For a stateful operation, read back the affected state after success and after an expected failure. For rollback or durability changes, include a retry or restart as appropriate. For an event, match the fixture identity and the precise headers, event name, and structured parameters.

Match a Pub/Sub pull to the message ID returned by that publish. In watch tests, distinguish a new notification from a retry by its channel ID and message number. Use the container exit result to distinguish graceful restart from forced termination.

## Report what was verified

- **Local Go tests** cover the named cases and Go race instrumentation.
- **SDK and container workflows** cover reachable endpoints, configured credentials, and application behavior in the tested environment.
- **Recorded live fixtures** capture selected behavior observed previously against Google. Replaying a fixture runs against the emulator and requires no Google credentials.
- **Fresh live verification** requires an authorized test tenant. Report the exact method, scenario, and readback. Mark unresolved differences in the service guide.
- **Hosted CI** is verified from the workflow run for the commit under review.
