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

SQLite initialization uses the server startup context for migrations, reads, and the initial commit. Startup retries short SQLite lock waits so contention can respond to cancellation. The normal runtime lock wait resumes after startup.

Fixture imports through `POST /_floci/state` validate identity indexes, owners, group cycles, counters, channels, and spreadsheet dimensions and types before replacing state. Organizational unit paths must match their stored keys. Calendar fixture timestamps must use RFC 3339, sheet and chart IDs must fit signed 32-bit integers, and watch counters must leave room for another notice. Unknown or trailing fixture JSON is rejected. These checks apply to the emulator's local fixture API. Some rules apply only to new imports: channel ID and token whitespace, fixture `id` keys, and fixture eligibility flags. A database written by an earlier release that breaks only those rules still opens. Startup still checks fixture owners, calendar timestamps, sheet and chart ID ranges, and identity indexes, and SQLite still requires relationship targets to exist.

Failed commits and panics before commit restore memory and discard the request’s pending notices. Memory mode uses the same request snapshot: a request that fails with an error status or panics leaves state, audit activity, and watch notices unchanged, and notices are queued for delivery only after the request succeeds.

### Memory-mode rollback cost

Each write encodes the whole state before it runs, and a failed write also restores it. Reads are unaffected. The cost grows with total state size, not with the size of the request, and writes are serialized, so it also caps write throughput. Measured on an Apple M-series laptop with Go 1.27.4:

| State size | Example contents | Added per successful write | Added per failed write | Approximate write ceiling |
| --- | --- | --- | --- | --- |
| 42 KiB | 10 users, 5 groups | 0.17 ms | 0.43 ms | 5,000/s |
| 0.7 MiB | 200 users, 50 groups | 3 ms | 7 ms | 300/s |
| 4.4 MiB | 1,000 users, 200 groups | 20 ms | 45 ms, about 60 MB allocated | 50/s |

The write itself takes microseconds. If a large fixture makes writes too slow, set `FLOCI_GWS_MEMORY_ROLLBACK=off`; the Compose files pass it through from the shell or `.env`. Writes then skip the snapshot. A failed request still discards its watch notices, but any state it changed before failing stays changed. The setting has no effect in SQLite mode, which always snapshots. A failed rollback disables further API access. Both signal shutdown and a listener failure drain requests before closing SQLite.

Each successful mutation computes the changed and removed resource rows from the last committed state and applies those changes with audit and outbox updates in one bounded transaction. Snapshot encoding and comparison still scale with organization size. The request lock covers mutation, comparison, and commit. The committed row index advances only after the transaction succeeds. Enforcing mode checks authorization before buffering a protected body, releases the lock during the bounded upload, and checks authorization again under the request lock before proceeding.

The server prepares a stable response while it holds the locks needed to read state. It writes headers and body to the client after releasing those locks. In SQLite mode the transaction commits before the response is sent.

SQLite plus a local volume provides crash recovery on the tested local filesystem. Delivery is at least once. Use channel ID and message number to handle duplicates. If the worker encounters an outbox row with unreadable payload or invalid delivery counters, it logs the row ID and discards that notice so subsequent deliveries can proceed.

## Measure SQLite write cost

```sh
go test ./internal/directory -run '^$' -bench '^BenchmarkSQLiteGroupMutation$' -benchtime=300ms -count=3
```

The benchmark renames a group in a seeded directory of 100 or 1,000 groups. It reports end-to-end Go handler time and SQL rows changed per update. Compare runs on the same machine and filesystem. This benchmark covers a small update with existing audit history.
