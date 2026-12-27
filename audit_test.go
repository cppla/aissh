package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDurableAuditMirror(t *testing.T) {
	dir := t.TempDir()
	a, err := newApp(dir, "")
	must(t, err)
	actor := Actor{ID: "token-id", Name: "Codex", Source: "CLI", IP: "192.0.2.4"}
	h := Host{ID: "h1", Name: "dev", Address: "host.example", Port: 2202, User: "ops"}
	id, err := a.event(actor, "task", h, "env PASSWORD='one two' echo test", "queued", 0)
	must(t, err)
	_, err = a.db.Exec("UPDATE events SET state='running',updated=? WHERE id=?", now(), id)
	must(t, err)
	code := 0
	a.finish(id, "success", "", &code, []byte("not for the audit file"))
	// Block the mirror once, close the database and recover from its queue.
	logDir := filepath.Join(dir, "logs")
	if _, err = a.flushAudit(logDir); err == nil {
		t.Fatal("write to missing log directory succeeded")
	}
	must(t, a.db.Close())
	a, err = newApp(dir, "")
	must(t, err)
	defer a.db.Close()
	must(t, os.Mkdir(logDir, 0700))
	n, err := a.flushAudit(logDir)
	must(t, err)
	if n != 3 {
		t.Fatalf("expected three changes, got %d", n)
	}
	n, err = a.flushAudit(logDir)
	must(t, err)
	if n != 0 {
		t.Fatal("already committed lines were written twice")
	}
	files, err := filepath.Glob(filepath.Join(logDir, "audit-*.jsonl"))
	must(t, err)
	var lines []auditLine
	for _, path := range files {
		info, err := os.Stat(path)
		must(t, err)
		if info.Mode().Perm() != 0600 {
			t.Fatalf("log permissions: %v", info.Mode())
		}
		b, err := os.ReadFile(path)
		must(t, err)
		for _, raw := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
			if bytes.Contains(raw, []byte("one two")) || bytes.Contains(raw, []byte("not for the audit file")) {
				t.Fatal("audit leaked sensitive data")
			}
			var line auditLine
			must(t, json.Unmarshal(raw, &line))
			lines = append(lines, line)
		}
	}
	if len(lines) != 3 {
		t.Fatalf("got %d audit lines", len(lines))
	}
	for i, state := range []string{"queued", "running", "success"} {
		l := lines[i]
		if l.EventID != id || l.Sequence != int64(i+1) || l.State != state || l.Command != "env PASSWORD=•••••• echo test" ||
			l.IP != actor.IP || l.Host != "dev · ops@host.example:2202" || l.Target != "h1" || l.Actor != actor.Name || l.Source != "CLI" {
			t.Fatalf("incomplete audit line: %+v", l)
		}
		_, err = time.Parse(time.RFC3339Nano, l.Time)
		must(t, err)
	}
	if lines[2].Exit == nil || *lines[2].Exit != 0 {
		t.Fatal("missing successful exit code")
	}
}

func TestAuditShutdownFlushAndRecovery(t *testing.T) {
	s := testServer(t)
	dir := t.TempDir()
	for range 133 {
		must(t, s.record(Actor{ID: "admin"}, "login", Host{}, "登录工作台", "success", 0))
	}
	drain, err := s.auditWriter(dir)
	must(t, err)
	drain()
	var count int
	must(t, s.db.QueryRow("SELECT count(*) FROM audit_pending").Scan(&count))
	if count != 0 {
		t.Fatalf("failed to flush %d lines", count)
	}
	files, err := filepath.Glob(filepath.Join(dir, "audit-*.jsonl"))
	must(t, err)
	for _, path := range files {
		raw, err := os.ReadFile(path)
		must(t, err)
		count += bytes.Count(raw, []byte("\n"))
	}
	if count != 133 {
		t.Fatalf("got %d of 133 lines", count)
	}
}

func TestAuditLargeCommandBacklog(t *testing.T) {
	s := testServer(t)
	dir := t.TempDir()
	cmd := strings.Repeat("<", 256<<10)
	for range 3 {
		must(t, s.record(Actor{ID: "admin"}, "command", Host{}, cmd, "success", 0))
	}
	batch, err := s.auditBatch()
	must(t, err)
	if len(batch) != 2 {
		t.Fatalf("large commands were not split into smaller batches: %d", len(batch))
	}
	drain, err := s.auditWriter(dir)
	must(t, err)
	drain()
	var pending int
	must(t, s.db.QueryRow("SELECT count(*) FROM audit_pending").Scan(&pending))
	if pending != 0 {
		t.Fatalf("shutdown left %d records in the queue", pending)
	}
}

func TestAuditRotationRetry(t *testing.T) {
	s := testServer(t)
	dir := t.TempDir()
	u := Actor{ID: "admin", Name: "test", Source: "Web", IP: "192.0.2.1"}
	h := Host{ID: "dev", Name: "demo", Address: "host.example", User: "ops", Port: 22}
	must(t, s.record(u, "login", Host{}, "登录工作台", "success", 0))
	must(t, s.record(u, "host", h, "添加主机", "success", 0))
	must(t, s.record(u, "command", h, "echo example", "success", 42))
	midnight := time.Date(2025, 2, 1, 0, 0, 0, 0, time.Local)
	_, err := s.db.Exec("UPDATE audit_pending SET ts=?+seq-3", midnight.UnixMilli())
	must(t, err)
	previous := filepath.Join(dir, "audit-2025-01-31.jsonl")
	next := filepath.Join(dir, "audit-2025-02-01.jsonl")
	must(t, os.Mkdir(next, 0700))
	for _, want := range []int{2, 0} {
		if n, err := s.flushAudit(dir); err == nil || n != want {
			t.Fatalf("blocked rotation committed %d records, want %d and an error, got %v", n, want, err)
		}
	}
	must(t, os.Remove(next))
	_, err = s.flushAudit(dir)
	must(t, err)
	before, err := os.ReadFile(previous)
	must(t, err)
	after, err := os.ReadFile(next)
	must(t, err)
	if bytes.Count(before, []byte("\n")) != 2 || bytes.Count(after, []byte("\n")) != 1 {
		t.Fatalf("unexpected records after retry: %s / %s", before, after)
	}
	for i, raw := range bytes.Split(bytes.TrimSpace(append(before, after...)), []byte("\n")) {
		var l auditLine
		must(t, json.Unmarshal(raw, &l))
		if l.Sequence != int64(i+1) || l.Kind != []string{"login", "host", "command"}[i] || l.IP != u.IP {
			t.Fatalf("incorrect record after rotation: %+v", l)
		}
		if i > 0 && (l.Host != h.label() || l.Target != h.ID) {
			t.Fatalf("missing host: %+v", l)
		}
		if i == 2 && (l.Command != "echo example" || l.Detail != "" || l.Parent != 42) {
			t.Fatalf("incorrect command: %+v", l)
		}
	}
}

func TestAuditRestartAfterPartialWrite(t *testing.T) {
	dir, logs := t.TempDir(), t.TempDir()
	a, err := newApp(dir, "")
	must(t, err)
	u := Actor{ID: "admin", Name: "test", Source: "Web"}
	id, err := a.event(u, "command", Host{ID: "demo"}, "echo 示例", "running", 42)
	must(t, err)
	pending, err := a.auditBatch()
	must(t, err)
	if len(pending) != 1 || pending[0].State != "running" {
		t.Fatalf("expected one running command: %+v", pending)
	}
	raw, err := json.Marshal(pending[0])
	must(t, err)
	// Simulate a short write ending inside a multi-byte character.
	path := filepath.Join(logs, "audit-"+pending[0].Time[:10]+".jsonl")
	must(t, os.WriteFile(path, raw[:bytes.Index(raw, []byte("示"))+1], 0600))
	must(t, a.db.Close())

	a, err = newApp(dir, "")
	must(t, err)
	defer a.db.Close()
	drain, err := a.auditWriter(logs)
	must(t, err)
	drain()
	files, err := filepath.Glob(filepath.Join(logs, "audit-*.jsonl"))
	must(t, err)
	var all []byte
	for _, path := range files {
		b, err := os.ReadFile(path)
		must(t, err)
		all = append(all, b...)
	}
	lines := bytes.Split(bytes.TrimSuffix(all, []byte("\n")), []byte("\n"))
	if len(lines) != 2 || !bytes.Equal(lines[0], raw) {
		t.Fatalf("incorrect recovery: %s", all)
	}
	var last auditLine
	must(t, json.Unmarshal(lines[1], &last))
	if last.Sequence != 2 || last.EventID != id || last.State != "interrupted" || last.Command != "echo 示例" {
		t.Fatalf("missing interruption: %+v", last)
	}
}

func TestAuditRetryAfterLostAcknowledgement(t *testing.T) {
	s := testServer(t)
	dir := t.TempDir()
	u := Actor{ID: "admin", Name: "test", Source: "Web"}
	h := Host{ID: "cloud"}
	must(t, s.record(u, "login", Host{}, "登录工作台", "success", 0))
	_, err := s.flushAudit(dir)
	must(t, err)
	id, err := s.event(u, "terminal", h, "终端回放", "running", 0)
	must(t, err)
	// The file is durable, but the SQLite acknowledgement fails. Another
	// event and the terminal's Bash readiness can arrive before the retry.
	_, err = s.db.Exec(`CREATE TEMP TRIGGER hold_audit BEFORE DELETE ON audit_pending
 BEGIN SELECT RAISE(ABORT, 'hold queue'); END`)
	must(t, err)
	retry := func() {
		t.Helper()
		if n, err := s.flushAudit(dir); err == nil || n != 0 || !strings.Contains(err.Error(), "hold queue") {
			t.Fatalf("expected blocked acknowledgement, got %d, %v", n, err)
		}
	}
	retry()
	retry()
	stream := streamAudit{a: s.App, id: id}
	must(t, stream.mark([]byte("ready;bash")))
	must(t, s.record(u, "command", h, "echo "+strings.Repeat("好", 4096), "success", id))
	retry()
	must(t, s.finish(id, "success", "", nil, nil))
	_, err = s.db.Exec("DROP TRIGGER hold_audit")
	must(t, err)
	n, err := s.flushAudit(dir)
	must(t, err)
	if n != 3 {
		t.Fatalf("acknowledged %d changes, want 3", n)
	}
	files, err := filepath.Glob(filepath.Join(dir, "audit-*.jsonl"))
	must(t, err)
	var records []auditLine
	for _, path := range files {
		data, err := os.ReadFile(path)
		must(t, err)
		for _, raw := range bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
			var line auditLine
			must(t, json.Unmarshal(raw, &line))
			records = append(records, line)
		}
	}
	if len(records) != 4 {
		t.Fatalf("got %d lines for 4 changes", len(records))
	}
	for i, line := range records {
		if line.Sequence != int64(i+1) {
			t.Fatalf("line %d has sequence %d", i, line.Sequence)
		}
	}
	if records[1].State != "running" || !strings.HasSuffix(records[3].Detail, "Bash 命令") || records[2].Parent != id {
		t.Fatal("lost terminal metadata or command association")
	}
}

func TestAuditAppendPreservesEarlierRecords(t *testing.T) {
	previous := `{"seq":1,"detail":"` + strings.Repeat("x", 1024) + `"}`
	rows := []auditLine{{Sequence: 2, Kind: "login"}, {Sequence: 3, Kind: "host"}}
	var pending bytes.Buffer
	must(t, encodeAudit(&pending, rows))
	want := previous + "\n" + pending.String()
	for _, prefix := range []string{
		previous,        // Existing unrelated record without its final LF.
		previous + "\n", // No replay.
		want[:len(previous)+2+bytes.IndexByte(pending.Bytes(), '\n')], // First record already durable.
		want[:len(want)-10], // One pending record and part of the next.
		want[:len(want)-1],  // Only the final LF is missing.
		want,                // Whole batch durable, acknowledgement missing.
	} {
		path := filepath.Join(t.TempDir(), "audit.jsonl")
		must(t, os.WriteFile(path, []byte(prefix), 0600))
		f, err := openLogFile(path, os.O_RDWR)
		must(t, err)
		err = appendAudit(f, rows)
		must(t, f.Close())
		must(t, err)
		got, err := os.ReadFile(path)
		must(t, err)
		if string(got) != want {
			t.Errorf("unexpected content after recovery at byte %d: %s", len(prefix), got)
		}
	}
}

func TestAuditLogRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "link")
	must(t, os.Symlink(filepath.Join(dir, "other"), path))
	for _, access := range []int{os.O_WRONLY, os.O_RDWR} {
		if f, err := openLogFile(path, access); err == nil {
			f.Close()
			t.Fatal("log followed a symlink")
		}
	}
}

func TestRedactionForHostAudit(t *testing.T) {
	for _, input := range []string{
		"TOKEN='hide-me please' whoami",
		"PASSWORD=p,hide-me whoami",
		`curl -d '{"password":"quoted \" hide-me","token":"hide-me"}'`,
		"tool --passphrase 'hide-me'",
		"git clone https://me:hide-me@example.org/repo",
		"curl -H 'Authorization: Bearer hide-me' https://example.org",
		"BeArEr\thide-me",
		"ais_hide-me" + strings.Repeat("a", 32),
		"tool --token hide-me",
		"docker login -p hide-me",
		"sshpass -p'hide-me' ssh target",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nhide-me\n-----END OPENSSH PRIVATE KEY-----",
		"-----BEGIN EC PRIVATE KEY-----\nhide-me\n",
	} {
		output := redact(input)
		if strings.Contains(output, "hide-me") || redact(output) != output {
			t.Errorf("redaction failed for %q", input)
		}
	}
}

func TestAuditMissingSourceKeepsQueue(t *testing.T) {
	s := testServer(t)
	logs := t.TempDir()
	for _, cmd := range []string{"echo one", "echo two", "echo three"} {
		must(t, s.record(Actor{Admin: true}, "command", Host{}, cmd, "success", 0))
	}
	// Simulate mismatched restored rows. A later valid event must not cause
	// the missing record to be acknowledged and discarded.
	_, err := s.db.Exec("UPDATE audit_pending SET event_id=9001 WHERE seq=2")
	must(t, err)
	n, err := s.flushAudit(logs)
	var count int
	must(t, s.db.QueryRow("SELECT count(*) FROM audit_pending").Scan(&count))
	if n != 0 || err == nil || !strings.Contains(err.Error(), "9001") || count != 3 {
		t.Fatalf("unexpected acknowledgement: written=%d pending=%d error=%v", n, count, err)
	}
	_, err = s.db.Exec("UPDATE audit_pending SET event_id=2 WHERE seq=2")
	must(t, err)
	for _, want := range []int{3, 0} {
		n, err = s.flushAudit(logs)
		must(t, err)
		if n != want {
			t.Fatalf("after restore got %d acknowledgements, want %d", n, want)
		}
	}
	files, err := filepath.Glob(filepath.Join(logs, "audit-*.jsonl"))
	must(t, err)
	var seq int64
	for _, file := range files {
		raw, err := os.ReadFile(file)
		must(t, err)
		for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
			var event auditLine
			must(t, json.Unmarshal(line, &event))
			seq++
			if event.Sequence != seq || event.EventID != seq {
				t.Fatalf("out-of-order record: %+v", event)
			}
		}
	}
	if seq != 3 {
		t.Fatalf("expected 3 changes, got %d", seq)
	}
}
