# Standalone container verification

This workflow starts floci-gws by itself in local auth mode. Run it from the repository root with Docker Compose and Go 1.27.4 or later.

```sh
go test -race ./...
go vet ./...
docker compose up -d --build --wait --wait-timeout 120
container_id=$(docker compose ps -q floci-gws)
docker exec "$container_id" /floci-gws --healthcheck
go run ./cmd/standalone-smoke
docker compose --profile smoke build standalone-smoke
docker compose --profile smoke run --rm --use-aliases standalone-smoke
docker stop --timeout 12 "$container_id"
docker inspect --format '{{.State.ExitCode}} {{.State.Status}}' "$container_id"
docker compose down
```

The smoke app uses official Directory v1, Groups Settings v1, Reports v1, and Data Transfer v1 Go clients. It exercises group and user create/get/list/update/patch/delete, user archive/suspend/restore, member role changes, group Settings, Reports group notices, Directory user add/update notices, and Drive/Calendar transfer with ownership readback before and after source deletion. It runs once from the host and once as a disposable non-root container on the Compose network. It uses emulator-only fixture routes for Drive and Calendar ownership; it does not claim full APIs for those services. The callback host defaults to `host.docker.internal` for host execution and is set to `standalone-smoke` inside the app container. The Workspace endpoint defaults to `http://127.0.0.1:4590/` on the host and is set to `http://floci-gws:4590/` inside the app container. The configured organization defaults to `example.test` in the smoke app and Compose.

Expect exit code 0 after SIGTERM. The [CI job](CI.md) also inspects UID/GID 65532, read-only root filesystem, dropped capabilities, and privilege settings. Container non-root execution and rootless Docker are separate properties. This walkthrough uses in-memory state. For SQLite recovery and forced restart checks, see [persistence](PERSISTENCE.md) and the [DWD workflow](DWD_SUPPORT.md#verification).
