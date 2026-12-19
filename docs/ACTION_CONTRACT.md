# Aegis Action Contract (`v1`)

Any external application can integrate with Aegis for policy-gated recovery by implementing this HTTP contract. Aegis has no application-specific endpoints or assumptions.

## 1. Endpoint

```http
POST {base}/aegis/actions/{type}
Content-Type: application/json
```

Where `{base}` is the service's registered `recoveryBinding.baseUrl` (e.g. `http://orders:8080`) and `{type}` is the canonical lowercase action type:

- `restart`
- `scale_up`
- `flush_cache`
- `increase_pool`
- `reroute_traffic`
- `kill_blocking_query`
- `failover`
- `circuit_break`

Path overrides are optional in `WebhookExecutor` configuration, but `{base}/aegis/actions/{type}` is the default contract path.

## 2. HMAC Request Signing

Every request is signed with HMAC-SHA256 using the service's registered `auth_token` secret:

- `X-Aegis-Timestamp`: Unix epoch seconds (integer string, e.g. `1734600000`). Receivers should reject timestamps skewed by more than 300 seconds.
- `X-Aegis-Signature`: `sha256=<lowercase-hex-hmac>` computed over `"{X-Aegis-Timestamp}.{raw_request_body}"`.

Receivers **must** verify `X-Aegis-Signature` in constant time and return `401 Unauthorized` on missing or invalid signatures.

## 3. Request Payload

Schema: [`docs/schemas/action-request.schema.json`](schemas/action-request.schema.json)

```json
{
  "action_id": "act-1734600000-orders",
  "target": "orders",
  "params": {
    "enabled": "true"
  },
  "dry_run": false
}
```

| Field | Type | Required | Description |
|---|---|---|---|
| `action_id` | `string` | Yes | Unique idempotency identifier for this recovery step. |
| `target` | `string` | Yes | Target service or resource identifier (`recoveryBinding.target`). |
| `params` | `object` (`string -> string`) | No | Action-specific parameters (`replicas`, `n`, `query_id`, `target_route`, `enabled`). |
| `dry_run` | `boolean` | Yes | When `true`, validate signature, target, and action support without mutating state. |

## 4. Response Payload

Schema: [`docs/schemas/action-response.schema.json`](schemas/action-response.schema.json)

```json
{
  "status": "ok",
  "details": "circuit breaker opened for orders"
}
```

| Field | Type | Required | Description |
|---|---|---|---|
| `status` | `"ok" \| "unsupported" \| "failed"` | Yes | Execution outcome. Never return `"ok"` for a no-op. |
| `details` | `string` | Yes | Human-readable explanation of what was executed or why it failed/is unsupported. |
| `simulated` | `boolean` | No | Present and `true` only when `AEGIS_SIMULATE=true`. |

### HTTP Status Codes

- `200 OK`: Action executed (`status: "ok"`), dry-run validated (`status: "ok"`), or idempotent replay (`status: "ok"`).
- `501 Not Implemented`: Action `{type}` is not supported by this service (`status: "unsupported"`).
- `401 Unauthorized` / `403 Forbidden`: Missing/invalid HMAC signature or expired timestamp.
- `400 Bad Request`: Invalid JSON or missing required fields (`action_id`, `target`).
- `500 Internal Server Error`: Execution attempted and failed (`status: "failed"`).

## 5. Idempotency & Replay Protection

Replay protection combines two mechanisms:
1. **Signed Timestamp Window**: `X-Aegis-Timestamp` is bound into `X-Aegis-Signature` (`"{timestamp}.{raw_body}"`); receivers must reject requests outside a ±300-second clock-skew window.
2. **Idempotency / Deduplication by `action_id`**: Receivers must store processed `action_id` keys (acting as a deduplicating nonce) for at least the timestamp window (≥ 600s recommended). Repeated deliveries with the same `action_id` must **not** re-execute side effects and must return the previously recorded `{status, details}` response.
- Dry-run requests (`dry_run: true`) must not mutate state or consume the `action_id` for future real execution.
