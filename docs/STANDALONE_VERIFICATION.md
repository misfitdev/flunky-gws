# Standalone milestone verification

Milestone 1 runs one floci-gws container, with no floci-gcp service or token endpoint. From the repository root:

```sh
go test -race ./...
go vet ./...
docker compose up -d --build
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

The container check observed exit code 0 after SIGTERM and Docker settings of UID/GID 65532, a read-only root filesystem, all capabilities dropped, no privilege escalation, and no privileged mode. This proves the Compose configuration on the tested Docker engine; rootless-engine compatibility has not been separately exercised. State is in memory and disappears after container removal. See the service support matrices for method and live-parity limits.
