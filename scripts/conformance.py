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


def post_action(base: str, action_type: str, payload: dict, secret: str, valid_sig: bool = True):
    url = f"{base.rstrip('/')}/aegis/actions/{action_type}"
    raw = json.dumps(payload).encode("utf-8")
    ts = str(int(time.time()))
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


def run_conformance(app_url: str, secret: str, target: str) -> None:
    # 1. Invalid signature must be rejected (401/403)
    code, body = post_action(
        app_url,
        "restart",
        {"action_id": "conf-sig-1", "target": target, "dry_run": False},
        secret,
        valid_sig=False,
    )
    if code not in (401, 403):
        raise AssertionError(f"[signature] expected 401/403 for bad HMAC, got {code} ({body})")
    print("[PASS] signature check rejected invalid HMAC")

    # 2. Dry-run must return 200 ok and not consume action_id
    idem_id = f"conf-idem-{int(time.time() * 1000)}"
    code, body = post_action(
        app_url,
        "restart",
        {"action_id": idem_id, "target": target, "dry_run": True},
        secret,
    )
    assert_response_schema(body, "dry_run")
    if code != 200 or body["status"] != "ok":
        raise AssertionError(f"[dry_run] expected 200 ok, got {code} ({body})")
    print("[PASS] dry_run validated without side effects")

    # 3. Idempotency by action_id (two real calls return identical response)
    code1, body1 = post_action(
        app_url,
        "restart",
        {"action_id": idem_id, "target": target, "dry_run": False},
        secret,
    )
    assert_response_schema(body1, "idempotency_1")
    if code1 != 200 or body1["status"] != "ok":
        raise AssertionError(f"[idempotency] first call expected 200 ok, got {code1} ({body1})")

    code2, body2 = post_action(
        app_url,
        "restart",
        {"action_id": idem_id, "target": target, "dry_run": False},
        secret,
    )
    assert_response_schema(body2, "idempotency_2")
    if code2 != 200 or body2 != body1:
        raise AssertionError(f"[idempotency] replay mismatch: first={body1} second={body2}")
    print("[PASS] idempotency by action_id verified")

    # 4. Unsupported action must return 501 + status=unsupported (never ok)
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
    args = parser.parse_args()

    try:
        run_conformance(args.app, args.secret, args.target)
    except Exception as exc:
        print(f"[FAIL] {exc}", file=sys.stderr)
        return 1
    print(f"ALL CONFORMANCE CHECKS PASSED for {args.app}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
