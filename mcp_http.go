package main

import (
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The SDK sets no-cache on successful transport responses. Task output
// follows the same no-store policy as the authenticated JSON API.
type mcpResponseWriter struct{ http.ResponseWriter }

func (w mcpResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w mcpResponseWriter) WriteHeader(code int) {
	w.Header().Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(code)
}

func (w mcpResponseWriter) Write(data []byte) (int, error) {
	w.Header().Set("Cache-Control", "no-store")
	return w.ResponseWriter.Write(data)
}

// A client supplies its bearer token on every request. There is no session
// cookie, background event stream or session ID carrying privileges forward.
func (a *App) mcpHandler(api http.Handler) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		origin := a.origin
		if origin == "" {
			// The outer host check permits only loopback in local mode.
			origin = "http://" + r.Host
		}
		return remoteMCPProfile(api, r, origin).mcpServer()
	}, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		JSONResponse:                 true,
		MaxRequestBodyBytes:          128 << 10,
		PropagateRequestCancellation: true,
		// A reverse proxy can talk to a loopback listener with the public
		// Host. With a pinned HTTPS origin, router already verified this
		// exact authority. Keep the SDK's loopback check in local mode.
		DisableLocalhostProtection: a.origin != "",
	})
}
