#!/usr/bin/env python3
"""Black-box REST conformance suite for dok3search-go (issue #23).

Uses only the Python standard library. Starts a real dok3search server against
a synthetic corpus in a temporary directory and checks:
  1. Source-targeted incremental reindex (POST /api/v1/index/jobs + source_id)
     preserves unchanged sources, untargeted sources, and API documents.
  2. POST /api/v1/files contract: svcids, paths (relative, not filename-only),
     names, include_body/body alias, source/name/svcid fields, limit, unmatched.
  3. Source registration (extra_extensions) and deletion isolation.
  4. search_mode=ident finds body identifier call-sites.
"""

from __future__ import annotations

import argparse
import json
import os
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path


def pick_free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def write_file(root: Path, rel: str, content: str) -> None:
    p = root / rel
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(content, encoding="utf-8")


def http_json(
    base: str,
    method: str,
    path: str,
    payload: dict | None = None,
    timeout: float = 15.0,
) -> tuple[int, dict]:
    data = None
    headers = {"Accept": "application/json"}
    if payload is not None:
        data = json.dumps(payload).encode("utf-8")
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(
        f"{base}{path}", data=data, headers=headers, method=method
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read().decode("utf-8")
            return resp.status, json.loads(raw) if raw else {}
    except urllib.error.HTTPError as e:
        raw = e.read().decode("utf-8", errors="replace")
        raise AssertionError(f"{method} {path} returned HTTP {e.code}: {raw}") from e


def wait_ready(base: str, proc: subprocess.Popen, timeout: float = 15.0) -> None:
    deadline = time.monotonic() + timeout
    last_err = None
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            out = proc.stdout.read() if proc.stdout else ""
            raise RuntimeError(f"server exited early with code {proc.returncode}:\n{out}")
        try:
            status, body = http_json(base, "GET", "/health/ready", timeout=2.0)
            if status == 200 and body.get("status") == "ready":
                return
        except Exception as exc:  # noqa: BLE001
            last_err = exc
        time.sleep(0.1)
    raise RuntimeError(f"server not ready within {timeout}s: {last_err}")


def assert_eq(actual, expected, msg: str) -> None:
    if actual != expected:
        raise AssertionError(f"{msg}: got {actual!r}, want {expected!r}")


def assert_true(cond: bool, msg: str) -> None:
    if not cond:
        raise AssertionError(msg)


def run_suite(binary: Path) -> None:
    with tempfile.TemporaryDirectory(prefix="dok3-conformance-") as tmp:
        work = Path(tmp)
        data_dir = work / "data"
        default_dir = work / "default"
        pt_dir = work / "pt"
        bt_dir = work / "bt"
        data_dir.mkdir()

        write_file(default_dir, "runbook.md", "# Default Runbook\n\nDefaultMarkerAlpha\n")
        write_file(
            pt_dir,
            "web/view/P_A_01_view.jsp",
            "<div>pt view CALLS_SVC_ALPHA</div>\n",
        )
        write_file(
            pt_dir,
            "web/WEB-INF/svc/xml/WSVC.P_SVC_01.xml",
            '<svc id="P_SVC_01">pt xml service</svc>\n',
        )
        write_file(
            bt_dir,
            "web/biz/BT_B_01_biz.jsp",
            "<% bt biz initial %>\n",
        )

        port = pick_free_port()
        base = f"http://127.0.0.1:{port}"
        env = {k: v for k, v in os.environ.items() if not k.startswith("DOK3_")}
        env.update(
            {
                "DOK3_BIND": "127.0.0.1",
                "DOK3_PORT": str(port),
                "DOK3_DATA_DIR": str(data_dir),
                "DOK3_SOURCE_DIR": str(default_dir),
                "DOK3_ENABLE_ADMIN": "true",
                "DOK3_AUTH_MODE": "public",
                "NO_PROXY": "127.0.0.1",
                "no_proxy": "127.0.0.1",
            }
        )

        proc = subprocess.Popen(
            [str(binary)],
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
        )
        try:
            wait_ready(base, proc)
            print("[1/7] Server ready with default source")

            status, res = http_json(
                base, "POST", "/api/v1/search", {"query": "DefaultMarkerAlpha"}
            )
            assert_eq(status, 200, "default search status")
            assert_eq(res["total_hits"], 1, "default doc indexed")

            print("[2/7] PUT /api/v1/documents/{id}")
            status, _ = http_json(
                base,
                "PUT",
                "/api/v1/documents/api-note-1",
                {"title": "API Note", "body": "ApiMarkerBeta unique body"},
            )
            assert_true(status in (200, 201), f"PUT document status: {status}")

            print("[3/7] POST /api/v1/sources (pt with extra_extensions=[xml], bt)")
            status, pt_src = http_json(
                base,
                "POST",
                "/api/v1/sources",
                {
                    "source_id": "pt",
                    "path": str(pt_dir),
                    "extra_extensions": [".XML", "xml"],
                },
            )
            assert_true(status in (200, 201), f"register pt status: {status}")
            assert_eq(pt_src["document_count"], 2, "pt document_count")
            assert_eq(pt_src["extra_extensions"], ["xml"], "pt extra_extensions")

            status, bt_src = http_json(
                base,
                "POST",
                "/api/v1/sources",
                {"source_id": "bt", "path": str(bt_dir)},
            )
            assert_true(status in (200, 201), f"register bt status: {status}")
            assert_eq(bt_src["document_count"], 1, "bt document_count")

            print("[4/7] Targeted incremental reindex (POST /api/v1/index/jobs + source_id=bt)")
            write_file(
                bt_dir,
                "web/biz/BT_B_02_biz.jsp",
                "<% bt biz added BtAddedGamma %>\n",
            )
            status, job = http_json(
                base,
                "POST",
                "/api/v1/index/jobs",
                {"mode": "incremental", "source_id": "bt"},
            )
            assert_true(status in (200, 201, 202), f"trigger job status: {status}")
            assert_eq(job["state"], "succeeded", "job state")
            assert_eq(job.get("source_id"), "bt", "job source_id recorded")

            # Verify every other source + API document survived
            for marker, label in [
                ("DefaultMarkerAlpha", "default source after bt reindex"),
                ("ApiMarkerBeta", "API doc after bt reindex"),
                ("CALLS_SVC_ALPHA", "pt jsp after bt reindex"),
                ("BtAddedGamma", "new bt file after bt reindex"),
            ]:
                _, sres = http_json(
                    base, "POST", "/api/v1/search", {"query": marker}
                )
                assert_eq(sres["total_hits"], 1, label)

            print("[5/7] POST /api/v1/files contract checks")
            # svcids lookup (not treated as path) + source/name/svcid fields
            _, fres = http_json(
                base,
                "POST",
                "/api/v1/files",
                {"svcids": ["P_SVC_01", "MISSING_SVC"]},
            )
            assert_eq(len(fres["files"]), 1, "svcids match count")
            f0 = fres["files"][0]
            assert_eq(f0["path"], "web/WEB-INF/svc/xml/WSVC.P_SVC_01.xml", "svcid path")
            assert_eq(f0["source"], "pt", "svcid source field")
            assert_eq(f0["name"], "WSVC.P_SVC_01.xml", "svcid name field")
            assert_eq(f0["svcid"], "P_SVC_01", "svcid field")
            assert_true("body" not in f0 or f0["body"] is None, "body omitted by default")
            assert_eq(fres["unmatched"], ["MISSING_SVC"], "unmatched svcid")

            # paths: exact relative path matches; filename-only does NOT match
            _, pres = http_json(
                base,
                "POST",
                "/api/v1/files",
                {"paths": ["web/view/P_A_01_view.jsp", "P_A_01_view.jsp"]},
            )
            assert_eq(len(pres["files"]), 1, "paths exact match only")
            assert_eq(pres["unmatched"], ["P_A_01_view.jsp"], "filename-only unmatched in paths")

            # names: filename matches + body alias
            _, nres = http_json(
                base,
                "POST",
                "/api/v1/files",
                {"names": ["BT_B_02_biz.jsp"], "body": True},
            )
            assert_eq(len(nres["files"]), 1, "names match count")
            assert_true("BtAddedGamma" in (nres["files"][0].get("body") or ""), "body alias honored")

            # include_body: false overrides body: true
            _, ores = http_json(
                base,
                "POST",
                "/api/v1/files",
                {"names": ["BT_B_02_biz.jsp"], "include_body": False, "body": True},
            )
            assert_true(
                "body" not in ores["files"][0] or ores["files"][0]["body"] is None,
                "include_body=false overrides body=true",
            )

            # limit caps returned files
            _, lres = http_json(
                base,
                "POST",
                "/api/v1/files",
                {"names": ["BT_B_01_biz.jsp", "BT_B_02_biz.jsp"], "limit": 1},
            )
            assert_eq(len(lres["files"]), 1, "limit=1 caps files")

            print("[6/7] DELETE /api/v1/sources/pt isolation")
            status, _ = http_json(base, "DELETE", "/api/v1/sources/pt")
            assert_true(status in (200, 204), f"DELETE pt status: {status}")
            _, pt_after = http_json(
                base, "POST", "/api/v1/search", {"query": "CALLS_SVC_ALPHA"}
            )
            assert_eq(pt_after["total_hits"], 0, "deleted source docs removed")
            for marker, label in [
                ("DefaultMarkerAlpha", "default kept after pt delete"),
                ("ApiMarkerBeta", "API doc kept after pt delete"),
                ("BtAddedGamma", "bt kept after pt delete"),
            ]:
                _, sres = http_json(
                    base, "POST", "/api/v1/search", {"query": marker}
                )
                assert_eq(sres["total_hits"], 1, label)

            print("[7/7] search_mode=ident finds body identifier call-site")
            _, ires = http_json(
                base,
                "POST",
                "/api/v1/search",
                {"query": "BtAddedGamma", "search_mode": "ident"},
            )
            assert_eq(ires["total_hits"], 1, "ident mode matches body identifier")

            print("Conformance checks passed")
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait(timeout=5)


def main() -> int:
    parser = argparse.ArgumentParser(description="Run dok3search-go REST conformance suite.")
    parser.add_argument("--binary", help="Path to prebuilt dok3search binary")
    args = parser.parse_args()

    if args.binary:
        run_suite(Path(args.binary).resolve())
        return 0

    repo_root = Path(__file__).resolve().parent.parent
    exe = "dok3search.exe" if os.name == "nt" else "dok3search"
    with tempfile.TemporaryDirectory(prefix="dok3-build-") as bdir:
        binary = Path(bdir) / exe
        env = os.environ.copy()
        env["CGO_ENABLED"] = "0"
        subprocess.run(
            ["go", "build", "-o", str(binary), "./cmd/dok3search"],
            cwd=repo_root,
            env=env,
            check=True,
        )
        run_suite(binary)
    return 0


if __name__ == "__main__":
    sys.exit(main())
