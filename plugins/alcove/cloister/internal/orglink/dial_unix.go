//go:build !windows

package orglink

import (
	"context"
	"net"
	"strings"
)

// dial opens the daily sidecar's endpoint: a Unix socket path (host:port
// for tests).
func dial(ctx context.Context, endpoint string) (net.Conn, error) {
	var d net.Dialer
	if strings.HasPrefix(endpoint, "/") {
		return d.DialContext(ctx, "unix", endpoint)
	}
	return d.DialContext(ctx, "tcp", endpoint)
}
