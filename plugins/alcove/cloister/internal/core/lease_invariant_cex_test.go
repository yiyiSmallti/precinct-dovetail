//go:build invariants_cex

package core

// 运行：go test -tags invariants_cex -run TestInvariantCex ./plugins/alcove/cloister/internal/core/

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 反例 CEX-CL-2：README 写明 refresh token“每次轮换，先落盘再用”。
// authToken 在 save() 失败时已经把新 org_token / refresh token 写进内存
// （applyGrant 在 save 之前），第一次调用报错，第二次调用直接返回这个
// org_token 供使用；磁盘上仍是已被 Cloister 作废的旧 refresh token。
// 边车此后重启 → 旧 refresh token 换不到 → 401 → wipe（清除全部组织数据）。
func TestInvariantCexRefreshTokenUsedBeforePersisted(t *testing.T) {
	var current = "rt-1"
	srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/access/refresh" {
			apiErr(w, 404, "not_found", false)
			return
		}
		var body struct {
			RefreshToken string `json:"refresh_token"`
		}
		jsonDecode(r, &body)
		if body.RefreshToken != current {
			apiErr(w, 401, "unauthorized", false)
			return
		}
		current = "rt-2" // rotated
		writeJSON(w, 200, map[string]any{"org_id": "org_t", "org_user_id": "u1", "device_id": invDev, "device_state": "approved",
			"refresh_token": "rt-2", "org_token": "org-2", "expires_at": time.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339)})
	})
	c, h := newInvCore(t, srv)
	c.mu.Lock()
	c.token = ""                     // needs a refresh
	if err := c.save(); err != nil { // disk: rt-1
		c.mu.Unlock()
		t.Fatal(err)
	}
	c.mu.Unlock()
	// The next state write fails (disk full, permissions…): stand-in, a directory where the temp file goes.
	tmp := filepath.Join(c.cfg.DataDir, StateFile+".tmp")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err1 := c.authToken(context.Background())
	tok2, err2 := c.authToken(context.Background())
	disk, _ := os.ReadFile(filepath.Join(c.cfg.DataDir, StateFile))
	os.Remove(tmp)
	// What a restart reads.
	c2, err := New(c.cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c2.Close)
	_, err3 := c2.authToken(context.Background())
	c2.mu.Lock()
	wiped := c2.st.DeviceState == ""
	c2.mu.Unlock()
	if err1 != nil && err2 == nil && tok2 != "" {
		t.Fatalf("org_token %q 在新 refresh token 落盘前就被交出使用（第一次 save 错误：%v）；磁盘上的 refresh token 仍是 rt-1：%v；"+
			"重启后 authToken=%v，组织数据被清除=%v", tok2, err1, strings.Contains(string(disk), `"rt-1"`), err3, wiped)
	}
}
