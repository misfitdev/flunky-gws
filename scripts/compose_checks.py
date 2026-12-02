"""Shared setup and cleanup for disposable Compose verification stacks."""

import contextlib
import re
import signal
import subprocess
import sys


def exit_on_sigterm():
    def interrupt(signum, _frame):
        raise SystemExit(128 + signum)

    signal.signal(signal.SIGTERM, interrupt)


def published_port(command, root, env):
    address = subprocess.check_output(command, cwd=root, env=env, text=True, timeout=15).strip()
    match = re.fullmatch(r"127\.0\.0\.1:(\d+)", address)
    if not match or not 1 <= int(match[1]) <= 65535:
        raise RuntimeError(f"expected one loopback port binding, got {address!r}")
    return match[1]


def images(project, *services):
    tags = {service: f"{project}/{service}:test" for service in services}
    variables = {
        "floci-gws": "FLOCI_GWS_IMAGE",
        "workspace-e2e": "FLOCI_GWS_E2E_IMAGE",
        "standalone-smoke": "FLOCI_GWS_SMOKE_IMAGE",
    }
    return {variables[service]: tag for service, tag in tags.items()}, list(tags.values())


def cleanup(action):
    """Report a cleanup error without replacing an already active failure."""
    primary = sys.exc_info()[1]
    try:
        action()
    except (OSError, subprocess.SubprocessError) as err:
        if primary is None:
            raise
        print(f"Cleanup also failed: {err}", file=sys.stderr)


def remove_images(tags, root, env):
    result = subprocess.run(
        ["docker", "image", "rm", *tags], cwd=root, env=env, capture_output=True, text=True, timeout=30,
    )
    if result.returncode:
        diagnostics = result.stderr.splitlines()
        missing = {f"Error response from daemon: No such image: {tag}" for tag in tags}
        if not diagnostics or any(line not in missing for line in diagnostics):
            print(result.stderr, end="", file=sys.stderr)
            result.check_returncode()


@contextlib.contextmanager
def disposable(compose, env, root, tags):
    try:
        yield
    except Exception:
        cleanup(lambda: subprocess.run(
            compose + ["logs", "--no-color", "--tail", "100"],
            cwd=root, env=env, check=True, timeout=30,
        ))
        raise
    finally:
        try:
            cleanup(lambda: subprocess.run(
                compose + ["down", "--volumes", "--remove-orphans", "--timeout", "15"],
                cwd=root, env=env, check=True, timeout=60,
            ))
        finally:
            # Remove only images tagged for this run. Some may never have built.
            cleanup(lambda: remove_images(tags, root, env))
