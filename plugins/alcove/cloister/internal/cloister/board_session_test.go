package cloister

import (
	"context"
	"net/http"
	"testing"
)

type boardTransport func(*http.Request) (*http.Response, error)

func (f boardTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestBoardSession(t *testing.T) {
	for _, tc := range []struct{ cookie, want string }{
		{"cloister_board=abc; Path=/; HttpOnly; Secure; SameSite=Lax", "abc"},
		{"other=abc; HttpOnly", ""},
		{"cloister_board=abc", ""},
	} {
		c := Client{AccessURL: "https://board.example/", HTTP: &http.Client{Transport: boardTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != "https://board.example/v1/project/web/device-session" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer native" {
				t.Fatal("wrong board request")
			}
			return &http.Response{StatusCode: 204, Header: http.Header{"Set-Cookie": {tc.cookie}}, Body: http.NoBody}, nil
		})}}
		got, err := c.BoardSession(context.Background(), "native")
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Fatal("unexpected board session result")
		}
	}
}
