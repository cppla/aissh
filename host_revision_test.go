package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

type hostRevisionEdit struct {
	Host
	BaseRevision string `json:"baseRevision"`
}

func TestHostEditRevision(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, calls := sshFixture(t)
	input := struct {
		hostRecord
		credential
	}{hostRecord{Host: h, Revision: "supplied-by-form"}, h.secret}
	var saved hostRecord
	must(t, json.Unmarshal(s.call("POST", "hosts", input, "", 200), &saved))
	if saved.Revision == "" || saved.Revision == input.Revision {
		t.Fatal("expected a fresh server-issued revision")
	}
	var list []hostRecord
	must(t, json.Unmarshal(s.call("GET", "hosts", nil, "", 200), &list))
	if len(list) != 1 || list[0].Revision != saved.Revision {
		t.Fatal("web inventory missing saved revision")
	}
	g := s.grant(saved.ID, false)
	if bytes.Contains(s.call("GET", "hosts", nil, g.Token, 200), []byte(`"revision"`)) {
		t.Fatal("client inventory included a web edit revision")
	}

	// Both forms read the same host. The second edit must not undo the
	// first rename, even if the browser missed its change notification.
	first := hostRevisionEdit{saved.Host, saved.Revision}
	second := first
	first.Name = "new name"
	second.Group = "other group"
	var renamed hostRecord
	must(t, json.Unmarshal(s.call("POST", "hosts", first, "", 200), &renamed))
	if renamed.Revision == "" || renamed.Revision == saved.Revision {
		t.Fatal("rename did not advance revision")
	}
	s.call("POST", "hosts", second, "", 409)
	got, _, err := s.hostSnapshot(saved.ID)
	must(t, err)
	if calls.Load() != 2 || got.Name != first.Name || got.Group != first.Group || got.Revision != renamed.Revision {
		t.Fatal("stale edit connected or changed host")
	}

	// A save with identical visible fields must also invalidate open forms.
	fresh := hostRevisionEdit{renamed.Host, renamed.Revision}
	s.call("POST", "hosts", fresh, "", 200)
	s.call("POST", "hosts", fresh, "", 409)
	if calls.Load() != 3 {
		t.Fatal("stale edit connected after a same-value save")
	}
}

func TestLegacyHostEditRevision(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, calls := sshFixture(t)
	var saved Host
	must(t, json.Unmarshal(s.call("POST", "hosts", hostFormFixture{h, h.secret}, "", 200), &saved))
	// Simulate a record written before revisions existed.
	_, err := s.db.Exec("UPDATE hosts SET public=? WHERE id=?", jsonBytes(saved), saved.ID)
	must(t, err)
	edit := hostRevisionEdit{saved, ""}
	edit.Name = "updated"
	s.call("POST", "hosts", edit, "", 200)
	s.call("POST", "hosts", edit, "", 409)
	// An older client omits baseRevision entirely.
	saved.Group = "older client"
	var latest hostRecord
	must(t, json.Unmarshal(s.call("POST", "hosts", saved, "", 200), &latest))
	if calls.Load() != 3 || latest.Group != saved.Group || latest.Revision == "" {
		t.Fatal("legacy revision handling incorrect")
	}
}

func TestHostDeleteRevision(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, _ := sshFixture(t)
	var saved, renamed hostRecord
	must(t, json.Unmarshal(s.call("POST", "hosts", hostFormFixture{h, h.secret}, "", 200), &saved))
	g := s.grant(saved.ID, false)
	edit := hostRevisionEdit{saved.Host, saved.Revision}
	edit.Name = "renamed"
	must(t, json.Unmarshal(s.call("POST", "hosts", edit, "", 200), &renamed))
	remove := func(revision string, status int) {
		t.Helper()
		s.call("DELETE", "hosts/"+saved.ID, object{"revokeGrants": true, "baseRevision": revision}, "", status)
	}
	remove(saved.Revision, 409)
	remove("", 409)

	// A conditional delete that affects no rows must not revoke grants
	// or record a successful removal.
	_, err := s.db.Exec("CREATE TEMP TRIGGER skip_delete BEFORE DELETE ON hosts BEGIN SELECT RAISE(IGNORE); END")
	must(t, err)
	remove(renamed.Revision, 409)
	_, err = s.db.Exec("DROP TRIGGER skip_delete")
	must(t, err)
	s.call("GET", "hosts", nil, g.Token, 200)
	got, err := s.host(saved.ID)
	must(t, err)
	events, err := s.events(t.Context(), Actor{Admin: true}, "host", "", "", saved.ID, 0)
	must(t, err)
	if got.Name != renamed.Name || len(events) != 2 {
		t.Fatal("stale delete changed the host or its audit trail")
	}
	remove(renamed.Revision, 200)
	s.call("GET", "hosts", nil, g.Token, 401)
}

func TestLegacyHostDeleteRevision(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, _ := sshFixture(t)
	var saved Host
	must(t, json.Unmarshal(s.call("POST", "hosts", hostFormFixture{h, h.secret}, "", 200), &saved))
	_, err := s.db.Exec("UPDATE hosts SET public=? WHERE id=?", jsonBytes(saved), saved.ID)
	must(t, err)
	s.call("DELETE", "hosts/"+saved.ID, object{"baseRevision": ""}, "", 200)
}
