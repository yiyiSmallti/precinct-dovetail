//go:build windows

package ipc

import (
	"crypto/rand"
	"encoding/hex"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// Listen opens a named pipe only the current user can open.
func Listen() (net.Listener, string, func(), error) {
	tok := windows.GetCurrentProcessToken()
	u, err := tok.GetTokenUser()
	if err != nil {
		return nil, "", nil, err
	}
	b := make([]byte, 8)
	rand.Read(b)
	path := `\\.\pipe\precinct-daily-` + hex.EncodeToString(b)
	ln, err := winio.ListenPipe(path, &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;" + u.User.Sid.String() + ")",
	})
	if err != nil {
		return nil, "", nil, err
	}
	return ln, path, func() { ln.Close() }, nil
}
