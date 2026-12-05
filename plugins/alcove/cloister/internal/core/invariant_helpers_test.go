package core

// Helpers shared by the invariant tests (lease_invariant_test.go and
// lease_invariant_fixed_test.go, the counterexamples since fixed).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

const (
	invWS    = "wInv"
	invCloud = "ws_inv"
	invDev   = "dev_me"
)

// newInvCore builds a Core without Start (no background loops), already
// "approved" with a valid org_token, holding one org workspace whose lease
// this device does not hold. srv answers every Cloister call.
func newInvCore(t *testing.T, srv http.Handler) (*Core, *fakeHost) {
	t.Helper()
	hs := httptest.NewServer(srv)
	t.Cleanup(hs.Close)
	h := newFakeHost()
	dir := t.TempDir()
	c, err := New(Config{DataDir: filepath.Join(dir, "cloister"), LinkFile: filepath.Join(dir, "bot-org", "org-link.json"),
		Server: hs.URL, Version: "test", LinkPoll: time.Hour}, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	wsDir := filepath.Join(t.TempDir(), "proj")
	c.mu.Lock()
	c.st.DeviceState, c.st.DeviceID, c.st.OrgID, c.st.OrgUserID, c.st.RefreshToken = "approved", invDev, "org_t", "u1", "rt-1"
	c.token, c.tokenExp = "org-tok", time.Now().Add(time.Hour)
	c.st.Workspaces = map[string]*OrgWS{invWS: {AlcoveID: invWS, CloudID: invCloud, Name: "项目", Dir: wsDir, DataClass: "internal"}}
	c.gw = map[string]cloister.GatewayGrant{invCloud: {GatewayToken: "gwt", GatewayURL: "http://gateway.example", ExpiresAt: time.Now().Add(time.Hour), WorkspaceID: invCloud, DataClass: "internal"}}
	c.mu.Unlock()
	return c, h
}

func leaseEv(gen int, holder cloister.Holder, token string) *cloister.Lease {
	return &cloister.Lease{Resource: "workspace:" + invCloud, State: "held", Generation: gen, Holder: holder, LeaseToken: token}
}

func (c *Core) invToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st.Workspaces[invWS].LeaseToken
}

func jsonDecode(r *http.Request, v any) error { return json.NewDecoder(r.Body).Decode(v) }
