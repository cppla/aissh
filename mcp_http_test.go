package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestMCPHTTPBoundary(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	g := s.grant("cloud", false)
	const ping = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	const origin = "https://console.example:8443"
	// A TLS terminator forwards the original public Host over loopback.
	s.origin = origin
	h := s.router()
	request := func(method, body string) *http.Request {
		r := httptest.NewRequest(method, origin+"/mcp", strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8022}))
		r.Header.Set("Authorization", "Bearer "+g.Token)
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("Origin", origin)
		return r
	}
	serve := func(r *http.Request, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s /mcp: HTTP %d, want %d", r.Method, w.Code, status)
		}
		headers := w.Result().Header
		if headers.Get("Cache-Control") != "no-store" || headers.Get("Mcp-Session-Id") != "" || headers.Get("Set-Cookie") != "" {
			t.Fatal("expected non-cacheable and stateless response")
		}
		return w
	}
	// The transport itself must require a grant even for discovery and
	// even when the browser has a valid administrator session.
	unauthorized := request("POST", ping)
	unauthorized.Header.Del("Authorization")
	for _, withCookie := range []bool{false, true} {
		if withCookie {
			unauthorized.AddCookie(s.cookie)
		}
		if w := serve(unauthorized, http.StatusUnauthorized); w.Result().Header.Get("WWW-Authenticate") != `Bearer realm="AiSSH"` {
			t.Fatal("expected a bearer challenge before MCP dispatch")
		}
	}
	w := serve(request("POST", ping), 200)
	if !json.Valid(w.Body.Bytes()) || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatal("expected JSON response")
	}
	if w := serve(request("GET", ""), 405); w.Header().Get("Allow") != "POST" {
		t.Fatal("invalid transport methods")
	}
	r := request("POST", ping)
	r.Header.Set("Content-Type", "text/plain")
	serve(r, 415)
	r = request("POST", ping)
	r.Host = "different.example"
	serve(r, 403)
	r = request("POST", ping)
	r.Header.Set("Origin", "https://another.example")
	serve(r, 403)
	serve(request("POST", strings.Repeat(" ", 128<<10)+ping), 413)

	t.Setenv("AISSH_TRUST_PROXY", "1")
	r = request("POST", `{"jsonrpc":"2.0","method":"tools/call","id":2,"params":{"name":"run_command","arguments":{"target":"cloud","command":"pwd"}}}`)
	r.Header.Set("X-Real-IP", "192.0.2.53")
	w = serve(r, 200)
	var rpc struct {
		Result struct {
			Task Event `json:"structuredContent"`
		} `json:"result"`
	}
	must(t, json.Unmarshal(w.Body.Bytes(), &rpc))
	task := rpc.Result.Task
	if task.ID <= 0 || task.State != "pending" || task.ReviewURL != origin+"/#tasks/"+strconv.FormatInt(task.ID, 10) {
		t.Fatal("expected manual approval link on configured HTTPS origin")
	}
	var ip, source string
	must(t, s.db.QueryRow("SELECT ip,source FROM events WHERE id=?", task.ID).Scan(&ip, &source))
	if ip != "192.0.2.53" || source != "MCP" {
		t.Fatal("MCP audit must preserve the trusted proxy address and client type")
	}
}
