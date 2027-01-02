package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	_ "time/tzdata" // Keep calendar tests self-contained on minimal Linux hosts.
)

const historyURL = "settings/history"

func readHistorySettings(t *testing.T, s *testApp) historySchedule {
	t.Helper()
	var v historySchedule
	must(t, json.Unmarshal(s.call("GET", historyURL, nil, "", 200), &v))
	return v
}

func TestHistorySettingsAdminOnly(t *testing.T) {
	s := testServer(t)
	s.call("GET", historyURL, nil, "", 401)
	s.call("PUT", historyURL, object{}, "", 401)
	s.setup()
	inspectionTokenInventory(t, s)
	original := readHistorySettings(t, s)
	if original.Period != "5y" || original.Revision == "" {
		t.Fatal("invalid initial policy")
	}
	short, ok := findPeriod(original.Choices, "30d")
	if !ok || short.Before == "" {
		t.Fatal("missing cutoff")
	}
	change := object{"period": short.Value, "revision": original.Revision, "confirm_before": short.Before}
	for _, mode := range []string{"manual", "auto", "inspect"} {
		var g grant
		must(t, json.Unmarshal(s.call("POST", "tokens", object{"name": mode, "days": 1, "hosts": []string{"node-a"}, "auto": mode == "auto", "inspect": mode == "inspect"}, "", 200), &g))
		s.call("GET", historyURL, nil, g.Token, 403)
		s.call("PUT", historyURL, change, g.Token, 403)
		// A token must not borrow an administrator's ambient cookie.
		r := httptest.NewRequest("PUT", "http://127.0.0.1:8022/api/"+historyURL, strings.NewReader(string(jsonBytes(change))))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://127.0.0.1:8022")
		r.Header.Set("Authorization", "Bearer "+g.Token)
		r.AddCookie(s.cookie)
		w := httptest.NewRecorder()
		s.handler.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("cookie and %s token returned %d", mode, w.Code)
		}
	}
	for _, origin := range []string{"", "https://unrelated.invalid"} {
		r := httptest.NewRequest("PUT", "http://127.0.0.1:8022/api/"+historyURL, strings.NewReader(string(jsonBytes(change))))
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		r.AddCookie(s.cookie)
		w := httptest.NewRecorder()
		s.handler.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("untrusted origin returned %d", w.Code)
		}
	}
	for _, invalid := range []object{
		{"period": "0d", "revision": original.Revision}, {"period": "1d"}, {"period": "-1y", "revision": original.Revision},
		{"period": "30d", "revision": original.Revision, "skip": true}, {"period": 30, "revision": original.Revision},
	} {
		s.call("PUT", historyURL, invalid, "", 400)
	}
	s.call("PUT", historyURL, object{"period": "30d", "revision": original.Revision}, "", 409)
	s.call("PUT", historyURL, object{"period": "30d", "revision": original.Revision, "confirm_before": "1970-01-01"}, "", 409)
	if readHistorySettings(t, s).historyPolicy != original.historyPolicy {
		t.Fatal("invalid change affected stored policy")
	}

	_, err := s.db.Exec("CREATE TRIGGER fail_policy_audit BEFORE INSERT ON events WHEN NEW.kind='access' BEGIN SELECT RAISE(ABORT,'audit offline'); END")
	must(t, err)
	s.call("PUT", historyURL, change, "", 500)
	if readHistorySettings(t, s).historyPolicy != original.historyPolicy || len(s.historyWake) != 0 {
		t.Fatal("policy changed despite audit failure")
	}
	_, err = s.db.Exec("DROP TRIGGER fail_policy_audit")
	must(t, err)
	s.call("PUT", historyURL, change, "", 200)
	got := readHistorySettings(t, s)
	if got.Period != "30d" || got.Revision == original.Revision || len(s.historyWake) != 1 {
		t.Fatal("updated policy or scheduling notification missing")
	}
	s.call("PUT", historyURL, object{"period": "10y", "revision": original.Revision}, "", 409)
	s.call("PUT", historyURL, object{"period": "10y", "revision": got.Revision}, "", 200)
	if readHistorySettings(t, s).Period != "10y" {
		t.Fatal("could not extend retention")
	}
	var n int
	must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='access' AND detail LIKE '历史记录保留期限%'").Scan(&n))
	if n != 2 {
		t.Fatalf("unexpected change count: %d", n)
	}
	must(t, s.db.Close())
	a, err := newApp(s.dir, "")
	must(t, err)
	defer a.db.Close()
	p, err := readHistoryPolicy(t.Context(), a.db)
	must(t, err)
	if p.Period != "10y" {
		t.Fatal("retention was not persisted")
	}
}

func TestHistoryLocalCalendar(t *testing.T) {
	zone := time.FixedZone("UTC+8", 8*3600)
	current := time.Date(2024, 2, 29, 0, 1, 0, 0, zone)
	list := historyPeriods(current)
	for key, day := range map[string]string{"1d": "2024-02-28", "30d": "2024-01-30", "1y": "2023-02-28", "5y": "2019-02-28"} {
		p, ok := findPeriod(list, key)
		if !ok || p.Before != day {
			t.Errorf("%s cutoff=%s, want %s", key, p.Before, day)
		}
	}
	// A missing midnight must not run the timer in a tight loop. For a
	// repeated midnight, retain even the first occurrence of the cutoff date.
	for _, tc := range []struct{ zone, day string }{
		{"America/Sao_Paulo", "2018-11-04"}, {"America/Havana", "2023-11-05"},
	} {
		loc, err := time.LoadLocation(tc.zone)
		must(t, err)
		day, err := time.Parse(time.DateOnly, tc.day)
		must(t, err)
		start := historyMidnight(day, loc)
		if start.Format(time.DateOnly) != tc.day || start.Add(-time.Millisecond).Format(time.DateOnly) >= tc.day {
			t.Errorf("bad local day boundary for %s: %s", tc.zone, start)
		}
	}
}

func seedHistory(t *testing.T, s *testApp, kind, state string, at, updated int64) int64 {
	t.Helper()
	r, err := s.db.Exec(`INSERT INTO events(at,updated,kind,actor,owner,source,ip,target,label,detail,state,result)
 VALUES(?,?,?,'example','admin','Web','','node-a','Test','old sample',?,x'0102')`, at, updated, kind, state)
	must(t, err)
	id, err := r.LastInsertId()
	must(t, err)
	return id
}

func TestHistoryPrunesCompletedRecordsAndArchives(t *testing.T) {
	s := testServer(t)
	s.setup()
	inspectionTokenInventory(t, s)
	s.call("PUT", "hosts/node-a/pin", object{"pinned": true}, "", 200)
	var g grant
	must(t, json.Unmarshal(s.call("POST", "tokens", object{"name": "preserve", "days": 1, "hosts": []string{"node-a"}, "inspect": true}, "", 200), &g))
	dir := t.TempDir()
	now := time.Date(2026, 3, 4, 9, 0, 0, 0, time.Local)
	cutoff := time.Date(2021, 3, 4, 0, 0, 0, 0, now.Location()).UnixMilli()
	old := cutoff - 1
	for _, name := range []string{"audit-2021-03-03.jsonl", "audit-2021-03-04.jsonl", "audit-2021-03-05.jsonl", "audit-2021-02-30.jsonl", "audit-2020-02-02.jsonl.bak", "other-2020-01-01.jsonl", "aissh.log"} {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0600))
	}
	must(t, os.Symlink("aissh.log", filepath.Join(dir, "audit-2020-01-01.jsonl")))
	must(t, os.Mkdir(filepath.Join(dir, "audit-2020-01-02.jsonl"), 0700))
	_, err := s.db.Exec("PRAGMA foreign_keys=ON")
	must(t, err)
	var keep []int64
	for _, state := range []string{"running", "pending", "queued", "canceling"} {
		keep = append(keep, seedHistory(t, s, "task", state, old, old))
	}
	open := seedHistory(t, s, "terminal", "running", old, old)
	boundary := seedHistory(t, s, "terminal", "success", old, cutoff)
	keep = append(keep, open, boundary, seedHistory(t, s, "task", "success", old, cutoff+10))
	var expired []int64
	for _, kind := range []string{"login", "access", "ssh", "command", "task", "inspect", "host", "workspace", "terminal"} {
		expired = append(expired, seedHistory(t, s, kind, "success", old, old))
	}
	last := expired[len(expired)-1]
	for _, id := range []int64{open, boundary, last} {
		_, err = s.db.Exec("INSERT INTO frames(session,ms,data) VALUES(?,0,x'01')", id)
		must(t, err)
	}
	for _, id := range []int64{expired[3], keep[len(keep)-1]} {
		_, err = s.db.Exec("INSERT INTO command_favorites(event_id) VALUES(?)", id)
		must(t, err)
	}
	_, err = s.db.Exec("INSERT INTO masked_requests(event_id,sealed_digest) VALUES(?,x'01')", expired[4])
	must(t, err)
	_, err = s.db.Exec("INSERT INTO workspace_requests(request_hash,action,event_id) VALUES('old','restart',?)", expired[7])
	must(t, err)
	must(t, s.cleanHistory(t.Context(), dir, now))
	for _, id := range keep {
		if _, err := s.getEvent(t.Context(), Actor{Admin: true}, id, false); err != nil {
			t.Fatalf("protected #%d: %v", id, err)
		}
	}
	for _, id := range expired {
		if _, err := s.getEvent(t.Context(), Actor{Admin: true}, id, false); err == nil {
			t.Fatalf("expired #%d survived", id)
		}
	}
	for stmt, want := range map[string]int{
		"SELECT count(*) FROM frames": 2, "SELECT count(*) FROM masked_requests": 0, "SELECT count(*) FROM workspace_requests": 0,
		"SELECT count(*) FROM command_favorites": 1, "SELECT count(*) FROM host_preferences WHERE pinned=1": 1,
		"SELECT count(*) FROM audit_pending p LEFT JOIN events e ON p.event_id=e.id WHERE e.id IS NULL": 0,
		"SELECT count(*) FROM events WHERE owner='system' AND kind='access'":                            1,
	} {
		var got int
		must(t, s.db.QueryRow(stmt).Scan(&got))
		if got != want {
			t.Errorf("%s = %d, want %d", stmt, got, want)
		}
	}
	s.call("GET", "hosts", nil, g.Token, 200)
	for {
		n, err := s.flushAudit(dir)
		must(t, err)
		if n == 0 {
			break
		}
	}
	must(t, checkAuditSources(s.db.DB))
	if _, err = os.Stat(filepath.Join(dir, "audit-2021-03-03.jsonl")); !os.IsNotExist(err) {
		t.Fatal("expired archive retained or recreated")
	}
	for _, name := range []string{"audit-2021-03-04.jsonl", "audit-2021-03-05.jsonl", "audit-2021-02-30.jsonl", "audit-2020-02-02.jsonl.bak", "other-2020-01-01.jsonl", "aissh.log", "audit-2020-01-01.jsonl", "audit-2020-01-02.jsonl"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s must be preserved: %v", name, err)
		}
	}
	next := seedHistory(t, s, "task", "success", cutoff, cutoff)
	if next <= last {
		t.Fatalf("stale event ID reused: %d <= %d", next, last)
	}
}

// Even when the database is full or an association cannot be removed, a
// failed batch must not leave a recording or an approval link half deleted.
func TestHistoryRollbackAndInvalidPolicy(t *testing.T) {
	s := testServer(t)
	dir := t.TempDir()
	ctx := t.Context()
	id := seedHistory(t, s, "terminal", "success", 1, 1)
	_, err := s.db.Exec("INSERT INTO frames(session,ms,data) VALUES(?,0,x'0102')", id)
	must(t, err)
	_, err = s.db.Exec("CREATE TRIGGER stop_retention BEFORE DELETE ON events BEGIN SELECT RAISE(ABORT,'blocked'); END")
	must(t, err)
	path := filepath.Join(dir, "audit-2000-01-01.jsonl")
	must(t, os.WriteFile(path, []byte("keep"), 0600))
	check := func() {
		t.Helper()
		if err := s.cleanHistory(ctx, dir, time.Now()); err == nil {
			t.Fatal("unsafe cleanup succeeded")
		}
		var n int
		must(t, s.db.QueryRow("SELECT count(*) FROM frames f JOIN events e ON f.session=e.id JOIN audit_pending p ON p.event_id=e.id").Scan(&n))
		if n != 1 {
			t.Fatal("rollback lost data")
		}
		_, err = os.Stat(path)
		must(t, err)
	}
	check()
	_, err = s.db.Exec("DROP TRIGGER stop_retention")
	must(t, err)
	for _, b := range []string{"bad", `{"period":"0d","revision":"changed"}`} {
		_, err = s.db.Exec("INSERT OR REPLACE INTO settings(k,v) VALUES(?,?)", historyKey, b)
		must(t, err)
		check()
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err = s.cleanHistory(canceled, dir, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestHistoryExtensionStopsOlderSweep(t *testing.T) {
	s := testServer(t)
	s.setup()
	dir := t.TempDir()
	ctx := t.Context()
	original := readHistorySettings(t, s)
	now := time.Now()
	old := now.AddDate(-6, 0, 0)
	file := filepath.Join(dir, "audit-"+old.Format(time.DateOnly)+".jsonl")
	must(t, os.WriteFile(file, []byte("keep"), 0600))
	_, err := s.db.Exec(`WITH RECURSIVE nums(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM nums WHERE i<?)
		INSERT INTO events(at,updated,kind,actor,owner,source,ip,target,label,detail,state)
		SELECT ?,?,'command','admin','admin','Web','','id','demo','ls','success' FROM nums`,
		historyBatchSize+1, old.UnixMilli(), old.UnixMilli())
	must(t, err)
	pass := historySweep{policy: original.historyPolicy, cutoff: now.AddDate(-5, 0, 0)}
	must(t, s.db.QueryRow("SELECT max(id) FROM events").Scan(&pass.lastID))
	if n, err := s.trimHistory(ctx, pass, true); n != historyBatchSize || err != nil {
		t.Fatalf("first batch %d: %v", n, err)
	}
	s.call("PUT", historyURL, object{"period": "10y", "revision": original.Revision}, "", 200)
	if _, err = s.trimHistory(ctx, pass, false); !errors.Is(err, errHistoryChanged) {
		t.Fatalf("old sweep continued: %v", err)
	}
	if err = s.trimAuditFiles(ctx, dir, pass.policy, pass.cutoff); !errors.Is(err, errHistoryChanged) {
		t.Fatalf("old archive pass continued: %v", err)
	}
	must(t, s.cleanHistory(ctx, dir, now))
	var left int
	must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='command'").Scan(&left))
	if left != 1 {
		t.Fatalf("expected final protected row, got %d", left)
	}
	_, err = os.Stat(file)
	must(t, err)
}

func TestHistoryMidnightAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testServer(t)
		dir := t.TempDir()
		now := time.Now()
		day := historyDate(now).AddDate(-5, 0, 0)
		start := historyMidnight(day, now.Location()).UnixMilli()
		next := historyMidnight(historyDate(now).AddDate(0, 0, 1), now.Location())
		id := seedHistory(t, s, "terminal", "success", start, start)
		_, err := s.db.Exec("INSERT INTO frames(session,ms,data) VALUES(?,0,x'01')", id)
		must(t, err)
		path := filepath.Join(dir, "audit-"+day.Format(time.DateOnly)+".jsonl")
		must(t, os.WriteFile(path, nil, 0600))
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.maintainHistory(ctx, dir)
		}()
		defer func() { cancel(); <-done }()
		check := func(keep bool) {
			t.Helper()
			synctest.Wait()
			var present bool
			must(t, s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM frames f JOIN events e ON e.id=f.session WHERE e.id=?)", id).Scan(&present))
			_, err := os.Stat(path)
			if present != keep || (err == nil) != keep || err != nil && !os.IsNotExist(err) {
				t.Fatalf("at %s expected keep=%v, found recording=%v, archive error=%v", time.Now(), keep, present, err)
			}
		}
		check(true)
		time.Sleep(time.Until(next) - time.Millisecond)
		check(true)
		_, err = s.db.Exec("CREATE TRIGGER transient BEFORE DELETE ON events BEGIN SELECT RAISE(ABORT,'offline'); END")
		must(t, err)
		time.Sleep(time.Millisecond)
		check(true)
		_, err = s.db.Exec("DROP TRIGGER transient")
		must(t, err)
		time.Sleep(time.Minute - time.Millisecond)
		check(true)
		time.Sleep(time.Millisecond)
		check(false)
	})
}

func TestHistoryWorkerOnStartAndSave(t *testing.T) {
	s := testServer(t)
	s.setup()
	dir := t.TempDir()
	now := time.Now()
	files := []string{}
	for _, date := range []time.Time{now.AddDate(-6, 0, 0), now.AddDate(0, 0, -90), now} {
		seedHistory(t, s, "command", "success", date.UnixMilli(), date.UnixMilli())
		path := filepath.Join(dir, "audit-"+date.Format(time.DateOnly)+".jsonl")
		must(t, os.WriteFile(path, nil, 0600))
		files = append(files, path)
	}
	// Exercise the actual writer: an append racing cleanup must not cause
	// either a dangling audit source or a recreated day after draining.
	drain, err := s.auditWriter(dir)
	must(t, err)
	defer func() {
		drain()
		for _, path := range files[:2] {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("old archive was recreated: %s", path)
			}
		}
		fi, err := os.Stat(files[2])
		if err != nil || fi.Size() == 0 {
			t.Error("current archive missing after drain")
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.maintainHistory(ctx, dir)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("worker did not stop")
		}
	}()
	await := func(want int, expired string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var n int
			must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='command'").Scan(&n))
			_, fileErr := os.Stat(expired)
			if n == want && os.IsNotExist(fileErr) {
				return
			}
			if n < want || time.Now().After(deadline) {
				t.Fatalf("commands retained: got %d, want %d, old archive stat: %v", n, want, fileErr)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	await(2, files[0])
	_, err = os.Stat(files[1])
	must(t, err)
	initial := readHistorySettings(t, s)
	p, _ := findPeriod(initial.Choices, "30d")
	s.call("PUT", historyURL, object{"period": p.Value, "revision": initial.Revision, "confirm_before": p.Before}, "", 200)
	await(1, files[1])
	must(t, checkAuditSources(s.db.DB))
}
