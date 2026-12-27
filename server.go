package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed web
var web embed.FS

type apiError struct {
	status int
	msg    string
}

func (e apiError) Error() string    { return e.msg }
func fail(code int, s string) error { return apiError{code, s} }
func message(e error) string {
	var ae apiError
	if errors.As(e, &ae) {
		return ae.msg
	}
	return "服务内部错误"
}
func decode(w http.ResponseWriter, r *http.Request, out any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(out); e != nil || d.Decode(&struct{}{}) != io.EOF {
		return fail(400, "请求内容错误或过长")
	}
	return nil
}
func reply(w http.ResponseWriter, data any) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	return json.NewEncoder(w).Encode(data)
}
func writeError(w http.ResponseWriter, e error) {
	var ae apiError
	if !errors.As(e, &ae) {
		log.Printf("request failed: %v", e)
		ae = apiError{500, "服务内部错误"}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(ae.status)
	_ = reply(w, map[string]string{"error": ae.msg})
}

type endpoint func(http.ResponseWriter, *http.Request, Actor) error

func (a *App) wrap(admin bool, fn endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, e := a.authenticate(r)
		if e == nil && admin && !u.Admin {
			e = fail(403, "仅允许管理员网页登录")
		}
		if e == nil {
			e = fn(w, r, u)
		}
		if e != nil {
			writeError(w, e)
		}
	}
}
func (a *App) router() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/session", func(w http.ResponseWriter, r *http.Request) {
		p, e := a.password()
		if e != nil {
			writeError(w, e)
			return
		}
		u, _ := a.authenticate(r)
		result := object{"loggedIn": u.Admin, "setup": len(p) == 0, "standalone": a.standalone, "usernameRequired": a.adminName != ""}
		if u.Admin {
			result["username"] = a.adminName
		}
		_ = reply(w, result)
	})
	m.HandleFunc("POST /api/login", func(w http.ResponseWriter, r *http.Request) {
		if e := a.signIn(w, r); e != nil {
			writeError(w, e)
		}
	})
	admin := func(path string, fn endpoint) { m.HandleFunc(path, a.wrap(true, fn)) }
	authenticated := func(path string, fn endpoint) { m.HandleFunc(path, a.wrap(false, fn)) }
	admin("POST /api/logout", a.signOut)
	admin("POST /api/password", a.changePassword)
	admin("GET /api/tokens", a.tokens)
	admin("POST /api/tokens", a.tokens)
	admin("DELETE /api/tokens/{id}", a.tokens)
	authenticated("GET /api/hosts", func(w http.ResponseWriter, r *http.Request, u Actor) error {
		h, e := a.hosts(u)
		if e != nil {
			return e
		}
		return reply(w, h)
	})
	admin("POST /api/hosts", a.saveHost)
	admin("POST /api/hosts/fingerprint", a.saveHost)
	admin("DELETE /api/hosts/{id}", a.removeHost)
	admin("GET /api/workspaces", a.listWorkspaces)
	admin("POST /api/workspaces", a.createWorkspace)
	admin("POST /api/workspaces/{id}/{action}", a.workspaceAction)
	admin("DELETE /api/workspaces/{id}", a.workspaceAction)
	admin("GET /api/terminal/{id}", a.terminal)
	authenticated("POST /api/tasks", a.submit)
	authenticated("POST /api/tasks/{id}/{action}", a.taskAction)
	list := func(w http.ResponseWriter, r *http.Request, u Actor) error {
		q := r.URL.Query()
		kind := q.Get("kind")
		if r.URL.Path == "/api/tasks" {
			kind = "task"
		}
		before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
		events, e := a.events(u, kind, q.Get("q"), q.Get("state"), q.Get("target"), before)
		if e != nil {
			return e
		}
		return reply(w, events)
	}
	admin("GET /api/events", list)
	admin("GET /api/export", a.exportLogs)
	authenticated("GET /api/tasks", list)
	single := func(w http.ResponseWriter, r *http.Request, u Actor) error {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		v, e := a.getEvent(u, id, true)
		if e != nil {
			return e
		}
		if strings.HasPrefix(r.URL.Path, "/api/tasks/") && v.Kind != "task" {
			return fail(404, "找不到任务")
		}
		var review string
		if u.Admin && v.State == "pending" {
			review, e = a.taskCommand(id)
			if e != nil {
				return e
			}
		}
		return reply(w, struct {
			Event
			Review string `json:"review,omitempty"`
		}{v, review})
	}
	authenticated("GET /api/tasks/{id}", single)
	admin("GET /api/events/{id}", single)
	admin("GET /api/recordings/{id}", func(w http.ResponseWriter, r *http.Request, u Actor) error {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		return a.recording(w, id)
	})
	admin("GET /api/counts", func(w http.ResponseWriter, r *http.Request, u Actor) error {
		var pending, running int
		e := a.db.QueryRow("SELECT count(*) FILTER(WHERE state='pending'),count(*) FILTER(WHERE state IN ('queued','running','canceling')) FROM events WHERE kind='task'").Scan(&pending, &running)
		if e != nil {
			return e
		}
		return reply(w, map[string]int{"pending": pending, "running": running})
	})
	m.HandleFunc("GET /api/", func(w http.ResponseWriter, r *http.Request) { writeError(w, fail(404, "接口不存在")) })
	static, _ := fs.Sub(web, "web")
	files := http.FileServerFS(static)
	m.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if r.URL.Path == "/healthz" && r.Method == "GET" {
			w.Write([]byte("ok\n"))
			return
		}
		expected := a.origin
		if expected == "" {
			if !loopback(r.Host) {
				writeError(w, fail(403, "远程访问需要配置 AISSH_ORIGIN 和 HTTPS"))
				return
			}
			expected = "http://" + r.Host
		} else if expected != "https://"+r.Host {
			writeError(w, fail(403, "请求域名与 AISSH_ORIGIN 不匹配"))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			origin := r.Header.Get("Origin")
			if origin != "" && origin != expected || strings.HasPrefix(r.URL.Path, "/api/terminal/") && origin != expected {
				writeError(w, fail(403, "来源不匹配"))
				return
			}
			if r.Method != "GET" && r.Method != "HEAD" {
				if origin == "" && r.Header.Get("Authorization") == "" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
					writeError(w, fail(403, "需要同源 JSON 请求或访问令牌"))
					return
				}
			}
		}
		m.ServeHTTP(w, r)
	})
}
func loopback(host string) bool {
	if name, _, e := net.SplitHostPort(host); e == nil {
		host = name
	}
	return host == "localhost" || net.ParseIP(strings.Trim(host, "[]")).IsLoopback()
}
func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
func serve(dir string) error {
	// SQLite also creates auxiliary WAL files in this directory.
	syscall.Umask(0077)
	addr := env("AISSH_LISTEN", "127.0.0.1:8022")
	origin := strings.TrimRight(os.Getenv("AISSH_ORIGIN"), "/")
	if origin != "" {
		u, e := url.Parse(origin)
		if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("AISSH_ORIGIN 应为 https://ssh.example.com")
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "service.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("数据目录已被使用或无法锁定: %w", err)
	}
	logDir := env("AISSH_LOG_DIR", filepath.Join(dir, "logs"))
	closeLog, e := serviceLog(logDir, "aissh.log")
	if e != nil {
		return e
	}
	defer closeLog()
	standalone := os.Getenv("AISSH_STANDALONE") == "1"
	var input workerInput
	var https net.Listener
	s := &http.Server{Addr: addr, ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 16384}
	listen := s.ListenAndServe
	if standalone {
		if e := json.NewDecoder(io.LimitReader(os.Stdin, 4<<20)).Decode(&input); e != nil {
			return errors.New("无法读取 HTTPS 启动配置")
		}
		if s.TLSConfig, e = directTLS(origin, input.TLS); e != nil {
			return e
		}
		sock := os.NewFile(3, "https-80")
		https, e = net.FileListener(sock)
		_ = sock.Close()
		if e != nil {
			return e
		}
		defer https.Close()
		// Bind both sockets before starting either ServeTLS loop. The
		// original port remains available to existing 8443 deployments.
		legacy, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		defer legacy.Close()
		listen = func() error { return s.ServeTLS(legacy, "", "") }
	}
	a, e := newAppWithAdmin(dir, origin, input.Admin)
	if e != nil {
		return e
	}
	defer a.db.Close()
	drain, e := a.auditWriter(logDir)
	if e != nil {
		return e
	}
	defer drain()
	a.standalone = standalone
	if a.standalone {
		a.channels = standaloneChannels
	}
	if e = a.loadCloud(os.Getenv("AISSH_CLOUD_DIR"), env("AISSH_CLOUD_ADDR", "cloud:2222")); e != nil {
		return e
	}
	s.Handler = a.router()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if path := os.Getenv("AISSH_MANAGER_SOCKET"); path != "" {
		a.manager = localManager{socketClient(path)}
		a.jobs.Go(func() { a.monitorWorkspaces(ctx) })
	}
	done := make(chan error, 2)
	if https != nil {
		log.Printf("AiSSH HTTPS listening on %s and %s", https.Addr(), addr)
		go func() { done <- s.ServeTLS(https, "", "") }()
	} else {
		log.Printf("AiSSH listening on %s", addr)
	}
	go func() { done <- listen() }()
	select {
	case e = <-done:
		stop()
	case <-ctx.Done():
	}
	deadline, end := context.WithTimeout(context.Background(), 6*time.Second)
	defer end()
	_ = s.Shutdown(deadline)
	a.authMu.Lock()
	for _, v := range a.sessions {
		v.stop()
	}
	a.authMu.Unlock()
	a.tasksMu.Lock()
	for _, cancel := range a.running {
		cancel()
	}
	a.tasksMu.Unlock()
	a.jobs.Wait()
	return e
}
func main() {
	var e error
	dir := env("AISSH_DATA", "data")
	args := os.Args[1:]
	if len(args) == 0 {
		usage()
		return
	}
	switch args[0] {
	case "standalone":
		e = standalone()
	case "cloud":
		// Replace the launcher so sshd receives container stop signals directly.
		if len(args) != 1 || os.Geteuid() != 0 {
			e = errors.New("cloud 仅用于启动 CloudShell 容器，请通过 Docker Compose 运行")
		} else {
			e = syscall.Exec("/bin/sh", []string{"sh", "/usr/local/bin/cloud-entry"}, os.Environ())
		}
	case "manager":
		e = serveManager()
	case "manager-health":
		e = managerHealth()
	case "serve":
		e = serve(dir)
	case "setup-code":
		if _, err := os.Stat("/run/aissh/standalone"); err == nil {
			dir = "/config/data"
		}
		var b []byte
		if b, e = os.ReadFile(filepath.Join(dir, "setup-code")); e == nil {
			fmt.Print(string(b))
		} else {
			e = errors.New("尚未启动服务或初始化已完成")
		}
	default:
		e = command(args)
	}
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}

// Export matching events in bounded pages so slow downloads do not lock SQLite.
// Credentials, pending command bodies and binary recordings are excluded.
func (a *App) exportLogs(w http.ResponseWriter, r *http.Request, u Actor) error {
	q := r.URL.Query()
	var before int64
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=aissh-"+time.Now().UTC().Format("20060102-150405")+".jsonl")
	enc := json.NewEncoder(w)
	for {
		rows, e := a.events(u, q.Get("kind"), q.Get("q"), q.Get("state"), q.Get("target"), before)
		if e != nil {
			return e
		}
		for _, v := range rows {
			if e = enc.Encode(v); e != nil {
				return e
			}
		}
		if len(rows) < 50 {
			break
		}
		before = rows[len(rows)-1].ID
	}
	return a.record(u, "access", Host{}, "导出审计记录", "success", 0)
}
