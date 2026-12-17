// Command gatehouse-cloister is the Gatehouse plugin that connects Gatehouse
// org mode to Cloister (Dovetail PRD D5). It serves two extension points:
//
//   - AuthPolicy: POST <url>/v1/gateway/resolve maps a gateway_token to the
//     tenant context (Cloister contracts/v1/gateway-context.schema.json).
//   - AuditSink: POST <url>/v1/gateway/audit forwards Gatehouse audit records
//     as Cloister audit records (origin "gateway", category counts only).
//
// The service secret for /v1/gateway/* never goes on the command line: it is
// read from an environment variable (default GATEHOUSE_CLOISTER_SECRET) or a
// file.
//
// Gatehouse config:
//
//	plugins:
//	  - name: cloister
//	    kind: auth_policy
//	    path: .../bin/gatehouse-cloister
//	    args: [--url, https://cloister.example.com]
//	  - name: cloister-audit
//	    kind: audit_sink
//	    path: .../bin/gatehouse-cloister
//	    args: [--url, https://cloister.example.com]
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	gp "github.com/yiyiSmallti/precinct-dovetail/sdk/gatehouse-plugin-go"
)

var version = "0.1.0-alpha.1"

func main() {
	url := flag.String("url", os.Getenv("GATEHOUSE_CLOISTER_URL"), "Cloister base URL (without /v1)")
	secretEnv := flag.String("secret-env", "GATEHOUSE_CLOISTER_SECRET", "environment variable holding the gateway service secret")
	secretFile := flag.String("secret-file", "", "file holding the gateway service secret (overrides --secret-env)")
	timeout := flag.Duration("timeout", 5*time.Second, "per-request timeout to Cloister")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("gatehouse-cloister", version)
		return
	}
	secret := os.Getenv(*secretEnv)
	if *secretFile != "" {
		b, err := os.ReadFile(*secretFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, "gatehouse-cloister:", err)
			os.Exit(2)
		}
		secret = strings.TrimSpace(string(b))
	}
	if *url == "" || secret == "" {
		fmt.Fprintln(os.Stderr, "gatehouse-cloister: --url and a service secret (--secret-env/--secret-file) are required")
		os.Exit(2)
	}
	c := &client{base: strings.TrimRight(*url, "/"), secret: secret, http: &http.Client{
		Timeout:       *timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	// One executable serves both kinds; Gatehouse dispenses the kind each
	// plugins[] entry declares.
	gp.Serve(gp.Set{AuthPolicy: c, AuditSink: c})
}

type client struct {
	base   string
	secret string
	http   *http.Client
}

// apiError is a non-2xx answer from Cloister.
type apiError struct {
	status int
	code   string
	msg    string
}

func (e *apiError) Error() string { return fmt.Sprintf("cloister %d %s: %s", e.status, e.code, e.msg) }

func (c *client) post(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.secret)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		return &apiError{status: resp.StatusCode, code: e.Error.Code, msg: e.Error.Message}
	}
	return json.Unmarshal(b, out)
}

// ---------- AuthPolicy ----------

type gatewayContext struct {
	Tenant        string   `json:"tenant"`
	User          string   `json:"user"`
	Department    string   `json:"department"`
	OnBehalfOf    string   `json:"on_behalf_of"`
	InstanceID    string   `json:"instance_id"`
	WorkspaceID   string   `json:"workspace_id"`
	DataClass     string   `json:"data_class"`
	AllowedGroups []string `json:"allowed_groups"`
	Models        []string `json:"models"`
	ByoAPI        struct {
		Enabled  bool   `json:"enabled"`
		MaxClass string `json:"max_class"`
	} `json:"byo_api"`
	Budget *struct {
		TokensRemaining           *int64 `json:"tokens_remaining"`
		Period                    string `json:"period"`
		DepartmentTokensRemaining *int64 `json:"department_tokens_remaining"`
	} `json:"budget"`
	PolicyVersion int64     `json:"policy_version"`
	ExpiresAt     time.Time `json:"expires_at"`
}

// incomplete names what a 2xx resolve answer lacks of the fields
// gateway-context.schema.json requires (tenant, user, data_class,
// allowed_groups, byo_api.enabled, policy_version ≥ 1, expires_at), or "" when
// nothing is missing. raw is the answer gc was decoded from: it tells an
// absent field from an empty one.
func (gc *gatewayContext) incomplete(raw json.RawMessage) string {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	present := func(m map[string]json.RawMessage, k string) bool {
		v, ok := m[k]
		return ok && string(v) != "null"
	}
	var byo map[string]json.RawMessage
	if present(fields, "byo_api") {
		_ = json.Unmarshal(fields["byo_api"], &byo)
	}
	switch {
	case gc.Tenant == "":
		return "without tenant"
	case gc.User == "":
		return "without user"
	case !dataClasses[gc.DataClass]:
		return fmt.Sprintf("with data_class %q", gc.DataClass)
	case !present(fields, "allowed_groups"):
		return "without allowed_groups"
	case !present(byo, "enabled"):
		return "without byo_api.enabled"
	case gc.PolicyVersion < 1:
		return "without policy_version"
	case gc.ExpiresAt.IsZero():
		return "without expires_at"
	}
	return ""
}

func (c *client) Resolve(ctx context.Context, token string, meta *gp.RequestMeta) (*gp.GatewayContext, error) {
	if strings.HasPrefix(token, reviewPrefix) {
		return resolveReview(token, meta)
	}
	rm := map[string]string{}
	for k, v := range map[string]string{"model": meta.GetModel(), "route_group": meta.GetRouteGroup(), "client_ip": meta.GetClientIp(), "request_id": meta.GetRequestId()} {
		if v != "" {
			rm[k] = v
		}
	}
	in := map[string]any{"token": token}
	if len(rm) > 0 {
		in["request_meta"] = rm
	}
	var raw json.RawMessage
	if err := c.post(ctx, "/v1/gateway/resolve", in, &raw); err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			switch ae.status {
			case http.StatusUnauthorized:
				if ae.code == "unauthorized" && strings.Contains(ae.msg, "service secret") {
					// our own credential is wrong: an operator problem, not the caller's
					return nil, gp.Unavailable("cloister rejected the gateway service secret")
				}
				return nil, gp.Unauthenticated(ae.msg)
			case http.StatusForbidden:
				return nil, gp.Forbidden(ae.msg)
			}
			return nil, gp.Unavailable(fmt.Sprintf("cloister resolve: status %d", ae.status))
		}
		return nil, gp.Unavailable("cloister resolve: " + err.Error())
	}
	var gc gatewayContext
	if err := json.Unmarshal(raw, &gc); err != nil {
		return nil, gp.Unavailable("cloister resolve: " + err.Error())
	}
	if bad := gc.incomplete(raw); bad != "" {
		// A context without its required fields would read as "no limits"
		// on the Gatehouse side (any model, no expiry): org mode fails closed.
		return nil, gp.Unavailable("cloister resolve: context " + bad)
	}
	out := &gp.GatewayContext{
		Tenant: gc.Tenant, User: gc.User, Department: gc.Department, OnBehalfOf: gc.OnBehalfOf,
		InstanceId: gc.InstanceID, WorkspaceId: gc.WorkspaceID, DataClass: gc.DataClass,
		AllowedGroups: gc.AllowedGroups, Models: gc.Models,
		ByoApi:        &gp.ByoApi{Enabled: gc.ByoAPI.Enabled, MaxClass: gc.ByoAPI.MaxClass},
		PolicyVersion: gc.PolicyVersion, ExpiresAtUnix: gc.ExpiresAt.Unix(),
	}
	if b := gc.Budget; b != nil {
		out.Budget = &gp.Budget{Period: b.Period}
		if b.TokensRemaining != nil {
			out.Budget.HasTokensRemaining, out.Budget.TokensRemaining = true, *b.TokensRemaining
		}
		if b.DepartmentTokensRemaining != nil {
			out.Budget.HasDepartmentTokensRemaining, out.Budget.DepartmentTokensRemaining = true, *b.DepartmentTokensRemaining
		}
	}
	return out, nil
}

// ---------- AuditSink ----------

// gatehouseRecord is the subset of Gatehouse's audit record (SPEC 3.6) that
// maps onto a Cloister audit record. Nothing here carries prompt text.
type gatehouseRecord struct {
	Time           time.Time `json:"time"`
	RequestID      string    `json:"request_id"`
	TokenName      string    `json:"token_name"`
	User           string    `json:"user"`
	OnBehalfOf     string    `json:"on_behalf_of"`
	InstanceID     string    `json:"instance_id"`
	WorkspaceID    string    `json:"workspace_id"`
	PolicyVersion  int64     `json:"policy_version"`
	RequestedModel string    `json:"requested_model"`
	DataClass      string    `json:"data_class"`
	Group          string    `json:"group"`
	Model          string    `json:"model"`
	Target         string    `json:"target"`
	Redaction      *struct {
		Mode   string         `json:"mode"`
		Counts map[string]int `json:"counts"`
	} `json:"redaction"`
	Status           int    `json:"status"`
	Error            string `json:"error"`
	PromptTokens     int    `json:"prompt_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
}

var (
	dataClasses = map[string]bool{"public": true, "internal": true, "confidential": true}
	targets     = map[string]bool{"local": true, "external": true, "byo_api": true}
	modes       = map[string]bool{"off": true, "audit": true, "mask": true, "warn": true, "block": true}
)

// toCloister maps one Gatehouse record onto contracts/v1/audit-record.schema.json.
func toCloister(r gatehouseRecord) (map[string]any, bool) {
	if r.RequestID == "" {
		return nil, false
	}
	actor := r.User
	if actor == "" {
		actor = r.TokenName
	}
	if actor == "" {
		actor = "gatehouse" // rejected before the policy resolved a user
	}
	resource := r.Model
	if resource == "" {
		resource = r.RequestedModel
	}
	if resource == "" {
		resource = "unknown"
	}
	result := "ok"
	switch {
	case r.Status == http.StatusUnauthorized || r.Status == http.StatusForbidden || r.Status == http.StatusBadRequest && strings.HasPrefix(r.Error, "redaction_blocked"):
		result = "denied"
	case r.Status/100 != 2:
		result = "error"
	}
	out := map[string]any{
		"id": "gw:" + r.RequestID, "origin": "gateway", "actor": actor, "action": "model.call",
		"resource": "model:" + resource, "ts": r.Time.UTC().Format("2006-01-02T15:04:05.000Z"), "result": result,
	}
	if r.OnBehalfOf != "" {
		out["on_behalf_of"] = r.OnBehalfOf
	}
	if r.InstanceID != "" {
		out["instance_id"] = r.InstanceID
	}
	if r.WorkspaceID != "" {
		out["workspace_id"] = r.WorkspaceID
	}
	if dataClasses[r.DataClass] {
		out["data_class"] = r.DataClass
	}
	if r.PolicyVersion >= 1 {
		out["policy_version"] = r.PolicyVersion
	}
	if r.Error != "" {
		// "<code>: <message>"; only the code goes out, the message may name models or limits
		code, _, _ := strings.Cut(r.Error, ":")
		out["reason"] = code
	}
	gw := map[string]any{"tokens_in": max(r.PromptTokens, 0), "tokens_out": max(r.CompletionTokens, 0)}
	if r.Group != "" {
		gw["route_group"] = r.Group
	}
	if r.Model != "" {
		gw["model"] = r.Model
	}
	if targets[r.Target] {
		gw["target"] = r.Target
	}
	if r.Redaction != nil {
		if modes[r.Redaction.Mode] {
			gw["redaction_mode"] = r.Redaction.Mode
		}
		if len(r.Redaction.Counts) > 0 {
			gw["redaction_counts"] = r.Redaction.Counts
		}
	}
	out["gateway"] = gw
	return out, true
}

// maxBatch is Cloister's audit_ingest limit.
const maxBatch = 500

func (c *client) Write(ctx context.Context, records [][]byte) (int, error) {
	var mapped []map[string]any
	for _, b := range records {
		var r gatehouseRecord
		if err := json.Unmarshal(b, &r); err != nil {
			continue
		}
		if m, ok := toCloister(r); ok {
			mapped = append(mapped, m)
		}
	}
	accepted := 0
	for len(mapped) > 0 {
		n := min(len(mapped), maxBatch)
		var out struct {
			Accepted int `json:"accepted"`
		}
		if err := c.post(ctx, "/v1/gateway/audit", map[string]any{"records": mapped[:n]}, &out); err != nil {
			// Gatehouse retries the whole batch; ingest is idempotent on id
			return accepted, err
		}
		accepted += out.Accepted
		mapped = mapped[n:]
	}
	return accepted, nil
}
