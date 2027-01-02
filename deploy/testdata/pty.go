// Run after setup from either Docker test. Read the fixture password from stdin.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	port := flag.Uint("port", 8443, "HTTPS origin port inside the standalone fixture")
	user := flag.String("username", "", "optional fixture administrator")
	outputOnly := flag.Bool("output-only", false, "expect playback without Bash command tracking")
	flag.Parse()
	addr, err := netip.ParseAddrPort(flag.Arg(0))
	if err != nil || addr.Addr().String() != "127.0.0.1" || addr.Port() == 0 || flag.NArg() > 2 {
		log.Fatal("usage: pty [-port 8444] [-username root] 127.0.0.1:PORT [server.pem]")
	}
	origin := "http://" + addr.String()
	transport := &http.Transport{}
	if flag.NArg() == 2 {
		// Preserve the configured Host/Origin while dialing Docker's random port.
		origin = fmt.Sprintf("https://127.0.0.1:%d", *port)
		cert, err := os.ReadFile(flag.Arg(1))
		check(err)
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(cert) {
			log.Fatal("invalid fixture certificate")
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: pool}
		transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, addr.String())
		}
	}
	jar, err := cookiejar.New(nil)
	check(err)
	client := &http.Client{Jar: jar, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	api := func(method, path string, body io.Reader, result any) {
		req, err := http.NewRequestWithContext(ctx, method, origin+"/api/"+path, body)
		check(err)
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		check(err)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			log.Fatalf("%s: %s", path, resp.Status)
		}
		check(json.NewDecoder(resp.Body).Decode(result))
	}
	password, err := io.ReadAll(os.Stdin)
	check(err)
	login, err := json.Marshal(map[string]string{"username": *user, "password": strings.TrimRight(string(password), "\r\n")})
	check(err)
	var result struct{ OK bool }
	api("POST", "login", bytes.NewReader(login), &result)
	if !result.OK {
		log.Fatal("fixture login failed")
	}
	conn, _, err := websocket.Dial(ctx, origin+"/api/terminal/cloud?cols=108&rows=22",
		&websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Origin": {origin}}})
	check(err)
	defer conn.CloseNow()
	id := exercise(ctx, conn, *outputOnly)

	var events []struct {
		ID, Parent          int64
		Kind, State, Detail string
		Code                *int
	}
	api("GET", "events?target=cloud", nil, &events)
	var commands []string
	var terminal bool
	for _, e := range events {
		switch {
		case e.Kind == "terminal" && e.ID == id:
			terminal = true
		case e.Kind == "command" && e.Parent == id:
			commands = append(commands, e.Detail)
		default:
			continue
		}
		if e.State != "success" || e.Code == nil || *e.Code != 0 {
			log.Fatalf("%s event %d did not exit successfully", e.Kind, e.ID)
		}
	}
	if *outputOnly {
		var frames []struct{ Data []byte }
		api("GET", "recordings/"+strconv.FormatInt(id, 10), nil, &frames)
		var recording bytes.Buffer
		for _, frame := range frames {
			recording.Write(frame.Data)
		}
		if !terminal || len(commands) != 0 || !bytes.Contains(recording.Bytes(), []byte("playback-ok")) {
			log.Fatal("expected only a playable terminal recording")
		}
		fmt.Println("Output-only terminal status and recording passed.")
		return
	}
	// Keys sent to Vim and top must not turn into separate Bash commands.
	if !terminal || !slices.Equal(commands, []string{"exit", "top", edit, probe}) {
		log.Fatalf("unexpected audit for terminal %d (%d commands)", id, len(commands))
	}
	fmt.Println("WebSocket PTY, prompt boundary, interactive Vim and top, exit and Bash audit passed.")
}

// The echoed command cannot contain the output marker. printf omits the LF.
const probe = "declare -p BASH_COMPLETION_VERSINFO >/dev/null && stty size && printf %s%s pty -ok"
const edit = `f=$(mktemp .vim.XXXXXX) && vim -c 'echo "vim" . "-ready"' "$f" && grep -qx edited "$f" && rm "$f"`

func exercise(ctx context.Context, conn *websocket.Conn, outputOnly bool) int64 {
	var pending []byte
	var id int64
	var audited, closed bool
	expect := func(want string) {
		for {
			// Consume only through this match, even when the next prompt is in the same frame.
			if want != "" {
				if i := bytes.Index(pending, []byte(want)); i >= 0 {
					pending = pending[i+len(want):]
					return
				}
			}
			kind, b, err := conn.Read(ctx)
			if want == "" && closed && websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return
			}
			if err != nil {
				log.Fatalf("waiting for %q (closed=%t): %v", want, closed, err)
			}
			if kind == websocket.MessageBinary {
				pending = append(pending, b...)
				continue
			}
			var status struct{ State, Message string }
			check(json.Unmarshal(b, &status))
			switch status.State {
			case "open":
				id, err = strconv.ParseInt(status.Message, 10, 64)
				check(err)
			case "audit":
				audited = status.Message == "bash"
			case "closed":
				closed = true
			default:
				log.Fatalf("unexpected terminal status %q", status.State)
			}
		}
	}
	send := func(s string) { check(conn.Write(ctx, websocket.MessageBinary, []byte(s))) }
	expect("$ ")
	if id <= 0 || audited == outputOnly {
		log.Fatal("missing terminal ID or unexpected Bash audit state")
	}
	if outputOnly {
		send("printf '%s%s\\n' playback -ok\r")
		expect("playback-ok\r\n")
		expect("$ ")
		send("exit\r")
		expect("")
		return id
	}
	send(probe + "\r")
	expect("22 108\r\npty-ok\r\n")
	expect("$ ")
	send(edit + "\r")
	expect("vim-ready")
	send("iedited\x1b:wq\r")
	expect("$ ")
	send("top\r")
	expect("COMMAND")
	send("q")
	expect("$ ")
	send("exit\r")
	expect("")
	return id
}
