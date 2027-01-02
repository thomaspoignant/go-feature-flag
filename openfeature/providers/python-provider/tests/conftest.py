from __future__ import annotations

import json
import logging
import os
import tempfile
import time
from functools import lru_cache
from pathlib import Path
from typing import Iterator

import pytest
import requests
import yaml

PACKAGE_LOGGER_NAME = "gofeatureflag_python_provider"

_TESTS_DIR = Path(__file__).parent

# Use the released relay by default. RELAYPROXY_IMAGE also names the image
# built by make build-relayproxy-docker for testing unreleased changes.
RELAY_PROXY_IMAGE = os.getenv(
    "RELAYPROXY_IMAGE", "gofeatureflag/go-feature-flag:latest"
)
RELAY_PROXY_PORT = 1031
_HEALTH_TIMEOUT_SECONDS = 60
_HEALTH_POLL_INTERVAL_SECONDS = 0.5


@pytest.fixture(autouse=True)
def reset_package_logger_level():
    """Restore the package logger's level between tests.

    GoFeatureFlagProvider.__init__ applies options.log_level to the package-root
    logger only when nothing has configured it yet (level is NOTSET). That check
    makes the level sticky for the rest of the process, so without this reset the
    first provider a test constructs would silently decide the level for every
    test that runs after it.
    """
    logger = logging.getLogger(PACKAGE_LOGGER_NAME)
    previous = logger.level
    logger.setLevel(logging.NOTSET)
    yield
    logger.setLevel(previous)


@lru_cache(maxsize=1)
def docker_is_available() -> bool:
    """Check Docker once per test session."""
    try:
        from testcontainers.core.docker_client import DockerClient

        DockerClient().client.ping()
    except Exception:
        return False
    return True


def _write_relay_proxy_config(
    directory: Path, flags: dict, enrichment: dict | None
) -> None:
    """Write the flag file and relay configuration for the /goff mount."""
    (directory / "flags.json").write_text(json.dumps(flags))

    config = {
        "server": {"mode": "http", "port": RELAY_PROXY_PORT},
        "pollingInterval": 1000,
        "startWithRetrieverError": False,
        "retriever": {
            "kind": "file",
            "path": "/goff/flags.json",
            "fileFormat": "json",
        },
        "exporter": {"kind": "log"},
        "evaluationContextEnrichment": enrichment or {},
    }
    # /goff/ is one of the relay proxy's default configuration locations, so
    # mounting the directory is enough — no command line or env var needed.
    (directory / "goff-proxy.yaml").write_text(yaml.safe_dump(config))


def _wait_until_healthy(endpoint: str, container) -> None:
    """Block until the relay proxy answers /health, or give up with its logs.

    /health lives on the API port here because monitoringPort defaults to 0.
    Polling it mirrors what openfeature/provider_tests/integration_tests.sh does
    and keeps this independent of the testcontainers wait-strategy API.
    """
    deadline = time.monotonic() + _HEALTH_TIMEOUT_SECONDS
    while time.monotonic() < deadline:
        try:
            if requests.get(f"{endpoint}/health", timeout=1).status_code == 200:
                return
        except requests.RequestException:
            pass
        time.sleep(_HEALTH_POLL_INTERVAL_SECONDS)

    logs = container.get_logs()[0].decode("utf-8", errors="replace")
    raise RuntimeError(
        f"relay proxy at {endpoint} was not healthy after "
        f"{_HEALTH_TIMEOUT_SECONDS}s. Container logs:\n{logs}"
    )


def _run_relay_proxy(flags: dict, enrichment: dict | None = None) -> Iterator[str]:
    """Run a relay container with the supplied flags and yield its base URL."""
    if not docker_is_available():
        if os.getenv("CI"):
            pytest.fail("Docker is required for relay proxy integration tests in CI")
        pytest.skip("Docker is not available")
    from testcontainers.core.container import DockerContainer

    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp)
        _write_relay_proxy_config(directory, flags, enrichment)

        container = (
            DockerContainer(RELAY_PROXY_IMAGE)
            .with_exposed_ports(RELAY_PROXY_PORT)
            .with_volume_mapping(str(directory), "/goff", "ro")
        )
        with container:
            # A random host port, so this never collides with a relay proxy a
            # developer already has running on 1031.
            endpoint = (
                f"http://{container.get_container_host_ip()}:"
                f"{container.get_exposed_port(RELAY_PROXY_PORT)}"
            )
            _wait_until_healthy(endpoint, container)
            yield endpoint


@pytest.fixture(scope="session")
def relay_proxy() -> Iterator[str]:
    """Share one relay with the same flags and enrichment the mocked tests replay."""
    source = json.loads(
        (_TESTS_DIR / "mock_responses" / "config" / "valid-all-types.json").read_text()
    )
    yield from _run_relay_proxy(
        source["flags"], source.get("evaluationContextEnrichment")
    )


@pytest.fixture
def parent_relay_proxy(parent_variant: str) -> Iterator[str]:
    """Give each dependency case its own relay and parent configuration."""
    root = _TESTS_DIR.resolve().parents[3]
    flags = yaml.safe_load((root / "testdata/flag-config-parent-flag.yaml").read_text())
    if parent_variant == "missing":
        del flags["parent"]
    else:
        flags["parent"]["defaultRule"]["variation"] = parent_variant
    yield from _run_relay_proxy(flags)
