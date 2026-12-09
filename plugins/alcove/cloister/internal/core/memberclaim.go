package core

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

// Member claims (Charter ADR 0012 design 8, B7): Cloister signs which
// organisation and member this device belongs to, for Alcove's mesh
// identity; Alcove shows the claim to the member's other devices, which
// share the organisation's bots only with a device whose claim checks out
// against the keys in their own policy (_snapshot.member_claim_keys).

// MemberNS is Alcove's protected settings namespace the claim is written
// to: only a plugin with policy_write may write it, like the policy.
const MemberNS = "policy/member"

// MemberClaim is this device's member claim and what it was asked for.
type MemberClaim struct {
	Claim         string    `json:"claim"`
	ExpiresAt     time.Time `json:"expires_at"`
	IssuedAt      time.Time `json:"issued_at"`
	OrgID         string    `json:"org_id"`
	MeshDeviceID  string    `json:"mesh_device_id"`
	MeshPublicKey string    `json:"mesh_public_key"`
}

// fresh reports whether the claim still has more than half its life left
// and is for this Alcove and organisation.
func (m *MemberClaim) fresh(now time.Time, org, dev, key string) bool {
	if m == nil || m.Claim == "" || m.OrgID != org || m.MeshDeviceID != dev || m.MeshPublicKey != key {
		return false
	}
	return now.Before(m.IssuedAt.Add(m.ExpiresAt.Sub(m.IssuedAt) / 2))
}

// syncClaim asks Cloister for a new member claim when there is none, it is
// past half its life, or Alcove's mesh identity or the organisation
// changed, and hands it to Alcove. An older Alcove (no mesh identity in
// hello) or Cloister (no member-claim endpoint) gets none: the
// organisation's bots then stay on the device that has them.
func (c *Core) syncClaim(ctx context.Context) {
	dev, key := c.cfg.MeshDeviceID, c.cfg.MeshPublicKey
	if dev == "" || key == "" {
		return
	}
	c.claimMu.Lock()
	defer c.claimMu.Unlock()
	c.mu.Lock()
	org, device, approved, have := c.st.OrgID, c.st.DeviceID, c.st.DeviceState == "approved", c.st.Claim
	c.mu.Unlock()
	if !approved || org == "" {
		return
	}
	if have.fresh(time.Now(), org, dev, key) {
		// Still renew it once the policy's member_claim_keys no longer
		// verify it (the key that signed it was rotated out): the member's
		// other devices check it against those keys.
		if _, ok := c.checkClaim(have.Claim); ok {
			return
		}
	}
	var g cloister.ClaimGrant
	err := c.call(ctx, func(tok string) error {
		var err error
		g, err = c.client().MemberClaim(ctx, tok, dev, key)
		return err
	})
	switch {
	case cloister.Status(err) == http.StatusNotFound:
		c.logf("info", "Cloister does not issue member claims yet (API 1.12.0): the organisation's bots stay on the device that has them")
		return
	case cloister.Code(err) == "mesh_binding_conflict":
		const why = "这台设备在组织里绑定的是另一个 Alcove，组织的 bot 不能在设备之间共用；请退出组织后从这台 Alcove 重新加入。"
		c.mu.Lock()
		was := c.claimErr
		c.claimErr = why
		c.mu.Unlock()
		if was != why {
			c.h.Log("warn", why)
			c.refreshUI()
		}
		return
	case err != nil:
		c.logf("warn", "member claim: %v", err)
		return
	}
	payload, ok := c.checkClaim(g.Claim)
	if !ok || payload.OrgID != org || payload.MeshDeviceID != dev || payload.MeshPublicKey != key {
		// Signed by a key the policy did not list (rotated), or not what
		// was asked for: fetch the whole policy, then try again next time.
		c.mu.Lock()
		c.claimKeysStale = true
		c.mu.Unlock()
		c.logf("warn", "member claim does not verify with the policy's member_claim_keys; refetching the policy")
		if err := c.syncPolicy(ctx); err != nil {
			c.logf("warn", "refetching the policy: %v", err)
			return
		}
		if payload, ok = c.checkClaim(g.Claim); !ok || payload.OrgID != org || payload.MeshDeviceID != dev || payload.MeshPublicKey != key {
			c.logf("error", "member claim from Cloister does not verify with its own policy's keys")
			return
		}
	}
	m := &MemberClaim{Claim: g.Claim, ExpiresAt: time.Unix(payload.Exp, 0).UTC(), IssuedAt: time.Unix(payload.Iat, 0).UTC(), OrgID: org, MeshDeviceID: dev, MeshPublicKey: key}
	// Write it only while the membership it was asked for still holds:
	// wipe ends the membership before it clears policy/member under
	// memberMu, so either this sees it ended, or wipe clears what this wrote.
	c.memberMu.Lock()
	if !c.member(org, device) {
		c.memberMu.Unlock()
		return
	}
	err = c.h.SettingsWrite(ctx, MemberNS, map[string]any{"claim": m.Claim, "expires_at": m.ExpiresAt, "org_id": org, "mesh_device_id": dev})
	c.memberMu.Unlock()
	if err != nil {
		c.logf("error", "writing the member claim: %v", err)
		return
	}
	c.mu.Lock()
	if c.st.OrgID == org && c.st.DeviceID == device && c.st.DeviceState == "approved" {
		c.st.Claim = m
		c.save()
	}
	hadErr := c.claimErr != ""
	c.claimErr = ""
	c.mu.Unlock()
	if hadErr {
		c.refreshUI()
	}
	c.logf("info", "member claim until %s", m.ExpiresAt.Format(time.RFC3339))
}

// member reports whether this device is still the approved device of org it
// was (device): what it fetched for that membership may be written to
// Alcove. Callers hold memberMu.
func (c *Core) member(org, device string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return org != "" && c.st.OrgID == org && c.st.DeviceID == device && c.st.DeviceState == "approved"
}

// claimPayload is api#/$defs/member_claim_payload.
type claimPayload struct {
	OrgID         string `json:"org_id"`
	OrgUserID     string `json:"org_user_id"`
	MeshDeviceID  string `json:"mesh_device_id"`
	MeshPublicKey string `json:"mesh_public_key"`
	Iat           int64  `json:"iat"`
	Exp           int64  `json:"exp"`
}

// checkClaim verifies a claim with the policy's member claim keys.
func (c *Core) checkClaim(claim string) (claimPayload, bool) {
	c.mu.Lock()
	keys := append([]string(nil), c.st.ClaimKeys...)
	c.mu.Unlock()
	parts := strings.Split(claim, ".")
	if len(parts) != 3 || parts[0] != "mc1" {
		return claimPayload{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return claimPayload{}, false
	}
	msg := []byte("precinct-member-claim/1." + parts[1])
	ok := false
	for _, k := range keys {
		raw, err := base64.StdEncoding.DecodeString(k)
		if err == nil && len(raw) == ed25519.PublicKeySize && ed25519.Verify(ed25519.PublicKey(raw), msg, sig) {
			ok = true
			break
		}
	}
	var p claimPayload
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if !ok || err != nil || json.Unmarshal(body, &p) != nil {
		return claimPayload{}, false
	}
	return p, true
}
