package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestExportUsesOneSnapshotWhileTasksFinish(t *testing.T) {
	for _, state := range []string{"running", "success", ""} {
		t.Run("state="+state, func(t *testing.T) {
			s := testAdminServer(t, filepath.Join(t.TempDir(), "历史 #1 %20 ?"), nil)
			s.db.history.SetMaxOpenConns(1)
			u := Actor{ID: "admin", Admin: true}
			h := Host{ID: "demo"}
			old, err := s.event(u, "task", h, "old", "running", 0)
			must(t, err)
			for range 50 {
				must(t, s.record(u, "task", h, "new", "success", 0))
				must(t, s.record(u, "task", h, "new", "running", 0))
			}
			// Change a record beyond the first page and add a new one while
			// the client is still receiving the first line.
			change := sync.OnceFunc(func() {
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				_, err := s.db.ExecContext(ctx, "UPDATE events SET state='success',updated=?,code=0 WHERE id=?", now(), old)
				must(t, err)
				must(t, s.record(u, "task", h, "too late", "success", 0))
				list, err := s.events(ctx, u, "task", "old", "", h.ID, 0)
				must(t, err)
				if len(list) != 1 || list[0].ID != old || list[0].State != "success" {
					t.Fatalf("interactive history did not see the latest state: %+v", list)
				}
			})
			w := httptest.NewRecorder()
			r := httptest.NewRequest("GET", "/api/export?kind=task&target=demo&state="+state, nil)
			must(t, s.exportLogs(checkingResponseWriter{w, change}, r, u))
			want := map[string]int{"running": 51, "success": 50, "": 101}[state]
			if got := bytes.Count(w.Body.Bytes(), []byte("\n")); got != want {
				t.Fatalf("export returned %d records, want %d from the start of the download", got, want)
			}
			var last int64
			for _, line := range bytes.Split(bytes.TrimSuffix(w.Body.Bytes(), []byte("\n")), []byte("\n")) {
				var v Event
				must(t, json.Unmarshal(line, &v))
				if v.Kind != "task" || v.Target != h.ID || state != "" && v.State != state || last != 0 && v.ID >= last {
					t.Fatalf("unexpected record or order after #%d: %+v", last, v)
				}
				last = v.ID
				if v.Detail == "too late" || v.ID == old && (v.State != "running" || v.Code != nil) {
					t.Fatalf("included a change made during the download: %+v", v)
				}
			}
			if state != "success" && last != old {
				t.Fatalf("missing original record #%d", old)
			}
		})
	}
}

func TestExportRedactsLegacyFieldsAndDisplayNames(t *testing.T) {
	s := testServer(t)
	u := Actor{Admin: true, Name: "token=hide-me"}
	h := Host{ID: "demo", Name: "password=hide-me"}
	id, err := s.event(u, "task", h, "test", "success", 0)
	must(t, err)
	// An old database may predate the current masking rules.
	_, err = s.db.Exec("UPDATE events SET detail='echo TOKEN=hide-me', msg='api_key=hide-me' WHERE id=?", id)
	must(t, err)
	w := httptest.NewRecorder()
	must(t, s.exportLogs(w, httptest.NewRequest("GET", "/api/export?kind=task", nil), u))
	var v Event
	must(t, json.Unmarshal(w.Body.Bytes(), &v))
	if v.ID != id || bytes.Contains(w.Body.Bytes(), []byte("hide-me")) || bytes.Count(w.Body.Bytes(), []byte("••••••")) != 4 {
		t.Fatalf("expected all four free-form fields to be masked: %s", w.Body)
	}
	// Reapply the current rules to the download only, not the stored record.
	original, err := s.getEvent(t.Context(), u, id, false)
	must(t, err)
	if original.Detail != "echo TOKEN=hide-me" || original.Label != h.Name || original.Actor != u.Name {
		t.Fatal("export changed the audit history")
	}
}

func TestHistoryReadsCommittedEventsDuringWrite(t *testing.T) {
	s := testServer(t)
	u := Actor{Admin: true}
	must(t, s.record(u, "command", Host{}, "echo committed", "success", 0))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	_, err = insertEvent(tx, u, "command", Host{}, "echo new", "success", 0)
	must(t, err)
	_, err = tx.Exec("INSERT INTO frames(session,ms,data) VALUES(1,0,?)", s.seal("frame:1", []byte("new")))
	must(t, err)

	events, err := s.events(ctx, u, "command", "echo", "", "", 0)
	must(t, err)
	if len(events) != 1 || events[0].Detail != "echo committed" {
		t.Fatalf("saw uncommitted history: %+v", events)
	}
	batch, err := s.auditBatch()
	must(t, err)
	if len(batch) != 1 || batch[0].EventID != events[0].ID {
		t.Fatalf("mirror and history disagree: %+v", batch)
	}
	replay := httptest.NewRecorder()
	must(t, s.recording(ctx, replay, 1, 0))
	if replay.Body.String() != "[]\n" {
		t.Fatal("playback exposed an uncommitted frame")
	}
	must(t, tx.Commit())
	events, err = s.events(ctx, u, "command", "echo", "", "", 0)
	must(t, err)
	if len(events) != 2 || events[0].Detail != "echo new" {
		t.Fatalf("reader kept a stale snapshot: %+v", events)
	}
	if _, err := s.db.history.ExecContext(ctx, "UPDATE events SET detail=detail WHERE id=1"); err == nil {
		t.Fatal("history connection allowed a write")
	}
}

func TestExportEmptyAndUnreadableFirstRecord(t *testing.T) {
	s := testServer(t)
	s.setup()
	export := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "http://localhost/api/export?kind=command", nil)
		r.AddCookie(s.cookie)
		w := httptest.NewRecorder()
		s.handler.ServeHTTP(w, r)
		return w
	}
	w := export()
	if w.Code != http.StatusOK || w.Body.Len() != 0 || w.Result().Header.Get("Content-Disposition") == "" {
		t.Fatalf("expected an empty download, got %d %s", w.Code, w.Body)
	}
	must(t, s.record(Actor{Admin: true}, "command", Host{}, "fixture", "success", 0))
	_, err := s.db.Exec("UPDATE events SET msg=NULL WHERE kind='command'")
	must(t, err)
	w = export()
	if w.Code != http.StatusInternalServerError || w.Result().Header.Get("Content-Disposition") != "" || !json.Valid(w.Body.Bytes()) {
		t.Fatalf("expected a JSON error instead of a download, got %d %s", w.Code, w.Body)
	}
	events, err := s.events(t.Context(), Actor{Admin: true}, "access", "导出审计记录", "", "", 0)
	must(t, err)
	if len(events) != 2 || events[0].State != "failed" || events[1].State != "success" {
		t.Fatalf("unexpected export history: %+v", events)
	}
}

func TestCancelExportWaitingForReader(t *testing.T) {
	s := testServer(t)
	s.db.exports.SetMaxOpenConns(1)
	held, err := s.db.exports.Conn(t.Context())
	must(t, err)
	defer held.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	u := Actor{Admin: true}
	r := httptest.NewRequestWithContext(ctx, "GET", "/api/export", nil)
	w := httptest.NewRecorder()
	done := make(chan error, 1)
	go func() { done <- s.exportLogs(w, r, u) }()
	deadline := time.Now().Add(3 * time.Second)
	for s.db.exports.Stats().WaitCount == 0 {
		if time.Now().After(deadline) {
			t.Fatal("export did not queue for a reader")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || w.Body.Len() != 0 {
			t.Fatalf("abandoned export returned %v and %d bytes", err, w.Body.Len())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("canceled export still waiting for a reader")
	}
	events, err := s.events(t.Context(), u, "access", "", "", "", 0)
	must(t, err)
	if len(events) != 1 || events[0].State != "interrupted" {
		t.Fatalf("unexpected audit state: %+v", events)
	}
}

func TestExportFinishWriteFailure(t *testing.T) {
	for _, mode := range []string{"retry", "restart"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			s := testAdminServer(t, dir, nil)
			u := Actor{Admin: true}
			must(t, s.record(u, "command", Host{}, "echo fixture", "success", 0))
			// The download is complete when the queue rejects its final change.
			_, err := s.db.Exec(`CREATE TEMP TRIGGER hold_export_end BEFORE INSERT ON audit_pending
				WHEN NEW.state='success' BEGIN SELECT RAISE(ABORT, 'storage unavailable'); END`)
			must(t, err)
			w := httptest.NewRecorder()
			must(t, s.exportLogs(w, httptest.NewRequest("GET", "/api/export", nil), u))
			var row Event
			must(t, json.Unmarshal(w.Body.Bytes(), &row))
			if row.Kind != "command" || row.Detail != "echo fixture" {
				t.Fatal("unexpected contents after download")
			}
			read := func() Event {
				t.Helper()
				rows, err := s.events(t.Context(), u, "access", "", "", "", 0)
				must(t, err)
				if len(rows) != 1 {
					t.Fatalf("got %d export records", len(rows))
				}
				return rows[0]
			}
			initial := read()
			if initial.State != "running" || len(s.pendingEnds) != 1 {
				t.Fatal("failed audit insert did not roll back and queue the completion")
			}
			want := "success"
			if mode == "retry" {
				_, err = s.db.Exec("DROP TRIGGER hold_export_end")
				must(t, err)
				must(t, s.retryEnds())
			} else {
				must(t, s.db.Close())
				s = testAdminServer(t, dir, nil)
				want = "interrupted"
			}
			final := read()
			if final.ID != initial.ID || final.State != want {
				t.Fatalf("unexpected export after %s: %+v", mode, final)
			}
			if mode == "restart" && !strings.Contains(final.Msg, "导出") {
				t.Errorf("wrong recovery advice for an export: %q", final.Msg)
			}
			batch, err := s.auditBatch()
			must(t, err)
			if len(batch) != 3 || batch[1].State != "running" || batch[2].State != want || batch[2].EventID != final.ID {
				t.Fatalf("unexpected audit changes: %+v", batch)
			}
		})
	}
}
