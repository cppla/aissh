package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

type hostFormFixture struct {
	Host
	credential
}

func TestHostIPv6Enrollment(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, calls := sshFixture(t)
	// A mapped loopback literal exercises IPv6 input on IPv4-only runners.
	h.Address = " [::ffff:127.0.0.1] "
	wantPin := h.Fingerprint
	h.Fingerprint = ""
	must(t, json.Unmarshal(s.call("POST", "hosts/fingerprint", h, "", 200), &h))
	if h.Fingerprint != wantPin || calls.Load() != 0 {
		t.Fatal("fingerprint lookup should return the fixture pin without logging in")
	}
	var saved Host
	must(t, json.Unmarshal(s.call("POST", "hosts", hostFormFixture{h, h.secret}, "", 200), &saved))
	if saved.Address != "::ffff:127.0.0.1" || saved.addr() != "[::ffff:127.0.0.1]:"+strconv.Itoa(h.Port) {
		t.Fatalf("unexpected stored address %q or endpoint %q", saved.Address, saved.addr())
	}
	for _, invalid := range []string{"[localhost]", "[127.0.0.1]", "[::1]:22", "[::1", "::1]"} {
		h.Address = invalid
		s.call("POST", "hosts/fingerprint", h, "", 400)
	}
}

func TestHostRenameAndCredentials(t *testing.T) {
	s := testServer(t)
	s.setup()
	first, calls := sshFixture(t)
	second, _ := sshFixture(t)
	first.Name, second.Name = "主机一", "Web-02"
	for _, h := range []*Host{&first, &second} {
		data := s.call("POST", "hosts", hostFormFixture{*h, h.secret}, "", 200)
		must(t, json.Unmarshal(data, h))
	}
	edit := first
	edit.Name, edit.Group = "  Web-01  ", "  测试组  "
	s.call("POST", "hosts", edit, "", 200) // Public fields only, keep the saved credential.
	edit.Name = " web-02 "
	s.call("POST", "hosts", edit, "", 409)
	edit.ID = ""
	s.call("POST", "hosts/fingerprint", edit, "", 409)
	if calls.Load() != 2 {
		t.Errorf("duplicate name caused an extra login, got %d logins", calls.Load())
	}
	got, err := s.host(first.ID)
	must(t, err)
	if got.Name != "Web-01" || got.Group != "测试组" || got.Auth != first.Auth ||
		got.secret != first.secret || got.Fingerprint != first.Fingerprint {
		t.Fatal("renaming changed the credential, fingerprint or metadata")
	}
	other, err := s.host(second.ID)
	must(t, err)
	if other != second || first.ID == second.ID {
		t.Fatal("renaming affected another host")
	}
	events, err := s.events(Actor{Admin: true}, "host", "", "", first.ID, 0)
	must(t, err)
	if len(events) != 2 || !strings.Contains(events[0].Detail, first.Fingerprint) ||
		!strings.Contains(events[1].Detail, first.Fingerprint) {
		t.Fatal("host creation or update missing its fingerprint in the audit log")
	}
}
