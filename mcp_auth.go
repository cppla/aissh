package main

import (
	"errors"
	"net/http"
	"strings"
)

// authorizeMCP runs on every request, including discovery. A Web login is
// never a substitute for the grant that will be used to dispatch MCP tools.
func (a *App) authorizeMCP(w http.ResponseWriter, r *http.Request, expected string) bool {
	origins := r.Header.Values("Origin")
	if len(origins) > 1 || len(origins) == 1 && !sameOrigin(expected, origins[0]) {
		writeError(w, fail(http.StatusForbidden, "来源不匹配"))
		return false
	}

	const challenge = `Bearer realm="AiSSH"`
	header := r.Header.Get("Authorization")
	// /mcp has no URL parameters. Never interpret an endpoint URL as a
	// credential or choose between multiple supplied credentials.
	if r.URL.User != nil || r.URL.RawQuery != "" || len(r.Header.Values("Authorization")) > 1 || strings.Contains(header, ",") {
		w.Header().Set("WWW-Authenticate", challenge+`, error="invalid_request"`)
		writeError(w, fail(http.StatusBadRequest, "请使用不带参数的 MCP 地址，仅在 Authorization 请求头中提供一次令牌"))
		return false
	}
	scheme, value, ok := strings.Cut(header, " ")
	token := strings.TrimLeft(value, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		w.Header().Set("WWW-Authenticate", challenge)
		writeError(w, fail(http.StatusUnauthorized, "MCP 需要 AiSSH 访问令牌"))
		return false
	}
	// HTTP authentication schemes are case-insensitive. Keep the credential
	// unchanged and give the API and the dispatcher the same canonical header.
	if scheme != "Bearer" || value != token {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if _, err := a.bearerActor(r); err != nil {
		var ae apiError
		if errors.As(err, &ae) && ae.status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", challenge+`, error="invalid_token"`)
			writeError(w, fail(http.StatusUnauthorized, "令牌无效、已过期或已撤销"))
		} else {
			writeError(w, fail(http.StatusInternalServerError, "暂时无法验证访问令牌"))
		}
		return false
	}
	return true
}
