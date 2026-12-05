package host

// DY-4（原反例 CEX-DY-1，已修复：panelDeliverable 与 lark.go clipBytes 改用
// clipUTF8，只在字符边界截断）。原反例：panelDeliverable 把 Summary 按字节截到 200（panel.go:166），
// 中文等多字节文本会被从字符中间切断，得到非法 UTF-8；经 JSON 交给 Alcove
// 任务面板时被替换成 U+FFFD（显示成“�”）。期望：截断结果是合法 UTF-8，且
// 是原文按字符的前缀。

import (
	"encoding/json"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestInvariantCexDeliverableSummaryCutsARune(t *testing.T) {
	text := strings.Repeat("答", 100) // 300 bytes
	raw, _ := json.Marshal(map[string]string{"kind": "answer", "text": text})
	d := panelDeliverable(raw)
	b, _ := json.Marshal(d)
	if !utf8.ValidString(d.Summary) {
		t.Fatalf("Summary 截断后不是合法 UTF-8（%d 字节，末尾 % x）；发给 Alcove 的 JSON 末尾成了 %q", len(d.Summary), d.Summary[len(d.Summary)-2:], string(b[len(b)-12:]))
	}
}

// clipUTF8 on valid text: valid UTF-8, a character prefix of s, at most n
// bytes, and the longest such prefix.
func TestInvariantClipUTF8IsLongestRunePrefix(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	alphabet := []rune{'a', 'é', '答', '😀', '\n'}
	for i := 0; i < 5000; i++ {
		var b strings.Builder
		for j := rng.Intn(80); j > 0; j-- {
			b.WriteRune(alphabet[rng.Intn(len(alphabet))])
		}
		s, n := b.String(), rng.Intn(120)
		got := clipUTF8(s, n)
		if !utf8.ValidString(got) || !strings.HasPrefix(s, got) || len(got) > n {
			t.Fatalf("clipUTF8(%q, %d) = %q", s, n, got)
		}
		if len(got) < len(s) {
			if _, size := utf8.DecodeRuneInString(s[len(got):]); len(got)+size <= n {
				t.Fatalf("clipUTF8(%q, %d) = %q stops a character short", s, n, got)
			}
		}
	}
}
