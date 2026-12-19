package mcp

import (
	"context"
	"net"
	"net/http"
	"time"
)

// teamHubTimeout bounds one call of the home's local service from a team
// conversation, as the CLI's own client is bounded.
var teamHubTimeout = 30 * time.Second

// unixClient is a client of the local service at the socket sock only.
func unixClient(sock string) *http.Client {
	return &http.Client{
		Timeout: teamHubTimeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
	}
}
