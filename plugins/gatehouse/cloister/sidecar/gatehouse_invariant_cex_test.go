//go:build invariants_cex

package main

// 反例 GH-4：Gatehouse 组织模式要求 fail-closed（sdk Unavailable 的注释："org mode
// fails closed"）。Cloister 契约 gateway-context.schema.json 要求 tenant、user、
// data_class、allowed_groups、byo_api、policy_version、expires_at。Resolve 对 2xx
// 的响应体不做任何校验：`{}` 或 `null` 得到一个全空的 GatewayContext 且无错误。
// Gatehouse 侧 convert() 把空 data_class 当成 internal，token.Scope.AllowsModel 对
// 空的 groups/models 返回 true（precinct-gatehouse internal/token/token.go:235），
// 也没有预算上限与过期时间——即放行任意模型。

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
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
