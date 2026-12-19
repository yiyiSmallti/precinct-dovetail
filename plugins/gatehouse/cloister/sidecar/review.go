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
//
// GATEHOUSE_REVIEW_MODEL lists the models the service may use, primary first
// and comma separated, so it can fall back to another provider. Each grant is
// signed for one of them and only works for that one.
func resolveReview(raw string, meta *gp.RequestMeta) (*gp.GatewayContext, error) {
	tenant := os.Getenv("GATEHOUSE_REVIEW_TENANT")
	models := reviewModels(os.Getenv("GATEHOUSE_REVIEW_MODEL"))
	pub, err := base64.StdEncoding.DecodeString(os.Getenv("GATEHOUSE_REVIEW_PUBLIC_KEY"))
	if tenant == "" || len(models) == 0 || err != nil || len(pub) != ed25519.PublicKeySize {
		return nil, gp.Unauthenticated("review service not configured")
	}
	expiry, encoded, ok := strings.Cut(strings.TrimPrefix(raw, reviewPrefix), ".")
	expires, parseErr := strconv.ParseInt(expiry, 10, 64)
	now := time.Now().Unix()
	if !ok || len(raw) > 128 || parseErr != nil || expires <= now || expires > now+1800 {
		return nil, gp.Unauthenticated("invalid review grant")
	}
	sig, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, gp.Unauthenticated("invalid review grant")
	}
	granted := ""
	for _, model := range models {
		message := strings.Join([]string{reviewPrefix + expiry, tenant, "gitea-codex-review", model}, "\n")
		if ed25519.Verify(pub, []byte(message), sig) {
			granted = model
			break
		}
	}
	if granted == "" {
		return nil, gp.Unauthenticated("invalid review grant")
	}
	// A request that names no model is served by the primary.
	want := meta.GetModel()
	if want == "" {
		want = models[0]
	}
	if meta.GetRouteGroup() != "" || want != granted {
		return nil, gp.Forbidden("review model not allowed")
	}
	return &gp.GatewayContext{
		Tenant: tenant, User: "service:gitea-codex-review", InstanceId: "gitea-codex-review",
		DataClass: "internal", Models: []string{granted}, ByoApi: &gp.ByoApi{},
		PolicyVersion: 1, ExpiresAtUnix: expires,
	}, nil
}

func reviewModels(raw string) []string {
	var models []string
	for _, model := range strings.Split(raw, ",") {
		if model = strings.TrimSpace(model); model != "" {
			models = append(models, model)
		}
	}
	return models
}
