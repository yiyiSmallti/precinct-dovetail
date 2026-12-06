package jsonrpc

import (
	"bytes"
	"encoding/json"
	"testing"
)

// encode writes the bytes json.Marshal wrote before it, for every shape of frame the connection sends.
func TestEncodeMatchesMarshal(t *testing.T) {
	raw := func(s string) *json.RawMessage { r := json.RawMessage(s); return &r }
	marshal := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	payload := map[string]any{"text": "a <b> &   消息", "n": 1.5, "list": []any{nil, true, "x"}}
	for _, f := range []frame{
		{ID: raw("1"), Method: "runtime.ensure", Params: marshal(payload)},
		{ID: raw(`"a<b>&"`), Result: marshal(payload)},
		{ID: raw(" 7 "), Result: marshal(json.RawMessage(`{ "spaced" : [ 1, 2 ] }`))},
		{ID: raw("2"), Result: marshal(nil)},
		{ID: raw("3"), Error: &Error{Code: CodeInternal, Message: "boom <x>", Data: json.RawMessage(`{ "d" : 1 }`)}},
		{Method: "event.notify", Params: marshal([]string{"<", ">"})},
		{Method: "ping"},
		{ID: raw("4"), Method: "m\"quoted\"", Params: marshal(map[string]string{})},
	} {
		want, err := json.Marshal(frame{JSONRPC: "2.0", ID: f.ID, Method: f.Method, Params: f.Params, Result: f.Result, Error: f.Error})
		if err != nil {
			t.Fatal(err)
		}
		got, err := encode(f)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, append(want, '\n')) {
			t.Errorf("encode = %s\nwant     %s", got, want)
		}
	}
}
