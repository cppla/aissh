package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
)

func TestTerminalStatsCommand(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(dir+"/stat", []byte("cpu  100 1 9 880 10 2 3 4 20 1\ncpu0 1 1 1 1\n"), 0600))
	must(t, os.WriteFile(dir+"/meminfo", []byte("MemTotal:  8192 kB\nMemFree:  64 kB\nMemAvailable:   2048 kB\n"), 0600))
	// Exercise the same shell script on Linux and macOS, including EOF and
	// the rule that only the aggregate CPU line should be returned.
	script := strings.ReplaceAll(terminalStatsCommand, "/proc/", "./")
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
	cmd.Dir, cmd.Stdin = dir, strings.NewReader("\n\n")
	out, err := cmd.Output()
	must(t, err)
	line := "aissh-stats 8192 2048 cpu  100 1 9 880 10 2 3 4 20 1\n"
	if string(out) != line+line {
		t.Fatalf("unexpected reads: %q", out)
	}
	v, prev, err := parseTerminalStats(line)
	must(t, err)
	if v.totalKiB != 8192 || v.availableKiB != 2048 || prev == nil || *prev != (cpuTicks{119, 890}) {
		t.Fatalf("unexpected memory or CPU counters: %+v, %+v", v, prev)
	}
	// A guest delta is already accounted for by user time. An I/O wait
	// delta counts towards elapsed time but must not increase busy time.
	_, next, err := parseTerminalStats("aissh-stats - - cpu 120 1 9 950 20 2 3 4 40 1")
	must(t, err)
	if next == nil || next.percentSince(*prev) == nil || *next.percentSince(*prev) != 20 {
		t.Fatalf("unexpected CPU delta: %+v", next)
	}
	if prev.percentSince(*next) != nil || prev.percentSince(*prev) != nil {
		t.Fatal("counter resets and missing intervals should have no value")
	}
}

func TestTerminalStatsPartial(t *testing.T) {
	for _, line := range []string{
		"aissh-stats 8192 0", "aissh-stats 8192 0 cpu 0 -1 0 0 0 0 0 0",
		"aissh-stats 8192 0 cpu 1152921504606846976 0 0 0 0 0 0 0",
	} {
		v, cpu, err := parseTerminalStats(line)
		if err != nil || cpu != nil || v.totalKiB != 8192 || v.availableKiB != 0 {
			t.Fatalf("should keep only memory: %q", line)
		}
	}
	for _, mem := range []string{"- -", "0 0", "1 2", "100 -1", "9007199254740992 10"} {
		v, cpu, err := parseTerminalStats("aissh-stats " + mem + " cpu 0 0 0 1 0 0 0 0")
		if err != nil || cpu == nil || v.totalKiB != 0 || v.availableKiB != 0 {
			t.Fatalf("should keep only CPU: %q", mem)
		}
	}
	for _, bad := range []string{"", "banner 800 120", "aissh-stats - - cpu0 1 2 3 4 5 6 7 8", "aissh-stats 9 10 cpu 0"} {
		if _, _, err := parseTerminalStats(bad); err == nil {
			t.Fatalf("invalid statistics accepted: %q", bad)
		}
	}
}

type blockedStatsConn struct {
	ssh.Conn
	opens   int
	unblock chan struct{}
}

func (c *blockedStatsConn) OpenChannel(string, []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	c.opens++
	<-c.unblock
	return nil, nil, io.EOF
}

func TestTerminalStatsTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn := &blockedStatsConn{unblock: make(chan struct{})}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		in := make(chan statsRequest, 1)
		out := make(chan terminalStats, 4)
		go watchTerminalStats(ctx, &ssh.Client{Conn: conn}, in, out)
		request := func(id uint64) {
			in <- statsRequest{id, time.Now()}
			synctest.Wait()
		}
		request(1)
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if len(out) != 1 || <-out != (terminalStats{probe: 1}) {
			t.Fatal("a stuck channel open must yield exactly one unavailable result")
		}
		time.Sleep(2 * time.Second)
		request(2)
		if conn.opens != 1 || len(out) != 0 {
			t.Fatal("opened another channel while still waiting for the first")
		}
		close(conn.unblock)
		synctest.Wait()
		if len(out) != 1 || <-out != (terminalStats{probe: 2}) || conn.opens != 1 {
			t.Fatal("late response leaked, or failed channel was immediately retried")
		}
		time.Sleep(time.Minute)
		request(3)
		if conn.opens != 2 || len(out) != 1 || <-out != (terminalStats{probe: 3}) {
			t.Fatal("did not retry after backoff")
		}
	})
}

func TestTerminalStats(t *testing.T) {
	s := testServer(t)
	s.setup()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var opens, reads atomic.Int32
	release := make(chan struct{})
	h, logins := sshFixtureWithHandlers(t, func(ch ssh.Channel, _ string) {
		if _, err := io.CopyN(ch, ch, 2); err == nil {
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
		}
	}, func(ch ssh.Channel, cmd string) {
		if cmd != terminalStatsCommand || opens.Add(1) != 1 {
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
			return
		}
		r := bufio.NewReader(ch)
		for {
			line, err := r.ReadString('\n')
			if err != nil || line != "\n" {
				return
			}
			n := reads.Add(1)
			fmt.Fprintf(ch, "aissh-stats 8192 3072 cpu %d 0 0 %d 0 0 0 0\n", n*25, n*75)
		}
	})
	saved := enrollBatchHost(t, s, h, "stats")
	before := logins.Load()
	web := httptest.NewServer(s.handler)
	defer web.Close()
	conn, _, err := websocket.Dial(ctx, web.URL+"/api/terminal/"+saved.ID, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {web.URL}, "Cookie": {s.cookie.Name + "=" + s.cookie.Value}},
	})
	must(t, err)
	defer conn.CloseNow()
	read := func(want websocket.MessageType) []byte {
		t.Helper()
		kind, data, err := conn.Read(ctx)
		must(t, err)
		if kind != want {
			t.Fatalf("unexpected frame %q", data)
		}
		return data
	}
	var opened struct{ State, Message string }
	must(t, json.Unmarshal(read(websocket.MessageText), &opened))
	if opened.State != "open" || opened.Message == "" {
		t.Fatalf("terminal did not open: %+v", opened)
	}
	for range 3 {
		must(t, conn.Write(ctx, websocket.MessageText, []byte(`{"latency":true,"stats":true,"probe":17}`)))
	}
	var heartbeat struct {
		State string
		Probe int
		MS    *int
	}
	must(t, json.Unmarshal(read(websocket.MessageText), &heartbeat))
	if heartbeat.State != "latency" || heartbeat.Probe != 17 || heartbeat.MS == nil {
		t.Fatalf("no independent SSH heartbeat: %+v", heartbeat)
	}
	echo := func(key string) {
		t.Helper()
		must(t, conn.Write(ctx, websocket.MessageBinary, []byte(key)))
		if got := string(read(websocket.MessageBinary)); got != key {
			t.Fatalf("PTY echoed %q, want %q", got, key)
		}
	}
	echo("a") // The separate sampling channel is still blocked.
	close(release)
	var sample struct {
		State     string
		Probe     int
		CPU       *int
		Total     int `json:"total_kib"`
		Available int `json:"available_kib"`
	}
	must(t, json.Unmarshal(read(websocket.MessageText), &sample))
	if sample.State != "stats" || sample.Probe != 17 || sample.CPU == nil || *sample.CPU != 25 ||
		sample.Total != 8192 || sample.Available != 3072 {
		t.Fatalf("unexpected resource sample: %+v", sample)
	}
	echo("b")
	var end struct{ State string }
	must(t, json.Unmarshal(read(websocket.MessageText), &end))
	if end.State != "closed" || opens.Load() != 1 || reads.Load() != 2 || logins.Load()-before != 1 {
		t.Fatalf("terminal %s, sessions %d, snapshots %d, logins %d", end.State, opens.Load(), reads.Load(), logins.Load()-before)
	}
	var frames []struct{ Data []byte }
	must(t, json.Unmarshal(s.call("GET", "recordings/"+opened.Message, nil, "", 200), &frames))
	var replay strings.Builder
	for _, frame := range frames {
		replay.Write(frame.Data)
	}
	if replay.String() != "ab" {
		t.Fatalf("sampling polluted the recording: %q", replay.String())
	}
}
