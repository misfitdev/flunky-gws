# Agent instructions for floci-gws

Follow the user's instructions first. Use the [implementation plan](docs/PLAN.md) for scope, the service support matrices linked by the [README](README.md#supported-api-surfaces) for current behavior, and [CONTRIBUTING.md](CONTRIBUTING.md) for the development workflow.

## API changes

- Preserve the API version and wire contract. Before changing routes, fields, selectors, pagination, status codes, or error bodies, identify the exact REST method, read its official reference and discovery document, and inspect the generated Go client where its transport affects the result.
- Add a black-box regression through the official Go client. Use raw HTTP for malformed inputs or other behavior the SDK cannot express. Validate the observable result by reading back the exact resource, field, or structured event.
- Verify reviewer findings against current source and upstream evidence. Treat undocumented behavior as unresolved until verified. Keep SDK compatibility, recorded live fixtures, and a fresh live test distinct in reports.
- Treat IDs as opaque. Split paths before decoding individual segments where a delimiter could be part of a resource key. Validate field types and response selectors before mutating state.
- Keep handlers thin and enforce lifecycle and relationship invariants in the domain service. Scope state to one configured Workspace organization. Keep Workspace customer identity distinct from GCP project identity.
- Keep server configuration under `FLOCI_GWS_*`. Model user archive and suspension as updates, separate from deletion, restore, and ownership transfer. Verify completed transfers with Drive and Calendar ownership readback through the fixtures.

## Locking, storage, and callbacks

- In enforcing mode, authorize before reading a protected upload. Read the bounded body outside shared locks, then recheck authorization under the request lock before mutation and commit. Document lock order and use deterministic interleaving tests for concurrency-sensitive changes.
- Snapshot or encode response data under the lock that protects it. Release shared state and request locks before writing headers or body to the client.
- Commit modeled state, audit events, and pending notices together. On error or panic before commit, restore state and discard notices from that request. Advance any committed-state index only after a successful transaction. Test failed commit followed by retry, and read back durable state after restart. Drain requests before closing storage.
- Apply webhook destination policy when connecting. Disable redirects and use explicit fixture exceptions. Keep delivery and retry outside the request transaction. Use documented Reports watches for group changes and Directory watches for user and alias changes. Do not model group notifications as Workspace Events, Pub/Sub, or CloudEvents.
- Stop watch timers and cancel in-memory delivery when closing the store. Wait for workers outside the state lock.
- Pass the startup context through SQLite initialization. Validate storage invariants at fixture import and migration as well as on API writes.
- Keep authorization-code redemption atomic with token allocation. Apply the current callback policy to stored OIDC registrations.
- Measure a representative workload before adding performance complexity. Record latency and the work the change avoids, such as SQLite rows written, with the workload and measurement method.

## Live probes and fixtures

- Run live probes only with authorization for a disposable test tenant. Verify the returned ID and expected identity before deletion. If creation is ambiguous, report the exact fixture address for manual verification. Use independent bounded cleanup and preserve both the primary failure and any cleanup failure.
- Record observed HTTP statuses and terminal operation outcomes. Use bounded, cancelable polling for propagation. Require method-specific evidence of absence and verify prerequisites before dependent cases. Check structured response and audit fields.
- Route modeled notification mail to an inspectable local sink. Never send real mail. Keep credentials and real tenant data out of logs, fixtures, and issues.

## Containers and verification

- Preserve standalone startup without floci-gcp and exercise both topologies when changing integration. Configure Workspace SDK endpoints explicitly. Keep local bypass, OIDC sign-in, DWD, and GCP credentials separate.
- Use OAuth scopes for live Admin API calls. Keep the emulator's bypass and fixture routes on private test networks.
- Keep the runtime static, digest-pinned, non-root, and read-only with dropped capabilities, no privilege escalation, and only required writable mounts. Use a shell-free health check. Test from the host and the app container when changing container behavior.
- Isolate disposable Compose runs by project and image tag. Let Docker allocate loopback ports and discover bindings after startup. Preserve the primary test failure through log collection and teardown.
- Build for the platform selected by BuildKit. Check health directly without proxying or following redirects. Verify the container exit result before counting a restart as graceful.
- Run the appropriate gates in the [CI guide](docs/CI.md). For Go server changes run module verification, tidy diff, vet, race tests, and the Docker build. Require a passing test in every named suite family. Run joint SDK, DWD restart, or Chromium sign-in gates when changing those paths. Report local, hosted CI, and live Workspace results separately.
- Update the human-facing service and coverage docs when observable behavior or verification changes.
