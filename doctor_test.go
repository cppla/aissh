package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestDoctorIsReadOnly(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, logins := sshFixture(t)
	h.ID = "cloud"
	s.cloud = &h
	manual, auto := s.grant(h.ID, false), s.grant(h.ID, true)
	revoked := s.grant(h.ID, true)
	s.call("DELETE", "tokens/"+revoked.ID, nil, "", 200)
	s.call("GET", "doctor", nil, "", 401) // An admin cookie cannot substitute for a CLI grant.
	s.call("GET", "doctor", nil, revoked.Token, 401)
	api := httptest.NewServer(s.handler)
	defer api.Close()
	_, err := s.db.Exec("PRAGMA query_only = ON")
	must(t, err)
	defer s.db.Exec("PRAGMA query_only = OFF")
	for _, tt := range []struct {
		g           grant
		mode, label string
	}{{manual, "manual", "逐条审批"}, {auto, "automatic", "自动执行"}} {
		data := s.call("GET", "doctor", nil, tt.g.Token, 200)
		var v agentStatus
		must(t, json.Unmarshal(data, &v))
		if v.Version != appVersion || v.Approval != tt.mode || v.Targets != 1 || v.Inactive != 0 || v.Expires <= now() ||
			!slices.Equal(v.Features, agentFeatures) || !versionPattern.MatchString(v.Version) {
			t.Fatal("wrong version, grant or capability report")
		}
		t.Setenv("AISSH_URL", api.URL)
		t.Setenv("AISSH_TOKEN", tt.g.Token)
		var out bytes.Buffer
		must(t, doctor(t.Context(), &out))
		if !strings.Contains(out.String(), tt.label) || !strings.Contains(out.String(), "功能匹配") || !strings.Contains(out.String(), appVersion) {
			t.Fatal("missing local version or mismatched grant")
		}
		for _, sensitive := range []string{tt.g.Token, tt.g.ID, h.Address, h.Fingerprint} {
			if bytes.Contains(data, []byte(sensitive)) || (sensitive != h.Address && strings.Contains(out.String(), sensitive)) {
				t.Fatal("diagnostics included credentials or inventory details")
			}
		}
	}
	if logins.Load() != 0 {
		t.Fatalf("diagnostics opened %d SSH connections", logins.Load())
	}
}

func TestDoctorStoppedWorkspace(t *testing.T) {
	s, _ := workspaceServer(t)
	space := s.space("Development", 0)
	g := s.grant(space.ID, false)
	s.call("POST", "workspaces/"+space.ID+"/stop", object{}, "", 200)
	p := cliServer(t, s.handler.ServeHTTP)
	p.Token = g.Token
	var out bytes.Buffer
	if err := p.checkConnection(t.Context(), &out); err == nil || !strings.Contains(err.Error(), "启动") || strings.Contains(out.String(), "功能匹配") {
		t.Fatal("a stopped workspace should lead to an actionable message")
	}
}

func TestDoctorCompatibility(t *testing.T) {
	for _, tc := range []struct {
		code       int
		body, want string
		legacy     bool
	}{
		{404, "", "未提供自检信息", true},
		{401, `{"error":"secret-echo"}`, "令牌无效", false},
		{403, "", "AISSH_ORIGIN", false},
		{502, `{"error":"secret-echo"}`, "HTTP 502", false},
		{200, `{"version":"secret-echo","approval":"manual","expires":2000000000000,"targets":1}`, "自检信息不完整", false},
		{200, `{"version":"1.2.3","approval":"manual","expires":2000000000000,"targets":1,"features":[]}`, "缺少部分功能", false},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("not a read-only request")
				}
				if r.URL.Path == "/api/hosts" && tc.legacy {
					_ = reply(w, []Host{{ID: "id", Name: "secret-echo"}})
					return
				}
				if r.URL.Path != "/api/doctor" {
					t.Error("unexpected request")
				}
				w.WriteHeader(tc.code)
				io.WriteString(w, tc.body)
			})
			var out bytes.Buffer
			err := p.checkConnection(t.Context(), &out)
			if (err == nil) != tc.legacy {
				t.Fatal("unexpected connection check result")
			}
			result := out.String() + fmt.Sprint(err)
			if !strings.Contains(result, tc.want) || strings.Contains(result, "secret-echo") || strings.Contains(result, p.Token) {
				t.Fatal("unexpected or unsanitized diagnostic")
			}
		})
	}
	if !strings.Contains(connectionAdvice(context.DeadlineExceeded).Error(), "超时") {
		t.Fatal("missing timeout advice")
	}
}

func TestDoctorInspectionCompatibility(t *testing.T) {
	status := grantStatus(Actor{Inspect: true}, []hostRecord{
		{Host: Host{ID: "cloud"}}, {Host: Host{ID: "space", Workspace: &workspace{State: "stopped"}}}, {Host: Host{ID: "ssh"}},
	})
	if status.Approval != "inspect" || !slices.Equal(status.Features, []string{"inspect"}) || status.Targets != 1 || status.Inactive != 0 {
		t.Fatal("doctor must count only SSH hosts and expose only inspection capability")
	}
	for _, tc := range []struct {
		mode     string
		features []string
		label    string
	}{
		{"inspect", []string{"inspect"}, "只读巡检"},
		{"automatic", []string{"task_filters", "task_wait", "output_pages", "output_tail", "cancel_retry"}, "自动执行"},
	} {
		p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/api/doctor" {
				t.Error("unexpected request while checking capabilities")
			}
			_ = reply(w, agentStatus{Version: "2.0.1", Features: tc.features, Approval: tc.mode, Expires: now() + 60000, Targets: 1})
		})
		var out bytes.Buffer
		must(t, p.checkConnection(t.Context(), &out))
		if !strings.Contains(out.String(), tc.label) || tc.mode == "automatic" && !strings.Contains(out.String(), "使用主机巡检请更新服务端") ||
			strings.Contains(out.String(), "支持主机巡检（inspect）") != slices.Contains(tc.features, "inspect") {
			t.Fatalf("wrong grant description: %s", out.String())
		}
	}
}
