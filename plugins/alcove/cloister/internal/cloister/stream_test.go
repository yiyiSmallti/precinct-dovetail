package cloister

import (
	"strings"
	"testing"
)

func TestReadSSE(t *testing.T) {
	in := ": connected\n\nevent: a\nid: 1\ndata: {\"x\":1}\n\n: ping\r\n\r\ndata: line1\ndata: line2\n\ndata: tail-without-blank"
	var got []string
	if err := readSSE(strings.NewReader(in), func(d string) error { got = append(got, d); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != `{"x":1}` || got[1] != "line1\nline2" {
		t.Fatalf("%q", got)
	}
}
