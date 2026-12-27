package main

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// The SSH command exits before its deadline while a progress snapshot is
// waiting for the single SQLite writer. The write deadline is not the exit time.
func TestTaskExitDuringBlockedProgress(t *testing.T) {
	s := testServer(t)
	s.setup()
	started := make(chan struct{})
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	h, calls := sshFixtureWithHandlers(t, nil, func(ch ssh.Channel, _ string) {
		fmt.Fprintln(ch, "progress")
		close(started)
		<-release
		fmt.Fprintln(ch, "completed")
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
	})
	h.ID = "cloud"
	s.cloud = &h
	spec := TaskSpec{Target: h.ID, Command: "fixture", Timeout: 4, RequestID: "busy-progress"}
	var task Event
	must(t, json.Unmarshal(s.call("POST", "tasks", spec, "", 200), &task))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not start")
	}
	conn, err := s.db.Conn(t.Context())
	must(t, err)
	defer conn.Close()
	deadline := time.UnixMilli(task.At).Add(time.Duration(spec.Timeout) * time.Second)
	baseline := s.db.Stats()
	waitFor := func(ready func() bool, name string) {
		t.Helper()
		for !ready() {
			if time.Until(deadline) < 500*time.Millisecond {
				t.Fatalf("did not observe %s before task deadline", name)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitFor(func() bool { return s.db.Stats().WaitCount > baseline.WaitCount }, "pending progress write")
	// Regular approval cleanup takes tasksMu before waiting on the writer.
	cleaned := make(chan error, 1)
	go func() { cleaned <- s.expireApprovals() }()
	waitFor(func() bool { return s.db.Stats().WaitCount > baseline.WaitCount+1 }, "approval cleanup")
	resume()
	waitFor(func() bool { return s.db.Stats().WaitDuration > baseline.WaitDuration }, "progress cancellation")
	time.Sleep(time.Until(deadline.Add(200 * time.Millisecond)))
	must(t, conn.Close())
	must(t, <-cleaned)
	s.jobs.Wait()
	var got Event
	must(t, json.Unmarshal(s.call("POST", "tasks?wait=true", spec, "", 200), &got))
	if got.Updated >= deadline.UnixMilli() {
		t.Fatalf("progress wait inflated execution time: %d ms, timeout=%ds, state=%s", got.Updated-task.At, spec.Timeout, got.State)
	}
	if got.ID != task.ID || calls.Load() != 1 || got.State != "success" || got.Code == nil || *got.Code != 0 || got.Output != "progress\ncompleted\n" {
		t.Fatalf("state=%s code=%v output=%q attempts=%d", got.State, got.Code, got.Output, calls.Load())
	}
}
