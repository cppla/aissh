package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestAuthorizeMCP(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	g := s.grant("cloud", false)
	expiring := s.grant("cloud", true)
	const expected = "https://SSH.Example.org:443"
	const challenge = `Bearer realm="AiSSH"`
	const invalid = challenge + `, error="invalid_token"`
	const malformed = challenge + `, error="invalid_request"`
	bearer := "Bearer " + g.Token
	request := func() *http.Request {
		return httptest.NewRequest("POST", expected+"/mcp", nil)
	}
	check := func(r *http.Request, status int, wantChallenge string) {
		t.Helper()
		w := httptest.NewRecorder()
		allowed := s.authorizeMCP(w, r, expected)
		if allowed != (status == 200) || w.Code != status {
			t.Fatalf("authorization returned %t, HTTP %d, want HTTP %d", allowed, w.Code, status)
		}
		if w.Header().Get("WWW-Authenticate") != wantChallenge {
			t.Fatal("unexpected Bearer challenge")
		}
		if allowed {
			if w.Body.Len() != 0 {
				t.Fatal("successful authorization must leave the request ready for dispatch")
			}
			return
		}
		if !json.Valid(w.Body.Bytes()) {
			t.Fatal("expected a JSON error")
		}
		for _, secret := range []string{g.Token, expiring.Token, s.cookie.Value} {
			if bytes.Contains(w.Body.Bytes(), []byte(secret)) {
				t.Fatal("unexpected credential in error response")
			}
		}
	}

	r := request()
	check(r, 401, challenge)
	r.AddCookie(s.cookie)
	check(r, 401, challenge)
	r.Header.Set("Authorization", "Basic")
	check(r, 401, challenge)
	r.Header.Set("Authorization", "Bearer example")
	check(r, 401, invalid)
	r.Header.Set("Authorization", bearer)
	check(r, 200, "")
	r = request()
	r.Header.Set("Authorization", "bearer  "+g.Token)
	r.Header.Set("Origin", "https://ssh.example.org")
	check(r, 200, "")
	if r.Header.Get("Authorization") != bearer {
		t.Fatal("expected a canonical Bearer header for dispatch")
	}
	r.Header.Set("Origin", "https://other.example.org")
	check(r, 403, "")
	r.Header.Set("Origin", expected)
	r.Header.Add("Origin", expected)
	check(r, 403, "")

	r = request()
	r.URL.RawQuery = "access_token=demo"
	check(r, 400, malformed)
	r.Header.Set("Authorization", bearer)
	check(r, 400, malformed)
	r.URL.RawQuery = ""
	r.URL.User = url.User("demo")
	check(r, 400, malformed)
	r.URL.User = nil
	r.Header.Add("Authorization", bearer)
	check(r, 400, malformed)
	r.Header.Set("Authorization", strings.Join([]string{bearer, bearer}, ", "))
	check(r, 400, malformed)

	r = request()
	r.Header.Set("Authorization", bearer)
	check(r, 200, "")
	s.call("DELETE", "tokens/"+g.ID, nil, "", 200)
	check(r, 401, invalid)
	r.Header.Set("Authorization", "Bearer "+expiring.Token)
	check(r, 200, "")
	_, err := s.db.Exec("UPDATE tokens SET expires=? WHERE id=?", now(), expiring.ID)
	must(t, err)
	check(r, 401, invalid)
	must(t, s.db.Close())
	check(r, 500, "")
}
