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
	"sync"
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

// Defer the returned function for error paths and call it explicitly
// before writing a successful response. A slow client must never hold a
// lock needed for unrelated logins, task dispatch or workspace maintenance.
func lockUntilReply(mu *sync.Mutex) func() {
	mu.Lock()
	return sync.OnceFunc(mu.Unlock)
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

func requestError(w http.ResponseWriter, r *http.Request, err error) {
	// A canceled database read has no client waiting for an error response.
	if err != nil && !errors.Is(err, r.Context().Err()) {
		writeError(w, err)
	}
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
		requestError(w, r, e)
	}
}
func (a *App) router() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/session", func(w http.ResponseWriter, r *http.Request) {
		p, e := a.password(r.Context())
		if e != nil {
			requestError(w, r, e)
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
		requestError(w, r, a.signIn(w, r))
	})
	m.HandleFunc("GET /api/doctor", func(w http.ResponseWriter, r *http.Request) {
		requestError(w, r, a.doctorStatus(w, r))
	})
	admin := func(path string, fn endpoint) { m.HandleFunc(path, a.wrap(true, fn)) }
	authenticated := func(path string, fn endpoint) { m.HandleFunc(path, a.wrap(false, fn)) }
	admin("POST /api/logout", a.signOut)
	admin("POST /api/password", a.changePassword)
	admin("GET /api/settings/history", a.historySettings)
	admin("PUT /api/settings/history", a.historySettings)
	admin("GET /api/tokens", a.tokens)
	admin("POST /api/tokens", a.tokens)
	admin("DELETE /api/tokens/{id}", a.tokens)
	authenticated("GET /api/hosts", func(w http.ResponseWriter, r *http.Request, u Actor) error {
		h, e := a.hosts(r.Context(), u)
		if e != nil {
			return e
		}
		return reply(w, h)
	})
	admin("POST /api/hosts", a.saveHost)
	admin("POST /api/hosts/fingerprint", a.saveHost)
	admin("PUT /api/hosts/{id}/note", a.saveHostNote)
	admin("PUT /api/hosts/{id}/pin", a.pinHost)
	admin("DELETE /api/hosts/{id}", a.removeHost)
	admin("GET /api/workspaces", a.listWorkspaces)
	admin("POST /api/workspaces", a.createWorkspace)
	admin("POST /api/workspaces/{id}/{action}", a.workspaceAction)
	admin("DELETE /api/workspaces/{id}", a.workspaceAction)
	admin("GET /api/terminal/{id}", a.terminal)
	admin("POST /api/batches", a.submitBatch)
	admin("GET /api/batches/{request}", a.batchStatus)
	authenticated("POST /api/tasks", a.submit)
	authenticated("POST /api/tasks/{id}/{action}", a.taskAction)
	list := func(w http.ResponseWriter, r *http.Request, u Actor) error {
		q := r.URL.Query()
		if r.URL.Path == "/api/tasks" {
			q.Set("kind", "task")
			q.Del("initiator")
			q.Del("favorites")
		}
		filter, err := parseEventFilter(q)
		if err != nil {
			return err
		}
		// A star change can belong to any loaded page. Check a single audit
		// summary against the current filters without reading command output.
		if r.URL.Path == "/api/events" && q.Has("id") {
			filter.id, err = strconv.ParseInt(q.Get("id"), 10, 64)
			if err != nil || filter.id <= 0 || len(q["id"]) != 1 {
				return fail(400, "无效的记录编号")
			}
		}
		var before int64
		if cursor := q.Get("before"); cursor != "" {
			before, err = strconv.ParseInt(cursor, 10, 64)
			if err != nil || before < 0 {
				return fail(400, "无效的分页位置")
			}
		}
		events, err := a.listEvents(r.Context(), u, filter, before)
		if err != nil {
			return err
		}
		return reply(w, events)
	}
	admin("GET /api/events", list)
	admin("PUT /api/events/{id}/favorite", a.favoriteCommand)
	admin("GET /api/export", a.exportLogs)
	authenticated("GET /api/tasks", list)
	single := func(w http.ResponseWriter, r *http.Request, u Actor) error {
		id, err := eventID(r)
		if err != nil {
			return err
		}
		v, e := a.getEvent(r.Context(), u, id, true)
		if e != nil {
			return e
		}
		if strings.HasPrefix(r.URL.Path, "/api/tasks/") {
			if v.Kind != "task" {
				return fail(404, "找不到任务")
			}
			query := r.URL.Query()
			if query.Has("tail") || query.Has("before") {
				lines, err := strconv.Atoi(query.Get("tail"))
				if err != nil || len(query["tail"]) != 1 || query.Has("offset") {
					return fail(400, "请单独指定尾部行数")
				}
				var before int
				if query.Has("before") {
					before, err = strconv.Atoi(query.Get("before"))
					if err != nil || len(query["before"]) != 1 || before <= 0 {
						return fail(400, "无效的输出位置，请使用上一页的 offset")
					}
				}
				page, err := tailPage(v, lines, before)
				if err != nil {
					return err
				}
				return reply(w, page)
			}
			if values, ok := query["offset"]; ok {
				offset, err := strconv.Atoi(values[0])
				if err != nil || len(values) != 1 {
					return fail(400, "无效的输出位置，请使用上页的 next_offset")
				}
				page, err := outputPage(v, offset)
				if err != nil {
					return err
				}
				return reply(w, page)
			}
		}
		return reply(w, struct {
			Event
			Review        string `json:"review,omitempty"`
			MiddleOmitted bool   `json:"middle_omitted,omitempty"`
		}{Event: v, Review: v.review, MiddleOmitted: strings.Contains(v.Output, outputGap)})
	}
	authenticated("GET /api/tasks/{id}", single)
	admin("GET /api/events/{id}", single)
	admin("GET /api/recordings/{id}", func(w http.ResponseWriter, r *http.Request, u Actor) error {
		id, err := eventID(r)
		if err != nil {
			return err
		}
		var offset int
		if values, ok := r.URL.Query()["offset"]; ok {
			offset, err = strconv.Atoi(values[0])
			if err != nil || offset < 0 || len(values) != 1 {
				return fail(400, "无效的回放起始位置")
			}
		}
		return a.recording(r.Context(), w, id, offset)
	})
	admin("GET /api/counts", func(w http.ResponseWriter, r *http.Request, u Actor) error {
		var pending, running int
		// Restrict the index range before aggregating. Every open browser
		// polls this endpoint, even when all historical tasks are complete.
		e := a.db.QueryRowContext(r.Context(), `SELECT count(*) FILTER(WHERE state='pending'), count(*) FILTER(WHERE state!='pending')
			FROM events WHERE kind='task' AND state IN ('pending','queued','running','canceling')`).Scan(&pending, &running)
		if e != nil {
			return e
		}
		result := object{"pending": pending, "running": running}
		// Share the notice with the existing admin poll. No extra database
		// reads or new timers are needed in an otherwise idle browser.
		if cleanup := a.lastCleanup.Load(); cleanup != nil {
			result["cleanup"] = cleanup
		}
		// Keep paginated lists live without reloading earlier pages or
		// downloading task output just to check a status.
		if watch := r.URL.Query().Get("watch"); watch != "" {
			var ids []int64
			if len(watch) > 4200 || json.Unmarshal([]byte(watch), &ids) != nil || len(ids) == 0 || len(ids) > 200 {
				return fail(400, "每次可查询 1 至 200 条记录的状态")
			}
			for _, id := range ids {
				if id <= 0 {
					return fail(400, "无效的记录编号")
				}
			}
			rows, err := a.db.QueryContext(r.Context(), "SELECT id,updated,state,code FROM events WHERE id IN (SELECT value FROM json_each(?))", string(jsonBytes(ids)))
			if err != nil {
				return err
			}
			defer rows.Close()
			states := make([]object, 0, len(ids))
			for rows.Next() {
				var v Event
				if err = rows.Scan(&v.ID, &v.Updated, &v.State, &v.Code); err != nil {
					return err
				}
				states = append(states, object{"id": v.ID, "updated": v.Updated, "state": v.State, "code": v.Code})
			}
			if err = rows.Err(); err != nil {
				return err
			}
			result["states"] = states
		}
		return reply(w, result)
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
	// Only the outside handler exposes the MCP transport. The in-process
	// tools receive the API mux, never the transport itself.
	mcpHandler := a.mcpHandler(m)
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
		} else if !sameOrigin(expected, "https://"+r.Host) {
			writeError(w, fail(403, "请求域名与 AISSH_ORIGIN 不匹配"))
			return
		}
		if r.URL.Path == "/mcp" {
			if a.authorizeMCP(w, r, expected) {
				mcpHandler.ServeHTTP(mcpResponseWriter{w}, r)
			}
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			origin := r.Header.Get("Origin")
			if (origin != "" || strings.HasPrefix(r.URL.Path, "/api/terminal/")) && !sameOrigin(expected, origin) {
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

func eventID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, fail(400, "无效的记录编号")
	}
	return id, nil
}

// Browsers lowercase the hostname and omit the default HTTPS port.
func sameOrigin(expected, actual string) bool {
	const https = "https://"
	if expected == actual || !strings.HasPrefix(expected, https) || !strings.HasPrefix(actual, https) {
		return expected == actual
	}
	host := func(origin string) string {
		h := strings.TrimPrefix(origin, https)
		if _, port, err := net.SplitHostPort(h); err == nil && port == "443" {
			return strings.TrimSuffix(h, ":443")
		}
		return h
	}
	return strings.EqualFold(host(expected), host(actual))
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
		u, err := parseHTTPSOrigin(origin)
		if err != nil {
			return err
		}
		origin = "https://" + u.Host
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
	}
	// Bind before initializing data or starting background jobs. In standalone
	// mode this keeps the original 8443 port alongside the inherited listener.
	listener, e := net.Listen("tcp", addr)
	if e != nil {
		log.Printf("AiSSH 监听失败: %v", e)
		return e
	}
	defer listener.Close()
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
	}
	a.jobs.Go(func() { a.maintain(ctx) })
	a.jobs.Go(func() { a.maintainHistory(ctx, logDir) })
	done := make(chan error, 2)
	if https != nil {
		log.Printf("AiSSH HTTPS listening on %s and %s", https.Addr(), listener.Addr())
		go func() { done <- s.ServeTLS(https, "", "") }()
		go func() { done <- s.ServeTLS(listener, "", "") }()
	} else {
		log.Printf("AiSSH listening on %s", listener.Addr())
		go func() { done <- s.Serve(listener) }()
	}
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
	for _, worker := range a.running {
		worker.cancel()
	}
	a.tasksMu.Unlock()
	a.jobs.Wait()
	return e
}

func usage() {
	fmt.Print(`AiSSH · 自托管 SSH 工作台

  aissh serve             启动 Web 服务、远程 MCP 与 HTTP API
  aissh setup-code        查看一次性初始化码
  aissh version           查看服务版本
  aissh standalone        启动 HTTPS 与 CloudShell（镜像默认入口）
  aissh manager           启动工作空间管理服务（容器专用）
  aissh manager-health    检查工作空间管理服务（容器专用）
  aissh cloud             启动 CloudShell 环境（容器专用）
`)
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
	case "help", "-h", "--help":
		usage()
	case "version", "--version":
		if len(args) != 1 {
			e = errors.New("用法: aissh version")
			break
		}
		fmt.Println("AiSSH", appVersion)
	case "cloud":
		// Replace the launcher so sshd receives container stop signals directly.
		if len(args) != 1 || os.Geteuid() != 0 {
			e = errors.New("cloud 仅用于启动 CloudShell 容器，请通过 Docker Compose 运行")
		} else {
			e = syscall.Exec("/bin/sh", []string{"sh", "/usr/local/bin/cloud-entry"}, os.Environ())
		}
	case "serve", "setup-code", "standalone", "manager", "manager-health":
		if len(args) != 1 {
			hint := "用法: aissh " + args[0] + "\n" + map[string]string{
				"serve":          "使用环境变量 AISSH_LISTEN 设置监听地址（默认 127.0.0.1:8022），AISSH_DATA 设置数据目录（默认 ./data）。",
				"setup-code":     "请在另一终端使用与服务相同的工作目录和 AISSH_DATA。",
				"standalone":     "在 AiSSH 单容器镜像中启动 HTTPS 与 CloudShell。",
				"manager":        "在 Docker Compose 中启动工作空间管理服务。",
				"manager-health": "在管理容器中检查工作空间管理服务是否正常。",
			}[args[0]]
			if len(args) == 2 && (args[1] == "-h" || args[1] == "--help") {
				fmt.Println(hint)
				return
			}
			e = errors.New(hint)
			break
		}
		switch args[0] {
		case "standalone":
			e = standalone()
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
			var code string
			if code, e = readSetupCode(filepath.Join(dir, "setup-code")); e == nil {
				fmt.Println(code)
			} else if os.IsNotExist(e) {
				e = errors.New("尚未启动服务或初始化已完成。若正在初始化，请确认工作目录和 AISSH_DATA 与服务一致")
			}
		}
	default:
		e = errors.New("未知命令，请使用 aissh help 查看服务管理命令")
	}
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}

func parseEventFilter(q url.Values) (eventFilter, error) {
	f := eventFilter{
		kind: q.Get("kind"), text: q.Get("q"), state: q.Get("state"),
		target: q.Get("target"), initiator: q.Get("initiator"),
	}
	if q.Has("favorites") {
		if len(q["favorites"]) != 1 || q.Get("favorites") != "1" {
			return eventFilter{}, fail(400, "无效的收藏筛选")
		}
		f.favorites = true
	}
	if len(q["initiator"]) <= 1 {
		switch f.initiator {
		case "", "human", "ai", "system":
			return f, nil
		}
	}
	return eventFilter{}, fail(400, "无效的发起方筛选")
}

// Stream one read-only SELECT. An ID cutoff alone would let tasks that
// finish mid-download enter or leave later pages of a filtered export.
func (a *App) exportLogs(w http.ResponseWriter, r *http.Request, u Actor) error {
	ctx := r.Context()
	filter, err := parseEventFilter(r.URL.Query())
	if err != nil {
		return err
	}
	// Record the request before sending any bytes. Its ID also bounds the
	// snapshot so the download never includes its own audit entry.
	id, err := a.event(u, "access", Host{}, "导出审计记录", "running", 0)
	if err != nil {
		return err
	}
	state := "failed"
	defer func() {
		// The audit write must survive a disconnected downloader.
		if state != "success" && ctx.Err() != nil {
			state = "interrupted"
		}
		a.finish(id, state, "", nil, nil)
	}()
	query, args := filter.query(ctx, a.db.exports, u, id, fields)
	rows, err := a.db.exports.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=aissh-"+time.Now().UTC().Format("20060102-150405")+".jsonl")
	enc := json.NewEncoder(w)
	sent := false
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var v Event
		v, err = readEvent(rows)
		if err != nil {
			break
		}
		// Older summaries may predate current masking rules. Display
		// names and messages also come from outside the command field.
		v.Detail = redact(v.Detail)
		v.Actor = redact(v.Actor)
		v.Label = redact(v.Label)
		v.Msg = redact(v.Msg)
		if err = enc.Encode(v); err != nil {
			state = "interrupted"
			panic(http.ErrAbortHandler)
		}
		sent = true
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		err = rows.Err()
	}
	if err != nil {
		if !sent {
			w.Header().Del("Content-Disposition")
			return err
		}
		// A JSON error would be mistaken for another row in the download.
		log.Printf("导出审计记录失败: %v", err)
		panic(http.ErrAbortHandler)
	}
	// The final lines may still be in net/http's buffer.
	if err := http.NewResponseController(w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		state = "interrupted"
		panic(http.ErrAbortHandler)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	state = "success"
	return nil
}
