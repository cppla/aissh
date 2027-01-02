package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"modernc.org/sqlite"
)

const schema = `
PRAGMA journal_mode=WAL;
CREATE TABLE IF NOT EXISTS settings (k TEXT PRIMARY KEY, v BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS hosts (
 id TEXT PRIMARY KEY, name TEXT NOT NULL COLLATE NOCASE UNIQUE, public BLOB NOT NULL, secret BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS host_preferences (
 host_id TEXT PRIMARY KEY REFERENCES hosts(id) ON DELETE CASCADE,
 pinned INTEGER NOT NULL DEFAULT 0, note BLOB, revision TEXT NOT NULL DEFAULT ''
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS tokens (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, hash TEXT NOT NULL UNIQUE, hosts TEXT NOT NULL,
 auto INTEGER NOT NULL, created INTEGER NOT NULL, expires INTEGER NOT NULL, used INTEGER NOT NULL DEFAULT 0,
 revoked INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS token_requests (
 request_hash TEXT PRIMARY KEY NOT NULL, content_hash TEXT NOT NULL, token_id TEXT NOT NULL REFERENCES tokens(id)
);
CREATE TABLE IF NOT EXISTS events (
 id INTEGER PRIMARY KEY, at INTEGER NOT NULL, updated INTEGER NOT NULL, kind TEXT NOT NULL,
 actor TEXT NOT NULL, owner TEXT NOT NULL, source TEXT NOT NULL, ip TEXT NOT NULL,
 target TEXT NOT NULL, label TEXT NOT NULL, detail TEXT NOT NULL, state TEXT NOT NULL,
 parent INTEGER DEFAULT 0, code INTEGER, msg TEXT DEFAULT '', timeout INTEGER DEFAULT 0,
 secret BLOB, result BLOB, nonce TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS dedup ON events(owner,nonce) WHERE nonce IS NOT NULL;
CREATE TABLE IF NOT EXISTS workspace_requests (
 request_hash TEXT PRIMARY KEY, action TEXT NOT NULL, event_id INTEGER NOT NULL REFERENCES events(id)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS masked_requests (
 event_id INTEGER PRIMARY KEY, sealed_digest BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS command_favorites (
 event_id INTEGER PRIMARY KEY REFERENCES events(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS by_kind ON events(kind,id);
CREATE INDEX IF NOT EXISTS by_target ON events(target);
CREATE INDEX IF NOT EXISTS by_owner ON events(owner,kind,id);
CREATE INDEX IF NOT EXISTS task_state ON events(kind,state,id);
CREATE INDEX IF NOT EXISTS history_expiry ON events(updated) WHERE ` + finishedHistory + `;
CREATE INDEX IF NOT EXISTS workspace_event ON workspace_requests(event_id);
CREATE TABLE IF NOT EXISTS frames (
 id INTEGER PRIMARY KEY, session INTEGER NOT NULL, ms INTEGER NOT NULL, data BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS recordings ON frames(session,id);
`

// Serialize writes, but read history from independent WAL snapshots.
// Downloads keep their cursor while the network drains, so give them
// their own bounded pool to keep interactive searches responsive.
type appDB struct {
	*sql.DB
	history *sql.DB
	exports *sql.DB
}

func openSQLite(file, options string) (*sql.DB, error) {
	path, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: options}
	return sql.Open("sqlite", dsn.String())
}

func openAppDB(file string) (*appDB, error) {
	// Unlike WAL mode, these settings belong to each physical connection.
	// Reapply them even if the pool has to replace its single writer.
	writer, err := openSQLite(file, "_busy_timeout=5000&_synchronous=FULL")
	if err != nil {
		return nil, err
	}
	writer.SetMaxOpenConns(1)
	const readOnly = "mode=ro&_busy_timeout=5000"
	history, err := openSQLite(file, readOnly)
	if err != nil {
		writer.Close()
		return nil, err
	}
	exports, err := openSQLite(file, readOnly)
	if err != nil {
		history.Close()
		writer.Close()
		return nil, err
	}
	history.SetMaxOpenConns(2)
	exports.SetMaxOpenConns(2)
	return &appDB{DB: writer, history: history, exports: exports}, nil
}

func (db *appDB) Close() error {
	return errors.Join(db.exports.Close(), db.history.Close(), db.DB.Close())
}

type App struct {
	db          *appDB
	vault       cipher.AEAD
	dir, origin string
	cloud       *Host
	standalone  bool
	adminName   string // Set once at startup. Empty for password-only installations.
	manager     cloudControl
	channels    string
	workspaceMu sync.Mutex

	authMu   sync.Mutex
	sessions map[string]*session
	failures map[string][]time.Time

	tasksMu sync.Mutex
	running map[int64]*taskWorker
	workers chan struct{}
	jobs    sync.WaitGroup

	historyWake chan struct{}
	lastCleanup atomic.Pointer[historyCleanup]
	historyMu   sync.Mutex // Serialize policy changes with snapshots and archive removal.
	auditMu     sync.Mutex // Finish any in-flight file append before unlinking a day.

	finishMu     sync.Mutex
	pendingEnds  map[int64]eventEnd
	pendingBytes int
}

func now() int64 { return time.Now().UnixMilli() }
func randomID(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
func digest(s string) string                      { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
func (a *App) seal(scope string, b []byte) []byte { return a.vault.Seal(nil, nil, b, []byte(scope)) }
func (a *App) open(scope string, b []byte) ([]byte, error) {
	return a.vault.Open(nil, nil, b, []byte(scope))
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func secureFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		// O_EXCL succeeded, so this is our incomplete file.
		_ = os.Remove(path)
	}
	return err
}

// Publish only after the complete file has reached storage. The temporary
// file shares its parent's filesystem so the rename is atomic.
func replacePrivateFile(path string, data []byte) error {
	tmp := path + "." + randomID(8)
	if err := secureFile(tmp, data); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Dir(path))
}

// An incomplete restore must not be mistaken for an empty installation.
// serve may already have created service.lock and logs/aissh.log on first boot.
func checkStoreFiles(dir string, hasKey bool) error {
	info, err := os.Stat(filepath.Join(dir, "aissh.db"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if hasKey {
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return errors.New("原 aissh.db 缺失或无效，请检查数据目录并恢复完整备份")
		}
		return nil
	}
	if err == nil {
		return errors.New("缺少原 master.key，请恢复备份")
	}
	incomplete := errors.New("发现旧数据但缺少 aissh.db 和 master.key，请恢复完整备份")
	for _, name := range []string{"aissh.db-wal", "aissh.db-shm", "aissh.db-journal", "setup-code"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return incomplete
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	entries, err := os.ReadDir(filepath.Join(dir, "logs"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "audit-") && strings.HasSuffix(entry.Name(), ".jsonl") {
			return incomplete
		}
	}
	return nil
}

// Check the original tables even if the key matches. A partial logical
// restore can keep settings while omitting the source of pending changes.
func (a *App) checkExistingStore(file string) (checked bool, err error) {
	// A plain read-only connection can still create WAL sidecars. Use a
	// short-lived immutable reader only for a cleanly stopped database.
	// After a crash, the WAL may hold the entire schema and committed data.
	reader := a.db.history
	_, walErr := os.Stat(file + "-wal")
	_, journalErr := os.Stat(file + "-journal")
	if os.IsNotExist(walErr) && os.IsNotExist(journalErr) {
		reader, err = openSQLite(file, "mode=ro&immutable=1")
		if err != nil {
			return false, err
		}
		defer reader.Close()
	}
	var check []byte
	err = reader.QueryRow("SELECT v FROM settings WHERE k='keycheck'").Scan(&check)
	if err != nil && err != sql.ErrNoRows {
		return false, fmt.Errorf("无法确认 aissh.db 是有效的 AiSSH 数据库，请检查挂载目录和备份完整性（%w）", err)
	}
	checked = err == nil
	if checked {
		if _, err = a.open("keycheck", check); err != nil {
			return false, fmt.Errorf("校验 master.key 失败，请恢复同一份备份中的 aissh.db 和 master.key（%w）", err)
		}
	}
	// A legacy or interrupted installation may lack the check row or newer
	// tables. Validate the core schema without fetching any business data.
	rows, err := reader.Query(`SELECT h.public,t.hosts,t.auto,e.owner,e.target,e.detail,e.state,e.nonce
		FROM hosts h, tokens t, events e LIMIT 0`)
	if err != nil {
		return false, fmt.Errorf("aissh.db 核心表不完整，请核对挂载目录并恢复完整备份（%w）", err)
	}
	if err = rows.Close(); err != nil {
		return false, err
	}
	if err = checkAuditSources(reader); err != nil {
		return false, fmt.Errorf("aissh.db 审计记录异常，请核对备份完整性（%w）", err)
	}
	return checked, nil
}

// Drop the retired permission only after revoking its grants. Otherwise
// those tokens would silently become manual command grants. Retain the
// corresponding history as non-executable audit records, never as commands.
func retireInspection(db *sql.DB) error {
	var present bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('tokens') WHERE name='inspect')").Scan(&present); err != nil || !present {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	at := now()
	if _, err = tx.Exec("UPDATE tokens SET revoked=? WHERE revoked=0 AND inspect IS NOT 0", at); err != nil {
		return err
	}
	// Only internal requests could use a nonce longer than 100 bytes.
	// Keep completed results, timestamps and audit IDs intact.
	if _, err = tx.Exec(`UPDATE events SET kind='inspect',secret=NULL
		WHERE kind='task' AND nonce GLOB 'inspect:*' AND length(nonce)>100`); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE events SET state='rejected',updated=?,msg='功能已移除，未执行'
		WHERE kind='inspect' AND state IN ('pending','queued')`, at); err != nil {
		return err
	}
	if _, err = tx.Exec("ALTER TABLE tokens DROP COLUMN inspect"); err != nil {
		return err
	}
	return tx.Commit()
}

func newApp(dir, origin string) (app *App, err error) {
	return newAppWithAdmin(dir, origin, nil)
}

func newAppWithAdmin(dir, origin string, preset *initialAdmin) (app *App, err error) {
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	file := filepath.Join(dir, "aissh.db")
	keyfile := filepath.Join(dir, "master.key")
	key, err := os.ReadFile(keyfile)
	fresh := errors.Is(err, os.ErrNotExist)
	if err != nil && !fresh {
		return nil, err
	}
	if err = checkStoreFiles(dir, !fresh); err != nil {
		return nil, err
	}
	if fresh {
		key = make([]byte, 32)
		if _, err = rand.Read(key); err != nil {
			return nil, err
		}
		if err = secureFile(keyfile, key); err != nil {
			return nil, err
		}
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	vault, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	db, err := openAppDB(file)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			db.Close()
		}
	}()
	a := &App{db: db, vault: vault, dir: dir, origin: origin, sessions: make(map[string]*session), failures: make(map[string][]time.Time), running: make(map[int64]*taskWorker), workers: make(chan struct{}, 8)}
	a.channels = channelsDir
	a.historyWake = make(chan struct{}, 1)
	var checked bool
	if !fresh {
		if checked, err = a.checkExistingStore(file); err != nil {
			return nil, err
		}
	}
	if _, err = db.Exec(schema + auditSchema); err != nil {
		return nil, fmt.Errorf("无法初始化 aissh.db，请检查数据目录权限、可用空间和备份完整性（%w）", err)
	}
	if !fresh {
		if err = retireInspection(db.DB); err != nil {
			return nil, fmt.Errorf("无法停用旧巡检授权（%w）", err)
		}
	}
	if err = os.Chmod(file, 0600); err != nil {
		return nil, err
	}
	if !checked {
		if _, err = db.Exec("INSERT INTO settings(k,v) VALUES('keycheck',?)", a.seal("keycheck", []byte("aissh"))); err != nil {
			return nil, fmt.Errorf("无法保存 master.key 校验记录（%w）", err)
		}
	}
	if err = a.initAdmin(preset); err != nil {
		return nil, err
	}
	// A crash may have happened after dispatch. Never replay a command on startup.
	_, err = db.Exec(`UPDATE events SET state='interrupted',secret=NULL,updated=?,
		msg=CASE
			WHEN `+cleanupEventSQL+` THEN '服务已重启，将按当前保留期限重新检查过期记录'
			WHEN kind='access' THEN '服务已重启，请检查导出文件是否完整，必要时重新导出'
			WHEN kind='workspace' THEN '服务已重启，请核实工作空间当前状态'
			ELSE '服务已重启，请核实远端执行状态'
		END WHERE state IN ('running','queued','canceling')`, now())
	if err != nil {
		return nil, err
	}
	return a, nil
}

type Actor struct {
	ID, Name, Source, IP string
	Admin, Auto          bool
	Expires              int64
	Hosts                []string
	Session              *session
}

func (u Actor) allows(id string) bool {
	if u.Admin {
		return true
	}
	for _, h := range u.Hosts {
		if h == id {
			return true
		}
	}
	return false
}

type Event struct {
	ID      int64  `json:"id"`
	At      int64  `json:"at"`
	Updated int64  `json:"updated"`
	Kind    string `json:"kind"`
	Actor   string `json:"actor"`
	Owner   string `json:"owner,omitempty"`
	Source  string `json:"source"`
	IP      string `json:"ip,omitempty"`
	Target  string `json:"target"`
	Label   string `json:"label"`
	Detail  string `json:"detail"`
	State   string `json:"state"`
	Parent  int64  `json:"parent,omitempty"`
	Code    *int   `json:"code,omitempty"`
	Msg     string `json:"message,omitempty"`
	Timeout int    `json:"timeout,omitempty"`
	Output  string `json:"output,omitempty"`
	// Only the administrator can see a star. The audit event stays unchanged.
	Favorite bool `json:"favorite,omitempty"`
	// Derived by the MCP bridge from its configured origin, never stored.
	ReviewURL string `json:"review_url,omitempty"`
	// Only the admin detail endpoint explicitly includes this value.
	review string
}

const fields = "id,at,updated,kind,actor,owner,source,ip,target,label,detail,state,parent,code,msg,timeout"

// A queued task can be rejected after it was starred. Apply the same rule
// to existing references, filtered exports, and newly added favorites.
const favoriteState = "state NOT IN ('pending','rejected')"

// Look up only the current page's stars. Exports and token clients don't
// need to know which commands the web administrator uses frequently.
func favoriteColumn(u Actor) string {
	if !u.Admin {
		return ",0"
	}
	return ",(" + favoriteState + " AND EXISTS(SELECT 1 FROM command_favorites WHERE event_id=events.id))"
}

func readEvent(r interface{ Scan(...any) error }, extra ...any) (v Event, err error) {
	dst := []any{&v.ID, &v.At, &v.Updated, &v.Kind, &v.Actor, &v.Owner, &v.Source, &v.IP, &v.Target, &v.Label, &v.Detail, &v.State, &v.Parent, &v.Code, &v.Msg, &v.Timeout}
	err = r.Scan(append(dst, extra...)...)
	return
}

var authHeader = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*)(bearer|basic)\s+[^\s"']+`)

const secretField = `(?:password|passwd|passphrase|secret|token|api[_-]?key|authorization)`
const secretValue = `(?:"(?:[^"\\]|\\.)*"|'[^']*'|[^\s]+)`

var structuredSecrets = regexp.MustCompile(`(?i)(` + secretField + `["']\s*[:=]\s*)` + secretValue)
var secrets = regexp.MustCompile(`(?i)(` + secretField + `\s*[:=]\s*|--(?:password|token|secret|api-key|passphrase)\s+|bearer\s+)` + secretValue)
var apiKey = regexp.MustCompile(`ais_[A-Za-z0-9_-]{32,}`)
var privateKeyBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)
var uriPassword = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/@\s:]+:)[^@/\s]+@`)
var cliPassword = regexp.MustCompile(`(\b(?:sshpass|docker\s+login)\s+-p\s*)(?:"[^"]*"|'[^']*'|[^\s]+)`)

func redact(s string) string {
	// Audit exports revisit every summary. Avoid scanning and copying
	// ordinary text once per regexp when a required delimiter is absent.
	if strings.Contains(s, "-----BEGIN ") {
		s = privateKeyBlock.ReplaceAllString(s, "••••••")
	}
	if strings.Contains(s, "://") {
		s = uriPassword.ReplaceAllString(s, "${1}••••••@")
	}
	if strings.Contains(s, "-p") {
		s = cliPassword.ReplaceAllString(s, "${1}••••••")
	}
	field := strings.ContainsAny(s, ":=")
	if field {
		s = authHeader.ReplaceAllString(s, "$1••••••")
		s = structuredSecrets.ReplaceAllString(s, `$1"••••••"`)
	}
	if field || strings.Contains(s, "--") || strings.Contains(strings.ToLower(s), "bearer") {
		s = secrets.ReplaceAllString(s, "$1••••••")
	}
	if strings.Contains(s, "ais_") {
		s = apiKey.ReplaceAllString(s, "ais_••••••")
	}
	return s
}

type eventWriter interface {
	Exec(string, ...any) (sql.Result, error)
}

// Use the caller's transaction for an operation that changes persistent
// state. The audit queue is populated by the same INSERT via its trigger.
func insertEvent(db eventWriter, u Actor, kind string, h Host, detail, state string, parent int64) (int64, error) {
	ts := now()
	r, err := db.Exec(`INSERT INTO events(at,updated,kind,actor,owner,source,ip,target,label,detail,state,parent) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		ts, ts, kind, u.Name, u.ID, u.Source, u.IP, h.ID, h.label(), redact(detail), state, parent)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}
func (a *App) event(u Actor, kind string, h Host, detail, state string, parent int64) (int64, error) {
	return insertEvent(a.db, u, kind, h, detail, state, parent)
}
func (a *App) record(u Actor, kind string, h Host, detail, state string, parent int64) error {
	_, err := a.event(u, kind, h, detail, state, parent)
	return err
}

// The command has already ended. Only its final audit write may be retried.
// Never keep an executable command or plaintext output in this queue.
type eventEnd struct {
	at         int64
	state, msg string
	code       *int
	sealed     []byte
}

const pendingOutputLimit = 8 << 20

// Called under finishMu. Keep the original completion timestamp and avoid
// overwriting a final state if SQLite committed before reporting an error.
func (a *App) writeEnd(id int64, end eventEnd) error {
	_, err := a.db.Exec(`UPDATE events SET updated=?,state=?,msg=?,code=?,result=COALESCE(?,result),secret=NULL
 WHERE id=? AND state IN ('running','queued','canceling','pending')`,
		end.at, end.state, end.msg, end.code, end.sealed, id)
	if err == nil {
		a.pendingBytes -= len(a.pendingEnds[id].sealed)
		delete(a.pendingEnds, id)
	}
	return err
}

func (a *App) finish(id int64, state, msg string, code *int, result []byte) error {
	return a.finishAt(id, now(), state, msg, code, result)
}

// A task can finish before it obtains the decision lock. Record the observed
// end time even if another request is still waiting for the SQLite writer.
func (a *App) finishAt(id, at int64, state, msg string, code *int, result []byte) error {
	end := eventEnd{at: at, state: state, msg: msg}
	if code != nil {
		end.code = new(*code)
	}
	if result != nil {
		end.sealed = a.seal(fmt.Sprint("result:", id), result)
	}
	a.finishMu.Lock()
	defer a.finishMu.Unlock()
	// Terminal teardown can call finish again with less information, such
	// as 'interrupted' after a known command exit. Prefer the first result.
	if original, ok := a.pendingEnds[id]; ok {
		return a.writeEnd(id, original)
	}
	err := a.writeEnd(id, end)
	if err == nil {
		return nil
	}
	if a.pendingEnds == nil {
		a.pendingEnds = make(map[int64]eventEnd)
	}
	if len(end.sealed)+a.pendingBytes > pendingOutputLimit {
		end.sealed = nil
		end.msg = strings.TrimSpace(end.msg + " 存储异常，未能保存完整输出")
	}
	a.pendingBytes += len(end.sealed)
	a.pendingEnds[id] = end
	log.Printf("审计写入失败 #%d，将重试保存结果: %v", id, err)
	return err
}

func (a *App) retryEnds() error {
	// Allow fresh completions between retries. A busy database may block
	// each attempt for several seconds, so don't wait that long per entry.
	a.finishMu.Lock()
	ids := make([]int64, 0, len(a.pendingEnds))
	for id := range a.pendingEnds {
		ids = append(ids, id)
	}
	a.finishMu.Unlock()
	var first error
	start := time.Now()
	for _, id := range ids {
		a.finishMu.Lock()
		if end, ok := a.pendingEnds[id]; ok {
			if err := a.writeEnd(id, end); err != nil && first == nil {
				first = err
			}
		}
		a.finishMu.Unlock()
		if first != nil && time.Since(start) >= time.Second {
			break
		}
	}
	return first
}

func (a *App) getEvent(ctx context.Context, u Actor, id int64, output bool) (Event, error) {
	// Read state and content from the same snapshot. A concurrent decision
	// can clear the pending command or replace partial output at any time.
	var v Event
	var err error
	var result, pending []byte
	if output {
		var favorite bool
		v, err = readEvent(a.db.QueryRowContext(ctx, "SELECT "+fields+favoriteColumn(u)+`,result,
			CASE WHEN ? AND kind='task' AND state='pending' THEN secret END
			FROM events WHERE id=?`, u.Admin, id), &favorite, &result, &pending)
		v.Favorite = favorite
	} else {
		v, err = readEvent(a.db.QueryRowContext(ctx, "SELECT "+fields+" FROM events WHERE id=?", id))
	}
	if err == sql.ErrNoRows || err == nil && !u.Admin && (v.Owner != u.ID || v.Kind != "task" || !u.allows(v.Target)) {
		return Event{}, fail(404, "找不到记录")
	}
	if err != nil {
		return v, err
	}
	if !u.Admin {
		v.IP = ""
	}
	if output && v.Kind == "task" && u.Admin && v.State == "pending" {
		cmd, e := a.open(fmt.Sprint("task:", id), pending)
		if e != nil {
			return v, e
		}
		v.review = string(cmd)
	}
	if len(result) > 0 && v.Kind == "task" {
		plain, e := a.open(fmt.Sprint("result:", id), result)
		if e != nil {
			return v, e
		}
		v.Output = string(plain)
	}
	return v, nil
}

// SQLite lower() folds only ASCII. Match each field separately, using the
// same Unicode conversion as host search, before applying the page limit.
func init() {
	sqlite.MustRegisterFunction("aissh_contains", &sqlite.FunctionImpl{
		NArgs: -1, Deterministic: true,
		VolatileArgs: true, // Only read SQLite's strings during this call.
		Scalar: func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			if len(args) < 2 {
				return false, nil
			}
			needle, _ := args[0].(string)
			for _, value := range args[1:] {
				if field, ok := value.(string); ok && strings.Contains(strings.ToLower(field), needle) {
					return true, nil
				}
			}
			return false, nil
		},
	})
}

// q is a lowercased literal. Keep common searches inside SQLite, without
// allocating Go strings for each row in a long history.
func eventTextMatch(q string, admin bool) string {
	columns := []string{"detail", "actor", "label", "source", "target", "CAST(id AS TEXT)"}
	if admin {
		columns = append(columns, "ip", "owner")
	}
	for _, c := range q {
		if c == 0 || c > unicode.MaxASCII && unicode.SimpleFold(c) != c {
			return "aissh_contains(?," + strings.Join(columns, ",") + ")"
		}
	}
	// q cannot contain NUL, so a match cannot span two fields.
	text := strings.Join(columns, "||x'00'||")
	// The only non-ASCII runes Go maps to ASCII lowercase are İ and K.
	if strings.Contains(q, "i") {
		text = "replace(" + text + ",'İ','i')"
	}
	if strings.Contains(q, "k") {
		text = "replace(" + text + ",'K','k')"
	}
	if strings.ToUpper(q) != q {
		text = "lower(" + text + ")"
	}
	return "instr(" + text + ",?)>0"
}

type eventFilter struct {
	kind, text, state, target, initiator string
	favorites                            bool
	id                                   int64
}

// A global kind/state or owner/kind index can scan millions of unrelated
// events to find a handful of matches on a quiet host. Bounded index probes
// affect the plan only. Leave exact IDs and busy hosts to SQLite.
func (f eventFilter) preferTarget(ctx context.Context, db *sql.DB, u Actor) bool {
	if f.target == "" || f.kind == "" || strings.HasPrefix(strings.TrimSpace(f.text), "#") {
		return false
	}
	var one int
	if !u.Admin {
		// A grant may have far more old tasks than its remaining host.
		// Keep the owner plan for small grants and never probe outside scope.
		if !u.allows(f.target) {
			return false
		}
		err := db.QueryRowContext(ctx, "SELECT 1 FROM events WHERE target=? LIMIT 1 OFFSET 512", f.target).Scan(&one)
		if !errors.Is(err, sql.ErrNoRows) {
			return false
		}
		return db.QueryRowContext(ctx, "SELECT 1 FROM events WHERE owner=? AND kind='task' LIMIT 1 OFFSET 512", u.ID).Scan(&one) == nil
	}
	if f.state != "success" && f.state != "failed" && !(f.state == "" && f.initiator == "human") {
		return false
	}
	err := db.QueryRowContext(ctx, "SELECT 1 FROM events WHERE target=? LIMIT 1 OFFSET 4096", f.target).Scan(&one)
	return errors.Is(err, sql.ErrNoRows)
}

// Apply the same historical filters before pagination and export. Never
// join current names or grants, which may have changed or been removed.
func (f eventFilter) query(ctx context.Context, db *sql.DB, u Actor, before int64, columns string) (string, []any) {
	if !u.Admin {
		f.kind = "task"
		if f.target == "" && len(u.Hosts) == 1 {
			f.target = u.Hosts[0]
		}
	}
	query := "SELECT " + columns + " FROM events"
	if f.id == 0 && !f.favorites && f.preferTarget(ctx, db, u) {
		query += " INDEXED BY by_target"
	}
	query += " WHERE 1=1"
	args := []any{}
	add := func(s string, x any) { query += " AND " + s; args = append(args, x) }
	if f.id > 0 {
		add("id=?", f.id)
	}
	if !u.Admin {
		add("owner=?", u.ID)
		// Removed workspaces must not consume slots in the 50-row page.
		add("target IN (SELECT value FROM json_each(?))", string(jsonBytes(u.Hosts)))
	} else if f.favorites {
		query += " AND " + favoriteState + " AND id IN (SELECT event_id FROM command_favorites)"
	}
	if f.kind == "commands" {
		query += " AND kind IN ('task','command')"
	} else if f.kind == "cleanup" {
		query += " AND " + cleanupEventSQL
	} else if f.kind != "" {
		add("kind=?", f.kind)
	}
	switch f.initiator {
	case "human":
		add("owner=?", "admin")
	case "system":
		add("owner=?", "system")
	case "ai":
		// A nonempty, non-reserved owner is the original token ID.
		query += " AND owner NOT IN ('','admin','system')"
	}
	if f.state != "" {
		add("state=?", f.state)
	}
	if f.target != "" {
		add("target=?", f.target)
	}
	if before > 0 {
		add("id<?", before)
	}
	if q := strings.TrimSpace(f.text); q != "" {
		// The UI prints #123. Look up that exact event, even if other
		// commands or approval messages happen to mention its number.
		if n, err := strconv.ParseInt(strings.TrimPrefix(q, "#"), 10, 64); strings.HasPrefix(q, "#") && err == nil && n > 0 {
			add("id=?", n)
		} else {
			q = strings.ToLower(q)
			add(eventTextMatch(q, u.Admin), q)
		}
	}
	return query + " ORDER BY id DESC", args
}

func (a *App) listEvents(ctx context.Context, u Actor, filter eventFilter, before int64) ([]Event, error) {
	query, args := filter.query(ctx, a.db.history, u, before, fields+favoriteColumn(u))
	rows, err := a.db.history.QueryContext(ctx, query+" LIMIT 50", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Event{}
	for rows.Next() {
		var favorite bool
		v, e := readEvent(rows, &favorite)
		if e != nil {
			return nil, e
		}
		v.Favorite = favorite
		if !u.Admin {
			v.IP = ""
		}
		list = append(list, v)
	}
	return list, rows.Err()
}
func jsonBytes(x any) []byte {
	b, err := json.Marshal(x)
	if err != nil {
		panic(err)
	}
	return b
}
