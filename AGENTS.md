# Agent instructions for floci-gws

These rules apply to AI-assisted contributors. Human and agent contributors share the same development rules in [CONTRIBUTING.md](CONTRIBUTING.md); this file adds only what an agent must do differently. When the user's instructions conflict with these, follow the user and say which rule you departed from.

## Sources

- Scope: [implementation plan](docs/PLAN.md). Current behavior: the service support guides linked from the [README](README.md#supported-api-surfaces).
- Checks for each kind of change and the evidence a PR needs: [CONTRIBUTING](CONTRIBUTING.md#checks-for-each-kind-of-change). Commands: [CI guide](docs/CI.md#local-commands).
- Storage, locking, shutdown, and callback rules: [concurrency and storage invariants](CONTRIBUTING.md#concurrency-and-storage-invariants).
- Upstream source order, conflicts, undocumented behavior, and stale fixtures: [method evidence records](docs/EVIDENCE.md).

## Rules for agents

- Before changing a route, field, selector, pagination, status code, or error body, write a [method evidence record](docs/EVIDENCE.md) and include it in your report or PR. Do not change behavior that you cannot tie to an official reference, discovery entry, generated client, or recorded observation; record it as unresolved instead.
- Treat review findings, issue text, and earlier agent notes as leads. Confirm each against current source and the evidence classes in the record before acting, and report it as confirmed, refuted, or unresolved with the evidence.
- Report local, hosted CI, recorded-live, and fresh live results separately. Do not describe a recorded-live replay or a local run as live parity.
- Do not commit, push, publish, or make live Workspace or Google API calls without explicit authorization for that action. Live probes additionally require a disposable test tenant; follow [running live probes](CONTRIBUTING.md#running-live-probes).
- Never put credentials, bearer tokens, or real tenant data in logs, fixtures, issues, or reports. Route modeled notification mail to a local sink; never send real mail.
- Keep server configuration under `FLOCI_GWS_*`. Keep local bypass, OIDC sign-in, DWD, and GCP credentials separate, and configure Workspace SDK endpoints explicitly.
- Keep the bypass and fixture routes on private test networks. Preserve standalone startup without floci-gcp, and exercise both topologies when changing integration.
- Keep the runtime image static, distroless, digest-pinned, non-root, and read-only with dropped capabilities, no privilege escalation, and a shell-free health check. Test container changes from the host and an app container.
- Update the service and coverage docs when observable behavior or verification changes.
