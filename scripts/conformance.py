#!/usr/bin/env python3
"""Conformance test suite for Aegis Action Contract (docs/ACTION_CONTRACT.md)."""

import argparse
import hashlib
import hmac
import json
import sys
import time
import urllib.error
import urllib.request


def sign(secret: str, ts: str, body: bytes) -> str:
    digest = hmac.new(secret.encode("utf-8"), f"{ts}.".encode("utf-8") + body, hashlib.sha256).hexdigest()
    return f"sha256={digest}"


def post_action(base: str, action_type: str, payload: dict, secret: str, valid_sig: bool = True, ts_override: str | None = None):
    url = f"{base.rstrip('/')}/aegis/actions/{action_type}"
    raw = json.dumps(payload).encode("utf-8")
    ts = ts_override if ts_override is not None else str(int(time.time()))
    sig = sign(secret, ts, raw) if valid_sig else "sha256=0000000000000000"
    req = urllib.request.Request(
        url,
        data=raw,
        method="POST",
        headers={
            "Content-Type": "application/json",
            "X-Aegis-Timestamp": ts,
            "X-Aegis-Signature": sig,
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=5) as resp:
            return resp.status, json.loads(resp.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8")
        try:
            parsed = json.loads(body)
        except Exception:
            parsed = {"raw": body}
        return exc.code, parsed


def assert_response_schema(resp: dict, label: str) -> None:
    if not isinstance(resp, dict):
        raise AssertionError(f"{label}: response must be JSON object, got {type(resp)}")
    if resp.get("status") not in {"ok", "unsupported", "failed"}:
        raise AssertionError(f"{label}: invalid status {resp.get('status')!r}")
    if not isinstance(resp.get("details"), str) or not resp["details"].strip():
        raise AssertionError(f"{label}: details must be a non-empty string")


def run_conformance(app_url: str, secret: str, target: str, capabilities: list[str]) -> None:
    # 1. Invalid signature must be rejected (401/403)
    code, body = post_action(
        app_url,
        capabilities[0],
        {"action_id": "conf-sig-1", "target": target, "dry_run": False},
        secret,
        valid_sig=False,
    )
    if code not in (401, 403):
        raise AssertionError(f"[signature] expected 401/403 for bad HMAC, got {code} ({body})")
    print("[PASS] signature check rejected invalid HMAC")

    # 2. Stale timestamp (>300s skew) must be rejected (401/403)
    stale_ts = str(int(time.time()) - 600)
    code_ts, body_ts = post_action(
        app_url,
        capabilities[0],
        {"action_id": "conf-stale-ts-1", "target": target, "dry_run": False},
        secret,
        valid_sig=True,
        ts_override=stale_ts,
    )
    if code_ts not in (401, 403):
        raise AssertionError(f"[replay/timestamp] expected 401/403 for stale timestamp, got {code_ts} ({body_ts})")
    print("[PASS] stale timestamp (>300s) rejected")

    # 3. Every declared capability must succeed in dry_run and real execution
    for cap in capabilities:
        cap_id = f"conf-cap-{cap}-{int(time.time() * 1000)}"
        code_d, body_d = post_action(
            app_url,
            cap,
            {"action_id": cap_id, "target": target, "dry_run": True},
            secret,
        )
        assert_response_schema(body_d, f"dry_run:{cap}")
        if code_d != 200 or body_d["status"] != "ok":
            raise AssertionError(f"[dry_run:{cap}] expected 200 ok, got {code_d} ({body_d})")

        code_r, body_r = post_action(
            app_url,
            cap,
            {"action_id": cap_id, "target": target, "dry_run": False},
            secret,
        )
        assert_response_schema(body_r, f"execute:{cap}")
        if code_r != 200 or body_r["status"] != "ok":
            raise AssertionError(f"[execute:{cap}] expected 200 ok, got {code_r} ({body_r})")
        print(f"[PASS] declared capability '{cap}' passed dry_run and execution")

    # 4. Idempotency by action_id (two real calls return identical response)
    idem_id = f"conf-idem-{int(time.time() * 1000)}"
    code1, body1 = post_action(
        app_url,
        capabilities[0],
        {"action_id": idem_id, "target": target, "dry_run": False},
        secret,
    )
    assert_response_schema(body1, "idempotency_1")
    if code1 != 200 or body1["status"] != "ok":
        raise AssertionError(f"[idempotency] first call expected 200 ok, got {code1} ({body1})")

    code2, body2 = post_action(
        app_url,
        capabilities[0],
        {"action_id": idem_id, "target": target, "dry_run": False},
        secret,
    )
    assert_response_schema(body2, "idempotency_2")
    if code2 != 200 or body2 != body1:
        raise AssertionError(f"[idempotency] replay mismatch: first={body1} second={body2}")
    print("[PASS] idempotency by action_id verified")

    # 5. Unsupported action must return 501 + status=unsupported (never ok)
    code_u, body_u = post_action(
        app_url,
        "unsupported_probe_action",
        {"action_id": f"conf-unsup-{int(time.time() * 1000)}", "target": target, "dry_run": False},
        secret,
    )
    assert_response_schema(body_u, "unsupported")
    if code_u != 501 or body_u["status"] != "unsupported":
        raise AssertionError(f"[unsupported] expected 501 unsupported, got {code_u} ({body_u})")
    print("[PASS] unsupported action returned 501 status=unsupported")


def main() -> int:
    parser = argparse.ArgumentParser(description="Verify Aegis Action Contract compliance.")
    parser.add_argument("--app", required=True, help="Base URL of target service (e.g. http://127.0.0.1:18081)")
    parser.add_argument("--secret", default="aegis-conformance-secret", help="HMAC shared secret")
    parser.add_argument("--target", default="service-1", help="Target service identifier")
    parser.add_argument("--capabilities", default="restart", help="Comma-separated declared capabilities to test")
    args = parser.parse_args()

    caps = [c.strip().lower().replace("-", "_") for c in args.capabilities.split(",") if c.strip()]
    if not caps:
        caps = ["restart"]

    try:
        run_conformance(args.app, args.secret, args.target, caps)
    except Exception as exc:
        print(f"[FAIL] {exc}", file=sys.stderr)
        return 1
    print(f"ALL CONFORMANCE CHECKS PASSED for {args.app} (capabilities={','.join(caps)})")
    return 0


if __name__ == "__main__":
    sys.exit(main())
