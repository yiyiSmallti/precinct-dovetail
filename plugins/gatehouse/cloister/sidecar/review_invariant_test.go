package main

// 不变量（gatehouse-cloister，review.go）：评审服务授权 ghreview2.<expiry>.<sig>
// 可能出错的方式，每条对应下面的一组用例：
//  RV-1 伪造：别的密钥签、签名被改、签的是别的租户/服务名/模型/过期时间 → Unauthenticated。
//  RV-2 时间：已过期、正好到期、超过 30 分钟后才过期 → Unauthenticated。
//  RV-3 畸形：缺点号、过期时间不是数字、签名不是 base64url、超长 → Unauthenticated，不 panic。
//  RV-4 未配置：缺租户、缺模型、公钥缺失/非 base64/长度不对 → Unauthenticated，一律不放行。
//  RV-5 越权：调用方要别的模型或指定 route group → PermissionDenied；不带模型可以。
//  RV-6 不外泄：评审 token 不发给 Cloister；其它 token（含旧的 ghreview1.）照旧走 Cloister。
//  RV-7 放行内容：租户和模型只来自网关环境变量，用户是服务身份，只许这一个模型，
//       不开 BYO，过期时间等于 token 的过期时间。
//  RV-8 降级模型：GATEHOUSE_REVIEW_MODEL 可列多个模型（逗号分隔，首个为主模型）。
//       签给列表里某个降级模型的授权只能用于该模型，放行内容只含该模型；
//       签给 A 的授权拿去请求 B、请求列表外的模型、不带模型却拿降级授权 → PermissionDenied；
//       签给列表外模型的授权 → Unauthenticated；只配一个模型时与原来完全一致；
//       列表里只有逗号和空白 → 视为未配置。
// 签名格式与 gitea-codex-review 的 deploy/gatehouse-review.py 一致：
// 消息为 "ghreview2.<expiry>\n<tenant>\ngitea-codex-review\n<model>"，签名 base64url 无填充。

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	gp "github.com/yiyiSmallti/precinct-dovetail/sdk/gatehouse-plugin-go"
)

func reviewGrant(key ed25519.PrivateKey, expires int64, tenant, service, model string) string {
	prefix := reviewPrefix + strconv.FormatInt(expires, 10)
	msg := strings.Join([]string{prefix, tenant, service, model}, "\n")
	return prefix + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(msg)))
}

func reviewEnv(t *testing.T, pub ed25519.PublicKey) {
	t.Setenv("GATEHOUSE_REVIEW_TENANT", "acme")
	t.Setenv("GATEHOUSE_REVIEW_MODEL", "gpt-5.5")
	t.Setenv("GATEHOUSE_REVIEW_PUBLIC_KEY", base64.StdEncoding.EncodeToString(pub))
}

func TestInvariantReviewGrant(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	reviewEnv(t, pub)
	var cloisterCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cloisterCalls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"code":"unauthorized","message":"unknown token"}}`))
	}))
	defer srv.Close()
	c := testClient(srv.URL)
	now := time.Now().Unix()
	good := reviewGrant(key, now+1200, "acme", "gitea-codex-review", "gpt-5.5")
	resolve := func(tok string, meta *gp.RequestMeta) (*gp.GatewayContext, codes.Code) {
		t.Helper()
		gc, err := c.Resolve(context.Background(), tok, meta)
		return gc, status.Code(err)
	}

	// RV-7
	gc, code := resolve(good, &gp.RequestMeta{Model: "gpt-5.5", RequestId: "req_1"})
	if code != codes.OK || gc.GetTenant() != "acme" || gc.GetUser() != "service:gitea-codex-review" ||
		len(gc.GetModels()) != 1 || gc.GetModels()[0] != "gpt-5.5" || gc.GetByoApi().GetEnabled() ||
		gc.GetExpiresAtUnix() != now+1200 || len(gc.GetAllowedGroups()) != 0 {
		t.Fatalf("valid grant: code=%v gc=%+v", code, gc)
	}
	if _, code := resolve(good, nil); code != codes.OK {
		t.Fatalf("valid grant without meta: %v", code)
	}
	if _, code := resolve(good, &gp.RequestMeta{}); code != codes.OK {
		t.Fatalf("valid grant without a model: %v", code)
	}

	sig := good[strings.LastIndexByte(good, '.')+1:]
	flipped := []byte(sig)
	if flipped[0] == 'A' {
		flipped[0] = 'B'
	} else {
		flipped[0] = 'A'
	}
	exp := strconv.FormatInt(now+1200, 10)
	cases := map[string]string{
		// RV-1
		"other key":      reviewGrant(other, now+1200, "acme", "gitea-codex-review", "gpt-5.5"),
		"other tenant":   reviewGrant(key, now+1200, "evil", "gitea-codex-review", "gpt-5.5"),
		"other service":  reviewGrant(key, now+1200, "acme", "someone-else", "gpt-5.5"),
		"other model":    reviewGrant(key, now+1200, "acme", "gitea-codex-review", "gpt-5.5-pro"),
		"tampered sig":   reviewPrefix + exp + "." + string(flipped),
		"moved expiry":   reviewPrefix + strconv.FormatInt(now+1300, 10) + "." + sig,
		"empty sig":      reviewPrefix + exp + ".",
		"sig of nothing": reviewPrefix + exp + "." + base64.RawURLEncoding.EncodeToString(make([]byte, 64)),
		"padded sig":     reviewPrefix + exp + "." + base64.URLEncoding.EncodeToString(ed25519.Sign(key, []byte("x"))),
		// RV-2
		"expired":         reviewGrant(key, now-1, "acme", "gitea-codex-review", "gpt-5.5"),
		"expires now":     reviewGrant(key, now, "acme", "gitea-codex-review", "gpt-5.5"),
		"too far ahead":   reviewGrant(key, now+1801, "acme", "gitea-codex-review", "gpt-5.5"),
		"negative expiry": reviewGrant(key, -1, "acme", "gitea-codex-review", "gpt-5.5"),
		// RV-3
		"prefix only":   reviewPrefix,
		"no dot":        reviewPrefix + exp,
		"word expiry":   reviewPrefix + "soon." + sig,
		"huge expiry":   reviewPrefix + "99999999999999999999." + sig,
		"not base64":    reviewPrefix + exp + ".!!!!",
		"too long":      good + strings.Repeat("A", 64),
		"extra segment": good + ".x",
	}
	for name, tok := range cases {
		if gc, code := resolve(tok, &gp.RequestMeta{Model: "gpt-5.5"}); code != codes.Unauthenticated || gc != nil {
			t.Errorf("%s: code=%v gc=%+v", name, code, gc)
		}
	}

	// RV-5
	for name, meta := range map[string]*gp.RequestMeta{
		"other model": {Model: "gpt-4.1"},
		"route group": {Model: "gpt-5.5", RouteGroup: "external-strong"},
		"group only":  {RouteGroup: "default"},
	} {
		if gc, code := resolve(good, meta); code != codes.PermissionDenied || gc != nil {
			t.Errorf("%s: code=%v gc=%+v", name, code, gc)
		}
	}

	// RV-6
	if n := cloisterCalls.Load(); n != 0 {
		t.Fatalf("review grants reached Cloister %d times", n)
	}
	for _, tok := range []string{"tok_member", "ghreview1.123.abc", "GHREVIEW2.1.x"} {
		if _, code := resolve(tok, nil); code != codes.Unauthenticated {
			t.Errorf("%s: code=%v", tok, code)
		}
	}
	if n := cloisterCalls.Load(); n != 3 {
		t.Fatalf("other tokens reached Cloister %d times, want 3", n)
	}

	// RV-4
	for name, env := range map[string][2]string{
		"no tenant":    {"GATEHOUSE_REVIEW_TENANT", ""},
		"no model":     {"GATEHOUSE_REVIEW_MODEL", ""},
		"no key":       {"GATEHOUSE_REVIEW_PUBLIC_KEY", ""},
		"key not b64":  {"GATEHOUSE_REVIEW_PUBLIC_KEY", "not base64!"},
		"short key":    {"GATEHOUSE_REVIEW_PUBLIC_KEY", base64.StdEncoding.EncodeToString(pub[:31])},
		"url-safe key": {"GATEHOUSE_REVIEW_PUBLIC_KEY", base64.RawURLEncoding.EncodeToString(append(pub[:0:0], 0xff, 0xfe))},
	} {
		t.Run(name, func(t *testing.T) {
			reviewEnv(t, pub)
			t.Setenv(env[0], env[1])
			if gc, code := resolve(good, &gp.RequestMeta{Model: "gpt-5.5"}); code != codes.Unauthenticated || gc != nil {
				t.Errorf("code=%v gc=%+v", code, gc)
			}
		})
	}
}

func TestInvariantReviewFallbackModels(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	reviewEnv(t, pub)
	t.Setenv("GATEHOUSE_REVIEW_MODEL", " gpt-5.5 , glm-5.3-flash,deepseek-v4 ")
	c := testClient("http://127.0.0.1:1")
	now := time.Now().Unix()
	grant := func(model string) string {
		return reviewGrant(key, now+1200, "acme", "gitea-codex-review", model)
	}
	resolve := func(tok string, meta *gp.RequestMeta) (*gp.GatewayContext, codes.Code) {
		t.Helper()
		gc, err := c.Resolve(context.Background(), tok, meta)
		return gc, status.Code(err)
	}

	// RV-8：每个列出的模型各自的授权只放行该模型。
	for _, model := range []string{"gpt-5.5", "glm-5.3-flash", "deepseek-v4"} {
		gc, code := resolve(grant(model), &gp.RequestMeta{Model: model})
		if code != codes.OK || gc.GetTenant() != "acme" || gc.GetUser() != "service:gitea-codex-review" ||
			len(gc.GetModels()) != 1 || gc.GetModels()[0] != model || gc.GetByoApi().GetEnabled() ||
			gc.GetExpiresAtUnix() != now+1200 || len(gc.GetAllowedGroups()) != 0 {
			t.Fatalf("%s grant for %s: code=%v gc=%+v", model, model, code, gc)
		}
	}
	// 不带模型的请求按主模型算。
	if gc, code := resolve(grant("gpt-5.5"), nil); code != codes.OK || gc.GetModels()[0] != "gpt-5.5" {
		t.Fatalf("primary grant without a model: code=%v gc=%+v", code, gc)
	}

	for name, tc := range map[string]struct {
		tok  string
		meta *gp.RequestMeta
	}{
		"fallback grant used for primary":   {grant("glm-5.3-flash"), &gp.RequestMeta{Model: "gpt-5.5"}},
		"primary grant used for fallback":   {grant("gpt-5.5"), &gp.RequestMeta{Model: "glm-5.3-flash"}},
		"fallback grant used for other one": {grant("glm-5.3-flash"), &gp.RequestMeta{Model: "deepseek-v4"}},
		"fallback grant without a model":    {grant("glm-5.3-flash"), nil},
		"fallback grant, empty meta":        {grant("glm-5.3-flash"), &gp.RequestMeta{}},
		"fallback grant, unlisted model":    {grant("glm-5.3-flash"), &gp.RequestMeta{Model: "gpt-4.1"}},
		"fallback grant with route group":   {grant("glm-5.3-flash"), &gp.RequestMeta{Model: "glm-5.3-flash", RouteGroup: "default"}},
		"fallback grant, group only":        {grant("glm-5.3-flash"), &gp.RequestMeta{RouteGroup: "default"}},
	} {
		if gc, code := resolve(tc.tok, tc.meta); code != codes.PermissionDenied || gc != nil {
			t.Errorf("%s: code=%v gc=%+v", name, code, gc)
		}
	}

	for name, tok := range map[string]string{
		"unlisted model":          grant("gpt-4.1"),
		"whole list as model":     grant(" gpt-5.5 , glm-5.3-flash,deepseek-v4 "),
		"untrimmed model":         grant(" glm-5.3-flash"),
		"empty model":             grant(""),
		"fallback, other tenant":  reviewGrant(key, now+1200, "evil", "gitea-codex-review", "glm-5.3-flash"),
		"fallback, other service": reviewGrant(key, now+1200, "acme", "someone-else", "glm-5.3-flash"),
		"fallback, expired":       reviewGrant(key, now-1, "acme", "gitea-codex-review", "glm-5.3-flash"),
	} {
		for _, meta := range []*gp.RequestMeta{{Model: "gpt-4.1"}, {Model: "glm-5.3-flash"}, nil} {
			if gc, code := resolve(tok, meta); code != codes.Unauthenticated || gc != nil {
				t.Errorf("%s (meta %+v): code=%v gc=%+v", name, meta, code, gc)
			}
		}
	}

	// 只配一个模型：签给别的模型的授权一律不认，哪怕请求的正是那个模型。
	t.Run("single model", func(t *testing.T) {
		t.Setenv("GATEHOUSE_REVIEW_MODEL", "gpt-5.5")
		for _, meta := range []*gp.RequestMeta{{Model: "glm-5.3-flash"}, {Model: "gpt-5.5"}, nil} {
			if gc, code := resolve(grant("glm-5.3-flash"), meta); code != codes.Unauthenticated || gc != nil {
				t.Errorf("glm grant (meta %+v): code=%v gc=%+v", meta, code, gc)
			}
		}
		if gc, code := resolve(grant("gpt-5.5"), &gp.RequestMeta{Model: "glm-5.3-flash"}); code != codes.PermissionDenied || gc != nil {
			t.Errorf("primary grant used for glm: code=%v gc=%+v", code, gc)
		}
	})

	// RV-4：列表里没有任何模型等于没配。
	for _, value := range []string{",", " , ,", " "} {
		t.Run("empty list "+strconv.Quote(value), func(t *testing.T) {
			t.Setenv("GATEHOUSE_REVIEW_MODEL", value)
			if gc, code := resolve(grant("gpt-5.5"), &gp.RequestMeta{Model: "gpt-5.5"}); code != codes.Unauthenticated || gc != nil {
				t.Errorf("code=%v gc=%+v", code, gc)
			}
		})
	}
}
