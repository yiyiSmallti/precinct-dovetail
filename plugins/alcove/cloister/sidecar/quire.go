package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Use the renderer behind Quire's office_preview tool for both formats.
// The Alcove pane registration in Quire 0.1.2 only covers Word.
const renderQuire = `
import { readFileSync } from 'node:fs'
import { basename } from 'node:path'
import { pathToFileURL } from 'node:url'
const [modulePath, ...files] = process.argv.slice(1)
const { kindOf, renderPage } = await import(pathToFileURL(modulePath).href)
const pages = files.map(file => {
  if (!['docx', 'xlsx'].includes(kindOf(file))) throw new Error('Unsupported Office format')
  return renderPage(basename(file), readFileSync(file)).html
})
process.stdout.write(JSON.stringify(pages))
`

func quireRenderer(data string) func(context.Context, []string) ([]string, error) {
	store := filepath.Join(data, "plugins", "@precinct", "quire")
	node := os.Getenv("ALCOVE_NODE")
	if node == "" {
		node = "node" // standalone sidecar and older development hosts
	}
	return func(ctx context.Context, paths []string) ([]string, error) {
		raw, err := os.ReadFile(filepath.Join(store, "current"))
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("请在 Alcove 安装支持 Office 预览的 Quire")
		}
		if err != nil {
			return nil, fmt.Errorf("读取 Quire 安装记录：%w", err)
		}
		var current struct {
			Name, Version        string
			Incomplete, Removing bool
		}
		if err := json.Unmarshal(raw, &current); err != nil {
			return nil, fmt.Errorf("解析 Quire 安装记录：%w", err)
		}
		if current.Incomplete || current.Removing {
			return nil, errors.New("Quire 未完成安装或正在卸载，无法预览 Office 文件")
		}
		if current.Name != "@precinct/quire" || !filepath.IsLocal(current.Version) || current.Version == "." || filepath.Base(current.Version) != current.Version {
			return nil, errors.New("Quire 安装记录的包名或版本无效")
		}
		entry := filepath.Join(store, current.Version, "lib", "render.js")
		if _, err := os.Stat(entry); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("Quire %s 缺少 lib/render.js，请重新安装支持 Office 预览的版本", current.Version)
			}
			return nil, err
		}
		args := append([]string{"--input-type=module", "--eval", renderQuire, "--", entry}, paths...)
		cmd := exec.CommandContext(ctx, node, args...)
		// Previewing delivery files does not need any credentials or runtime options.
		cmd.Env = []string{}
		b, err := cmd.Output()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return nil, fmt.Errorf("Quire 渲染失败：%s", strings.TrimSpace(string(exit.Stderr)))
			}
			return nil, fmt.Errorf("启动 Quire 预览：%w", err)
		}
		var pages []string
		if err := json.Unmarshal(b, &pages); err != nil {
			return nil, fmt.Errorf("读取 Quire 预览：%w", err)
		}
		return pages, nil
	}
}
