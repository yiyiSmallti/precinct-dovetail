package core

import (
	"context"
	"errors"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

func (c *Core) projectFilesDir() string { return filepath.Join(c.cfg.DataDir, "project-files") }

func (v projectView) diffFile(path string) (cloister.DiffFile, bool) {
	if v.diffID != "" {
		for _, file := range v.diff.Files {
			if file.Path == path {
				return file, true
			}
		}
	}
	return cloister.DiffFile{}, false
}

func (c *Core) saveProjectFile(ctx, membership context.Context, view projectView, side, path string) (result string, err error) {
	diff, _ := view.diffFile(path)
	entry := diff.After
	if side == "before" {
		entry = diff.Before
	}
	if entry == nil || entry.Size < 0 || entry.Size == math.MaxInt64 {
		return "", errors.New("交付单中没有这个文件版本")
	}

	name := filepath.Base(filepath.FromSlash(path))
	if name == "." || name == ".." || name == "" || strings.ContainsAny(name, "/\\:") {
		return "", errors.New("交付文件名不受支持")
	}
	dir := c.projectFilesDir()
	c.mu.Lock()
	if c.syncCtx != membership || c.st.DeviceState != "approved" {
		c.mu.Unlock()
		return "", errNotJoined
	}
	if err = os.MkdirAll(dir, 0o700); err == nil {
		dir, err = os.MkdirTemp(dir, side+"-")
	}
	c.mu.Unlock()
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	file, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	client := c.client()
	err = c.call(ctx, func(token string) error {
		return client.ProjectFile(ctx, token, view.project.ID, view.diffID, side, path, entry.Size, file)
	})
	closeErr := file.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return file.Name(), nil
}

func previewableProjectFile(path string) bool {
	if quireProjectFile(path) {
		return true
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".pptx", ".pdf", ".odt", ".ods":
		return true
	}
	return false
}

func projectFileURL(path string) string {
	path = filepath.ToSlash(path)
	if runtime.GOOS == "windows" {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}
