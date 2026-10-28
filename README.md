# floci-gws

A containerized Google Workspace API emulator for local testing. The Go server is tested with Google's official Go API clients and packaged in a distroless image that runs as a non-root user. The current scope covers Directory group and account CRUDL, member roles, group settings, account archive/suspend/delete/restore, Admin Reports activities, and webhook notices. Offboarding uses the separate Data Transfer API to move modeled Drive and Calendar ownership, with readback to verify it. Full Drive and Calendar APIs are later work. An opt-in integration will run it beside [floci-gcp](https://github.com/floci-io/floci-gcp) so applications can test Workspace and GCP calls in the same local environment.

The standalone container, Directory v1 routes, Groups Settings v1 `get`/`patch`/`update`, Admin Reports v1 activity and watch routes, and a narrow Data Transfer v1 workflow are implemented. Milestone 1 delivers standalone floci-gws; milestone 2 adds opt-in integration beside floci-gcp. A disposable simulated app will exercise the integrated mode, obtaining a test bearer from floci-gcp and using official Go clients against both containers. This exercises the OAuth request flow but does not validate Workspace permissions. See the [implementation plan](docs/PLAN.md), [Directory support matrix](docs/DIRECTORY_SUPPORT.md), [Groups Settings support](docs/GROUP_SETTINGS_SUPPORT.md), [Reports support](docs/REPORTS_SUPPORT.md), and [Data Transfer support](docs/DATA_TRANSFER_SUPPORT.md) for scope and current limits. [AGENTS.md](AGENTS.md) and [CONTRIBUTING.md](CONTRIBUTING.md) describe how to develop it.

## Standalone container

```sh
docker compose up -d --build
curl --fail http://127.0.0.1:4590/healthz
go run ./cmd/standalone-smoke
docker compose down
```

Compose binds the host port to loopback and runs the distroless image with a read-only root filesystem, no Linux capabilities, and no privilege escalation. The server requires `FLOCI_GWS_AUTH_MODE=local` and `FLOCI_GWS_DOMAIN`; the former is a test-only mode and does not authorize Workspace requests. Compose sets the domain to `example.test`. HTTP webhook callbacks are limited to loopback and the comma-separated hostnames in `FLOCI_GWS_HTTP_CALLBACK_HOSTS`; Compose allows `host.docker.internal` for local callbacks. The standalone smoke app uses official Google Go clients and a local callback listener to exercise the full milestone 1 workflow. See [standalone verification](docs/STANDALONE_VERIFICATION.md) for the gate. Directory v1, Groups Settings v1, Admin Reports v1, Data Transfer v1, emulator-only ownership fixtures, and `/healthz` routes are available. Run `go test ./...` and `go vet ./...` for source checks.

## CI

[GitHub Actions](.github/workflows/ci.yml) defines the private-repository test matrix: Go quality/race and vulnerability gates, named official-client API suites, macOS/Windows tests, and host plus application-container standalone workflows. The [CI guide](docs/CI.md) lists the jobs and local equivalents. These workflows take effect after the files are committed and pushed; the current checkout's passing checks are local evidence.
