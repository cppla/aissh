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
	events, err := s.events(t.Context(), Actor{Admin: true}, "host", "", "", first.ID, 0)
	must(t, err)
	if len(events) != 2 || !strings.Contains(events[0].Detail, first.Fingerprint) ||
		!strings.Contains(events[1].Detail, first.Fingerprint) {
		t.Fatal("host creation or update missing its fingerprint in the audit log")
	}
}

func TestHostEditDuringSSHLoginKeepsNewerCredential(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, _ := sshFixture(t)
	var edit Host
	must(t, json.Unmarshal(s.call("POST", "hosts", hostFormFixture{h, h.secret}, "", 200), &edit))
	// Simulate a second save committing a credential-only change while
	// the old form is still waiting on its SSH check.
	newer := credential{Secret: randomID(24)}
	_, err := s.db.Exec("CREATE TEMP TABLE newer_host(secret BLOB)")
	must(t, err)
	_, err = s.db.Exec("INSERT INTO newer_host VALUES (?)", s.seal("host:"+edit.ID, jsonBytes(newer)))
	must(t, err)
	_, err = s.db.Exec(`CREATE TEMP TRIGGER concurrent_save AFTER UPDATE OF state ON events
		WHEN NEW.kind='ssh' AND NEW.state='success' BEGIN
		UPDATE hosts SET secret=(SELECT secret FROM newer_host) WHERE id=NEW.target;
		END`)
	must(t, err)
	edit.Name = "stale rename"
	s.call("POST", "hosts", edit, "", 409)
	got, err := s.host(edit.ID)
	must(t, err)
	if got.Name != h.Name || got.secret != newer {
		t.Error("a slow SSH check overwrote the newer save")
	}
	events, err := s.events(t.Context(), Actor{Admin: true}, "host", "", "", edit.ID, 0)
	must(t, err)
	if len(events) != 1 {
		t.Error("a rejected edit was recorded as successful")
	}
}

func TestHostChangeAuditRollback(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, _ := sshFixture(t)
	block := func() func() {
		_, err := s.db.Exec("CREATE TEMP TRIGGER fail_host BEFORE INSERT ON events WHEN NEW.kind='host' BEGIN SELECT RAISE(ABORT,'host audit unavailable'); END")
		must(t, err)
		return func() { _, err := s.db.Exec("DROP TRIGGER fail_host"); must(t, err) }
	}
	input := hostFormFixture{h, h.secret}
	restore := block()
	s.call("POST", "hosts", input, "", 500)
	restore()
	hosts, err := s.hosts(t.Context(), Actor{Admin: true})
	must(t, err)
	if len(hosts) != 0 {
		t.Fatal("host was saved despite missing audit")
	}
	var saved Host
	must(t, json.Unmarshal(s.call("POST", "hosts", input, "", 200), &saved))
	rename := saved
	rename.Name = "new"
	restore = block()
	s.call("POST", "hosts", rename, "", 500)
	got, err := s.host(saved.ID)
	must(t, err)
	if got.Name != saved.Name {
		t.Error("unaudited rename committed")
	}
	s.call("DELETE", "hosts/"+saved.ID, object{}, "", 500)
	restore()
	if _, err = s.host(saved.ID); err != nil {
		t.Fatal("unaudited removal committed", err)
	}
	s.call("DELETE", "hosts/"+saved.ID, object{}, "", 200)
}

func TestWebRemovalUpdatesOnlySelectedTarget(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	h, _ := sshFixture(t)
	var host Host
	must(t, json.Unmarshal(s.call("POST", "hosts", hostFormFixture{h, h.secret}, "", 200), &host))
	only := s.grant(host.ID, false)
	var both grant
	must(t, json.Unmarshal(s.call("POST", "tokens", object{"name": "both", "days": 1, "hosts": []string{host.ID, "cloud"}}, "", 200), &both))
	var task Event
	must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: host.ID, Command: "fixture"}, both.Token, 200), &task))
	remove := func(status int) {
		t.Helper()
		s.call("DELETE", "hosts/"+host.ID, object{"revokeGrants": true}, "", status)
	}
	remove(409)
	event := "tasks/" + strconv.FormatInt(task.ID, 10)
	s.call("POST", event+"/reject", object{}, "", 200)
	_, err := s.db.Exec("CREATE TEMP TRIGGER host_rollback BEFORE INSERT ON events WHEN NEW.kind='host' BEGIN SELECT RAISE(ABORT,'storage offline'); END")
	must(t, err)
	remove(500)
	_, err = s.db.Exec("DROP TRIGGER host_rollback")
	must(t, err)
	s.call("GET", "hosts", nil, only.Token, 200)
	s.call("GET", event, nil, both.Token, 200)
	remove(200)
	s.call("GET", "hosts", nil, only.Token, 401)
	s.call("GET", event, nil, both.Token, 404)
	s.call("GET", event, nil, "", 200)
	u, err := s.tokenActor(t.Context(), "id", both.ID)
	must(t, err)
	if len(u.Hosts) != 1 || u.Hosts[0] != "cloud" {
		t.Fatalf("unexpected targets after removing one host: %v", u.Hosts)
	}
}
