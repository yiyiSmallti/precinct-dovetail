//go:build invariants_cex

package host

// 反例 CEX-DY-1：panelDeliverable 把 Summary 按字节截到 200（panel.go:166），
// 中文等多字节文本会被从字符中间切断，得到非法 UTF-8；经 JSON 交给 Alcove
// 任务面板时被替换成 U+FFFD（显示成“�”）。期望：截断结果是合法 UTF-8，且
// 是原文按字符的前缀。
// 运行：go test -tags invariants_cex -run TestInvariantCex ./plugins/alcove/daily/internal/host/

import (
	"encoding/json"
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
