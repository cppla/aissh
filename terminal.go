package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
)

// Bash supplies whole accepted command lines. No keylogger: password prompts,
// editing keystrokes and interactive applications are not treated as commands.
func bashCommand(tag string, allowBatch bool) string {
	// Probe assignments in a subshell. A read-only PROMPT_COMMAND must not
	// leave a live PS0 hook after we have fallen back to output-only mode.
	rc := `if [ -r "$HOME/.bashrc" ]; then . "$HOME/.bashrc"; fi
if (( BASH_VERSINFO[0] > 4 || (BASH_VERSINFO[0]==4 && BASH_VERSINFO[1]>=4) )) &&
   [[ -o history ]] && shopt -q promptvars &&
   command -v base64 >/dev/null && command -v tr >/dev/null &&
   ( [[ ! ${HISTSIZE-} =~ ^[[:space:]]*[-+]?0+[[:space:]]*$ ]] &&
     HISTCONTROL= && unset HISTIGNORE && PS0= && PROMPT_COMMAND= ) 2>/dev/null; then
  __aissh_pre() {
    local line
    line=$(HISTTIMEFORMAT= builtin history 1)
    printf '\033]777;TAG;start;%s\007' "$(printf '%s' "$line" | base64 | tr -d '\n')"
  }
  __aissh_post() {
    local rc=$?
    printf '\033]777;TAG;end;%s\007' "$rc"
    return "$rc"
  }
  if HISTCONTROL= && unset HISTIGNORE &&
     PS0='$(__aissh_pre)'${PS0-} && PROMPT_COMMAND="__aissh_post;${PROMPT_COMMAND-}"; then
    printf '\033]777;TAG;ready;bash\007'
    BATCH_HOOK
  fi
fi
`
	var hook string
	if allowBatch {
		hook = batchBash
	}
	rc = strings.Replace(rc, "BATCH_HOOK", hook, 1)
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	cmd := "exec bash --noprofile --rcfile <(printf %s " + quote(strings.ReplaceAll(rc, "TAG", tag)) + ") -i"
	return `case "$SHELL" in */bash) exec bash -c ` + quote(cmd) + ` ;; *) exec "$SHELL" -l ;; esac`
}

type streamAudit struct {
	a                      *App
	u                      Actor
	h                      Host
	id, current            int64
	start                  time.Time
	prefix, carry, frame   []byte
	total                  int
	truncated, tracked     bool
	skippingMarker         bool
	partialLine, savedLine bool
	escape                 []byte
	gate                   *shellGate
}

var historyLine = regexp.MustCompile(`^[ \t]*[0-9]+[ *][ \t]*`)

const (
	bashReadySuffix = " · Bash 命令"
	maxCommandBytes = 256 << 10
	// Leave room for the Bash history index before base64 encoding.
	maxMarkerBytes = len("start;") + (maxCommandBytes+64+2)/3*4
	omittedCommand = "# 交互命令超过 256 KiB，原文已省略 ••••••"
)

func (s *streamAudit) mark(data []byte) error {
	kind, value, ok := strings.Cut(string(data), ";")
	if !ok {
		return nil
	}
	if s.gate != nil {
		switch kind {
		case "start", "end":
			s.gate.reset()
		case "prompt":
			if s.tracked && s.current == 0 && value == "bash" {
				s.gate.prompt()
			}
		case "check":
			s.gate.answer(s.tracked && s.current == 0 && value == "empty")
		}
	}
	switch kind {
	case "ready":
		if s.tracked || value != "bash" {
			return nil
		}
		if _, err := s.a.db.Exec("UPDATE events SET detail=detail||? WHERE id=?", bashReadySuffix, s.id); err != nil {
			return err
		}
		s.tracked = true
	case "start":
		cmd := omittedCommand
		if len(data) <= maxMarkerBytes {
			b, e := base64.StdEncoding.DecodeString(value)
			if e != nil {
				return nil
			}
			line := strings.TrimSpace(historyLine.ReplaceAllString(string(b), ""))
			if line == "" {
				return nil
			}
			if len(line) <= maxCommandBytes {
				cmd = line
			}
		}
		if s.current != 0 {
			if e := s.a.finish(s.current, "interrupted", "未收到退出码", nil, nil); e != nil {
				return e
			}
		}
		id, e := s.a.event(s.u, "command", s.h, cmd, "running", s.id)
		if e != nil {
			return e
		}
		s.current = id
		s.partialLine, s.savedLine = false, false
		s.escape = s.escape[:0]
	case "end":
		if s.current == 0 {
			return nil
		}
		code, e := strconv.Atoi(value)
		if e != nil {
			return nil
		}
		state := "success"
		if code != 0 {
			state = "failed"
		}
		if e := s.a.finish(s.current, state, "", &code, nil); e != nil {
			return e
		}
		s.current = 0
	}
	return nil
}

// Track printable output across packets without modifying the PTY bytes.
// Ignore formatting and restore the main line when a full-screen app exits.
func (s *streamAudit) trackLine(chunk []byte) {
	for _, c := range chunk {
		switch {
		case c == '\x1b':
			s.escape = append(s.escape[:0], c)
		case len(s.escape) == 0:
			if c == '\n' || c == '\r' {
				s.partialLine = false
			} else if c >= ' ' && c != 0x7f {
				s.partialLine = true
			}
		case len(s.escape) == 1:
			if c == '[' || c == ']' || c >= ' ' && c <= '/' {
				s.escape = append(s.escape, c)
			} else {
				s.escape = s.escape[:0]
			}
		case s.escape[1] == ']' && c != '\a':
			// OSC text ends at BEL or ESC followed by a backslash.
		case s.escape[1] == '[' && c < 0x40:
			// Keep only enough CSI parameters to recognize screen switches.
			if len(s.escape) < 8 {
				s.escape = append(s.escape, c)
			}
		default:
			switch string(s.escape) {
			case "\x1b[?47", "\x1b[?1047", "\x1b[?1049":
				if c == 'h' {
					s.savedLine, s.partialLine = s.partialLine, false
				} else if c == 'l' {
					s.partialLine, s.savedLine = s.savedLine, false
				}
			}
			s.escape = s.escape[:0]
		}
	}
}

// Extract markers across arbitrary SSH packet boundaries. The rest is binary
// terminal output (including ANSI sequences), never HTML. A nil packet marks EOF.
func (s *streamAudit) feed(data []byte) ([]byte, error) {
	if s.skippingMarker {
		end := bytes.IndexByte(data, 7)
		if end < 0 {
			if data == nil {
				s.skippingMarker = false
			}
			return nil, nil
		}
		s.skippingMarker = false
		data = data[end+1:]
	}
	b := append(s.carry, data...)
	s.carry = nil
	var out []byte
	emit := func(chunk []byte) {
		if len(chunk) == 0 {
			return
		}
		if s.current != 0 && (s.h.ID == "cloud" || s.h.Workspace != nil) {
			s.trackLine(chunk)
		}
		out = append(out, chunk...)
	}
	if data == nil {
		// A short prefix (e.g. a lone ESC) is ordinary output. Never
		// expose an unfinished marker containing the full private prefix.
		if len(b) < len(s.prefix) {
			out = b
		}
		b = nil
	}
	for len(b) > 0 {
		i := bytes.Index(b, s.prefix)
		if i < 0 {
			keep := 0
			for n := min(len(s.prefix)-1, len(b)); n > 0; n-- {
				if bytes.HasSuffix(b, s.prefix[:n]) {
					keep = n
					break
				}
			}
			emit(b[:len(b)-keep])
			s.carry = bytes.Clone(b[len(b)-keep:])
			break
		}
		emit(b[:i])
		b = b[i:]
		j := bytes.IndexByte(b, 7)
		if j < 0 {
			if len(b)-len(s.prefix) <= maxMarkerBytes {
				s.carry = b
			} else {
				// Keep a status record, but never emit an oversized control
				// sequence into the terminal or buffer its remaining packets.
				if err := s.mark(b[len(s.prefix):]); err != nil {
					return nil, err
				}
				s.skippingMarker = true
			}
			break
		}
		running := s.current != 0
		if e := s.mark(b[len(s.prefix):j]); e != nil {
			return nil, e
		}
		// Readline erases the whole prompt line on a resize. Keep a partial
		// CloudShell result (e.g. printf without LF) on its own line, both
		// live and in the recording. Never rewrite an external host's PTY.
		if running && s.current == 0 && s.partialLine {
			out = append(out, '\r', '\n')
		}
		b = b[j+1:]
	}
	if len(out) > 0 && !s.truncated {
		n := min(len(out), 8*1024*1024-s.total)
		s.total += n
		s.frame = append(s.frame, out[:n]...)
		s.truncated = n < len(out)
		if len(s.frame) > 32*1024 {
			return out, s.flush()
		}
	}
	return out, nil
}

func (s *streamAudit) flush() error {
	if len(s.frame) == 0 {
		return nil
	}
	encrypted := s.a.seal(fmt.Sprint("frame:", s.id), s.frame)
	_, e := s.a.db.Exec("INSERT INTO frames(session,ms,data) VALUES(?,?,?)", s.id, time.Since(s.start).Milliseconds(), encrypted)
	if e == nil {
		s.frame = nil
	}
	return e
}
func (a *App) recording(ctx context.Context, w http.ResponseWriter, id int64, offset int) error {
	// Frames are append-only. Skip the portion already displayed before
	// loading and decoding the final flush of a previously active session.
	rows, e := a.db.history.QueryContext(ctx, "SELECT ms,data FROM frames WHERE session=? ORDER BY id LIMIT -1 OFFSET ?", id, offset)
	if e != nil {
		return e
	}
	defer rows.Close()
	type frame struct {
		Ms   int64  `json:"ms"`
		Data []byte `json:"data"`
	}
	frames := []frame{}
	for rows.Next() {
		var f frame
		var b []byte
		if e = rows.Scan(&f.Ms, &b); e != nil {
			return e
		}
		if f.Data, e = a.open(fmt.Sprint("frame:", id), b); e != nil {
			return e
		}
		frames = append(frames, f)
	}
	if e = rows.Err(); e != nil {
		return e
	}
	return reply(w, frames)
}
func dimensions(c, r int) (int, int) {
	if c < 10 || c > 500 {
		c = 100
	}
	if r < 3 || r > 200 {
		r = 28
	}
	return c, r
}

// Serialize admission with host removal and workspace state changes. Do
// not hold the lock across a WebSocket write or the SSH handshake.
func (a *App) startTerminal(u Actor, target string, cols, rows int) (Host, int64, error) {
	a.tasksMu.Lock()
	defer a.tasksMu.Unlock()
	h, err := a.host(target)
	if err != nil {
		return Host{}, 0, err
	}
	id, err := a.event(u, "terminal", h, fmt.Sprintf("终端回放 · %d × %d", cols, rows), "running", 0)
	if err != nil {
		return Host{}, 0, fail(500, "无法创建审计记录")
	}
	return h, id, nil
}

var errBrowserDisconnected = errors.New("浏览器连接意外中断")

func browserClose(err error) error {
	switch websocket.CloseStatus(err) {
	case websocket.StatusNormalClosure, websocket.StatusGoingAway, websocket.StatusNoStatusRcvd:
		return nil
	default:
		return errBrowserDisconnected
	}
}

func (a *App) terminal(w http.ResponseWriter, r *http.Request, u Actor) error {
	a.jobs.Add(1)
	defer a.jobs.Done()
	ws, e := websocket.Accept(w, r, nil)
	if e != nil {
		return nil
	}
	ws.SetReadLimit(256 * 1024)
	cols, _ := strconv.Atoi(r.URL.Query().Get("cols"))
	rows, _ := strconv.Atoi(r.URL.Query().Get("rows"))
	cols, rows = dimensions(cols, rows)
	h, id, e := a.startTerminal(u, r.PathValue("id"), cols, rows)
	ctx, cancel := context.WithCancelCause(u.Session.ctx)
	defer cancel(nil)
	if h.Workspace != nil && h.Workspace.Expires > 0 {
		var end context.CancelFunc
		ctx, end = context.WithDeadline(ctx, time.UnixMilli(h.Workspace.Expires))
		defer end()
	}
	// Send the normal close frame before canceling the reader. Otherwise
	// cancellation tears down the socket even on a clean shell exit.
	defer ws.Close(websocket.StatusNormalClosure, "session ended")
	write := func(t websocket.MessageType, b []byte) error {
		timeout, stop := context.WithTimeout(ctx, 10*time.Second)
		defer stop()
		return ws.Write(timeout, t, b)
	}
	status := func(state, msg string) {
		_ = write(websocket.MessageText, jsonBytes(map[string]string{"state": state, "message": msg}))
	}
	if e != nil {
		status("error", message(e))
		return nil
	}
	state, msg := "failed", "无法启动远端终端"
	opened := false
	var exitCode *int
	tag := randomID(18)
	audit := streamAudit{a: a, u: u, h: h, id: id, start: time.Now(), prefix: []byte("\x1b]777;" + tag + ";")}
	remote := h.ID != "cloud" && h.Workspace == nil
	var gate shellGate
	if remote {
		audit.gate = &gate
	}
	defer func() {
		if !opened && ctx.Err() != nil {
			state, msg = interruptedConnection(ctx)
		} else if state == "success" && exitCode == nil {
			switch context.Cause(ctx) {
			case errBrowserDisconnected:
				state, msg = "interrupted", errBrowserDisconnected.Error()
			case context.DeadlineExceeded:
				state, msg = "interrupted", "登录会话或临时空间已到期"
			}
		}
		var commandErr error
		if audit.current != 0 && exitCode != nil {
			commandErr = a.finish(audit.current, state, "", exitCode, nil)
		} else if audit.current != 0 {
			commandErr = a.finish(audit.current, "interrupted", "终端已关闭，未收到退出码", nil, nil)
		}
		if audit.truncated {
			msg += " · 仅保留前 8 MiB 终端输出"
		}
		if err := audit.flush(); err != nil || commandErr != nil {
			state, msg = "failed", "保存终端审计失败"
		}
		if err := a.finish(id, state, msg, exitCode, nil); err != nil {
			state, msg = "failed", "保存终端审计失败"
		}
		if state != "success" {
			status("error", msg)
		} else {
			status("closed", "终端连接已结束")
		}
	}()
	// WebSocket close frames are only processed while reading. Start the
	// reader before dialing so a closed tab also cancels a slow handshake.
	type packet struct {
		kind websocket.MessageType
		data []byte
	}
	incoming := make(chan packet, 4)
	go func() {
		for {
			typ, data, err := ws.Read(ctx)
			if err != nil {
				cancel(browserClose(err))
				return
			}
			if remote && typ == websocket.MessageBinary {
				gate.reset()
			}
			select {
			case incoming <- packet{typ, data}:
			case <-ctx.Done():
				return
			}
		}
	}()
	c, e := a.loginSSH(ctx, u, h, id)
	if e != nil {
		msg = message(e)
		return nil
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	handshake := time.AfterFunc(20*time.Second, func() { c.Close() })
	defer handshake.Stop()
	session, e := c.NewSession()
	if e != nil {
		return nil
	}
	defer session.Close()
	input, e := session.StdinPipe()
	if e != nil {
		return nil
	}
	if e = session.RequestPty("xterm-256color", rows, cols, ssh.TerminalModes{ssh.ECHO: 1}); e != nil {
		return nil
	}
	rd, wr := io.Pipe()
	defer rd.Close()
	defer wr.Close()
	session.Stdout = wr
	session.Stderr = wr
	if e = session.Start(bashCommand(tag, remote)); e != nil {
		return nil
	}
	handshake.Stop()
	opened = true
	open := object{"state": "open", "message": strconv.FormatInt(id, 10)}
	if remote {
		// A public audit number alone cannot stand in for a tab from
		// this window. This handle only travels on the original socket.
		handle := randomID(18)
		u.Session.terminals.Store(id, connectedTerminal{h.ID, handle, ctx})
		defer u.Session.terminals.Delete(id)
		open["connection"] = handle
	}
	if write(websocket.MessageText, jsonBytes(open)) != nil {
		cancel(errBrowserDisconnected)
		return nil
	}
	state, msg = "success", "终端已关闭"
	latency := make(chan latencySample, 1)
	var statsRequests chan statsRequest
	var statsResults chan terminalStats
	if remote {
		statsRequests = make(chan statsRequest, 1)
		statsResults = make(chan terminalStats, 1)
		go watchTerminalStats(ctx, c, statsRequests, statsResults)
	}
	exited := make(chan error, 1)
	go func() { exited <- session.Wait(); wr.Close() }()
	go func() {
		defer cancel(nil)
		var probe sshLatencyProbe
		for {
			var p packet
			select {
			case p = <-incoming:
			case <-ctx.Done():
				return
			}
			if p.kind == websocket.MessageBinary {
				if remote {
					gate.reset()
				}
				if _, err := input.Write(p.data); err != nil {
					return
				}
				continue
			}
			var control struct {
				Cols, Rows int
				Latency    bool
				Stats      bool
				Probe      uint64
				Batch      *terminalSend
			}
			if json.Unmarshal(p.data, &control) != nil {
				continue
			}
			if req := control.Batch; req != nil {
				msg, err := a.sendTerminalLine(ctx, u.Session, &gate, input, tag, id, *req)
				if err != nil || write(websocket.MessageText, jsonBytes(object{
					"state": "batch", "prompt": req.Prompt, "message": msg,
				})) != nil {
					return
				}
				continue
			}
			if control.Latency || control.Stats {
				if remote && control.Latency {
					probe.start(ctx, c, control.Probe, latency)
				}
				if remote && control.Stats {
					select {
					case statsRequests <- statsRequest{control.Probe, time.Now()}:
					default:
					}
				}
				continue
			}
			width, height := dimensions(control.Cols, control.Rows)
			if session.WindowChange(height, width) != nil {
				return
			}
		}
	}()
	go func() {
		tick := time.NewTicker(25 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				ping, stop := context.WithTimeout(ctx, 10*time.Second)
				err := ws.Ping(ping)
				stop()
				if err != nil {
					cancel(browserClose(err))
					return
				}
			}
		}
	}()
	chunks := make(chan []byte)
	go func() {
		defer close(chunks)
		for {
			b := make([]byte, 32*1024)
			n, e := rd.Read(b)
			if n > 0 {
				select {
				case chunks <- b[:n]:
				case <-ctx.Done():
					return
				}
			}
			if e != nil {
				return
			}
		}
	}()
	var lastPrompt string
	tick := time.NewTicker(350 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case sample := <-latency:
			_ = write(websocket.MessageText, jsonBytes(object{"state": "latency", "probe": sample.probe, "ms": sample.ms}))
		case v := <-statsResults:
			_ = write(websocket.MessageText, jsonBytes(object{
				"state": "stats", "probe": v.probe, "cpu": v.cpu,
				"total_kib": v.totalKiB, "available_kib": v.availableKiB,
			}))
		case <-tick.C:
			if e = audit.flush(); e != nil {
				state, msg = "failed", "审计存储失败，已断开"
				return nil
			}
		case b, ok := <-chunks:
			tracked, limited := audit.tracked, audit.truncated
			out, err := audit.feed(b)
			if audit.tracked && !tracked {
				status("audit", "bash")
			}
			if audit.truncated && !limited {
				status("limit", "此会话的输出回放已达 8 MiB 上限")
			}
			if err != nil {
				state, msg = "failed", "审计写入失败，已断开"
				return nil
			}
			if remote {
				prompt := gate.current()
				if lastPrompt != prompt {
					status("prompt", prompt)
					lastPrompt = prompt
				}
			}
			if len(out) > 0 {
				if err := write(websocket.MessageBinary, out); err != nil {
					cancel(browserClose(err))
					return nil
				}
			}
			if !ok {
				// Drain stdout/stderr (including all audit markers) before
				// using the SSH status. A browser disconnect has no status.
				select {
				case err := <-exited:
					if ctx.Err() == nil {
						state, msg, exitCode = sshExit(err)
						if state == "success" {
							msg = "终端已退出"
						} else if exitCode != nil {
							msg = "终端已退出，" + msg
						}
					}
				case <-ctx.Done():
				}
				return nil
			}
		}
	}
}
