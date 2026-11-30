# floci-gws

A containerized Google Workspace API emulator for local testing. The Go server is tested with Google's official Go API clients and packaged in a distroless image that runs as a non-root user. The current scope covers Directory group and account CRUDL, member roles, group settings, account archive/suspend/delete/restore, Admin Reports activities, and webhook notices. Offboarding uses the separate Data Transfer API to move modeled Drive and Calendar ownership, with readback to verify it. Full Drive and Calendar APIs are later work. An opt-in integration runs it beside [floci-gcp](https://github.com/floci-io/floci-gcp) so applications can test Workspace and GCP calls in the same local environment.

The standalone container, Directory v1 routes, Groups Settings v1 `get`/`patch`/`update`, Admin Reports v1 activity and watch routes, and a narrow Data Transfer v1 workflow are implemented. Narrow Cloud Identity v1 group labels and Sheets v4 values/chart methods are also available, along with opt-in SQLite state. Milestone 1 delivers standalone floci-gws. Milestone 2 adds the Workspace methods and persistent state required for full application workflows. Milestone 3 adds opt-in integration beside floci-gcp. The repository-owned E2E runner exercises the integrated mode, obtaining a test bearer from floci-gcp and using official Go clients against both containers. This exercises the OAuth request flow but does not validate Workspace permissions. See the [implementation plan](docs/PLAN.md), [Directory support matrix](docs/DIRECTORY_SUPPORT.md), [Groups Settings support](docs/GROUP_SETTINGS_SUPPORT.md), [Reports support](docs/REPORTS_SUPPORT.md), [Data Transfer support](docs/DATA_TRANSFER_SUPPORT.md), [Cloud Identity support](docs/CLOUD_IDENTITY_SUPPORT.md), [Sheets support](docs/SHEETS_SUPPORT.md), and [persistence guide](docs/PERSISTENCE.md) for scope and current limits. The [API parity audit](docs/API_PARITY_AUDIT.md) separates observed live behavior, documentation evidence, and remaining gaps. [AGENTS.md](AGENTS.md) and [CONTRIBUTING.md](CONTRIBUTING.md) describe how to develop it.

## Standalone container

```sh
docker compose up -d --build
curl --fail http://127.0.0.1:4590/healthz
go run ./cmd/standalone-smoke
docker compose down
```

Compose binds the host port to loopback and runs the distroless image with a read-only root filesystem, no Linux capabilities, and no privilege escalation. Set `FLOCI_GWS_DOMAIN` for the modeled organization. Compose defaults to test-only `FLOCI_GWS_AUTH_MODE=local`. Enable `enforcing` to validate delegated Workspace credentials. Compose sets the domain to `example.test`. HTTP webhook callbacks are limited to loopback and the comma-separated hostnames in `FLOCI_GWS_HTTP_CALLBACK_HOSTS`; Compose allows `host.docker.internal` for local callbacks. The standalone smoke app uses official Google Go clients and a local callback listener to exercise the full milestone 1 workflow. See [standalone verification](docs/STANDALONE_VERIFICATION.md) for the gate. Directory v1, Groups Settings v1, Admin Reports v1, Data Transfer v1, emulator-only ownership fixtures, and `/healthz` routes are available. Run `go test ./...` and `go vet ./...` for source checks.

To keep state across restarts, use `docker compose -f compose.yaml -f compose.persistence.yaml up -d --build floci-gws`. This mounts a writable volume at `/state` while the root filesystem stays read-only. See the [persistence guide](docs/PERSISTENCE.md) for seed/reset/export and recovery behavior.

## CI

[GitHub Actions](.github/workflows/ci.yml) runs Go quality/race and vulnerability gates, named official-client API suites, macOS/Windows tests, host plus application-container standalone workflows, and the repository-owned Workspace E2E gate. The [CI guide](docs/CI.md) lists the jobs, local equivalents, and required-check configuration.

The opt-in [joint verification setup](docs/JOINT_VERIFICATION.md) runs both emulators on an isolated Docker network; standalone startup remains unchanged.

Run the repository-owned merge check with `python3 scripts/e2e`. The [manual curl guide](docs/E2E_MANUAL.md) performs the same scenario without an application dependency.

## Local development with Just

With [just](https://just.systems) and Docker Compose installed, `just dev` starts only floci-gws; `just joint` starts floci-gws beside the digest-pinned floci-gcp image. **Both persist state by default.** To use memory-only state, set `FLOCI_DEV_PERSISTENCE=off` for the command:

```sh
just dev                          # GWS with SQLite
FLOCI_DEV_PERSISTENCE=off just dev # GWS in memory
just joint                        # GWS and GCP with named volumes
FLOCI_DEV_PERSISTENCE=off just joint # Both in memory, with no data volumes
```

Use `just dev-stop` or `just joint-stop` to stop the corresponding stack. When stopping, checking status, or following logs for a memory-only run, set `FLOCI_DEV_PERSISTENCE=off` on that command too; the modes use separate Compose projects. The memory-only joint stack uses tmpfs for floci-gcp's image-declared data directory, so neither container receives a data volume. Stop commands retain persistent volumes. The separate E2E script remains disposable and isolated.

The stacks publish only loopback ports: Workspace at `http://127.0.0.1:4590/` and, for joint mode, GCP at `http://127.0.0.1:4588/`. If a joint host port is occupied, choose free ports, for example `FLOCI_GWS_DEV_PORT=14590 FLOCI_GCP_DEV_PORT=14588 just joint`, and configure the application with those same endpoints. `just dev-status` and `just joint-status` show container status; `just dev-logs` and `just joint-logs` follow logs.

## Local Google sign-in

Opt in by setting the issuer and registering your app's exact callback. For a host application listening on port 8080:

```sh
FLOCI_GWS_OIDC_ISSUER=http://127.0.0.1:4590 \
FLOCI_GWS_OIDC_CLIENTS='[{"client_id":"local-app","client_secret":"local-test-secret","redirect_uris":["http://127.0.0.1:8080/callback"]}]' \
just joint
```

Seed a Directory account in `example.test` and point your app's local OIDC discovery at `http://127.0.0.1:4590`. The account picker is for test accounts. Configure the app's GCP SDK endpoints and backend credentials separately. See the [OIDC support guide](docs/OIDC_SUPPORT.md) for client configuration, container networking, and the browser-to-Pub/Sub check.


## Local Workspace delegation

For apps that use a service account on behalf of a Workspace user, enable `FLOCI_GWS_AUTH_MODE=enforcing`, set the local token URL and control token, and register a service-account public key with its Workspace scopes. This mode runs standalone and validates the delegated user and permitted methods. [DWD setup and method matrix](docs/DWD_SUPPORT.md)
