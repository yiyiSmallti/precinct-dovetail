package im

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

func openBrowser(ctx context.Context, address string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "/usr/bin/open", address)
	case "windows":
		cmd = exec.CommandContext(ctx, "rundll32.exe", "url.dll,FileProtocolHandler", address)
	default:
		cmd = exec.CommandContext(ctx, "xdg-open", address)
	}
	return cmd.Run()
}

type pairView struct {
	Prompt, Form string
	QR           template.URL
	Revision     uint64
	Done         bool
}
type pairInput struct {
	credentials Credentials
	pin         string
}
type pairPage struct {
	mu    sync.Mutex
	view  pairView
	input chan pairInput
	seen  chan struct{}
	once  sync.Once
}

func (p *pairPage) show(view pairView) {
	p.mu.Lock()
	defer p.mu.Unlock()
	view.Revision = p.view.Revision + 1
	p.view = view
}

var pairHTML = template.Must(template.New("pair").Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
{{if and (not .Done) (not .Form)}}<meta http-equiv="refresh" content="1">{{end}}
<title>Daily · 账号绑定</title></head><body><main>
<h1>Daily · 账号绑定</h1><p>{{.Prompt}}</p>
{{if .QR}}<img width="256" height="256" alt="微信绑定二维码" src="{{.QR}}">{{end}}
{{if .Form}}<form method="post" autocomplete="off"><input type="hidden" name="revision" value="{{.Revision}}">
{{if eq .Form "qq"}}<p><label>App ID <input name="appid" required></label></p>
<p><label>App Secret <input name="secret" type="password" required></label></p>
{{else}}<p><label>手机显示的数字 <input name="pin" type="password" inputmode="numeric" pattern="[0-9]+" required></label></p>{{end}}
<button type="submit">继续</button></form>{{end}}</main></body></html>`))

func (p *pairPage) handler(host, path string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src data:; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		if r.Host != host || r.URL.Path != path || r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			p.mu.Lock()
			view := p.view
			p.mu.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if pairHTML.Execute(w, view) == nil && view.Done {
				_ = http.NewResponseController(w).Flush()
				p.once.Do(func() { close(p.seen) })
			}
		case http.MethodPost:
			if r.Header.Get("Origin") != "http://"+host {
				http.Error(w, "invalid origin", 403)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
			if r.ParseForm() != nil {
				http.Error(w, "invalid form", 400)
				return
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.view.Form == "" || r.PostForm.Get("revision") != strconv.FormatUint(p.view.Revision, 10) {
				http.Redirect(w, r, path, 303)
				return
			}
			input := pairInput{}
			if p.view.Form == QQ {
				input.credentials = Credentials{AppID: strings.TrimSpace(r.PostForm.Get("appid")), Secret: strings.TrimSpace(r.PostForm.Get("secret"))}
				if validate(QQ, input.credentials) != nil {
					http.Error(w, "invalid QQ credentials", 400)
					return
				}
			} else {
				input.pin = strings.TrimSpace(r.PostForm.Get("pin"))
				if input.pin == "" || strings.Trim(input.pin, "0123456789") != "" {
					http.Error(w, "invalid PIN", 400)
					return
				}
			}
			p.view = pairView{Prompt: "正在验证，请稍候。", Revision: p.view.Revision + 1}
			p.input <- input
			http.Redirect(w, r, path, 303)
		default:
			w.Header().Set("Allow", "GET, POST")
			w.WriteHeader(405)
		}
	})
}

func (t *transport) pair(parent context.Context, channel string, save func(Credentials) error) error {
	if channel != QQ && channel != WeChat {
		return errChannel
	}
	if save == nil {
		return errors.New("missing IM credential callback")
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return errors.New("could not open local pairing page")
	}
	var nonce [32]byte
	rand.Read(nonce[:])
	path := "/pair/" + base64.RawURLEncoding.EncodeToString(nonce[:])
	host := ln.Addr().String()
	p := &pairPage{input: make(chan pairInput, 1), seen: make(chan struct{})}
	if channel == QQ {
		p.show(pairView{Prompt: "请输入 QQ 机器人开放平台的应用凭据。", Form: QQ})
	} else {
		p.show(pairView{Prompt: "正在获取微信绑定二维码。"})
	}

	srv := http.Server{Handler: p.handler(host, path), ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0)}
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			cancel()
		}
	}()
	defer func() { srv.Close(); ln.Close(); <-serverDone }()

	// Some launchers wait for their window to close. Run independently of the
	// pairing flow, but cancel and reap the launcher before returning.
	launchDone := make(chan struct{})
	var launchFailed bool
	go func() {
		defer close(launchDone)
		if t.open(ctx, "http://"+host+path) != nil && ctx.Err() == nil {
			launchFailed = true
			cancel()
		}
	}()
	defer func() { cancel(); <-launchDone }()

	var c Credentials
	if channel == QQ {
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case in := <-p.input:
			c = in.credentials
			_, err = t.qqToken(ctx, c, "")
		}
	} else {
		c, err = t.pairWeChat(ctx, p)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && save(c) != nil {
		err = errors.New("could not save paired IM credentials")
	}
	if ctx.Err() != nil {
		<-launchDone
		if launchFailed {
			return errors.New("could not open pairing browser")
		}
		return ctx.Err()
	}
	view := pairView{Done: true, Prompt: "绑定完成，可以关闭本页。"}
	if err != nil {
		view.Prompt = "绑定失败，请返回 Daily 重试。"
	}
	p.show(view)
	select {
	case <-p.seen:
	case <-time.After(2 * time.Second):
	case <-ctx.Done():
	}
	return err
}
