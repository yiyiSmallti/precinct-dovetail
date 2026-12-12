package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

func TestCreatePrivateRepo(t *testing.T) {
	for _, mode := range []string{"normal", "bots", "identity", "conflict", "redirect", "public", "wrong-bot", "partial"} {
		t.Run(mode, func(t *testing.T) {
			s := repoSetup{Owner: forgeAccount{11, "alice"}, Reader: forgeAccount{12, "reader"}, CI: forgeAccount{13, "ci"}, Reviewer: forgeAccount{14, "review"}, direct: true}
			var writes []string
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "token fixture" {
					t.Error("expected device authorization")
				}
				path := strings.TrimPrefix(r.URL.Path, "/api/v1")
				reply := json.NewEncoder(w).Encode
				switch r.Method {
				case "GET":
					if path == "/user" {
						if mode == "identity" {
							reply(forgeAccount{99, "alice"})
						} else {
							reply(s.Owner)
						}
						return
					}
					for _, a := range []forgeAccount{s.Reader, s.CI, s.Reviewer} {
						if path == "/users/"+a.Login {
							if mode == "wrong-bot" {
								a.ID++
							}
							reply(a)
							return
						}
					}
					t.Errorf("unexpected GET %s", path)
				case "POST":
					var body map[string]any
					if json.NewDecoder(r.Body).Decode(&body) != nil || body["name"] != "example" || body["private"] != true || body["auto_init"] != true || body["default_branch"] != "main" || path != "/user/repos" {
						t.Error("invalid create request")
					}
					writes = append(writes, "create")
					if mode == "conflict" {
						http.Error(w, "fixture", 409)
						return
					}
					if mode == "redirect" {
						http.Redirect(w, r, "/other", 307)
						return
					}
					reply(map[string]any{"owner": s.Owner, "id": 123, "full_name": "alice/example", "private": mode != "public"})
				case "PUT":
					var body map[string]string
					json.NewDecoder(r.Body).Decode(&body)
					writes = append(writes, strings.TrimPrefix(path, "/repos/alice/example/collaborators/")+"="+body["permission"])
					if mode == "partial" {
						http.Error(w, "fixture", 403)
						return
					}
					w.WriteHeader(204)
				default:
					t.Error("unexpected method")
				}
			}))
			defer server.Close()
			s.Base = server.URL
			f := memberForge{base: s.Base, grant: Forge{ForgeCredential: cloister.ForgeCredential{BaseURL: s.Base, Login: "alice", Token: "fixture"}}, http: *server.Client()}
			err := f.create(t.Context(), s, "example", mode == "bots" || mode == "partial")
			expected := map[string]string{"normal": "create,reader=read", "bots": "create,reader=read,ci=write,review=write", "conflict": "create", "redirect": "create", "public": "create", "partial": "create,reader=read"}
			if strings.Join(writes, ",") != expected[mode] || (err == nil) != (mode == "normal" || mode == "bots") || err != nil && strings.Contains(err.Error(), "fixture") {
				t.Fatalf("writes %v err %v", writes, err)
			}
		})
	}
}

func TestRejectInvalidRepoName(t *testing.T) {
	for _, name := range []string{"", "..", "a/b", "a.git", "b.GIT", "a?b", "a.", "../test", strings.Repeat("a", 101)} {
		if validRepoName(name) {
			t.Errorf("accepted %q", name)
		}
	}
}
