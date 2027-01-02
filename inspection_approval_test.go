package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestInspectionApprovalBatch(t *testing.T) {
	s := testServer(t)
	s.setup()
	first, a := inspectionContractHost(t, s, "first", true)
	second, b := inspectionContractHost(t, s, "second", true)
	baseA, baseB := a.Load(), b.Load()
	ids := []string{second.ID, first.ID}
	var manual grant
	must(t, json.Unmarshal(s.call("POST", "tokens", object{"name": "review", "hosts": ids, "days": 1}, "", 200), &manual))
	req := InspectionRequest{Targets: ids, RequestID: "review-this-pair"}
	submit := func() []InspectionResult {
		t.Helper()
		var out InspectionResponse
		must(t, json.Unmarshal(s.call("POST", "inspect", req, manual.Token, 200), &out))
		if len(out.Results) != len(ids) {
			t.Fatal("expected two receipts")
		}
		for i, v := range out.Results {
			if v.Target != ids[i] || v.TaskID <= 0 || v.Info != nil || v.Cached {
				t.Fatal("expected only a scoped approval receipt")
			}
		}
		return out.Results
	}
	firstTry, retry := submit(), submit()
	if firstTry[0].TaskID == firstTry[1].TaskID || firstTry[0].State != "pending" || firstTry[1].State != "pending" || retry[0].TaskID != firstTry[0].TaskID || retry[1].TaskID != firstTry[1].TaskID {
		t.Fatal("manual batch did not retain its original pair of approvals")
	}
	s.call("POST", "inspect", InspectionRequest{Targets: []string{first.ID, second.ID}, RequestID: req.RequestID}, manual.Token, 409)
	if a.Load() != baseA || b.Load() != baseB {
		t.Fatal("SSH login before review")
	}
	denied, allowed := firstTry[0].TaskID, firstTry[1].TaskID
	task := fmt.Sprintf("tasks/%d", allowed)
	var pending struct {
		Event
		Review string `json:"review"`
	}
	must(t, json.Unmarshal(s.call("GET", task, nil, "", 200), &pending))
	if !pending.Inspection || pending.Review != inspectionDescription || pending.State != "pending" {
		t.Fatal("missing inspection disclosure")
	}
	s.call("POST", task+"/approve", object{}, manual.Token, 403)
	s.call("POST", fmt.Sprintf("tasks/%d/reject", denied), object{}, "", 200)
	s.call("POST", task+"/approve", object{}, "", 200)
	s.jobs.Wait()
	var got Event
	must(t, json.Unmarshal(s.call("GET", task, nil, manual.Token, 200), &got))
	if got.State != "success" || !got.Inspection || a.Load() != baseA+1 || b.Load() != baseB {
		t.Fatalf("approved %s, login deltas %d %d", got.State, a.Load()-baseA, b.Load()-baseB)
	}
	var sample InspectionResult
	must(t, json.Unmarshal([]byte(got.Output), &sample))
	if sample.Info == nil || sample.Target != first.ID || sample.Info.OS == "" {
		t.Fatal("missing structured approved result")
	}
	after := submit()
	if after[0].State != "rejected" || after[1].State != "success" || after[1].TaskID != allowed || a.Load() != baseA+1 {
		t.Fatal("approval replayed an operation")
	}
	s.call("PUT", fmt.Sprintf("events/%d/favorite", allowed), object{"favorite": true}, "", 404)
	if !bytes.Equal(bytes.TrimSpace(s.call("GET", "events?kind=commands", nil, "", 200)), []byte("[]")) {
		t.Fatal("inspection exposed as reusable command")
	}
	req.RequestID = "fresh-review"
	if fresh := submit(); fresh[1].State != "pending" || fresh[1].TaskID == allowed || a.Load() != baseA+1 {
		t.Fatal("cached sample bypassed a new approval")
	}
	var ordinary Event
	must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: first.ID, Command: inspectionDescription, RequestID: "inspect:anything"}, manual.Token, 200), &ordinary))
	if ordinary.Inspection {
		t.Fatal("an ordinary task was mistaken for an inspection")
	}
	lines, err := s.auditBatch()
	must(t, err)
	var sawCommand, sawInspection bool
	for _, line := range lines {
		switch line.EventID {
		case ordinary.ID:
			sawCommand = !line.Inspection && line.Command == inspectionDescription
		case allowed:
			sawInspection = line.Inspection && line.Command == "" && line.Detail == inspectionDescription
		}
	}
	if !sawCommand || !sawInspection || bytes.Contains(jsonBytes(lines), []byte(sample.Info.OS)) {
		t.Fatal("audit mirror lost the task type or revealed a result")
	}
}

func TestInspectionApprovalBindsOriginalHost(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, logins := inspectionContractHost(t, s, "unchanged-name", true)
	g := s.grant(h.ID, false)
	req := InspectionRequest{Targets: []string{h.ID}, RequestID: "original-review"}
	var out InspectionResponse
	must(t, json.Unmarshal(s.call("POST", "inspect", req, g.Token, 200), &out))
	task := fmt.Sprintf("tasks/%d", out.Results[0].TaskID)
	// Saving the same destination with new credentials rotates the revision.
	s.call("POST", "hosts", hostFormFixture{h, h.secret}, "", 200)
	before := logins.Load()
	s.call("POST", "inspect", req, g.Token, 409)
	s.call("POST", task+"/approve", object{}, "", 200)
	s.jobs.Wait()
	var v Event
	must(t, json.Unmarshal(s.call("GET", task, nil, g.Token, 200), &v))
	if v.State != "rejected" || v.Output != "" || logins.Load() != before {
		t.Fatalf("stale approval %s, SSH connections %d", v.State, logins.Load()-before)
	}
}

func TestInspectionCacheScopesAndAudit(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, logins := inspectionContractHost(t, s, "revision", true)
	base := logins.Load()
	g1, g2 := s.inspectionContractGrant(h.ID), s.grant(h.ID, true)
	req := InspectionRequest{Targets: []string{h.ID}}
	fetch := func(token string, hit bool) {
		t.Helper()
		var out InspectionResponse
		must(t, json.Unmarshal(s.call("POST", "inspect", req, token, 200), &out))
		if len(out.Results) != 1 || out.Results[0].State != "success" || out.Results[0].Cached != hit {
			t.Fatal("incorrect cache scope")
		}
	}
	fetch(g1.Token, false)
	fetch(g1.Token, true)
	fetch(g2.Token, false)
	fetch("", false)
	s.call("POST", "hosts", hostFormFixture{h, h.secret}, "", 200)
	fetch(g1.Token, false)
	s.call("DELETE", "tokens/"+g1.ID, nil, "", 200)
	s.call("POST", "inspect", req, g1.Token, 401)
	if logins.Load() != base+5 {
		t.Fatal("unexpected SSH login count")
	}
	var stored, reads int
	must(t, s.db.QueryRow("SELECT count(*), count(result) FROM events WHERE kind='inspect' AND state='success'").Scan(&reads, &stored))
	if reads != 5 || stored != 0 {
		t.Fatalf("expected five audits without metric payloads, got %d / %d", reads, stored)
	}
	_, err := s.db.Exec("CREATE TEMP TRIGGER deny_inspection BEFORE INSERT ON events WHEN NEW.kind='inspect' BEGIN SELECT RAISE(ABORT,'audit unavailable'); END")
	must(t, err)
	s.call("POST", "inspect", req, g2.Token, 500)
	if logins.Load() != base+5 {
		t.Fatal("collected without an audit event")
	}
}

func TestInspectionRevokedWhileCollecting(t *testing.T) {
	s := testServer(t)
	s.setup()
	started, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	sshHost, _ := sshFixtureWithHandlers(t, nil, func(ch ssh.Channel, command string) {
		if command != inspectionScript {
			t.Error("inspection must send only the fixed script")
		}
		close(started)
		<-release
		io.WriteString(ch, inspectionContractCapture)
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
	})
	h := enrollBatchHost(t, s, sshHost, "delayed")
	g := s.inspectionContractGrant(h.ID)
	req := httptest.NewRequest("POST", "http://127.0.0.1:8022/api/inspect", bytes.NewReader(jsonBytes(InspectionRequest{Targets: []string{h.ID}})))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+g.Token)
	w := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() { defer close(finished); s.handler.ServeHTTP(w, req) }()
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("inspection did not start")
	}
	s.call("DELETE", "tokens/"+g.ID, nil, "", 200)
	resume()
	select {
	case <-finished:
	case <-time.After(6 * time.Second):
		t.Fatal("inspection did not finish")
	}
	if w.Code != http.StatusUnauthorized || bytes.Contains(w.Body.Bytes(), []byte(h.Name)) || bytes.Contains(w.Body.Bytes(), []byte("cpu_percent")) {
		t.Fatalf("a late result was not suppressed after revocation (HTTP %d)", w.Code)
	}
}
