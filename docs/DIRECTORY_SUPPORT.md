# Directory v1 support matrix

This matrix describes the Directory implementation tested with `google.golang.org/api/admin/directory/v1`. Routes and fields were checked against the Directory discovery document (`admin:directory_v1`, revision `20261026`). SDK round trips prove client interoperability with this emulator, not exact parity with live Google Workspace. State survives restart when SQLite mode is enabled.

| Resource | Methods | Implemented behavior |
|---|---|---|
| `groups` | `insert`, `get`, `list`, `update`, `patch`, `delete` | Stable IDs, email/name/description, external IDs, domain/customer lists, pagination, rename, alias lookup, deletion. |
| `groups.aliases` | `insert`, `list`, `delete` | Unique aliases within the local identity index; same-domain aliases. |
| `members` | `insert`, `get`, `list`, `update`, `patch`, `delete`, `hasMember` | OWNER/MANAGER/MEMBER changes, delivery settings, direct and nested membership, role filter, pagination, cycle rejection. |
| `users` | `insert`, `createGuest`, `get`, `list`, `update`, `patch`, `delete`, `undelete`, `makeAdmin`, `signOut` | Profile JSON, custom schemas, archive/suspend, soft delete and restore, admin status, search subset, projection, pagination. Passwords are validated but never stored or returned. |
| `users.aliases` | `insert`, `list`, `delete` | Unique same-domain aliases and lookup by alias. |
| `users.photos` | `get`, `update`, `patch`, `delete` | Stores and returns photo metadata and encoded data. |
| `orgunits` | `insert`, `get`, `list`, `update`, `patch`, `delete` | Hierarchy, path rename/move, user path updates, child and occupied-unit deletion guards. |

`users.watch` and `users.aliases.watch` register separate webhook channels for supported changes. Successful Directory and Groups Settings mutations record the modeled Admin Reports activities described in [Reports support](REPORTS_SUPPORT.md).

## Current compatibility limits

- The standalone runtime requires a primary `FLOCI_GWS_DOMAIN` and uses one synthetic customer ID (`C-<domain>`). `my_customer` resolves to that customer before any resource exists. New users and groups, list queries, guest customer selection, and org-unit routes reject a different domain/customer. External group members and guest email addresses may use other domains. Secondary domains in the same organization, reseller access, and real admin identity are not modeled. Alias creation is limited to the owner's domain. Isolated in-process tests may use an unconfigured store to exercise cross-domain protocol cases.
- Group search supports simple `email:<text>` and `name:<text>` matching. User search supports simple email, archived, suspended, and org-unit predicates. Compound/wildcard queries, event-filtered user lists, and `domain_public` view return explicit `501` errors.
- Pagination uses an offset token over the current in-memory list. Concurrent mutations can change page boundaries. IDs and ETags are synthetic.
- User fields not classified as output-only are preserved as JSON, but this does not implement every upstream field validation or side effect. `users.update` uses documented patch semantics: omitted fields survive a `PUT`. User creation requires an 8-100 character ASCII password or a supported MD5/SHA-1 hash; `crypt` is explicitly unsupported. Computed full names follow given/family names. Renaming a user or group retains its former address as an alias. Guest creation uses the external address directly and requires a customer when no primary domain exists.
- Photos are stored without image decoding, size limits, or resizing. Membership delivery settings are stored but do not send mail. Derived membership listing is a simple traversal and does not reproduce every Google response detail.
- Google [documents rejection of cycles in group memberships](https://developers.google.com/workspace/admin/directory/v1/guides/manage-group-members), but neither that guide nor the [`members.insert` reference](https://developers.google.com/workspace/admin/directory/reference/rest/v1/members/insert) specifies the error body. Live Directory v1 tests on 2026-10-27 (discovery revision `20261026`) with disposable `floci-gcp-` groups and delegated group-management access observed HTTP `412`, reason `conditionNotMet`, `location: If-Match`, and `locationType: header`. Self-membership returned `Cyclic memberships not allowed: <group email>`; a reverse link after a confirmed nested `GROUP` membership and 20-second wait returned `Condition not met`. The emulator now uses those observed responses. Google documents up to a 10-minute delay before child members appear in a parent; the emulator exposes nested membership immediately. A live insert without explicit member type initially returned `USER`, so the comparison specified `GROUP` and verified it by readback before testing the reverse link.
- Deletion keeps users available to `showDeleted=true` and reserves their addresses; undelete has no expiry window. User deletion removes direct group memberships. No real email is sent.
- State defaults to memory; [SQLite mode](PERSISTENCE.md) persists the shared organization state. The local auth mode does not validate OAuth scopes or principals. [Groups Settings v1](GROUP_SETTINGS_SUPPORT.md), [Admin Reports v1](REPORTS_SUPPORT.md), and [Data Transfer v1](DATA_TRANSFER_SUPPORT.md) now share this user and group store.

## Recorded live comparisons

[The parity audit](API_PARITY_AUDIT.md) records 26 fresh disposable-group comparisons, replayed against memory and SQLite handlers. These cover success readback, malformed and duplicate input, missing resources, partial-response validation, and mutation rejection. Automatic secondary-domain aliases are excluded because secondary domains are outside this model. The probe does not establish parity for live user mutations, photos, org units, quotas, licensing, or authorization. `groups.list`/`members.list` cap pages at 200 and `users.list` at 500.
