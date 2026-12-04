package httpapi

import (
	"net/http"
	"time"
)

// Server limits. ReadTimeout bounds how long a client may take to send a request (headers and body); it is
// generous because asset uploads can be large on a slow link.
const (
	ServerReadHeaderTimeout = 30 * time.Second
	ServerReadTimeout       = 5 * time.Minute
	ServerIdleTimeout       = 2 * time.Minute
	ServerMaxHeaderBytes    = 64 << 10
)

// ConfigureServer sets weft's timeouts and header limit on srv. ReadTimeout covers reading the request only:
// net/http doesn't cancel a handler that is still streaming (/events, MCP's streamable HTTP) when it passes,
// which TestServerTimeoutsSpareStreams checks.
func ConfigureServer(srv *http.Server) {
	srv.ReadHeaderTimeout = ServerReadHeaderTimeout
	srv.ReadTimeout = ServerReadTimeout
	srv.IdleTimeout = ServerIdleTimeout
	srv.MaxHeaderBytes = ServerMaxHeaderBytes
}
