package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestShellRuntimeSessions(t *testing.T) {
	t.Chdir(t.TempDir())
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: "test.sock", Net: "unix"})
	must(t, err)
	defer l.Close()
	rt := &shellRuntime{listener: l, done: make(chan struct{}), sessions: make(map[*exec.Cmd]struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Use cat as a local session that stays alive until the client sends EOF.
	connect := func() (*net.UnixConn, *exec.Cmd) {
		t.Helper()
		client, err := net.DialUnix("unix", nil, l.Addr().(*net.UnixAddr))
		must(t, err)
		t.Cleanup(func() { client.Close() })
		conn, err := l.AcceptUnix()
		must(t, err)
		defer conn.Close()
		cmd := exec.CommandContext(ctx, "/bin/cat")
		must(t, rt.launch(conn, cmd))
		return client, cmd
	}

	client, finished := connect()
	must(t, client.CloseWrite())
	rt.wg.Wait()
	if !finished.ProcessState.Success() || len(rt.sessions) != 0 {
		t.Fatal("session was not reaped on client EOF")
	}

	_, active := connect()
	rt.wg.Go(func() { rt.reports(ctx, ".", nil) })
	go rt.serve(nil)
	rt.close()
	if ctx.Err() != nil || active.ProcessState.Success() || len(rt.sessions) != 0 {
		t.Fatal("closing the runtime did not stop and reap the active session")
	}
}

func TestMatchesAccount(t *testing.T) {
	status := []byte("Name:\ttest\nUid:\t20001\t20002\t20002\t20002\n")
	if match, err := matchesAccount("20001", status, nil); !match || err != nil {
		t.Fatal("real UID not matched")
	}
	if match, err := matchesAccount("20002", status, nil); match || err != nil {
		t.Fatal("effective UID matched as real UID")
	}
	for _, errno := range []error{unix.ENOENT, unix.ESRCH} {
		if match, err := matchesAccount("20001", status, &os.PathError{Op: "read", Err: errno}); match || err != nil {
			t.Fatalf("exited process: match=%v, err=%v", match, err)
		}
	}
	if match, err := matchesAccount("20001", status, unix.EACCES); match || !errors.Is(err, unix.EACCES) {
		t.Fatalf("unexpected read error ignored: match=%v, err=%v", match, err)
	}
}
