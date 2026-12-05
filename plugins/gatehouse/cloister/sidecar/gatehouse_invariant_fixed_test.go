package main

// GH-4（已修复，原来是 invariants_cex 标签下的反例）：Resolve 现在按契约检查 2xx
// 响应的必需字段，缺了就返回 Unavailable。原反例：Gatehouse 组织模式要求 fail-closed（sdk Unavailable 的注释："org mode
// fails closed"）。Cloister 契约 gateway-context.schema.json 要求 tenant、user、
// data_class、allowed_groups、byo_api、policy_version、expires_at。Resolve 对 2xx
// 的响应体不做任何校验：`{}` 或 `null` 得到一个全空的 GatewayContext 且无错误。
// Gatehouse 侧 convert() 把空 data_class 当成 internal，token.Scope.AllowsModel 对
// 空的 groups/models 返回 true（precinct-gatehouse internal/token/token.go:235），
// 也没有预算上限与过期时间——即放行任意模型。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestInvariantCexResolveFailsOpenOnEmptyContext(t *testing.T) {
	for _, body := range []string{`{}`, `null`, `{"tenant":"t"}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, body)
		}))
		gc, err := testClient(srv.URL).Resolve(context.Background(), "tok", nil)
		srv.Close()
		if err == nil {
			t.Errorf("2xx %s：Resolve 成功返回 user=%q groups=%v models=%v policy_version=%d expires=%d，"+
				"缺少契约必需字段却未报错（应返回 Unavailable）", body, gc.GetUser(), gc.GetAllowedGroups(), gc.GetModels(), gc.GetPolicyVersion(), gc.GetExpiresAtUnix())
		}
	}
}

// Each field gateway-context.schema.json requires, taken out of (or nulled
// in) a complete context, turns success into Unavailable; the complete one
// and one with an empty allowed_groups (what Cloister sends when the policy
// allows no group) still resolve.
func TestInvariantResolveRequiresContractFields(t *testing.T) {
	full := func() map[string]any {
		return map[string]any{"tenant": "t", "user": "u", "data_class": "internal", "allowed_groups": []string{"g"},
			"byo_api": map[string]any{"enabled": false}, "policy_version": 3, "expires_at": "2026-12-05T00:00:00Z"}
	}
	resolve := func(m map[string]any) error {
		b, _ := json.Marshal(m)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(b) }))
		defer srv.Close()
		_, err := testClient(srv.URL).Resolve(context.Background(), "tok", nil)
		return err
	}
	if err := resolve(full()); err != nil {
		t.Fatalf("complete context refused: %v", err)
	}
	empty := full()
	empty["allowed_groups"] = []string{}
	if err := resolve(empty); err != nil {
		t.Fatalf("context with no allowed groups refused: %v", err)
	}
	for _, k := range []string{"tenant", "user", "data_class", "allowed_groups", "byo_api", "policy_version", "expires_at"} {
		for _, nulled := range []bool{false, true} {
			m := full()
			if nulled {
				m[k] = nil
			} else {
				delete(m, k)
			}
			if err := resolve(m); status.Code(err) != codes.Unavailable {
				t.Errorf("without %s (null=%v): %v, want Unavailable", k, nulled, err)
			}
		}
	}
	for k, v := range map[string]any{"data_class": "secret", "policy_version": 0, "byo_api": map[string]any{}, "tenant": ""} {
		m := full()
		m[k] = v
		if err := resolve(m); status.Code(err) != codes.Unavailable {
			t.Errorf("%s=%v: %v, want Unavailable", k, v, err)
		}
	}
}
