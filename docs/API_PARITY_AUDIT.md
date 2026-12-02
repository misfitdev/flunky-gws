# API compatibility audit - 2026-11-01

This dated audit records the fixes and evidence available on November 1–2, 2026. For current coverage, use the [coverage guide](COVERAGE.md) and the service support matrices linked by the [README](../README.md#supported-api-surfaces).

## Evidence

| Surface | Evidence obtained | Limits |
| --- | --- | --- |
| Directory v1 groups/members | 26 newly recorded live cases through official Go clients and bounded raw requests where necessary; complete normalized trace replay against memory and SQLite. | IDs, ETags, test addresses, and domains normalized. Automatic secondary-domain aliases excluded. Live user mutations were not performed. |
| Groups Settings v1 | All 130 previously recorded live cases across 11 suites replayed against the emulator, comparing requests, responses, errors, and readback. | Recorded tenant behavior, not a fresh live run of all 130 cases. External reserved-TLD test addresses remain external in the replay. |
| Cloud Identity v1 | Follow-up on 2026-11-02 recorded 39 live cases through official Go clients; 37 complete normalized request/response comparisons replay against memory and SQLite, plus explicit namespace/membership limits. Includes metadata/label patches, typed Operations, failures/readback, irreversible security labels, nested constraints and cleanup. | Single tenant and bounded methods/inputs. IDs/times normalized; automatic secondary-domain keys excluded. Namespace and Cloud Identity membership methods remain unsupported. See [Cloud Identity support](CLOUD_IDENTITY_SUPPORT.md). |
| Sheets v4 | Official REST/discovery/generated Go client inspection; positive/negative SDK tests, A1 parser fuzzing, sparse values/readback/counts, atomic batches, charts, and persistent restart. | Delegated token acquisition returns `401 unauthorized_client`; available ADC returns `403 ACCESS_TOKEN_SCOPE_INSUFFICIENT`. No live success/error parity established. |
| Reports/Directory notifications | Official push guides, SDK event/payload/filter tests in memory and SQLite, retries/stop/generation tests, callback read-after-commit, restart replay. | Prior live Reports reads cover only selected group audit events. Exact live webhook payloads and all mutation-to-event mappings remain unverified. |
| Data Transfer v1 | Official-client tests with Drive and Calendar ownership readback, rejection, and persistent restart. | No live ownership transfer; scope acquisition is blocked. Completion timing and live failure parity remain unverified. |
| Partial responses | `fields` parser/projection validated against official discovery response schemas, fuzzed, and tested through official clients; live invalid-selector rejection and non-mutation observed. | Unsupported methods still remain unsupported. Discovery schemas do not prove all dynamic response behavior. |
| Persistence | SQLite schema 0/1/2 migration tests, SQL relationship constraints, organization binding, writer exclusion, atomic state/audit/outbox rollback, corrupt fixture rejection, clean restart, retry replay, stale-channel generation isolation. | One writer. At the time of this audit, each mutation rewrote resource rows. Current writes apply row changes. [Persistence guide](PERSISTENCE.md) |
| Hardened container | Static distroless build; UID/GID 65532, read-only root, dropped capabilities, no privilege escalation; official-client smoke from host and app container in memory and SQLite modes; SIGTERM exit 0. | Rootless engines and other host platforms were not separately tested during this audit. |
| Forced container restart | SIGKILL with a failed pending callback, restart on the same named volume, resource and pending JSON payload/token replay, synchronous callback readback of committed state. | At-least-once delivery; duplicates can occur around acknowledgement. |

## Corrections with practical impact

- Reports watches emit documented event names, such as `ADD_GROUP_MEMBER`; Directory watches emit change states. `payload=true` controls event metadata. `sync` remains bodyless. Invented empty `exists` events were removed.
- `groupIdFilter` means actor group membership upstream, not target resource identity. Unsupported filters, including the previously invented `RESOURCE_ID`, now fail explicitly. Supported event filters include `GROUP_EMAIL==address` and `NEW_VALUE==value`.
- Groups Settings lock-down must use `archiveOnly=true` together with `whoCanPostMessage=NONE_CAN_POST`. Sending archive-only alone is insufficient in the recorded live behavior. Consumers must assert readback rather than infer policy from HTTP success.
- Directory rename preserves former primary addresses as aliases and refreshes member email readback. Live-observed missing/duplicate/invalid responses, default member delivery readback, zero/empty group field omission, and page limits are covered by recorded comparisons.
- `users.update` preserves omitted fields; user creation validates passwords without retaining them. User and group mutation support remains narrower than the complete upstream schemas.
- Sheets supports sparse RAW values, ROWS/COLUMNS, quoted A1 ranges, update/clear bounds and counts, grid metadata, supplied chart IDs, and ordered atomic batches. Valid unimplemented behavior fails `501`; malformed supported input fails `400`.
- Cloud Identity patches validate all masks/labels before applying changes, return the typed Group in the completed Operation, and preserve security-group constraints across Directory membership writes.
- SQLite schema 3 stores separate resource, identity, relationship, audit, and outbox records with transactional migration. Pending payload/retry/generation metadata survives restart. Legacy pending events without recoverable payloads fail migration explicitly.

## Sources

The checked discovery revisions are `20261026` for Directory, Reports, Data Transfer, and Sheets, `20261028` for Cloud Identity, and `20220614` for Groups Settings. Generated partial-response contracts retain their discovery URL/revision metadata in `internal/responsefields/contracts.json`.

- [Directory REST](https://developers.google.com/workspace/admin/directory/reference/rest), [user guide](https://developers.google.com/workspace/admin/directory/v1/guides/manage-users), and [Directory push](https://developers.google.com/workspace/admin/directory/v1/guides/push).
- [Groups Settings REST](https://developers.google.com/workspace/admin/groups-settings/v1/reference/groups).
- [Reports REST](https://developers.google.com/workspace/admin/reports/reference/rest) and [Reports push](https://developers.google.com/workspace/admin/reports/v1/guides/push).
- [Data Transfer REST](https://developers.google.com/workspace/admin/data-transfer/reference/rest).
- [Cloud Identity Groups REST](https://docs.cloud.google.com/identity/docs/reference/rest/v1/groups), [patch](https://docs.cloud.google.com/identity/docs/reference/rest/v1/groups/patch), and [security-group conversion](https://docs.cloud.google.com/identity/docs/how-to/update-group-to-security-group).
- [Sheets values](https://developers.google.com/workspace/sheets/api/reference/rest/v4/spreadsheets.values), [batchUpdate](https://developers.google.com/workspace/sheets/api/reference/rest/v4/spreadsheets/batchUpdate), [requests](https://developers.google.com/workspace/sheets/api/reference/rest/v4/spreadsheets/request), and [charts](https://developers.google.com/workspace/sheets/api/reference/rest/v4/spreadsheets/charts).
- Generated official Go clients in the pinned `google.golang.org/api` module, with distinct service clients for each API.

## Reproduction

```sh
go mod verify
go mod tidy -diff
go vet ./...
go test -race -count=1 ./...
go test ./cmd/... -run '^TestOfficial.*RecordedLive' -count=1 -v
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 .github/workflows/ci.yml
go run golang.org/x/vuln/cmd/govulncheck@v1.3.0 ./...
docker build -t floci-gws:local .
```

All above checks passed locally during this audit. The vulnerability scan found no reachable vulnerabilities and reported three advisories in required modules whose vulnerable packages/symbols were not imported/called. Fuzzing completed approximately 1.19 million selector executions and 396 thousand A1 parser executions without failure. See [standalone verification](STANDALONE_VERIFICATION.md) and [persistence](PERSISTENCE.md) for the container setup. Remote CI results are recorded on the pull request for its tested commit; these local results alone do not establish a CI pass. An external CodeRabbit review was unavailable because the CLI's provider identity could not be verified.

`cmd/directory-parity-probe` defaults to the local emulator and can record traces for disposable groups. Its live mode creates/deletes real groups and must only run with authorization and delegated credentials. The normal regression suite replays checked-in sanitized evidence and requires no live credentials.

## Remaining compatibility limits

The audit ran before local delegated authorization and sign-in were implemented. Current scope is described in the [DWD guide](DWD_SUPPORT.md) and [OIDC guide](OIDC_SUPPORT.md). Licensing, quotas, secondary domains, and propagation delays remain outside the modeled scope. Cloud Identity has the bounded live evidence described above; Sheets error messages still have documentation/SDK evidence rather than observed live-service evidence. Explicit `501` responses are deliberate emulator limitations, not promises that Google rejects those requests. Joint operation with the GCP emulator is covered by the [joint verification workflow](JOINT_VERIFICATION.md).


## Validation ownership

API compatibility, persistence, container and joint-emulator validation are owned entirely by this repository. The official-client scenario is `cmd/workspace-e2e`, orchestrated by `scripts/e2e`; the manual curl equivalent is [E2E_MANUAL.md](E2E_MANUAL.md). Downstream applications and their tests are not acceptance, merge or release dependencies.
