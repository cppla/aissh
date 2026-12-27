package main

import (
	"encoding/json"
	"maps"
	"strconv"
	"testing"
)

func checkTokenWrites(t *testing.T, s *testApp, rows, events int) {
	t.Helper()
	var n, a int
	must(t, s.db.QueryRow("SELECT (SELECT count(*) FROM tokens), (SELECT count(*) FROM events WHERE kind='access')").Scan(&n, &a))
	if n != rows || a != events {
		t.Fatalf("got %d tokens and %d access events, want %d and %d", n, a, rows, events)
	}
}

func TestTokenRequestRetry(t *testing.T) {
	dir, password := t.TempDir(), randomID(18)
	open := func(preset *initialAdmin) *testApp {
		s := testAdminServer(t, dir, preset)
		s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
		s.call("POST", "login", object{"username": "ops", "password": password}, "", 200)
		return s
	}
	s := open(&initialAdmin{Username: "ops", Hash: newPassword(password)})
	in := object{"request_id": "7c72eb13-fdf4-45e0-837b-312ffec6288e", "name": "demo", "hosts": []string{"cloud"}, "days": 7}

	// A failed audit write must also release the request ID for a real retry.
	restore := blockAuthAudit(t, s)
	s.call("POST", "tokens", in, "", 500)
	restore()
	checkTokenWrites(t, s, 0, 0)

	// Each caller has its own response cookie and test context.
	var replies [6]object
	t.Run("concurrent", func(t *testing.T) {
		for i := range replies {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				client := *s
				client.t = t
				must(t, json.Unmarshal(client.call("POST", "tokens", in, "", 200), &replies[i]))
			})
		}
	})
	checkTokenWrites(t, s, 1, 1)
	var id string
	var expires, revoked int64
	must(t, s.db.QueryRow("SELECT id, expires FROM tokens").Scan(&id, &expires))
	if id == "" || expires <= now() {
		t.Fatal("invalid persisted grant")
	}
	// Match the whole replay response so even an empty or null token fails.
	checkReplay := func(got object) {
		t.Helper()
		if !maps.Equal(got, object{"id": id, "expires": float64(expires), "replayed": true, "revoked": float64(revoked)}) {
			t.Fatal("expected only the original grant metadata and replay status")
		}
	}
	issued := 0
	for _, got := range replies {
		if got["replayed"] == true {
			checkReplay(got)
			continue
		}
		token, _ := got["token"].(string)
		if token == "" || !maps.Equal(got, object{"id": id, "expires": float64(expires), "token": token}) {
			t.Fatal("invalid first issuance")
		}
		issued++
	}
	if issued != 1 {
		t.Fatalf("expected one issuance, got %d", issued)
	}
	retry := func() {
		t.Helper()
		var got object
		must(t, json.Unmarshal(s.call("POST", "tokens", in, "", 200), &got))
		checkReplay(got)
	}
	retry()
	must(t, s.db.Close())
	s = open(nil)
	retry()
	checkTokenWrites(t, s, 1, 1)

	s.call("DELETE", "tokens/"+id, nil, "", 200)
	must(t, s.db.QueryRow("SELECT revoked FROM tokens WHERE id=?", id).Scan(&revoked))
	if revoked <= 0 {
		t.Fatal("missing revocation time")
	}
	retry()
	checkTokenWrites(t, s, 1, 2)
	var stored int64
	must(t, s.db.QueryRow("SELECT revoked FROM tokens WHERE id=?", id).Scan(&stored))
	if stored != revoked {
		t.Fatal("retry changed the revocation")
	}
}

func TestTokenRequestConflictsAndLegacyClients(t *testing.T) {
	s, _ := workspaceServer(t)
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	other := s.space("Other", 0)
	in := object{"request_id": "000d3a80-b67d-4945-a53b-949c890c82ff", "name": "demo", "hosts": []string{"cloud", other.ID}, "days": 7}
	seen := map[string]bool{}
	create := func() {
		t.Helper()
		var g grant
		must(t, json.Unmarshal(s.call("POST", "tokens", in, "", 200), &g))
		if g.ID == "" || seen[g.ID] || g.Token == "" {
			t.Fatal("expected an independent grant")
		}
		seen[g.ID] = true
	}
	create()
	// Deletion narrows the grant, but the retry still refers to its original scope.
	s.call("DELETE", "workspaces/"+other.ID, object{"confirm": other.Name}, "", 200)
	in["hosts"] = []string{other.ID, "cloud", "cloud"}
	var replay object
	must(t, json.Unmarshal(s.call("POST", "tokens", in, "", 200), &replay))
	if replay["replayed"] != true || replay["token"] != nil {
		t.Fatal("the original request was not recognized after removing a target")
	}
	changes := object{"name": "changed", "hosts": []string{"cloud"}, "days": 8, "auto": true}
	for key, value := range changes {
		t.Logf("changing %s", key)
		changed := maps.Clone(in)
		changed[key] = value
		s.call("POST", "tokens", changed, "", 409)
	}
	checkTokenWrites(t, s, 1, 1)
	in["hosts"] = []string{"cloud"}
	in["request_id"] = "289dd987-9fa1-497b-93f1-e83b716d027e"
	create()
	delete(in, "request_id")
	create()
	create()
	checkTokenWrites(t, s, 4, 4)
}
