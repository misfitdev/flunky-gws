# Local emulator stacks. The repository-owned E2E gate remains isolated.
# List available development commands
default:
    @just --list

# Start standalone floci-gws (persistent by default)
dev:
    bash scripts/dev-compose dev up -d --build --wait --wait-timeout 90 floci-gws
    @echo "Workspace: http://127.0.0.1:4590"

# Start floci-gws and floci-gcp (persistent by default)
joint:
    bash scripts/dev-compose joint up -d --build --wait --wait-timeout 90 floci-gws floci-gcp
    @echo "Workspace: http://127.0.0.1:${FLOCI_GWS_DEV_PORT:-4590}"
    @echo "GCP:       http://127.0.0.1:${FLOCI_GCP_DEV_PORT:-4588}"

# Stop the selected standalone mode without deleting persistent volumes
dev-stop:
    bash scripts/dev-compose dev down --remove-orphans

# Stop the selected joint mode without deleting persistent volumes
joint-stop:
    bash scripts/dev-compose joint down --remove-orphans

# Show the selected standalone mode's status
dev-status:
    bash scripts/dev-compose dev ps

# Follow the selected standalone mode's logs
dev-logs:
    bash scripts/dev-compose dev logs --follow --tail 100 floci-gws

# Show the selected joint mode's status
joint-status:
    bash scripts/dev-compose joint ps

# Follow the selected joint mode's logs
joint-logs:
    bash scripts/dev-compose joint logs --follow --tail 100 floci-gws floci-gcp
