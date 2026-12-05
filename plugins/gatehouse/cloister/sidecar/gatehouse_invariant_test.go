package main

// 不变量（gatehouse-cloister，main.go）：
//  GH-1 Resolve 状态映射（组织模式 fail-closed）：对任意 HTTP 状态/响应体/网络错误，
//       Resolve 要么返回 nil 错误（仅当 2xx 且体能解析），要么返回 gRPC 状态码
//       ∈ {Unauthenticated(仅401且非"service secret"), PermissionDenied(仅403), Unavailable}；
//       3xx 不跟随（不把 token 带到别处）。穷举状态码 100..599 × 若干响应体。
//  GH-2 生成方/消费方一致：对 Gatehouse 真实会产生的记录（request_id = "req_"+16 位 hex，
//       其余字段随机），toCloister 的输出通过 Cloister contracts/v1/audit-record.schema.json
//       的全部约束（id/workspace_id/instance_id 模式、action 模式、ts 格式、枚举、
//       policy_version>=1、tokens>=0、redaction_counts>=0），且 reason 不含 ':' 之后的文本。
//       （Cloister 的 /v1/gateway/audit 对整批做 schema 校验，一条坏记录会让整批 400，
//       Gatehouse 会无限重试同一批。）
//  GH-3 Write 分批：每批 ≤ 500 条，按顺序覆盖全部可映射记录，各一次；accepted 为各批之和。

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	gp "github.com/yiyiSmallti/precinct-dovetail/sdk/gatehouse-plugin-go"
)

func testClient(url string) *client {
	return &client{base: url, secret: "s3cret", http: &http.Client{Timeout: 2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func TestInvariantResolveStatusMapping(t *testing.T) {
	bodies := []string{
		`{"error":{"code":"unauthorized","message":"bad service secret"}}`,
		`{"error":{"code":"unauthorized","message":"token expired"}}`,
		`{"error":{"code":"forbidden","message":"no"}}`,
		`not json`, ``,
		`{"tenant":"t","user":"u","data_class":"internal","allowed_groups":["g"],"byo_api":{"enabled":false},"policy_version":3,"expires_at":"2026-12-05T00:00:00Z"}`,
	}
	var redirected sync.Map
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Store(r.Header.Get("Authorization"), true)
	}))
	defer elsewhere.Close()
	for code := 100; code <= 599; code++ {
		if code == 101 { // switching protocols cannot be answered by httptest meaningfully
			continue
		}
		for bi, body := range bodies {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if code/100 == 3 {
					w.Header().Set("Location", elsewhere.URL)
				}
				w.WriteHeader(code)
				if code != 204 && code != 304 && code >= 200 {
					fmt.Fprint(w, body)
				}
			}))
			gc, err := testClient(srv.URL).Resolve(context.Background(), "tok", &gp.RequestMeta{RequestId: "req_1"})
			srv.Close()
			st := status.Code(err)
			switch {
			case err == nil:
				if code/100 != 2 || gc == nil {
					t.Fatalf("%d body %d: success outside 2xx", code, bi)
				}
			case st == codes.Unauthenticated:
				if code != 401 || strings.Contains(body, "service secret") {
					t.Fatalf("%d body %d: Unauthenticated", code, bi)
				}
			case st == codes.PermissionDenied:
				if code != 403 {
					t.Fatalf("%d body %d: PermissionDenied", code, bi)
				}
			case st == codes.Unavailable:
				if code/100 == 2 && code != 204 && bi == len(bodies)-1 {
					t.Fatalf("%d: valid context refused", code)
				}
			default:
				t.Fatalf("%d body %d: unexpected code %v (%v)", code, bi, st, err)
			}
		}
	}
	// Network failure is Unavailable.
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	if _, err := testClient(url).Resolve(context.Background(), "t", nil); status.Code(err) != codes.Unavailable {
		t.Fatalf("network error: %v", err)
	}
	redirected.Range(func(k, _ any) bool { t.Fatalf("redirect followed with credentials %v", k); return false })
}

var (
	idRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$`)
	actionRe = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z0-9_]+)+$`)
	origins  = map[string]bool{"gateway": true, "access": true, "sync": true, "orchestrator": true, "bothost": true, "delivery": true, "policy": true, "console": true, "watchdog": true, "client": true, "project": true}
)

// validAudit checks a record against audit-record.schema.json after a JSON round trip.
func validAudit(m map[string]any) error {
	b, _ := json.Marshal(m)
	var r map[string]any
	json.Unmarshal(b, &r)
	for _, k := range []string{"id", "actor", "action", "resource", "ts", "result", "origin"} {
		if _, ok := r[k]; !ok {
			return fmt.Errorf("missing %s", k)
		}
	}
	str := func(k string) (string, bool) { s, ok := r[k].(string); return s, ok }
	for _, k := range []string{"id", "workspace_id", "instance_id", "executor_id", "task_id"} {
		if v, ok := r[k]; ok {
			if s, ok := v.(string); !ok || !idRe.MatchString(s) {
				return fmt.Errorf("%s %q not an id", k, v)
			}
		}
	}
	if s, _ := str("origin"); !origins[s] {
		return fmt.Errorf("origin %q", s)
	}
	if s, _ := str("actor"); s == "" {
		return fmt.Errorf("empty actor")
	}
	if s, _ := str("resource"); s == "" {
		return fmt.Errorf("empty resource")
	}
	if s, _ := str("action"); !actionRe.MatchString(s) {
		return fmt.Errorf("action %q", s)
	}
	if s, _ := str("ts"); true {
		if _, err := time.Parse(time.RFC3339, s); err != nil || !strings.HasSuffix(s, "Z") {
			return fmt.Errorf("ts %q", s)
		}
	}
	if s, _ := str("result"); s != "ok" && s != "denied" && s != "error" {
		return fmt.Errorf("result %q", s)
	}
	if v, ok := r["data_class"]; ok && !dataClasses[fmt.Sprint(v)] {
		return fmt.Errorf("data_class %v", v)
	}
	if v, ok := r["policy_version"]; ok {
		if f, ok := v.(float64); !ok || f < 1 || f != float64(int64(f)) {
			return fmt.Errorf("policy_version %v", v)
		}
	}
	if v, ok := r["reason"]; ok {
		if _, ok := v.(string); !ok {
			return fmt.Errorf("reason %v", v)
		}
	}
	if v, ok := r["on_behalf_of"]; ok {
		if _, ok := v.(string); !ok {
			return fmt.Errorf("on_behalf_of %v", v)
		}
	}
	gw, ok := r["gateway"].(map[string]any)
	if !ok {
		return fmt.Errorf("gateway missing")
	}
	for _, k := range []string{"tokens_in", "tokens_out"} {
		if v, ok := gw[k]; ok {
			if f, ok := v.(float64); !ok || f < 0 || f != float64(int64(f)) {
				return fmt.Errorf("%s %v", k, v)
			}
		}
	}
	if v, ok := gw["target"]; ok && !targets[fmt.Sprint(v)] {
		return fmt.Errorf("target %v", v)
	}
	if v, ok := gw["redaction_mode"]; ok && !modes[fmt.Sprint(v)] {
		return fmt.Errorf("redaction_mode %v", v)
	}
	if v, ok := gw["redaction_counts"]; ok {
		for k, c := range v.(map[string]any) {
			if f, ok := c.(float64); !ok || f < 0 || f != float64(int64(f)) {
				return fmt.Errorf("redaction_counts[%s] %v", k, c)
			}
		}
	}
	return nil
}

// gatehouseLike draws a record as Gatehouse's pipeline writes it: request_id
// from newID() ("req_" + 16 hex), instance/workspace ids from a resolved
// Cloister context (themselves Cloister ids), counts from the redactor (>= 0).
func gatehouseLike(rng *rand.Rand) gatehouseRecord {
	pick := func(xs ...string) string { return xs[rng.Intn(len(xs))] }
	r := gatehouseRecord{
		Time:      time.Unix(rng.Int63n(4e9), rng.Int63n(1e9)).In(time.FixedZone("x", (rng.Intn(25)-12)*3600)),
		RequestID: fmt.Sprintf("req_%016x", rng.Uint64()),
		TokenName: pick("", "ci-key", "工具"), User: pick("", "ou_1", "u@x.org", "用户"),
		OnBehalfOf: pick("", "ou_2", "某人"), InstanceID: pick("", "inst_01", "i:1@b"), WorkspaceID: pick("", "ws_1", "W.2"),
		PolicyVersion: int64(rng.Intn(4)) - 1, RequestedModel: pick("", "gpt", "anthropic/claude"), DataClass: pick("", "public", "internal", "confidential", "secret"),
		Group: pick("", "fast"), Model: pick("", "local/qwen", "a/b"), Target: pick("", "local", "external", "byo_api", "other"),
		Status:       []int{200, 201, 400, 401, 403, 429, 500, 502, 0}[rng.Intn(9)],
		Error:        pick("", "redaction_blocked: rule 身份证", "budget_exceeded: department limit 10", "x", ":leading", "a:b:c"),
		PromptTokens: rng.Intn(2000) - 100, CompletionTokens: rng.Intn(2000) - 100,
	}
	if rng.Intn(2) == 0 {
		r.Redaction = &struct {
			Mode   string         `json:"mode"`
			Counts map[string]int `json:"counts"`
		}{Mode: pick("off", "audit", "mask", "warn", "block", "weird"), Counts: map[string]int{"phone": rng.Intn(3), "id_card": rng.Intn(2)}}
	}
	return r
}

func TestInvariantAuditRecordsMatchSchema(t *testing.T) {
	rng := rand.New(rand.NewSource(17))
	for i := 0; i < 20000; i++ {
		r := gatehouseLike(rng)
		// Through JSON, as Write receives it.
		b, _ := json.Marshal(r)
		var back gatehouseRecord
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		m, ok := toCloister(back)
		if !ok {
			t.Fatalf("record with request_id dropped")
		}
		if err := validAudit(m); err != nil {
			t.Fatalf("schema violation %v for %s", err, b)
		}
		if reason, ok := m["reason"].(string); ok {
			if strings.Contains(reason, ":") || (back.Error != "" && !strings.HasPrefix(back.Error, reason)) {
				t.Fatalf("reason %q from %q", reason, back.Error)
			}
		}
		if m["id"] != "gw:"+back.RequestID {
			t.Fatalf("id %v", m["id"])
		}
	}
}

func TestInvariantWriteBatches(t *testing.T) {
	rng := rand.New(rand.NewSource(23))
	for round := 0; round < 40; round++ {
		var mu sync.Mutex
		var seen []string
		var sizes []int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Records []map[string]any `json:"records"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			mu.Lock()
			sizes = append(sizes, len(in.Records))
			for _, rec := range in.Records {
				seen = append(seen, rec["id"].(string))
			}
			mu.Unlock()
			fmt.Fprintf(w, `{"accepted":%d}`, len(in.Records))
		}))
		n := rng.Intn(1700)
		var recs [][]byte
		var want []string
		for i := 0; i < n; i++ {
			switch rng.Intn(20) {
			case 0:
				recs = append(recs, []byte("{broken"))
			case 1:
				recs = append(recs, []byte(`{"request_id":""}`))
			default:
				r := gatehouseLike(rng)
				b, _ := json.Marshal(r)
				recs = append(recs, b)
				want = append(want, "gw:"+r.RequestID)
			}
		}
		acc, err := testClient(srv.URL).Write(context.Background(), recs)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range sizes {
			if s > maxBatch || s == 0 {
				t.Fatalf("batch of %d", s)
			}
		}
		if acc != len(want) || fmt.Sprint(seen) != fmt.Sprint(want) {
			t.Fatalf("accepted %d of %d, order kept %v", acc, len(want), fmt.Sprint(seen) == fmt.Sprint(want))
		}
	}
}
