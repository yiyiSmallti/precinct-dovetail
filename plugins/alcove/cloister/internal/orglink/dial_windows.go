//go:build windows

package orglink

import (
	"context"
	"net"
	"strings"

	"github.com/Microsoft/go-winio"
)

// dial opens the daily sidecar's endpoint: a named pipe (host:port for
// tests).
func dial(ctx context.Context, endpoint string) (net.Conn, error) {
	if strings.HasPrefix(endpoint, `\\.\pipe\`) {
		return winio.DialPipeContext(ctx, endpoint)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", endpoint)
}
