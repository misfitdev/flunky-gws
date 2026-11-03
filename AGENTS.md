# Guidance for coding agents in floci-gws

This file adapts the operating rules in floci-gcp's `AGENTS.md` for this Go repository. Follow the user's instructions first. The [implementation plan](docs/PLAN.md) is the product and architecture contract; the [Directory support matrix](docs/DIRECTORY_SUPPORT.md) records currently implemented methods and limits.

## First principles

1. Preserve the published Google Workspace API version and wire behavior for each supported method.
   This repository owns all acceptance/merge/release validation. Downstream applications may depend on this emulator; its validation must not depend on their source, images, workflows or test outcomes.
2. Validate application-facing paths with Google's official Go API clients, not only hand-written HTTP.
3. Keep changes small, testable, and consistent with the established repository code once it exists.
4. Make unsupported behavior explicit. Never claim full API compatibility from a partial implementation.
5. Model one configured Workspace organization in the current milestones. Keep its identity distinct from floci-gcp project identity.

Google's `google.golang.org/api` packages are generated **clients**, not an emulator server framework. Use them as a compatibility target and source of client behavior. Implement server handlers from the service's REST reference and discovery document.

## Protocol and evidence

Before changing routes, fields, pagination, status codes, error details, or supported operations:

1. Name the API, version, method, and HTTP transport.
2. Read the official Workspace REST method reference and discovery document for that version.
3. Inspect the relevant generated Go client call when URL construction, headers, decoding, or media behavior matters.
4. Add or update an official-client black-box test. Use direct HTTP only for behavior the client cannot express.
5. Record unresolved upstream differences in the PR or support matrix. If live-service comparison was not done, do not call the result exact parity.

Do not transfer assumptions among Directory, Admin Reports, Gmail, Drive, Calendar, and Sheets. Their paths, event mechanisms, errors, and pagination conventions differ. The [contributor protocol guide](CONTRIBUTING.md#protocol-compatibility-and-upstream-evidence) gives the source hierarchy.

## Architecture and state

- Keep HTTP handlers thin: parse and validate the wire request, call a domain service, encode the wire response.
- Put lifecycle and relationship invariants in domain services, never in unlocked handler prechecks.
- Access data through repositories for the configured Workspace organization. Treat user-controlled IDs as opaque, including delimiters.
- Start with in-memory state; add persistence only with a documented schema, migration path, and restart tests.
- For a concurrency-sensitive change, state the invariant, inventory competing operations, define lock order, and test deterministic interleavings. Follow [Concurrency and storage invariants](CONTRIBUTING.md#concurrency-and-storage-invariants).
- When a Directory or Group Settings mutation has a documented audit event, record the state change and Admin Reports activity together, then queue webhook delivery. Never emit an activity for a rejected mutation. Keep callback retries out of the request transaction.
- Treat user archive and suspension as Directory User field updates; treat deletion, restore, and ownership reassignment as separate calls. A completed Data Transfer must change eligible modeled Drive and Calendar owners and support readback.
- Keep configuration under `FLOCI_GWS_*`. Default port is planned as 4590; check code/config once implemented before documenting it as shipped.

## Container and floci-gcp integration

- Keep floci-gws and floci-gcp as separate containers and data stores. Connect them with a user-defined Docker network for joint tests.
- Support both standalone floci-gws operation and opt-in integration beside floci-gcp. Neither startup nor Workspace requests may depend on floci-gcp in standalone mode; exercise the same Workspace workflow in both modes.
- Complete the standalone Workspace workflow as milestone 1, then full application workflows and persistence as milestone 2 before treating the integrated floci-gcp workflow as milestone 3. Broader service coverage follows concrete consumer demand.
- Configure Workspace clients' endpoints explicitly; there is no general Workspace `*_EMULATOR_HOST` contract.
- Do not assume a GCP project ID is a Workspace customer or that floci-gcp IAM grants Workspace permissions.
- Real Admin API calls require OAuth scopes; an API key is not a substitute. Make token bypass explicit for local tests and keep its endpoint off public interfaces. Do not describe the emulator's bypass as production authentication.
- The joint simulated app may request an OAuth-shaped token from floci-gcp's `/token` endpoint. Its current token is an opaque stub; verify bearer propagation without claiming Workspace scope or delegated-admin enforcement.
- No Docker socket or sidecar is required by the initial floci-gws design.
- Build a digest-pinned distroless final image with a static Go binary, CA certificates, and a fixed non-root UID/GID. Use a binary or external health probe because the final image has no shell.
- Keep the container root filesystem read-only, drop capabilities, disable privilege escalation, and mount only paths that need writes. Check webhook delivery and persistence under these settings; treat rootless engine compatibility as a separately tested property.
- Validate from inside the application container as well as from the host; `localhost` has a different meaning in each.
- Group-change notifications use Admin Reports `activities.watch` webhooks. Directory user and alias watches have separate channels. The Workspace Events API does not currently offer a Groups target. Do not invent a Pub/Sub or CloudEvents Group notification contract.
- Support notification-email options only where a real API exposes them. Route any modeled mail to an inspectable local sink; never send real email.

## Testing and development workflow

The Go server foundation exists. Run these checks for changes to it:

```sh
go mod verify
go mod tidy -diff
go test -race ./...
go vet ./...
docker build -t floci-gws:local .
```

Go 1.27.3 or later is required for the patched standard library. The private-repository [CI matrix](docs/CI.md) runs named official-client suites and the standalone container workflow. CI has no live Workspace credentials; report live-service proof separately. GitHub branch protection is unavailable on the current private-repository plan, so passing CI cannot be described as an enforced merge requirement.

For protocol changes, run focused service tests and an official Google Go client round trip. Cover Directory, Groups Settings, Reports, and Data Transfer with their respective clients. For transfer changes, read back Drive and Calendar ownership; a successful transfer status alone is insufficient. For container or integration changes, run the joint Compose workflow with floci-gcp. Report local unit, emulator SDK, container integration, and live Google Workspace evidence separately.

Before editing, check `bd ready` and the relevant issue. Before finishing, update its status and acceptance notes; push the Dolt Beads database to the configured DoltHub remote. Keep secrets and real customer data out of Beads.

## Code and documentation style

- Use ordinary Go formatting (`gofmt`) and idiomatic error handling. Do not ignore returned errors.
- Pass `context.Context` through request-scoped operations and use bounded timeouts for external calls.
- Avoid package-global mutable organization state. Keep logs useful without recording tokens or message content.
- Prefer clear names and small interfaces tied to real storage or test seams. Do not introduce broad abstractions before a second use exists.
- Update README, support matrix, config examples, and tests when behavior changes. Avoid documenting planned commands as if they already work.
- Follow focused PRs and Conventional Commit titles described in [CONTRIBUTING.md](CONTRIBUTING.md).

## Handoff

If upstream behavior is unclear, first state the uncertainty and evidence available. If a task requires changing the single-organization model or coupling it to floci-gcp internals, surface the tradeoff before broad implementation. Do not make release, publication, or compatibility claims unsupported by tests.

<!-- entire-agent:begin -->
Read .entire/agent-guide.md for this repository's workflow, source inspection, and verification guidance.
@.entire/agent-guide.md
<!-- entire-agent:end -->
