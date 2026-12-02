# Method evidence records

Use this record when you add, change, or review the observable behavior of a Workspace API method. Two reviewers who start from the same revision and the same sources should reach the same result, or be able to point to the field where their judgment differs.

## Record fields

Fill every field. Write `none` or `unknown` rather than leaving one out.

| Field | What to record | Where to find it |
| --- | --- | --- |
| Revision | `git rev-parse HEAD` and whether the worktree was clean. | Local checkout. |
| API and method ID | The discovery method ID and API version, for example `directory.groups.get` in `directory_v1`. | Discovery `resources.<resource>.methods.<method>.id`. |
| REST reference | The method's reference URL and the date you read it. | [Google Workspace developer documentation](https://developers.google.com/workspace). |
| Discovery | Both revisions: the one embedded in the pinned Go client and the live one, if you fetched it. | Pinned: `jq .revision "$(go env GOMODCACHE)"/google.golang.org/api@v0.309.0/admin/directory/v1/admin-api.json` (substitute the version from `go.mod` and the API's package directory). Live: `jq .sources.directory internal/responsefields/contracts.json` gives the URL and revision used for partial-response contracts. |
| Go client | The `google.golang.org/api` version from `go.mod` and the transport behavior that affects the result: path template and escaping, query parameters the client always adds (`alt=json`, `prettyPrint=false`), media upload URLs, and how errors are decoded. | Generated `doRequest` and `Do` in `<api>-gen.go`. |
| Emulator path | The route, handler, and service function, as `path:line`. | `internal/directory/directory.go` dispatch and the resource file. |
| Scopes and auth | The method's discovery scopes and the emulator auth mode used (local, enforcing DWD, OIDC). | Discovery `scopes`; `internal/dwd/policy.go`. |
| Assertion | The exact observable result: status, response fields, structured error (`code`, `errors[].reason`, `location`), and follow-up readback of the resource, owner, audit event, or notice. | The test you add or run. |
| Evidence class | One or more of: upstream documentation, discovery, generated client, recorded live fixture (file and case), local observation, fresh live run. | See [evidence classes](#evidence-classes). |
| Result | `matches`, `differs` (state how), or `unresolved` (state what evidence is missing). | Your comparison. |

## Evidence classes

Report each class separately. Do not present one as another.

- **Upstream documentation and discovery** describe the contract. Discovery schemas do not establish dynamic behavior such as error text, ordering, or propagation.
- **Generated client** behavior is established by reading or running the pinned generated package. It shows what the client sends and how it decodes responses, not what Google returns.
- **Recorded live fixtures** in `docs/fixtures` are previous observations of one tenant. Their replay runs against the emulator without credentials. A passing replay shows that the emulator still matches that recording.
- **Local observation** is what the emulator returned at the recorded revision.
- **Fresh live run** requires an authorized disposable test tenant. See [running live probes](../CONTRIBUTING.md#running-live-probes).

## When sources disagree

1. Prefer a fresh or recorded live observation of the same method, version, and scenario over the reference documentation for behavior the documentation does not specify, such as error text or reasons.
2. Prefer the reference documentation over a live observation when the observation could be explained by tenant configuration, propagation, or quota. Record the observation as `unresolved`.
3. Prefer the generated client over the documentation for what goes on the wire: URL escaping, query parameters, and request serialization. The emulator must accept what the pinned client sends.
4. When the pinned client's discovery revision differs from the live discovery revision, check the method in both. If they differ for the behavior you are changing, record both revisions and follow the live one unless the pinned client cannot express it.
5. Record each conflict and the rule you applied in the support guide for that service.

## Undocumented behavior

Behavior that neither the reference nor discovery specifies is unresolved until a live observation exists. Pick the emulator behavior that keeps the documented contract, list the choice under the service guide's compatibility limits, and return an explicit `501` for recognized but unmodeled options rather than an invented success.

## Stale fixtures

A recorded fixture is stale when the emulator change it covers is intentional and the upstream behavior has not been re-observed. Do not edit recorded live values to make a replay pass. Either re-record against an authorized test tenant, or keep the recording, mark the case as a known difference in the service guide with the reason, and adjust the replay expectation in the test with a reference to that note. Fixtures carry no capture date; the [API compatibility audit](API_PARITY_AUDIT.md) records when each set was captured and which discovery revisions applied.

## Worked example: `directory.groups.get`

This record was reproduced at revision `f3326cf` with `google.golang.org/api v0.309.0`.

| Field | Value |
| --- | --- |
| API and method ID | `directory.groups.get`, `directory_v1` |
| REST reference | <https://developers.google.com/workspace/admin/directory/reference/rest/v1/groups/get> |
| Discovery | Pinned client: `20260914`. Live revision used for partial-response contracts: `20261026`. Path `admin/directory/v1/groups/{groupKey}`, `GET`. |
| Go client | `GroupsGetCall.doRequest` in `admin/directory/v1/admin-gen.go` expands `{groupKey}` with path escaping, so `walk+x@example.test` is sent as `walk%2Bx%40example.test`. It always adds `alt=json&prettyPrint=false`. `googleapi.CheckResponse` decodes `error.code`, `error.message`, and `error.errors[]`. |
| Emulator path | `Directory.ServeHTTP` in `internal/directory/directory.go` splits the escaped path, unescapes each segment, and dispatches `groups` to `groupsRoute` in `internal/directory/groups.go`, which resolves the key with `d.lookup("group", key)`. Partial responses are applied by `internal/responsefields`. |
| Scopes and auth | `admin.directory.group` or `admin.directory.group.readonly`. Local auth mode for this example; DWD scope enforcement is covered by `TestDWD*`. |
| Assertion | Get by ID, primary email, and differently cased email all return the same group with `fields=email,id`. A missing key returns `404` with reason `notFound`. `fields=nosuch` returns `400 invalidParameter`. Repeated `fields` returns `400` with `location: fields`. |
| Evidence class | Generated client (read), local observation (run), recorded live fixture `docs/fixtures/directory-parity-live.jsonl` case `group.get`. |
| Result | `matches` for success shape and field masks against the recording. Error message text for the missing key is local behavior; the recorded fixture covers only the success case. |

Reproduce the local observation with `go test ./internal/server -run '^TestOfficialDirectoryGroupsGetKeysAndErrors$' -count=1 -v` and the recorded replay with `go test ./cmd/directory-parity-probe -run '^TestOfficialDirectoryRecordedLive' -count=1 -v`.
