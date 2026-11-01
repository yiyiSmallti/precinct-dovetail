//go:build !windows

package ipc

import (
	"net"
	"os"
	"path/filepath"
)

// Listen opens a Unix socket in a fresh 0700 directory under the temp dir,
// keeping the path short (macOS allows 104 bytes) and private to this user.
// The returned cleanup removes both.
func Listen() (net.Listener, string, func(), error) {
	dir, err := os.MkdirTemp("", "pdaily-")
	if err != nil {
		return nil, "", nil, err
	}
	path := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		os.RemoveAll(dir)
		return nil, "", nil, err
	}
	os.Chmod(path, 0o600)
	return ln, path, func() { ln.Close(); os.RemoveAll(dir) }, nil
}
