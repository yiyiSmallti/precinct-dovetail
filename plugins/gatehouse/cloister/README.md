# gatehouse/cloister

Gatehouse plugin `@precinct/gatehouse-cloister` (PRD D5). A single Go executable serves two Gatehouse plugin interface v1 extension points:

- **AuthPolicy**: calls Cloister `POST /v1/gateway/resolve`. The context Cloister returns (tenant, user, department, data class, allowed routing groups, budget, policy version, expiry) maps 1:1 onto Gatehouse's `GatewayContext`. Cloister 401 → Gatehouse 401, 403 → 403. An unreachable Cloister, any other status, a rejected service secret, or a 2xx context missing a field `gateway-context.schema.json` requires (tenant, user, data_class, allowed_groups, byo_api.enabled, policy_version, expires_at) → `UNAVAILABLE`, which makes Gatehouse return 503 (org mode fails closed).
- **AuditSink**: maps each Gatehouse audit record onto a Cloister audit record (`origin: gateway`, `action: model.call`, `id: gw:<request_id>`, redaction category counts only, error code only, no message text) and sends batches of up to 500 to `POST /v1/gateway/audit`. Gatehouse retries failed batches; ingest is idempotent on `id`.

Source: `sidecar/`, built on [`sdk/gatehouse-plugin-go`](../../../sdk/gatehouse-plugin-go). `build.sh` writes `bin/gatehouse-cloister` (linux-amd64) and `bin/gatehouse-cloister.exe` (windows-amd64) before `dovetail pack`; `bin/` is not committed.

## Download

Prebuilt Linux binaries are attached to the GitHub Releases of this repository tagged `gatehouse-cloister-v<version>` (they are not marked "latest"; look in the [releases list](https://github.com/yiyiSmallti/precinct-dovetail/releases)). Each release has `gatehouse-cloister-linux-amd64`, `gatehouse-cloister-linux-arm64` and `SHA256SUMS`. The [publish workflow](../../../.github/workflows/publish-gatehouse-cloister.yml) builds them when such a tag is pushed or when it is run by hand from `main`.

```sh
v=0.1.0-alpha.1   # the release you want
arch=amd64        # or arm64
base=https://github.com/yiyiSmallti/precinct-dovetail/releases/download/gatehouse-cloister-v$v
curl -fL -O "$base/gatehouse-cloister-linux-$arch" -O "$base/SHA256SUMS"
sha256sum -c SHA256SUMS --ignore-missing   # must print "gatehouse-cloister-linux-<arch>: OK"
install -D -m 0755 "gatehouse-cloister-linux-$arch" /opt/gatehouse/plugins/gatehouse-cloister/bin/gatehouse-cloister
/opt/gatehouse/plugins/gatehouse-cloister/bin/gatehouse-cloister --version
```

With the GitHub CLI: `gh release download gatehouse-cloister-v$v --repo yiyiSmallti/precinct-dovetail`, then the same `sha256sum -c`. Do not use a binary whose checksum does not match.

To build it yourself instead: `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o gatehouse-cloister ./plugins/gatehouse/cloister/sidecar` from the repository root.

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

The `/v1/gateway/*` service secret is read from the `GATEHOUSE_CLOISTER_SECRET` environment variable of the Gatehouse process (`--secret-env NAME` to rename it) or from `--secret-file PATH`; never put it in `args`. Other flags: `--timeout` (default 5s per call, keep it below Gatehouse's `org.policy_timeout`, which defaults to 3s, so raise `org.policy_timeout` to e.g. 6s or lower `--timeout`), `--version`.

Without `--url` (or `GATEHOUSE_CLOISTER_URL`) or without a service secret the plugin exits at startup with status 2; Gatehouse keeps restarting it and answers every request with 503 `policy_unavailable` (`/healthz` shows the restarts).

Routing group names in Gatehouse must match the `allowed_groups` names in Cloister's policy (`rules.models.allowed_groups`; Cloister's example policy uses `local-daily`, `local-general` and `external-strong`). A request for a group the context does not allow gets 403 `model_not_allowed`. That includes `model: auto`, which Gatehouse resolves to its `default_group`: pick a `default_group` that every member's policy allows at every data class (with the example policy, which narrows `confidential` to `local-*`, a `local-` group).

Gatehouse caches a resolved context for at most `org.policy_cache` (default 5s, never past the token's `expires_at`), so revocation in Cloister takes effect within that window. When the plugin process itself dies, Gatehouse stops using cached contexts and refuses requests.

## End-to-end check

[`e2e/d5-gatehouse-cloister.sh`](../../../e2e/d5-gatehouse-cloister.sh) runs a real Gatehouse (org mode) with this plugin against the Cloister fake. The [e2e workflow](../../../.github/workflows/e2e.yml) uploads the report in the `e2e-report-d4-d5` artifact.
