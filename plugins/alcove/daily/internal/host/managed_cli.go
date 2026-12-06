package host

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// managedLarkCLI only accepts a managed executable inside the version's
// directory. Unavailable or malformed pointers leave normal discovery intact.
func managedLarkCLI(data string) string {
	if data == "" {
		return ""
	}
	data, err := filepath.Abs(data)
	if err != nil {
		return ""
	}
	data, err = filepath.EvalSymlinks(data)
	if err != nil {
		return ""
	}
	root, err := filepath.EvalSymlinks(filepath.Join(data, "managed-cli", "feishu"))
	if err != nil || !insideDir(data, root) {
		return ""
	}
	pointer, err := filepath.EvalSymlinks(filepath.Join(root, "current.json"))
	if err != nil || !insideDir(root, pointer) {
		return ""
	}
	const limit = 16 << 10
	st, err := os.Stat(pointer)
	if err != nil || !st.Mode().IsRegular() || st.Size() > limit {
		return ""
	}
	f, err := os.Open(pointer)
	if err != nil {
		return ""
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	var manifest struct {
		Version    string `json:"version"`
		Executable string `json:"executable"`
	}
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &manifest) != nil || strings.TrimSpace(manifest.Version) == "" {
		return ""
	}
	dir, name, ok := strings.Cut(manifest.Executable, "/")
	if !ok || dir == "" || dir == "." || dir == ".." || strings.ContainsAny(dir, "\\:\x00") {
		return ""
	}
	if name != "lark-cli" && !(runtime.GOOS == "windows" && name == "lark-cli.exe") {
		return ""
	}
	versionDir, err := filepath.EvalSymlinks(filepath.Join(root, dir))
	if err != nil || !insideDir(root, versionDir) {
		return ""
	}
	path, err := filepath.EvalSymlinks(filepath.Join(versionDir, name))
	if err != nil || !insideDir(versionDir, path) {
		return ""
	}
	st, err = os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	resolved, _ := exec.LookPath(path)
	return resolved
}

func insideDir(dir, child string) bool {
	rel, err := filepath.Rel(dir, child)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
