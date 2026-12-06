package im

import (
	"context"
	"encoding/base64"
	"errors"
	"html/template"
	"net/url"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"
)

type qrStatus struct {
	weChatResult
	Status   string `json:"status"`
	Token    string `json:"bot_token"`
	BotID    string `json:"ilink_bot_id"`
	Base     string `json:"baseurl"`
	Redirect string `json:"redirect_host"`
}

var errRefreshQR = errors.New("WeChat pairing code expired or blocked")

func (t *transport) pairWeChat(ctx context.Context, p *pairPage) (Credentials, error) {
	for attempt := 0; attempt < 3; attempt++ {
		var qr struct {
			weChatResult
			Code    string `json:"qrcode"`
			Content string `json:"qrcode_img_content"`
		}
		err := t.wxRequest(ctx, weChatOrigin, "get_bot_qrcode?bot_type=3", "", map[string]any{"local_token_list": []string{}}, &qr, 15*time.Second)
		if err != nil {
			return Credentials{}, err
		}
		if err := qr.check(); err != nil {
			return Credentials{}, err
		}
		if qr.Code == "" || qr.Content == "" {
			return Credentials{}, errResponse
		}
		// Render the opaque display value locally. The polling value is separate
		// and never needs to leave the sidecar.
		png, err := qrcode.Encode(qr.Content, qrcode.Medium, 256)
		if err != nil {
			return Credentials{}, errors.New("invalid WeChat QR content")
		}
		img := template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
		p.show(pairView{QR: img, Prompt: "请用本人的微信扫描二维码，并在手机上确认。"})
		c, err := t.pollQR(ctx, p, qr.Code)
		if !errors.Is(err, errRefreshQR) {
			return c, err
		}
	}
	return Credentials{}, errRefreshQR
}

func (t *transport) pollQR(ctx context.Context, p *pairPage, code string) (Credentials, error) {
	base, pin := weChatOrigin, ""
	for {
		q := url.Values{"qrcode": {code}}
		if pin != "" {
			q.Set("verify_code", pin)
		}
		var r qrStatus
		err := t.wxRequest(ctx, base, "get_qrcode_status?"+q.Encode(), "", nil, &r, 35*time.Second)
		if ctx.Err() != nil {
			return Credentials{}, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			continue
		}
		if err != nil {
			return Credentials{}, err
		}
		if err = r.check(); err != nil {
			return Credentials{}, err
		}
		if strings.Contains(r.Status, "need_verifycode") {
			prompt := "请在本页输入手机微信显示的数字。"
			if pin != "" {
				prompt = "数字不匹配，请重新输入手机微信显示的数字。"
			}
			p.show(pairView{Form: "pin", Prompt: prompt})
			select {
			case <-ctx.Done():
				return Credentials{}, ctx.Err()
			case input := <-p.input:
				pin = input.pin
			}
			continue
		}
		switch r.Status {
		case "wait":
		case "scaned":
			pin = ""
			p.show(pairView{Prompt: "已扫码，请在微信中确认绑定。"})
		case "confirmed":
			if r.Base == "" {
				r.Base = base
			}
			c := Credentials{BotID: r.BotID, BotToken: r.Token, BaseURL: r.Base}
			return c, validate(WeChat, c)
		case "scaned_but_redirect":
			if r.Redirect == "" {
				return Credentials{}, errResponse
			}
			base, err = weChatBase("https://" + r.Redirect)
			if err != nil {
				return Credentials{}, err
			}
		case "expired", "verify_code_blocked":
			return Credentials{}, errRefreshQR
		case "binded_redirect":
			return Credentials{}, errors.New("WeChat bot already bound; no new credentials issued")
		default:
			return Credentials{}, errResponse
		}
		if err := pause(ctx, time.Second); err != nil {
			return Credentials{}, err
		}
	}
}
