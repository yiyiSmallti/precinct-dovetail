# gatehouse/cloister

Gatehouse plugin `@precinct/gatehouse-cloister` (PRD D5). A single Go executable serves two Gatehouse plugin interface v1 extension points:

- **AuthPolicy**: calls Cloister `POST /v1/gateway/resolve`. The context Cloister returns (tenant, user, department, data class, allowed routing groups, budget, policy version, expiry) maps 1:1 onto Gatehouse's `GatewayContext`. Cloister 401 → Gatehouse 401, 403 → 403. An unreachable Cloister, any other status, a rejected service secret, or a 2xx context missing a field `gateway-context.schema.json` requires (tenant, user, data_class, allowed_groups, byo_api.enabled, policy_version, expires_at) → `UNAVAILABLE`, which makes Gatehouse return 503 (org mode fails closed).
- **AuditSink**: maps each Gatehouse audit record onto a Cloister audit record (`origin: gateway`, `action: model.call`, `id: gw:<request_id>`, redaction category counts only, error code only, no message text) and sends batches of up to 500 to `POST /v1/gateway/audit`. Gatehouse retries failed batches; ingest is idempotent on `id`.

Source: `sidecar/`, built on [`sdk/gatehouse-plugin-go`](../../../sdk/gatehouse-plugin-go). `build.sh` writes `bin/gatehouse-cloister` (linux-amd64) and `bin/gatehouse-cloister.exe` (windows-amd64) before `dovetail pack`; `bin/` is not committed.

## Gatehouse configuration

```yaml
mode: org
plugins:
  - name: cloister
    kind: auth_policy
    path: /opt/gatehouse/plugins/gatehouse-cloister/bin/gatehouse-cloister
    args: [--url, https://cloister.example.com]
  - name: cloister-audit
    kind: audit_sink
    path: /opt/gatehouse/plugins/gatehouse-cloister/bin/gatehouse-cloister
    args: [--url, https://cloister.example.com]
```

The `/v1/gateway/*` service secret is read from the `GATEHOUSE_CLOISTER_SECRET` environment variable of the Gatehouse process (`--secret-env NAME` to rename it) or from `--secret-file PATH`; never put it in `args`. Other flags: `--timeout` (default 5s per call, keep it below Gatehouse's `org.policy_timeout`), `--version`.

Routing group names in Gatehouse must match the `allowed_groups` names in Cloister's policy (`rules.models.allowed_groups`).

Gatehouse caches a resolved context for at most `org.policy_cache` (default 60s, never past the token's `expires_at`), so revocation in Cloister takes effect within that window. When the plugin process itself dies, Gatehouse stops using cached contexts and refuses requests.

## End-to-end check

[`e2e/d5-gatehouse-cloister.sh`](../../../e2e/d5-gatehouse-cloister.sh) runs a real Gatehouse (org mode) with this plugin against the Cloister fake. The [e2e workflow](../../../.github/workflows/e2e.yml) uploads the report in the `e2e-report-d4-d5` artifact.
