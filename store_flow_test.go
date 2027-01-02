package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetryPreservesFirstExitAndBoundsOutput(t *testing.T) {
	s := testServer(t)
	u := Actor{ID: "admin", Admin: true}
	first, err := s.event(u, "command", Host{}, "true", "running", 1)
	must(t, err)
	second, err := s.event(u, "task", Host{}, "fixture", "running", 0)
	must(t, err)
	snapshot := s.seal(fmt.Sprint("result:", second), []byte("partial output"))
	_, err = s.db.Exec("UPDATE events SET result=? WHERE id=?", snapshot, second)
	must(t, err)
	_, err = s.db.Exec(`CREATE TEMP TRIGGER no_results BEFORE UPDATE OF state ON events
 BEGIN SELECT RAISE(ABORT, 'storage unavailable'); END`)
	must(t, err)
	code := 0
	if err := s.finish(first, "success", "", &code, nil); err == nil {
		t.Fatal("lost write did not surface an error")
	}
	at := s.pendingEnds[first].at
	code = 1
	if err := s.finish(first, "interrupted", "disconnect", nil, nil); err == nil {
		t.Fatal("second write unexpectedly succeeded")
	}
	if err := s.finish(second, "failed", "exit 1", &code, bytes.Repeat([]byte("x"), pendingOutputLimit)); err == nil {
		t.Fatal("oversized result unexpectedly persisted")
	}
	if s.pendingBytes != 0 || len(s.pendingEnds) != 2 {
		t.Fatal("queue dropped metadata or exceeded the output limit")
	}
	_, err = s.db.Exec("DROP TRIGGER no_results")
	must(t, err)
	must(t, s.retryEnds())
	must(t, s.retryEnds())
	finished, err := s.getEvent(t.Context(), u, first, true)
	must(t, err)
	if finished.Updated != at || finished.State != "success" || finished.Code == nil || *finished.Code != 0 {
		t.Fatalf("terminal teardown overwrote known exit: %+v", finished)
	}
	job, err := s.getEvent(t.Context(), u, second, true)
	must(t, err)
	if job.State != "failed" || job.Output != "partial output" || !strings.Contains(job.Msg, "未能保存完整输出") {
		t.Fatal("did not preserve last available output with an explicit warning")
	}
	if len(s.pendingEnds) != 0 || s.pendingBytes != 0 {
		t.Fatal("queue did not drain")
	}
}

func TestStorePagesAfterWorkspaceRemoval(t *testing.T) {
	a := testServer(t)
	u := Actor{ID: "tool", IP: "192.0.2.1", Hosts: []string{"current"}}
	var visible []int64
	for range 51 {
		id, err := a.event(u, "task", Host{ID: "current"}, "echo test", "success", 0)
		must(t, err)
		visible = append(visible, id)
	}
	// A removed workspace can account for all 50 most recent tasks.
	for range 50 {
		must(t, a.record(u, "task", Host{ID: "removed"}, "echo test", "success", 0))
	}
	first, err := a.events(t.Context(), u, "task", "", "", "", 0)
	must(t, err)
	if len(first) != 50 {
		t.Fatalf("first page has %d visible tasks, want 50", len(first))
	}
	for i, v := range first {
		if v.ID != visible[50-i] || v.IP != "" {
			t.Fatalf("unexpected task at index %d: %+v", i, v)
		}
	}
	second, err := a.events(t.Context(), u, "task", "", "", "", first[49].ID)
	must(t, err)
	if len(second) != 1 || second[0].ID != visible[0] {
		t.Fatalf("unexpected second page: %+v", second)
	}
}

func TestStoreRejectsIncompleteRestore(t *testing.T) {
	for _, name := range []string{"missing", "empty", "incomplete"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := testAdminServer(t, dir, nil)
			must(t, s.record(Actor{Admin: true}, "command", Host{}, "echo recovered", "success", 0))
			must(t, s.db.Close())

			// Set the fixture database aside to simulate a partial restore.
			file := filepath.Join(dir, "aissh.db")
			saved := filepath.Join(t.TempDir(), "saved.db")
			must(t, os.Rename(file, saved))
			var contents []byte
			if name == "incomplete" {
				contents = []byte("incomplete backup")
			}
			if name != "missing" {
				must(t, os.WriteFile(file, contents, 0600))
			}
			app, err := newApp(dir, "")
			if err == nil {
				app.db.Close()
				t.Fatal("incomplete restore started with a new empty database")
			}
			if !strings.Contains(err.Error(), "aissh.db") || !strings.Contains(err.Error(), "备份") {
				t.Fatalf("missing recovery guidance: %v", err)
			}
			got, err := os.ReadFile(file)
			if name == "missing" {
				if !os.IsNotExist(err) {
					t.Fatal("created a new database during failed startup")
				}
			} else if err != nil || !bytes.Equal(got, contents) {
				t.Fatal("failed startup changed the restored file")
			}

			must(t, os.Rename(saved, file))
			recovered := testAdminServer(t, dir, nil)
			rows, err := recovered.events(t.Context(), Actor{Admin: true}, "command", "", "", "", 0)
			must(t, err)
			if len(rows) != 1 || rows[0].Detail != "echo recovered" {
				t.Fatalf("lost history after restore: %+v", rows)
			}
		})
	}
}

func TestStoreWriterSettingsAfterReconnect(t *testing.T) {
	s := testServer(t)
	for _, stage := range []string{"initial", "reconnected"} {
		if stage == "reconnected" {
			s.db.SetMaxIdleConns(0)
		}
		var timeout, synchronous int
		var mode string
		must(t, s.db.QueryRow("PRAGMA busy_timeout").Scan(&timeout))
		must(t, s.db.QueryRow("PRAGMA synchronous").Scan(&synchronous))
		must(t, s.db.QueryRow("PRAGMA journal_mode").Scan(&mode))
		if timeout != 5000 || synchronous != 2 || mode != "wal" {
			t.Errorf("%s writer: busy_timeout=%d synchronous=%d journal_mode=%s", stage, timeout, synchronous, mode)
		}
	}
}

func TestStoreRejectsPartialDataDirectory(t *testing.T) {
	for _, name := range []string{"aissh.db-wal", "aissh.db-shm", "aissh.db-journal", "setup-code", "logs/audit-2026-01-02.jsonl"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			must(t, os.MkdirAll(filepath.Dir(path), 0700))
			must(t, os.WriteFile(path, []byte("fixture"), 0600))
			app, err := newApp(dir, "")
			if err == nil {
				app.db.Close()
				t.Fatal("started a fresh database in a partially restored directory")
			}
			if !strings.Contains(err.Error(), "恢复") {
				t.Fatalf("missing recovery guidance: %v", err)
			}
			if _, err := os.Stat(filepath.Join(dir, "aissh.db")); !os.IsNotExist(err) {
				t.Fatal("created a new database next to a partial backup")
			}
			got, err := os.ReadFile(path)
			must(t, err)
			if string(got) != "fixture" {
				t.Fatal("modified the remaining file")
			}
		})
	}
	// These files are created by serve before the first database is opened.
	dir := t.TempDir()
	must(t, os.Mkdir(filepath.Join(dir, "logs"), 0700))
	for _, name := range []string{"service.lock", "logs/aissh.log"} {
		must(t, os.WriteFile(filepath.Join(dir, name), nil, 0600))
	}
	testAdminServer(t, dir, nil)
}

func TestStoreRestartTransitionsOnce(t *testing.T) {
	dir := t.TempDir()
	s := testAdminServer(t, dir, nil)
	u := Actor{Admin: true}
	cases := []struct{ kind, state, want, advice string }{
		{"task", "queued", "interrupted", "远端"},
		{"task", "running", "interrupted", "远端"},
		{"task", "canceling", "interrupted", "远端"},
		{"workspace", "running", "interrupted", "工作空间"},
		{"task", "pending", "pending", ""},
		{"task", "success", "success", ""},
	}
	for _, tc := range cases {
		must(t, s.record(u, tc.kind, Host{}, "fixture", tc.state, 0))
	}
	for range 2 {
		must(t, s.db.Close())
		s = testAdminServer(t, dir, nil)
		rows, err := s.events(t.Context(), u, "", "", "", "", 0)
		must(t, err)
		if len(rows) != len(cases) {
			t.Fatalf("unexpected number of records: %d", len(rows))
		}
		for i, tc := range cases {
			got := rows[len(rows)-1-i]
			if got.State != tc.want || !strings.Contains(got.Msg, tc.advice) {
				t.Errorf("after %s %s: %+v", tc.kind, tc.state, got)
			}
		}
		batch, err := s.auditBatch()
		must(t, err)
		if len(batch) != len(cases)+4 {
			t.Fatalf("expected four interruption records, got %d", len(batch)-len(cases))
		}
	}
}

func TestStoreRejectsUnrelatedSQLiteBeforeWriting(t *testing.T) {
	for name, sqlText := range map[string]string{
		"blank":    "VACUUM",
		"wal":      "PRAGMA journal_mode=WAL; CREATE TABLE projects (title TEXT)",
		"other":    "CREATE TABLE projects (title TEXT); INSERT INTO projects VALUES ('demo')",
		"settings": "CREATE TABLE settings (k TEXT PRIMARY KEY, v BLOB NOT NULL)",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := testAdminServer(t, dir, nil)
			must(t, s.db.Close())
			file := filepath.Join(dir, "aissh.db")
			must(t, os.Rename(file, filepath.Join(t.TempDir(), "original.db")))
			other, err := sql.Open("sqlite", file)
			must(t, err)
			_, err = other.Exec(sqlText)
			must(t, err)
			must(t, other.Close())
			must(t, os.Chmod(file, 0640))
			before, err := os.ReadFile(file)
			must(t, err)
			if len(before) == 0 {
				t.Fatal("expected a nonempty SQLite file")
			}
			app, err := newApp(dir, "")
			if err == nil {
				app.db.Close()
				t.Error("started with a blank or unrelated SQLite database")
			} else if !strings.Contains(err.Error(), "备份") {
				t.Errorf("missing recovery guidance: %v", err)
			}
			after, err := os.ReadFile(file)
			must(t, err)
			info, err := os.Stat(file)
			must(t, err)
			if !bytes.Equal(before, after) || info.Mode().Perm() != 0640 {
				t.Errorf("changed unrelated file: %d -> %d bytes, mode %o", len(before), len(after), info.Mode().Perm())
			}
			for _, suffix := range []string{"-wal", "-shm", "-journal"} {
				if _, err := os.Stat(file + suffix); !os.IsNotExist(err) {
					t.Errorf("left an unexpected %s file", suffix)
				}
			}
		})
	}
}

const storeWithoutNewTables = `
DROP TRIGGER audit_insert;
DROP TRIGGER audit_change;
DROP TABLE audit_pending;
DROP TABLE masked_requests;`

func TestStoreWrongBackupPairDoesNotMigrate(t *testing.T) {
	s := testServer(t)
	other := testServer(t)
	must(t, s.db.Close())
	_, err := other.db.Exec(storeWithoutNewTables)
	must(t, err)
	must(t, other.db.Close())
	path := filepath.Join(s.dir, "aissh.db")
	must(t, os.Rename(filepath.Join(other.dir, "aissh.db"), path))
	before, err := os.ReadFile(path)
	must(t, err)
	app, err := newApp(s.dir, "")
	if err == nil {
		app.db.Close()
		t.Fatal("opened a database from a different installation")
	}
	after, err := os.ReadFile(path)
	must(t, err)
	if !bytes.Equal(before, after) {
		t.Fatal("upgraded the wrong database before checking its pairing")
	}
}

func TestStoreUpgradeAndInterruptedBootstrap(t *testing.T) {
	for _, tc := range []struct {
		stage             string
		hasData, hasCheck bool
	}{
		{"upgrade", true, true},
		{"legacy-no-check", true, false},
		{"before-check", false, false},
		{"before-admin", false, true},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			s := testServer(t)
			u := Actor{Admin: true}
			if tc.hasData {
				must(t, s.record(u, "command", Host{}, "echo before", "success", 0))
			} else {
				// Startup stopped before creating an administrator or setup code.
				must(t, os.Remove(filepath.Join(s.dir, "setup-code")))
			}
			_, err := s.db.Exec(storeWithoutNewTables)
			must(t, err)
			if !tc.hasCheck {
				_, err = s.db.Exec("DELETE FROM settings WHERE k='keycheck'")
				must(t, err)
			}
			must(t, s.db.Close())
			restored := testAdminServer(t, s.dir, nil)
			must(t, restored.record(u, "command", Host{}, "echo after", "success", 0))
			batch, err := restored.auditBatch()
			must(t, err)
			if len(batch) != 1 || batch[0].Command != "echo after" {
				t.Fatalf("upgrade did not restore the audit queue: %+v", batch)
			}
			must(t, restored.db.Close())
			reopened := testAdminServer(t, s.dir, nil)
			history, err := reopened.events(t.Context(), u, "command", "", "", "", 0)
			must(t, err)
			if len(history) == 0 || history[0].Detail != "echo after" {
				t.Fatalf("lost new record after %s: %+v", tc.stage, history)
			}
			if tc.hasData && (len(history) != 2 || history[1].Detail != "echo before") {
				t.Fatalf("lost original record after %s: %+v", tc.stage, history)
			}
		})
	}
}

func TestStoreReopenWithUncheckpointedWAL(t *testing.T) {
	s := testServer(t)
	u := Actor{Admin: true}
	must(t, s.record(u, "command", Host{}, "echo from WAL", "success", 0))
	// Recreate the files as they stood before the last connection closed.
	// The first installation's settings may exist only in the WAL.
	path := filepath.Join(s.dir, "aissh.db")
	base, err := os.ReadFile(path)
	must(t, err)
	wal, err := os.ReadFile(path + "-wal")
	must(t, err)
	if len(wal) == 0 {
		t.Fatal("expected an uncheckpointed transaction")
	}
	must(t, s.db.Close())
	must(t, os.WriteFile(path, base, 0600))
	must(t, os.WriteFile(path+"-wal", wal, 0600))
	restarted := testAdminServer(t, s.dir, nil)
	rows, err := restarted.events(t.Context(), u, "command", "", "", "", 0)
	must(t, err)
	if len(rows) != 1 || rows[0].Detail != "echo from WAL" {
		t.Fatalf("lost committed history: %+v", rows)
	}
}

func TestStoreRejectsIncompleteHistoryBeforeMigration(t *testing.T) {
	// A partial logical restore can preserve settings while omitting a table
	// or the newest event. Never let a new event inherit its pending changes.
	for _, tc := range []struct{ name, omit string }{
		{"events", "DROP TABLE events"},
		{"hosts", "DROP TABLE hosts"},
		{"tokens", "DROP TABLE tokens"},
		{"last-event", "DELETE FROM events WHERE id=1"},
		{"queue-with-triggers", "DROP TABLE audit_pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testServer(t)
			u := Actor{Admin: true}
			must(t, s.record(u, "command", Host{}, "echo original", "success", 0))
			_, err := s.db.Exec(tc.omit)
			must(t, err)
			must(t, s.db.Close())
			file := filepath.Join(s.dir, "aissh.db")
			before, err := os.ReadFile(file)
			must(t, err)
			app, err := newApp(s.dir, "")
			if err == nil {
				defer app.db.Close()
				must(t, app.record(u, "command", Host{}, "echo new", "running", 0))
				batch, e := app.auditBatch()
				must(t, e)
				t.Fatalf("accepted incomplete backup, pending changes: %+v", batch)
			}
			if !strings.Contains(err.Error(), "备份") {
				t.Fatalf("expected recovery advice, got %v", err)
			}
			after, err := os.ReadFile(file)
			must(t, err)
			if !bytes.Equal(before, after) {
				t.Fatal("modified incomplete backup before rejecting it")
			}
		})
	}
}

// A removed grant must never acquire command access, even after a failed
// upgrade. A former inspection request is history, not an executable task.
func TestRetireInspection(t *testing.T) {
	password := randomID(18)
	s := testAdminServer(t, t.TempDir(), &initialAdmin{Username: "demo", Hash: newPassword(password)})
	login := func(s *testApp) {
		s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
		s.call("POST", "login", object{"username": "demo", "password": password}, "", 200)
	}
	login(s)
	review, automatic, retired := s.grant("cloud", false), s.grant("cloud", true), s.grant("cloud", false)
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := s.db.Exec(query, args...)
		must(t, err)
	}
	// A real user request may legally start with the same prefix.
	submit := func(key string) int64 {
		var job Event
		must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: "cloud", Command: "true", RequestID: key}, review.Token, 200), &job))
		return job.ID
	}
	ordinary, old := submit("inspect:short"), submit("generated")
	exec("ALTER TABLE tokens ADD COLUMN inspect INTEGER NOT NULL DEFAULT 0 CHECK (inspect=0 OR (inspect=1 AND auto=0))")
	exec("UPDATE tokens SET inspect=1 WHERE id=?", retired.ID)
	exec("UPDATE events SET nonce=? WHERE id=?", "inspect:"+strings.Repeat("a", 120), old)
	exec(`CREATE TRIGGER block_retirement BEFORE UPDATE OF kind ON events
		BEGIN SELECT RAISE(ABORT,'blocked'); END`)
	if err := retireInspection(s.db.DB); err == nil {
		t.Fatal("partial retirement succeeded")
	}
	var original bool
	must(t, s.db.QueryRow("SELECT revoked=0 AND inspect=1 FROM tokens WHERE id=?", retired.ID).Scan(&original))
	if !original {
		t.Fatal("failed retirement did not roll back")
	}
	exec("DROP TRIGGER block_retirement")
	must(t, s.db.Close())
	s = testAdminServer(t, s.dir, nil)
	login(s)
	s.call("GET", "hosts", nil, retired.Token, 401)
	s.call("POST", "tasks", TaskSpec{Target: "cloud", Command: "true"}, retired.Token, 401)
	req := httptest.NewRequest("POST", "http://127.0.0.1:8022/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+retired.Token)
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatalf("retired grant at /mcp: %d", w.Code)
	}
	for token, mode := range map[string]string{review.Token: "manual", automatic.Token: "automatic"} {
		var status agentStatus
		must(t, json.Unmarshal(s.call("GET", "doctor", nil, token, 200), &status))
		if status.Approval != mode {
			t.Fatal("unrelated grant changed")
		}
	}
	var safe bool
	must(t, s.db.QueryRow(`SELECT kind='inspect' AND state='rejected' AND secret IS NULL
		FROM events WHERE id=?`, old).Scan(&safe))
	if !safe {
		t.Fatal("retired request not archived safely")
	}
	s.call("POST", fmt.Sprintf("tasks/%d/approve", old), object{}, "", 404)
	s.call("POST", fmt.Sprintf("tasks/%d/reject", ordinary), object{}, "", 200)
	s.call("POST", "tokens", object{"name": "old", "hosts": []string{"cloud"}, "days": 1, "inspect": true}, "", 400)
	s.call("POST", "inspect", object{}, review.Token, 405)
	if _, err := s.db.Exec("SELECT inspect FROM tokens"); err == nil {
		t.Fatal("obsolete permission still present")
	}
}
