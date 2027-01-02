package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
)

// Each outer request gets a new server. Never cache this bridge, the incoming
// request or its headers in a session or in a persisted CLI profile.
type mcpBridge struct {
	api                       http.Handler
	authorization, remoteAddr string
	done                      <-chan struct{}
	inspectOnly               bool
}

// This mark only travels within the server. External API clients cannot
// declare a request to be a remote MCP invocation with an HTTP header.
type mcpRequestKey struct{}

func remoteMCPProfile(api http.Handler, r *http.Request, origin string) profile {
	// Apply the API's proxy policy once. Do not copy proxy headers.
	addr := r.RemoteAddr
	host, _, _ := net.SplitHostPort(addr)
	if ip := remote(r); ip != "" && ip != host {
		addr = net.JoinHostPort(ip, "0")
	}
	return profile{
		URL: strings.TrimRight(origin, "/"),
		bridge: &mcpBridge{
			api: api, authorization: r.Header.Get("Authorization"),
			remoteAddr: addr, done: r.Context().Done(), inspectOnly: mcpInspectOnly(r),
		},
	}
}

// Only the registered tool routes are available. Tool arguments go into JSON
// or query parameters, never into arbitrary routes.
var mcpTaskPath = regexp.MustCompile(`^(GET /api/tasks(/[1-9][0-9]*)?|POST /api/tasks(/[1-9][0-9]*/cancel)?)$`)

func (b *mcpBridge) call(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	route := req.Method + " " + req.URL.EscapedPath()
	common := route == "GET /api/hosts" || route == "POST /api/inspect"
	if b.api == nil || !common && (b.inspectOnly || !mcpTaskPath.MatchString(route)) {
		return nil, errors.New("MCP 接口不可用")
	}
	if !strings.HasPrefix(b.authorization, "Bearer ") {
		return nil, fail(http.StatusUnauthorized, "需要访问令牌")
	}
	// Older MCP protocol versions detach the tool context from the HTTP
	// request. Keep only its cancellation signal, never the outer request.
	if done := b.done; done != nil {
		select {
		case <-done:
			return nil, context.Canceled
		default:
		}
		ctx, cancel := context.WithCancel(req.Context())
		defer cancel()
		go func() {
			select {
			case <-done:
				cancel()
			case <-ctx.Done():
			}
		}()
		req = req.WithContext(ctx)
	}
	// This is a fresh tool request, with the tool's context. ServeHTTP
	// rechecks the grant on every call and cannot follow redirects.
	req.Header.Set("Authorization", b.authorization)
	req.RemoteAddr = b.remoteAddr
	req.RequestURI = req.URL.RequestURI()
	rec := httptest.NewRecorder()
	ctx := context.WithValue(req.Context(), mcpRequestKey{}, true)
	b.api.ServeHTTP(rec, req.WithContext(ctx))
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	return rec.Result(), nil
}
