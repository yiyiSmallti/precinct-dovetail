package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"strconv"
	"strings"
	"time"

	gp "github.com/yiyiSmallti/precinct-dovetail/sdk/gatehouse-plugin-go"
)

const reviewPrefix = "ghreview2."

// A review is a service workload. Neither the PR author nor the caller
// chooses its tenant, actor or model. Personal review grants are unrelated.
func resolveReview(raw string, meta *gp.RequestMeta) (*gp.GatewayContext, error) {
	tenant := os.Getenv("GATEHOUSE_REVIEW_TENANT")
	model := os.Getenv("GATEHOUSE_REVIEW_MODEL")
	pub, err := base64.StdEncoding.DecodeString(os.Getenv("GATEHOUSE_REVIEW_PUBLIC_KEY"))
	if tenant == "" || model == "" || err != nil || len(pub) != ed25519.PublicKeySize {
		return nil, gp.Unauthenticated("review service not configured")
	}
	expiry, encoded, ok := strings.Cut(strings.TrimPrefix(raw, reviewPrefix), ".")
	expires, parseErr := strconv.ParseInt(expiry, 10, 64)
	now := time.Now().Unix()
	if !ok || len(raw) > 128 || parseErr != nil || expires <= now || expires > now+1800 {
		return nil, gp.Unauthenticated("invalid review grant")
	}
	sig, err := base64.RawURLEncoding.DecodeString(encoded)
	message := strings.Join([]string{reviewPrefix + expiry, tenant, "gitea-codex-review", model}, "\n")
	if err != nil || !ed25519.Verify(pub, []byte(message), sig) {
		return nil, gp.Unauthenticated("invalid review grant")
	}
	if meta.GetRouteGroup() != "" || (meta.GetModel() != "" && meta.GetModel() != model) {
		return nil, gp.Forbidden("review model not allowed")
	}
	return &gp.GatewayContext{
		Tenant: tenant, User: "service:gitea-codex-review", InstanceId: "gitea-codex-review",
		DataClass: "internal", Models: []string{model}, ByoApi: &gp.ByoApi{},
		PolicyVersion: 1, ExpiresAtUnix: expires,
	}, nil
}
