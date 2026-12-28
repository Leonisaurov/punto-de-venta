#!/usr/bin/env python3
"""Run a bounded smoke test against the standalone demo executable."""

from __future__ import annotations

import json
import os
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path


def require(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def fetch(base_url: str, path: str) -> tuple[int, str, bytes]:
    request = urllib.request.Request(base_url + path)
    with urllib.request.urlopen(request, timeout=2) as response:
        return (
            response.status,
            response.headers.get("Content-Type", "").lower(),
            response.read(),
        )


def expect_status(base_url: str, path: str, method: str, expected: int) -> None:
    request = urllib.request.Request(base_url + path, method=method)
    try:
        with urllib.request.urlopen(request, timeout=2) as response:
            status = response.status
    except urllib.error.HTTPError as error:
        status = error.code
    require(status == expected, f"{method} {path}: got HTTP {status}, want {expected}")


def main() -> None:
    require(len(sys.argv) == 2, "usage: ci-smoke-demo.py BINARY")
    source_binary = Path(sys.argv[1]).resolve(strict=True)
    temporary_parent = os.environ.get("RUNNER_TEMP")

    with tempfile.TemporaryDirectory(
        prefix="punto-demo-smoke-", dir=temporary_parent
    ) as temporary_directory:
        working_directory = Path(temporary_directory)
        binary = working_directory / "punto"
        shutil.copy2(source_binary, binary)
        empty_path = working_directory / "empty-path"
        empty_path.mkdir()
        environment = {
            "HOME": str(working_directory),
            "PATH": str(empty_path),
            "TMPDIR": str(working_directory),
            "LANG": "C.UTF-8",
        }
        require(
            shutil.which("node", path=environment["PATH"]) is None,
            "the isolated executable PATH unexpectedly contains Node.js",
        )

        for arguments in (
            ("-mode=production", "-listen=127.0.0.1:8080"),
            ("-mode=demo", "-listen=0.0.0.0:8080"),
        ):
            result = subprocess.run(
                [str(binary), *arguments],
                cwd=working_directory,
                env=environment,
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
                text=True,
                timeout=5,
                check=False,
            )
            require(
                result.returncode != 0,
                f"unsafe startup arguments were accepted: {arguments}",
            )

        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            port = listener.getsockname()[1]

        base_url = f"http://127.0.0.1:{port}"
        log_path = working_directory / "server.log"
        process: subprocess.Popen[bytes] | None = None
        try:
            with log_path.open("wb") as log_file:
                process = subprocess.Popen(
                    [str(binary), "-mode=demo", f"-listen=127.0.0.1:{port}"],
                    cwd=working_directory,
                    env=environment,
                    stdout=log_file,
                    stderr=subprocess.STDOUT,
                )

            startup_deadline = time.monotonic() + 8
            while time.monotonic() < startup_deadline:
                if process.poll() is not None:
                    raise AssertionError(
                        "demo executable exited during startup:\n"
                        + log_path.read_text(encoding="utf-8", errors="replace")
                    )
                try:
                    status, content_type, body = fetch(base_url, "/healthz")
                    if status == 200 and "application/json" in content_type:
                        require(
                            json.loads(body) == {"status": "ok"},
                            "health endpoint returned an unexpected response",
                        )
                        break
                except (OSError, urllib.error.URLError):
                    time.sleep(0.1)
            else:
                raise AssertionError("demo executable did not become ready in 8 seconds")

            status, content_type, body = fetch(base_url, "/version")
            require(status == 200, "version endpoint did not return HTTP 200")
            require("application/json" in content_type, "version endpoint is not JSON")
            version = json.loads(body).get("version")
            require(isinstance(version, str) and bool(version), "version value is empty")

            status, content_type, body = fetch(base_url, "/")
            require(status == 200, "frontend did not return HTTP 200")
            require("text/html" in content_type, "frontend content type is not HTML")
            html = body.decode("utf-8")
            js_match = re.search(r'src="(/assets/[^"]+\.js)"', html)
            css_match = re.search(r'href="(/assets/[^"]+\.css)"', html)
            require(js_match is not None, "frontend index does not reference a JS asset")
            require(css_match is not None, "frontend index does not reference a CSS asset")

            status, content_type, js_body = fetch(base_url, js_match.group(1))
            require(status == 200, "embedded JavaScript asset did not return HTTP 200")
            require("javascript" in content_type, "JavaScript asset has the wrong content type")
            require(b"Servidor local" in js_body, "JavaScript bundle is missing the application UI")

            status, content_type, css_body = fetch(base_url, css_match.group(1))
            require(status == 200, "embedded CSS asset did not return HTTP 200")
            require("text/css" in content_type, "CSS asset has the wrong content type")
            require(b"status-panel" in css_body, "CSS bundle is missing the status panel styles")

            expect_status(base_url, "/not-found", "GET", 404)
            expect_status(base_url, "/assets/missing.js", "GET", 404)
            expect_status(base_url, "/healthz", "POST", 405)

            process.send_signal(signal.SIGTERM)
            try:
                exit_code = process.wait(timeout=8)
            except subprocess.TimeoutExpired as error:
                process.kill()
                process.wait(timeout=2)
                raise AssertionError("demo executable did not shut down within 8 seconds") from error
            require(exit_code == 0, f"graceful shutdown exited with status {exit_code}")
            process = None
        finally:
            if process is not None and process.poll() is None:
                process.send_signal(signal.SIGTERM)
                try:
                    process.wait(timeout=2)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=2)

    print("Standalone demo smoke test passed: embedded UI/assets, API, 404/405, loopback and SIGTERM shutdown.")


if __name__ == "__main__":
    main()
