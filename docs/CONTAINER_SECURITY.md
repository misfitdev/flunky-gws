# Container security

This guide lists every image the repository runs, how each is hardened, and what a compromised process inside one could still reach. It describes local and CI test stacks; floci-gws is not a production service.

## Image inventory

| Image | Role | Base | Runs in | User | Read-only root | Other settings |
| --- | --- | --- | --- | --- | --- | --- |
| `floci-gws` (`Dockerfile` target `runtime`) | Emulator | `gcr.io/distroless/static-debian12:nonroot`, digest-pinned | Standalone, joint, DWD, E2E | `65532:65532` | Yes; SQLite under the `/state` volume | All capabilities dropped, `no-new-privileges`, `pids_limit: 128`, shell-free health check |
| `standalone-smoke` (target `smoke`) | Official-client test app | Same distroless base | Standalone and joint `smoke` profile | `65532:65532` | Yes | All capabilities dropped, `no-new-privileges` |
| `workspace-e2e` (target `e2e`) | Official-client E2E app | Same distroless base | Joint `e2e` profile | `65532:65532` | Yes; evidence under the `/evidence` volume | All capabilities dropped, `no-new-privileges` |
| `floci/floci-gcp` | GCP emulator, third-party | Not distroless: it has a shell and an entrypoint script | Joint only | `1001:0` (Compose override) | Yes; data under `/app/data`, `/tmp` as tmpfs | All capabilities dropped, `no-new-privileges`, `pids_limit: 512`, digest-pinned |
| `golang:1.27.4-alpine` | Build stage only | Digest-pinned | Image builds | n/a | n/a | Never runs as a service |

floci-gcp is the one exception to the distroless rule. Its image is published by the floci-gcp project, so this repository pins its digest and restricts it at run time instead of rebuilding it. It runs with group `0` because its image expects that; it has no capabilities, so group `0` grants only file access within its own container filesystem. It logs failed attempts to reach a Docker socket for Cloud Run jobs; none is mounted.

No service is privileged, shares a host namespace (PID, network, IPC, or user), mounts a host path, or mounts the Docker socket. Published ports bind to `127.0.0.1` only.

## Check a running stack

```sh
container_id=$(docker compose ps -q floci-gws)
docker inspect "$container_id" --format '{{.Config.User}} ro={{.HostConfig.ReadonlyRootfs}} priv={{.HostConfig.Privileged}} drop={{.HostConfig.CapDrop}} sec={{.HostConfig.SecurityOpt}} pid={{.HostConfig.PidMode}} net={{.HostConfig.NetworkMode}} ports={{.HostConfig.PortBindings}}'
docker run --rm --pid="container:$container_id" alpine sh -c 'grep -E "^(Uid|Gid|CapEff|CapBnd|NoNewPrivs|Seccomp):" /proc/1/status'
```

Expect UID and GID `65532`, `CapEff` and `CapBnd` of `0000000000000000`, `NoNewPrivs: 1`, and `Seccomp: 2` (Docker's default filter). For the joint stack, run the same commands against `floci-gcp` and expect UID `1001`, GID `0`, and the same capability and seccomp values. The hosted container job checks the `docker inspect` values on every run.

On 2026-12-01 these checks produced the expected values for `floci-gws` in the standalone stack and for both services in `just joint`, on Docker Engine 29.8.2 in OrbStack on macOS (arm64). Rootless Docker and Linux hosts with user-namespace remapping were not tested.

## What a compromised container can reach

If an attacker controls the floci-gws process:

- Everything the process holds: Workspace state, the DWD admin token, OIDC client secrets, and issued bearer tokens. These are test credentials only; never configure real ones.
- The `/state` volume, read and write.
- Other services on the same Compose network. In the joint stack this includes floci-gcp, which accepts its opaque local bearer.
- Outbound network access. The standalone stack's default network permits egress, and `host.docker.internal` resolves to the Docker host, so loopback-only services on the host are reachable through that gateway. The repository-owned E2E network is `internal: true` and has no egress.
- The kernel's system call interface, as filtered by Docker's default seccomp profile, with no capabilities and no way to gain them.

It cannot reach host files, the Docker API, or other containers' filesystems through any configured mount, and cannot listen on host interfaces other than the published loopback port.

## What these controls do and do not isolate

Non-root execution, dropped capabilities, `no-new-privileges`, and seccomp reduce what a compromised process can do inside the shared kernel. They do not create a separate kernel. A kernel vulnerability reachable through the allowed system calls still crosses the container boundary.

- **User namespaces.** Docker supports mapping container UIDs to unprivileged host UIDs, but it is not enabled by default. Without it, UID `65532` in the container is UID `65532` in the kernel that runs it.
- **Rootless Docker** runs the daemon itself as an unprivileged user, which limits what a daemon or runtime escape can do. It is a property of the engine installation, not of these images, and was not tested here.
- **Docker Desktop and OrbStack on macOS** run containers in a Linux VM. A kernel escape reaches that VM, not macOS directly. OrbStack states that its Linux machines share one kernel and are integrated with macOS by default, and that isolated machines are "not a substitute for a full VM against actively malicious code". Treat the VM as the boundary for untrusted code, not as a guarantee.

Sources, retrieved 2026-12-01: [Docker Engine security](https://docs.docker.com/engine/security/) ("Linux kernel capabilities", "Other kernel security features"), [OrbStack architecture](https://docs.orbstack.dev/architecture).
