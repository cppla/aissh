package main

import (
	"context"
	"io"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Install only in audited SSH Bash sessions. A normal prompt creates an
// opportunity to send, not permission to assume Readline is empty. A private
// key binding checks the actual edit buffer immediately before dispatch.
// Neither the probe nor the command is evaluated by a shell helper.
const batchBash = `
if [[ -t 0 && -o emacs && ${PS0-} == *'__aissh_pre'* && ${PROMPT_COMMAND-} == *'__aissh_post'* ]] &&
   builtin bind -x '"\e[777;TAG~":__aissh_check' 2>/dev/null; then
  __aissh_check() {
    if [[ ${READLINE_LINE-unset} == "" && ${READLINE_POINT-} == 0 &&
          ${PS0-} == *'__aissh_pre'* && ${PROMPT_COMMAND-} == *'__aissh_post'* && -o history && -o emacs ]] && shopt -q promptvars; then
      builtin printf '\033]777;TAG;check;empty\007'
    else
      builtin printf '\033]777;TAG;check;busy\007'
    fi
  }
  __aissh_prompt() {
    local rc=$?
    if [[ -o emacs && -o history && ${PS0-} == *'__aissh_pre'* && ${PROMPT_COMMAND-} == *'__aissh_post'* ]] && shopt -q promptvars; then
      builtin printf '\033]777;TAG;prompt;bash\007'
    fi
    return "$rc"
  }
  if (( BASH_VERSINFO[0] > 5 || (BASH_VERSINFO[0] == 5 && BASH_VERSINFO[1] >= 1) )); then
    PROMPT_COMMAND+=(__aissh_prompt)
  else
    PROMPT_COMMAND+=$'\n__aissh_prompt'
  fi
fi
`

type terminalSend struct {
	batchTarget
	Prompt  string `json:"prompt"`
	Command string `json:"command"`
}

// Shared only by the two halves of one authenticated terminal. A ticket is
// valid for one exact idle prompt and is consumed even on a refused send.
type shellGate struct {
	mu      sync.Mutex
	ticket  string
	waiting chan bool
}

func (g *shellGate) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.clear()
}

func (g *shellGate) clear() {
	g.ticket = ""
	if g.waiting != nil {
		close(g.waiting)
		g.waiting = nil
	}
}

func (g *shellGate) prompt() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.clear()
	g.ticket = randomID(12)
}

func (g *shellGate) current() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ticket
}

func (g *shellGate) answer(empty bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.waiting != nil {
		select {
		case g.waiting <- empty:
		default:
		}
	}
}

func (g *shellGate) begin(ticket string) chan bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if ticket == "" || g.ticket != ticket {
		return nil
	}
	g.ticket = ""
	g.waiting = make(chan bool, 1)
	return g.waiting
}

func (g *shellGate) consume(waiting chan bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.waiting != waiting {
		return false
	}
	g.clear()
	return true
}

func validTerminalLine(cmd string) bool {
	return len(cmd) <= 16384 && strings.TrimSpace(cmd) != "" && !strings.Contains(cmd, "••••••") &&
		!strings.ContainsAny(cmd, "!\u2028\u2029") &&
		strings.IndexFunc(cmd, func(c rune) bool { return unicode.Is(unicode.C, c) }) == -1
}

// Called by the socket's sole SSH input writer. Never queue the command for
// a later prompt, retry a partial write, or treat a write as a successful exit.
func (a *App) sendTerminalLine(ctx context.Context, login *session, gate *shellGate, input io.Writer,
	tag string, id int64, req terminalSend) (string, error) {
	const changed = "终端状态已变化，请重新选择。"
	if ctx.Err() != nil || req.Terminal != id || !req.connected(login) || !validTerminalLine(req.Command) {
		return "目标或命令不符合发送条件。", nil
	}
	waiting := gate.begin(req.Prompt)
	if waiting == nil {
		return changed, nil
	}
	defer gate.consume(waiting)
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := io.WriteString(input, "\x1b[777;"+tag+"~"); err != nil {
		return "", err
	}
	select {
	case empty := <-waiting:
		if !empty {
			return "无法确认命令行为空，请检查原终端。", nil
		}
	case <-probe.Done():
		return "未收到空闲确认，请检查原终端。", nil
	}
	if _, err := req.host(probe, a.db); err != nil {
		return "未能核对主机，请刷新后重新选择。", nil
	}
	if !gate.consume(waiting) || probe.Err() != nil || !req.connected(login) {
		return changed, nil
	}
	_, err := io.WriteString(input, req.Command+"\r")
	return "", err
}
