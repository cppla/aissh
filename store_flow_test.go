package main

import (
	"bytes"
	"fmt"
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
