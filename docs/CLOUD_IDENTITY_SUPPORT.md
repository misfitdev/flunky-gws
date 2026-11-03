# Cloud Identity v1 support

This is a narrow Cloud Identity Groups surface backed by the configured organization's Directory groups. Official Google Go clients exercise it against the emulator. A live comparison recorded 39 bounded cases on 2026-11-02; 37 normalized request/response cases replay against both memory and SQLite. This is evidence for the cases below, not complete Cloud Identity parity.

| Method | HTTP | Modeled behavior |
| --- | --- | --- |
| `groups.lookup` | `GET /v1/groups:lookup` | Resolve a Directory group by email EntityKey (not by Directory opaque ID) using `groupKey.id`. Namespaces are unsupported. |
| `groups.get` | `GET /v1/groups/{id}` | Return name, group key, aliases, parent, display name, description, labels, and timestamps. |
| `groups.patch` | `PATCH /v1/groups/{id}` | Patch `labels`, `display_name`/`displayName`, or `description`; return a completed Operation containing the typed Group response. Supports discussion forum and security labels. |

Unsupported methods and update masks return explicit errors. Directory group deletion removes the group's Cloud Identity readback. This surface does not model Cloud Identity authorization or asynchronous operation polling.

Security labels cannot be removed. Security-group conversion rejects non-security nested groups, and membership writes enforce the same restriction. External account association and valid but unimplemented labels/methods return `501`; malformed supported input returns explicit errors. Locked/dynamic/external labels, create/list/delete, namespace keys, authorization and propagation delays are not modeled. The v1 discovery document exposes no operation polling method; the observed patches completed immediately.

## Recorded live behavior

- Missing/deleted email lookup returns `403 PERMISSION_DENIED`, with error 2028. Deleted-group `get` also returns `403`, with error 2017 and `google.rpc.ResourceInfo`. These errors deliberately do not distinguish missing resources from inaccessible ones.
- Empty/malformed email keys, missing/mixed masks, empty/invalid labels, and malformed group names preserve observed `errors` and `google.rpc.BadRequest` field details. Invalid security conversion uses HTTP `400` with `FAILED_PRECONDITION` and reason `failedPrecondition`.
- CamelCase `displayName` masks work. A 4,097-character description succeeds and reads back; a presumed 4,096-character limit is not imposed on this API.
- The completed patch Operation has no `name`; its typed Group has `groupKey: {}` and no `additionalGroupKeys`. A fresh `get` provides the actual key and additional keys, including the primary email. Clients must read back state rather than assume the Operation carries every field.
- Rejected local mutations must leave the complete exported state unchanged, including counters and audit activity. Both memory and SQLite regression runs check this.

The [normalized trace](fixtures/cloud-identity-live.jsonl) retains requests, response bodies and completed Operations. IDs, timestamps, customer IDs and disposable names/domains are normalized. Automatic secondary-domain keys are excluded because this emulator models one primary domain. Thirty-seven cases compare the complete normalized request/response; the namespace case instead requires an explicit local `501`, and the membership-rejection case checks rejection across distinct Cloud Identity/Directory transports without claiming membership API parity. Opaque server-generated IDs differ between implementations; validation of arbitrary unassigned upstream IDs is sampled, not exhaustive.

Run the credential-free replay with:

```sh
go test -race ./cmd/cloud-identity-parity-probe -run '^TestOfficialCloudIdentityRecordedLiveContracts$' -count=1
```

The probe defaults to a local emulator. Its explicitly selected `--mode=live` uses the current gcloud user credential and requires `--domain`, `--customer`, `--quota-project` and a `--prefix` beginning with `floci-gcp-`. It creates three uniquely named disposable groups, guards writes to those resources, retries their creation lookup for propagation, and deletes them with a fresh cleanup deadline. Live mode requires authorization to mutate that domain; do not run it in normal CI. No credentials or real tenant identities are stored in the fixtures.
