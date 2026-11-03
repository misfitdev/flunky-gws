# Cloud Identity v1 support

This is a narrow Cloud Identity Groups surface backed by the configured organization's Directory groups. It is covered by an official Google Go client round trip against the emulator; live Google parity has not been verified.

| Method | HTTP | Modeled behavior |
| --- | --- | --- |
| `groups.lookup` | `GET /v1/groups:lookup` | Resolve a Directory group by email EntityKey (not by Directory opaque ID) using `groupKey.id`. Namespaces are unsupported. |
| `groups.get` | `GET /v1/groups/{id}` | Return name, group key, aliases, parent, display name, description, labels, and timestamps. |
| `groups.patch` | `PATCH /v1/groups/{id}` | Patch `labels`, `display_name`, or `description`; return a completed Operation containing the typed Group response. Supports discussion forum and security labels. |

Unsupported methods and update masks return explicit errors. Directory group deletion removes the group's Cloud Identity readback. This surface does not model Cloud Identity authorization or asynchronous operation polling.

Security labels cannot be removed. Security-group conversion rejects non-security nested groups, and membership writes enforce the same restriction. External account association and valid but unimplemented labels/methods return `501`; malformed supported fields/masks return `400`. Locked/dynamic/external labels, create/list/delete, namespace keys, authorization, propagation delays, and operation polling are not modeled. Error text for this surface has not been compared with the live service: delegated scope acquisition currently fails with `unauthorized_client`, and the available ADC identity encounters `SERVICE_DISABLED`.
