package core

import (
	"context"
	"errors"
	"html/template"
	"os"
	"path/filepath"
	"strings"
)

func quireProjectFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".docx", ".docm", ".dotx", ".dotm", ".xlsx", ".xlsm", ".xltx", ".xltm":
		return true
	}
	return false
}

type officeVersion struct {
	label string
	path  string
}

var officePreviewPage = template.Must(template.New("office-preview").Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; img-src data:; frame-src 'self' about:; base-uri 'none'; form-action 'none'">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · Quire 预览</title>
<style>
body{margin:0;height:100dvh;display:flex;flex-direction:column;background:#f1f3f6;color:#20242b;font:14px system-ui,sans-serif}
h1{margin:0;padding:12px 16px;font-size:16px}
main{display:flex;flex:1;min-height:0;gap:1px;background:#dce0e6}
section{flex:1;min-width:0;display:flex;flex-direction:column;background:white}
h2{margin:0;padding:8px 16px;font-size:14px}
iframe{display:block;flex:1;border:0;width:100%;min-height:0}
</style>
</head><body><h1>{{.Title}} · Quire 只读预览</h1><main>
{{range .Panes}}<section><h2>{{.Label}}</h2><iframe title="{{.Label}}" sandbox srcdoc="{{.HTML}}"></iframe></section>{{end}}
</main></body></html>
`))

func (c *Core) openQuirePreview(ctx context.Context, name string, versions []officeVersion) error {
	if c.cfg.RenderOffice == nil || c.cfg.OpenURL == nil {
		return errors.New("当前 Alcove 未提供 Quire 预览")
	}
	paths := make([]string, len(versions))
	for i, version := range versions {
		paths[i] = version.path
	}
	pages, err := c.cfg.RenderOffice(ctx, paths)
	if err != nil {
		return err
	}
	if len(pages) != len(versions) {
		return errors.New("Quire 返回的预览版本数不匹配")
	}
	type pane struct{ Label, HTML string }
	view := struct {
		Title string
		Panes []pane
	}{Title: name}
	for i, version := range versions {
		view.Panes = append(view.Panes, pane{version.label, pages[i]})
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	page, err := os.CreateTemp(c.projectFilesDir(), "quire-*.html")
	if err != nil {
		return err
	}
	renderErr := officePreviewPage.Execute(page, view)
	closeErr := page.Close()
	err = errors.Join(renderErr, closeErr, ctx.Err())
	if err == nil {
		err = c.cfg.OpenURL(projectFileURL(page.Name()))
	}
	if err != nil {
		os.Remove(page.Name())
	}
	return err
}

func (c *Core) compareProjectOffice(ctx, membership context.Context, view projectView, path string) error {
	file, ok := view.diffFile(path)
	if !ok || file.Before == nil || file.After == nil || !quireProjectFile(path) {
		return errors.New("并排预览需要同一 Word 或 Excel 文件的前后两个版本")
	}
	var versions []officeVersion
	for _, side := range []string{"before", "after"} {
		saved, err := c.saveProjectFile(ctx, membership, view, side, path)
		if err != nil {
			return err
		}
		defer os.RemoveAll(filepath.Dir(saved))
		versions = append(versions, officeVersion{projectVersionLabel(side), saved})
	}
	return c.openQuirePreview(ctx, filepath.Base(path), versions)
}

func projectVersionLabel(side string) string {
	if side == "before" {
		return "交付前版本"
	}
	return "交付后版本"
}
