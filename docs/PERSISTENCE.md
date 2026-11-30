# Persistent state

Set `FLOCI_GWS_STORAGE_MODE=sqlite` and `FLOCI_GWS_DB_PATH` to a file in a writable directory. The default `memory` mode remains available for isolated tests. The SQLite driver is pure Go and works in the static, non-root container.

For a local container with a named state volume, run `docker compose -f compose.yaml -f compose.persistence.yaml up --build floci-gws`. The state file and SQLite journal files live under `/state`, which is writable by UID/GID 65532. Keep the volume between restarts; removing the volume removes state.

The database has a versioned schema. The current schema stores one configured Workspace organization and rejects a different organization on reopen. A successful mutation writes Directory, Settings, ownership, transfer, Sheets, audit, channel, and pending-notice state in one SQLite transaction before returning a response. A failed database write rolls back the in-memory mutation. The pending-notice worker retries failed callbacks after restart; callbacks may be delivered more than once if the process ends after delivery and before acknowledgement is recorded.

`GET /_floci/state` exports a JSON state fixture. `POST /_floci/state` imports only into empty state; add `?reset=true` to replace nonempty state. The fixture endpoint is for local tests under the existing local auth mode. JSON fixtures include active channels, but pending delivery is held in the SQLite outbox and is not part of JSON export. Preserve the SQLite database for exact crash recovery.

SQLite WAL files require the same writable directory as the database. Clean shutdown and abrupt process termination rely on SQLite recovery. Do not copy a live database file without its WAL file; use the fixture export for portable test data.

## Schema and recovery limits

Schema 3 stores organization metadata, individual resources, identity addresses, resource relationships, audit activities, and a delivery outbox in separate tables. Resource JSON preserves extensible API fields; SQL primary/unique keys and deferred foreign keys constrain identities, memberships, ownership, and organizational-unit relationships. State, audit, and outbox commit together using WAL and `synchronous=FULL`. A process lock permits one emulator writer per database, and the organization is bound even before the first API mutation. The database file is created with mode 0600.

Schema 4 adds OIDC signing keys and fixture-registered clients in a separate table, partitioned by issuer. JSON fixture exports and resets leave that table untouched. Authorization codes and UserInfo access tokens remain in memory. Schema 5 adds a separate table for Workspace delegation grants. Access tokens are process-local. Workspace fixture import/export leaves both auth tables untouched. Each schema upgrade adds its table and advances the version in one transaction.

Migrations from schema 0/1/2 are transactional. Schema 2 resources and pending payload/retry metadata migrate to schema 3. Schema 1 non-sync pending events lack recoverable payloads and cause startup to fail explicitly; drain them with the earlier version or reset disposable data. Legacy watches using unsupported target-resource filters must be stopped/recreated before upgrade. Newer schema versions are rejected. Back up durable state before upgrading.

Fixture imports validate identity indexes, owners, group cycles, counters, channels, and spreadsheet dimensions/types before replacing state. Unknown/trailing fixture JSON is rejected. Pending notices are outside JSON fixtures. Imports are local test operations, not Google APIs. Failed commits restore memory before returning an error; a failed rollback disables further API access.

Each mutation currently rewrites the organization's resource rows inside a bounded transaction; this is intended for local test fixtures, not large production data sets. SQLite plus a local volume provides crash recovery on the tested local filesystem, not a distributed database or a guarantee for arbitrary network filesystems. Delivery is at least once: use channel ID and message number to handle duplicates.
