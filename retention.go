package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Changes take effect at local date boundaries, just like the daily audit files.
// Use the last update of each finished operation, so a long-running session
// still has its full retention period after disconnecting.
const finishedHistory = "state NOT IN ('pending','queued','running','canceling')"
const historyKey = "history_retention"

type historyPeriod struct {
	Value  string `json:"value"`
	Label  string `json:"label"`
	Before string `json:"before"`
}

// Keep calendar arithmetic independent of daylight saving changes. In some
// zones a local day starts at 01:00, or there are two midnight instants.
func historyDate(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func historyMidnight(day time.Time, loc *time.Location) time.Time {
	y, m, d := day.Date()
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if historyDate(t).Before(day) {
		// time.Date rounded a missing midnight back into the previous day.
		_, next := t.ZoneBounds()
		return next
	}
	if prev := t.Add(-time.Second); historyDate(prev).Equal(day) {
		_, offset := prev.Zone()
		return day.Add(-time.Duration(offset) * time.Second).In(loc)
	}
	return t
}

// Shortest first. The UI receives the server's dates, including the actual
// cutoff it must acknowledge before shortening the period.
func historyPeriods(now time.Time) []historyPeriod {
	today := historyDate(now)
	var list []historyPeriod
	for _, n := range []int{1, 7, 30, 90, 180} {
		list = append(list, historyPeriod{fmt.Sprintf("%dd", n), fmt.Sprintf("%d 天", n), today.AddDate(0, 0, -n).Format(time.DateOnly)})
	}
	for _, n := range []int{1, 2, 3, 5, 10} {
		start := today.AddDate(-n, 0, 0)
		if start.Month() != today.Month() { // February 29 in a non-leap year.
			start = start.AddDate(0, 0, -1)
		}
		list = append(list, historyPeriod{fmt.Sprintf("%dy", n), fmt.Sprintf("%d 年", n), start.Format(time.DateOnly)})
	}
	return list
}

type historyPolicy struct {
	Period   string `json:"period"`
	Revision string `json:"revision"`
}

func findPeriod(list []historyPeriod, value string) (historyPeriod, bool) {
	for _, p := range list {
		if p.Value == value {
			return p, true
		}
	}
	return historyPeriod{}, false
}

type historyReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readHistoryPolicy(ctx context.Context, db historyReader) (historyPolicy, error) {
	var p historyPolicy
	var blob []byte
	err := db.QueryRowContext(ctx, "SELECT v FROM settings WHERE k=?", historyKey).Scan(&blob)
	if err == sql.ErrNoRows {
		return historyPolicy{Period: "5y", Revision: "default"}, nil
	}
	if err != nil {
		return p, err
	}
	if json.Unmarshal(blob, &p) != nil || p.Revision == "" || p.Period == "" {
		return historyPolicy{}, errors.New("历史保留设置无效，已暂停自动清理")
	}
	return p, nil
}

// The settings UI and the cleaner must agree on both the allowed periods
// and the local day boundary. Unknown stored values suspend deletion.
type historySchedule struct {
	historyPolicy
	Choices []historyPeriod `json:"choices"`
	Cleanup *historyCleanup `json:"cleanup,omitempty"`
	current historyPeriod
}

// Only the most recent pass is needed in memory. Pruned is the ID of the
// last cleanup that actually removed records, retained across empty passes.
// The administrator's browser uses it to recheck cached IDs, not to guess
// which rows expired by comparing dates on the client.
type historyCleanup struct {
	Revision string `json:"revision"`
	Pruned   int64  `json:"pruned,omitempty"`
	Records  int    `json:"records,omitempty"`
	Archives int    `json:"archives,omitempty"`
	Failed   bool   `json:"failed,omitempty"`
}

func loadHistorySchedule(ctx context.Context, db historyReader, at time.Time) (historySchedule, error) {
	p, err := readHistoryPolicy(ctx, db)
	if err != nil {
		return historySchedule{}, err
	}
	choices := historyPeriods(at)
	current, ok := findPeriod(choices, p.Period)
	if !ok {
		return historySchedule{}, errors.New("无法识别历史保留期限，已暂停自动清理")
	}
	return historySchedule{historyPolicy: p, Choices: choices, current: current}, nil
}

func (a *App) historySettings(w http.ResponseWriter, r *http.Request, u Actor) error {
	ctx := r.Context()
	if r.Method != http.MethodPut {
		view, err := loadHistorySchedule(ctx, a.db.history, time.Now())
		if err != nil {
			return err
		}
		if last := a.lastCleanup.Load(); last != nil && last.Revision == view.Revision {
			view.Cleanup = last
		}
		return reply(w, view)
	}
	var input struct {
		historyPolicy
		ConfirmBefore string `json:"confirm_before"`
	}
	if err := decode(w, r, &input); err != nil {
		return err
	}
	// Check the revision and write both the setting and its audit event
	// in the same transaction, without holding a lock over network I/O.
	unlock := lockUntilReply(&a.historyMu)
	defer unlock()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	view, err := loadHistorySchedule(ctx, tx, time.Now())
	if err != nil {
		return err
	}
	target, ok := findPeriod(view.Choices, input.Period)
	if !ok || input.Revision == "" {
		return fail(400, "请选择有效的历史保留期限")
	}
	if input.Revision != view.Revision {
		return fail(409, "其他窗口已修改保留期限，请重新读取并核对")
	}
	if target.Before > view.current.Before && input.ConfirmBefore != target.Before {
		return fail(409, "请重新核对清理日期，再确认缩短保留期限")
	}
	changed := target.Value != view.Period
	if changed {
		detail := fmt.Sprintf("历史记录保留期限由 %s 改为 %s", view.current.Label, target.Label)
		view.historyPolicy = historyPolicy{Period: target.Value, Revision: randomID(12)}
		view.current = target
		_, err = tx.ExecContext(ctx, "INSERT INTO settings(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", historyKey, jsonBytes(view.historyPolicy))
		if err != nil {
			return err
		}
		if _, err = insertEvent(tx, u, "access", Host{}, detail, "success", 0); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if changed {
		select {
		case a.historyWake <- struct{}{}:
		default:
		}
	}
	unlock()
	return reply(w, view)
}

var errHistoryChanged = errors.New("历史保留设置已改变")

// Recheck the snapshot inside each writer transaction. A longer retention
// period committed in another window must stop an old pass between batches.
func checkHistoryPolicy(ctx context.Context, db historyReader, p historyPolicy) error {
	current, err := readHistoryPolicy(ctx, db)
	if err != nil {
		return err
	}
	if current != p {
		return errHistoryChanged
	}
	return nil
}

const historyBatchSize = 256

// Match system cleanup events without changing the existing audit format
// or matching the text of a command, a grant name or an export.
const cleanupEventSQL = "kind='access' AND owner='system' AND source='AiSSH'"

type historySweep struct {
	policy   historyPolicy
	cutoff   time.Time
	lastID   int64
	auditID  int64
	records  int
	archives int
}

func (pass *historySweep) startAudit(db eventWriter) (int64, error) {
	actor := Actor{ID: "system", Name: "系统", Source: "AiSSH"}
	detail := "按保留期限清理 " + pass.cutoff.Format(time.DateOnly) + " 之前已结束的操作记录和审计归档"
	return insertEvent(db, actor, "access", Host{}, detail, "running", 0)
}

func (a *App) trimHistory(ctx context.Context, pass *historySweep) (int, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err = checkHistoryPolicy(ctx, tx, pass.policy); err != nil {
		return 0, err
	}
	// Measure recordings by BLOB length without loading their bytes into Go.
	// Small sessions share a batch, but a full recording gets its own commit.
	cutoff := pass.cutoff.UnixMilli()
	rows, err := tx.QueryContext(ctx, `SELECT id,
		length(CAST(detail AS BLOB)) + coalesce(length(result),0) + coalesce(length(secret),0) +
		CASE WHEN kind='terminal' THEN (SELECT coalesce(sum(length(data)),0) FROM frames WHERE session=events.id) ELSE 0 END
		FROM events WHERE `+finishedHistory+` AND updated<? AND at<? AND id<=?
		ORDER BY updated,id LIMIT ?`, cutoff, cutoff, pass.lastID, historyBatchSize)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	ids := make([]int64, 0, historyBatchSize)
	size := 0
	for rows.Next() {
		var id int64
		var n int
		if err = rows.Scan(&id, &n); err != nil {
			return 0, err
		}
		if len(ids) > 0 && size+n > 8<<20 {
			break
		}
		ids = append(ids, id)
		size += n
	}
	if err = rows.Err(); err != nil {
		return 0, err
	}
	if err = rows.Close(); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	id := pass.auditID
	if id == 0 {
		// events uses INTEGER PRIMARY KEY, including in existing installations.
		// Allocate an audit event BEFORE deleting any old IDs, so even an empty
		// history cannot cause a stale task/approval link to resolve to a new ID.
		if id, err = pass.startAudit(tx); err != nil {
			return 0, err
		}
	}
	// Do not depend on foreign_keys being enabled on a particular pooled
	// connection. All references and the encrypted data disappear atomically.
	keys := string(jsonBytes(ids))
	for _, stmt := range []string{
		"DELETE FROM frames WHERE session",
		"DELETE FROM command_favorites WHERE event_id",
		"DELETE FROM masked_requests WHERE event_id",
		"DELETE FROM workspace_requests WHERE event_id",
		"DELETE FROM audit_pending WHERE event_id",
		"DELETE FROM events WHERE id",
	} {
		if _, err = tx.ExecContext(ctx, stmt+" IN (SELECT value FROM json_each(?))", keys); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	// A rolled-back ID may be reused. Never finish it or count uncommitted rows.
	pass.auditID = id
	pass.records += len(ids)
	return len(ids), nil
}

func expiredAuditFile(name, day string) bool {
	const prefix = "audit-"
	const suffix = ".jsonl"
	if len(name) != len(prefix)+len(time.DateOnly)+len(suffix) || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
		return false
	}
	date := name[len(prefix) : len(prefix)+len(time.DateOnly)]
	if date >= day {
		return false
	}
	_, err := time.Parse(time.DateOnly, date)
	return err == nil
}

func (a *App) trimAuditFiles(ctx context.Context, dir string, pass *historySweep) error {
	// A writer may still hold a batch it read before the SQL deletions.
	// Drain that append first. Old transitions of a still-active session must
	// not recreate an expired daily file on the next successful flush.
	a.auditMu.Lock()
	defer a.auditMu.Unlock()
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	if err := checkHistoryPolicy(ctx, a.db, pass.policy); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, "DELETE FROM audit_pending WHERE ts<?", pass.cutoff.UnixMilli()); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	day := pass.cutoff.Format(time.DateOnly)
	var first error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !expiredAuditFile(entry.Name(), day) || !entry.Type().IsRegular() {
			continue
		}
		if pass.auditID == 0 {
			// A retry after a file error may have no SQLite rows left.
			if pass.auditID, err = pass.startAudit(a.db); err != nil {
				return err
			}
		}
		err = os.Remove(filepath.Join(dir, entry.Name()))
		if err == nil {
			pass.archives++
		} else if !errors.Is(err, os.ErrNotExist) && first == nil {
			first = err
		}
	}
	if pass.archives > 0 {
		return errors.Join(first, syncDir(dir))
	}
	return first
}

func (a *App) finishHistory(pass *historySweep, cause error) error {
	state := "success"
	message := fmt.Sprintf("已清理 %d 条操作记录和 %d 份审计归档", pass.records, pass.archives)
	switch {
	case errors.Is(cause, errHistoryChanged):
		state, message = "canceled", message+"，保留期限已更改"
	case errors.Is(cause, context.Canceled):
		state, message = "interrupted", message+"，服务已停止"
	case cause != nil:
		state, message = "failed", message+"，清理未完成，将自动重试"
	}
	if pass.auditID != 0 {
		if err := a.finish(pass.auditID, state, message, nil, nil); err != nil {
			cause = errors.Join(cause, err)
		}
	}
	result := &historyCleanup{
		Revision: pass.policy.Revision, Records: pass.records, Archives: pass.archives,
		Failed: cause != nil && state != "canceled" && state != "interrupted",
	}
	if pass.records > 0 {
		result.Pruned = pass.auditID
	} else if last := a.lastCleanup.Load(); last != nil {
		result.Pruned = last.Pruned
	}
	a.lastCleanup.Store(result)
	return cause
}

func (a *App) cleanHistory(ctx context.Context, dir string, now time.Time) (err error) {
	// Consume only notifications covered by this snapshot. A change that
	// arrives later must still wake the worker, even between SQL batches.
	a.historyMu.Lock()
	select {
	case <-a.historyWake:
	default:
	}
	view, err := loadHistorySchedule(ctx, a.db.history, now)
	a.historyMu.Unlock()
	if err != nil {
		return err
	}
	day, err := time.Parse(time.DateOnly, view.current.Before)
	if err != nil {
		return err
	}
	cutoff := historyMidnight(day, now.Location())
	// Bound the pass to the original events, even across a clock change.
	pass := historySweep{policy: view.historyPolicy, cutoff: cutoff}
	defer func() { err = a.finishHistory(&pass, err) }()
	if err := a.db.history.QueryRowContext(ctx, "SELECT coalesce(max(id),0) FROM events").Scan(&pass.lastID); err != nil {
		return err
	}
	for {
		n, err := a.trimHistory(ctx, &pass)
		if err != nil {
			return err
		}
		if n == 0 {
			break
		}
	}
	return a.trimAuditFiles(ctx, dir, &pass)
}

// One worker per service process. Recompute after every local midnight,
// restart, settings change or retry, independently of CloudShell maintenance.
func (a *App) maintainHistory(ctx context.Context, dir string) {
	for ctx.Err() == nil {
		current := time.Now()
		next := historyMidnight(historyDate(current).AddDate(0, 0, 1), current.Location())
		err := a.cleanHistory(ctx, dir, current)
		if errors.Is(err, errHistoryChanged) {
			continue
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("自动清理历史记录失败，一分钟后重试: %v", err)
			next = time.Now().Add(time.Minute)
		}
		select {
		case <-ctx.Done():
			return
		case <-a.historyWake:
		case <-time.After(time.Until(next)):
		}
	}
}
