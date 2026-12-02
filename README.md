# floci-gws

floci-gws is a Google Workspace emulator for local development and integration testing. Use it to test Workspace API calls, Google-style sign-in, or delegated service-account access. Run it on its own or beside [floci-gcp](https://github.com/floci-io/floci-gcp) to test an application that uses Workspace and GCP together.

## Start the emulator

From this checkout, with Docker and Compose installed:

```sh
docker compose up -d --build --wait floci-gws
curl --fail http://127.0.0.1:4590/healthz
```

This starts a single Workspace organization, `example.test`, with in-memory state and local test authentication. The published endpoint is `http://127.0.0.1:4590/`. On the Compose network, use `http://floci-gws:4590/`. Configure each Workspace client with an explicit endpoint. Use `docker compose down` when you finish.

To keep Workspace state across restarts, use the persistence override:

```sh
docker compose -f compose.yaml -f compose.persistence.yaml up -d --build --wait floci-gws
```

The SQLite database and journal live in a named volume under `/state`. Keep that volume to retain state. The Compose image runs as a fixed non-root user with a read-only root filesystem, dropped capabilities, and privilege escalation disabled. [Persistence and recovery](docs/PERSISTENCE.md) · [Container security](docs/CONTAINER_SECURITY.md)

## Run Workspace and GCP side by side

Install [just](https://just.systems) and run `just joint`. Workspace defaults to `http://127.0.0.1:4590/` and GCP to `http://127.0.0.1:4588/`. For a container on the same Compose network, use `http://floci-gws:4590/` and `http://floci-gcp:4588/`.

Use `just dev` for Workspace alone. Both commands keep state by default. Set `FLOCI_DEV_PERSISTENCE=off` for an in-memory stack and reuse that setting with the corresponding stop, status, or log command. Compose projects are separate by checkout and persistence mode. The stop commands retain named volumes.

`FLOCI_DEV_PROJECT` adds a prefix to the derived project name. If a previous run used it as a full name, its old project and volumes remain under that name. Use the same prefix for start, stop, status, and logs.

If the joint stack's default ports are occupied, run `FLOCI_GWS_DEV_PORT=14590 FLOCI_GCP_DEV_PORT=14588 just joint` and use the URLs printed at startup. See the [joint verification guide](docs/JOINT_VERIFICATION.md) or the [manual workflow](docs/E2E_MANUAL.md).

## Choose an authentication mode

| What you are testing | How to configure it |
| --- | --- |
| Local Workspace API calls | Use `FLOCI_GWS_AUTH_MODE=local`, which the Compose files set, on a private dev or test endpoint. The binary requires this variable when run outside Compose and listens on `FLOCI_GWS_ADDR` (default `:4590`). In-memory state rolls back failed writes by default; see [memory-mode rollback cost](docs/PERSISTENCE.md#memory-mode-rollback-cost) before using large fixtures. |
| An application's Google sign-in | Configure the local OIDC issuer and register the exact redirect URI. Seed an active Directory test account. Configure GCP SDK endpoints and backend credentials separately. [OIDC setup](docs/OIDC_SUPPORT.md) |
| A service account acting on behalf of a Workspace user | Use `FLOCI_GWS_AUTH_MODE=enforcing` and register the service-account key and permitted scopes. [Domain-wide delegation setup](docs/DWD_SUPPORT.md) |

Keep emulator endpoints private. The joint smoke app uses an opaque floci-gcp test bearer and verifies exchange and propagation. Workspace scope, subject, and role enforcement are covered by the separate DWD checks.

For a host application with a callback on port 8080, start the joint stack with a local issuer:

```sh
FLOCI_GWS_OIDC_ISSUER=http://127.0.0.1:4590 \
FLOCI_GWS_OIDC_CLIENTS='[{"client_id":"local-app","client_secret":"local-test-secret","redirect_uris":["http://127.0.0.1:8080/callback"]}]' \
just joint
```

Configure the app to discover the issuer at `http://127.0.0.1:4590`. Use matching test client credentials and an active test account in `example.test`.

## Supported API surfaces

| API | Modeled workflows |
| --- | --- |
| [Directory v1](docs/DIRECTORY_SUPPORT.md) | Users, groups, memberships, aliases, photos, organizational units, and user lifecycle. |
| [Groups Settings v1](docs/GROUP_SETTINGS_SUPPORT.md) | Read and update group policy fields, with documented configuration and delivery limits. |
| [Admin Reports v1 and Directory watches](docs/REPORTS_SUPPORT.md) | Audit activity, local webhook notices, and channel lifecycle. |
| [Data Transfer v1](docs/DATA_TRANSFER_SUPPORT.md) | Offboarding transfers and ownership readback for modeled Drive files and Calendar events through fixtures. |
| [Cloud Identity v1](docs/CLOUD_IDENTITY_SUPPORT.md) | Group lookup and selected label and metadata operations. |
| [Sheets v4](docs/SHEETS_SUPPORT.md) | Spreadsheet and grid metadata, selected values operations, and org charts. |

The service guides list supported methods and limits. Use the [API compatibility audit](docs/API_PARITY_AUDIT.md) and [coverage guide](docs/COVERAGE.md) to check the evidence behind compatibility claims.

## Container releases

See [releases](https://github.com/misfitdev/flunky-gws/releases) for versioned Linux containers and their digests. The [release guide](docs/RELEASE.md) shows how to verify provenance and run a published image.

## Verify or contribute

Run `go run ./cmd/standalone-smoke` against the default standalone stack with Go 1.27.4 or later. Run `python3 scripts/e2e` with Docker Compose for the disposable joint SDK workflow. The [CI guide](docs/CI.md) lists the full set of checks and local commands. See [CONTRIBUTING.md](CONTRIBUTING.md) for development and review, and [the implementation plan](docs/PLAN.md) for project scope.
