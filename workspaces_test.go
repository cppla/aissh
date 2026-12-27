package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/ssh"
)

// Provide real per-workspace Unix sockets and SSH identities without a
// Docker dependency. The full image and actual SSH sessions have a separate
// opt-in Compose integration test.
type fixtureManager struct {
	t                *testing.T
	root             string
	states           runtimeStates
	calls            []managerRequest
	offline          bool
	delayAction      string
	expiredOnRestart bool
}

func (f *fixtureManager) call(_ context.Context, r managerRequest) (runtimeStates, error) {
	f.t.Helper()
	must(f.t, r.validate())
	f.calls = append(f.calls, r)
	if r.Action == f.delayAction {
		time.Sleep(time.Second)
	}
	if f.expiredOnRestart && r.Action == "restart" {
		return nil, fail(http.StatusGone, "临时空间已到期")
	}
	if f.offline {
		return nil, fail(503, "unavailable")
	}
	switch r.Action {
	case "create":
		dir := filepath.Join(f.root, r.ID)
		must(f.t, os.Mkdir(dir, 0700))
		l, err := net.Listen("unix", filepath.Join(dir, "ssh.sock"))
		must(f.t, err)
		f.t.Cleanup(func() { l.Close() })
		_, client, err := ed25519.GenerateKey(rand.Reader)
		must(f.t, err)
		key, err := ssh.MarshalPrivateKey(client, "fixture")
		must(f.t, err)
		must(f.t, os.WriteFile(filepath.Join(dir, "id"), pem.EncodeToMemory(key), 0600))
		f.rotate(r.ID)
		f.states[r.ID] = "running"
	case "start", "restart", "rebuild":
		f.states[r.ID] = "running"
	case "stop":
		f.states[r.ID] = "stopped"
	case "delete":
		delete(f.states, r.ID)
	}
	return f.states, nil
}
func (f *fixtureManager) rotate(id string) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	must(f.t, err)
	key, err := ssh.NewPublicKey(pub)
	must(f.t, err)
	must(f.t, os.WriteFile(filepath.Join(f.root, id, "host.pub"), ssh.MarshalAuthorizedKey(key), 0644))
}
func workspaceServer(t *testing.T) (*testApp, *fixtureManager) {
	t.Helper()
	s := testServer(t)
	// Keep Unix paths short enough for macOS sockaddr_un.
	root, err := os.MkdirTemp("/tmp", "aissh-test-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	s.channels = root
	f := &fixtureManager{t: t, root: root, states: runtimeStates{}}
	s.manager = f
	s.setup()
	return s, f
}
func (s *testApp) space(name string, minutes int) Host {
	s.t.Helper()
	in := workspaceInput{Name: name, Mode: "persistent", TTL: minutes}
	if minutes != 0 {
		in.Mode = "temporary"
	}
	var h Host
	data := s.call("POST", "workspaces", in, "", 200)
	must(s.t, json.Unmarshal(data, &h))
	if bytes.Contains(data, []byte("PRIVATE KEY")) || !workspaceID.MatchString(h.ID) || h.Workspace == nil ||
		h.Workspace.State != "running" || h.Fingerprint == "" || h.Workspace.Network || h.Workspace.Memory != 512 || h.Workspace.CPU != 1 {
		s.t.Fatal("invalid default configuration or unexpected secrets")
	}
	return h
}
func TestWorkspaceLifecycleAndGrants(t *testing.T) {
	s, f := workspaceServer(t)
	h, j := s.space("Codex", 0), s.space("Claude Code", 60)
	if h.Fingerprint == j.Fingerprint || j.Workspace.Expires <= now() {
		t.Fatal("identity or expiration not independent")
	}
	got, err := s.host(h.ID)
	must(t, err)
	if got.socket != filepath.Join(f.root, h.ID, "ssh.sock") || got.secret.Secret == "" {
		t.Fatal("invalid workspace transport")
	}
	var single = s.grant(h.ID, false)
	var shared grant
	must(t, json.Unmarshal(s.call("POST", "tokens", object{"name": "shared", "days": 1, "hosts": []string{h.ID, j.ID}}, "", 200), &shared))
	s.call("GET", "workspaces", nil, single.Token, 403)
	s.call("POST", "workspaces", workspaceInput{Name: "no", Mode: "persistent"}, single.Token, 403)
	path := "workspaces/" + h.ID
	s.call("POST", path+"/stop", object{}, single.Token, 403)
	s.call("DELETE", path, object{"confirm": h.Name}, single.Token, 403)
	s.call("DELETE", "hosts/"+h.ID, object{}, "", 400)
	s.call("POST", "hosts", h, "", 400)
	s.call("POST", "workspaces", workspaceInput{Name: "codex", Mode: "persistent"}, "", 409)
	s.call("POST", "tasks", TaskSpec{Target: j.ID, Command: "pwd"}, single.Token, 403)
	var pending Event
	must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: h.ID, Command: "pwd"}, single.Token, 200), &pending))
	for _, action := range []string{"stop", "restart", "rebuild"} {
		s.call("POST", path+"/"+action, object{}, "", 409)
	}
	s.call("DELETE", path, object{"confirm": h.Name}, "", 409)
	s.call("POST", "tasks/"+strconv.FormatInt(pending.ID, 10)+"/reject", object{}, "", 200)
	s.call("POST", path+"/stop", object{}, "", 200)
	s.call("POST", "tasks", TaskSpec{Target: h.ID, Command: "pwd"}, single.Token, 409)
	for _, op := range []string{"start", "restart", "rebuild"} {
		var updated Host
		must(t, json.Unmarshal(s.call("POST", path+"/"+op, object{}, "", 200), &updated))
		if updated.ID != h.ID || updated.Fingerprint != h.Fingerprint || updated.Workspace.State != "running" {
			t.Fatal("identity changed")
		}
	}
	s.call("DELETE", path, object{"confirm": "wrong"}, "", 400)
	s.call("DELETE", path, object{"confirm": h.Name}, "", 200)
	s.call("GET", "hosts", nil, single.Token, 401)
	s.call("GET", "tasks/"+strconv.FormatInt(pending.ID, 10), nil, shared.Token, 404)
	again := s.space(h.Name, 0)
	if again.ID == h.ID {
		t.Fatal("name reuse must not reuse grants")
	}
	var allowed []Host
	must(t, json.Unmarshal(s.call("GET", "hosts", nil, shared.Token, 200), &allowed))
	if len(allowed) != 1 || allowed[0].ID != j.ID {
		t.Fatal("incorrect scope after target deletion")
	}
	events, err := s.events(t.Context(), Actor{Admin: true}, "workspace", "", "success", h.ID, 0)
	must(t, err)
	if len(events) != 6 || !strings.Contains(events[0].Detail, "删除") {
		t.Fatal("lifecycle audit missing")
	}
	f.rotate(again.ID)
	if _, err = s.host(again.ID); err == nil {
		t.Fatal("changed host key was trusted")
	}
	must(t, s.reconcile(context.Background()))
	saved, err := s.workspaceHost(again.ID)
	must(t, err)
	if saved.Workspace.State != "error" || saved.Fingerprint != again.Fingerprint {
		t.Fatal("pin not preserved")
	}
}
func TestExpiredCloudCleanupRetry(t *testing.T) {
	s, f := workspaceServer(t)
	h := s.space("短期", 1)
	g := s.grant(h.ID, false)
	var event Event
	must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: h.ID, Command: "echo demo"}, g.Token, 200), &event))
	h.Workspace.Expires = now() - 1
	must(t, s.state(h, "running"))
	s.call("POST", "tasks", TaskSpec{Target: h.ID, Command: "pwd"}, g.Token, 410)
	s.call("POST", "workspaces/"+h.ID+"/start", object{}, "", 410)
	f.offline = true
	must(t, s.reconcile(context.Background()))
	var state string
	var encrypted []byte
	must(t, s.db.QueryRow("SELECT state,secret FROM events WHERE id=?", event.ID).Scan(&state, &encrypted))
	if state != "rejected" || len(encrypted) > 0 {
		t.Fatal("expired pending command retained")
	}
	saved, err := s.workspaceHost(h.ID)
	must(t, err)
	if saved.Workspace.State != "deleting" {
		t.Fatal("failed cleanup should be retried")
	}
	// Expiration must retire the grant even if the manager is offline.
	s.call("GET", "hosts", nil, g.Token, 401)
	f.offline = false
	must(t, s.reconcile(context.Background()))
	must(t, s.reconcile(context.Background()))
	s.call("GET", "hosts", nil, g.Token, 401)
	if _, err = s.workspaceHost(h.ID); err == nil {
		t.Fatal("expired workspace remains")
	}
	events, err := s.events(t.Context(), Actor{Admin: true}, "workspace", "", "success", h.ID, 0)
	must(t, err)
	if len(events) != 2 || events[0].Owner != "system" || !strings.Contains(events[0].Detail, "到期") {
		t.Fatal("missing automatic expiry audit")
	}
}

func TestAutoCleanupSurvivesMissingAuditWrite(t *testing.T) {
	s, f := workspaceServer(t)
	h := s.space("expires", 1)
	keep := s.space("keep", 0)
	var g grant
	must(t, json.Unmarshal(s.call("POST", "tokens", object{
		"name": "both", "hosts": []string{h.ID, keep.ID}, "days": 1,
	}, "", 200), &g))
	h.Workspace.Expires = now() - 1
	must(t, s.state(h, "running"))
	_, err := s.db.Exec(`CREATE TEMP TRIGGER pause_cleanup_audit BEFORE INSERT ON events
 WHEN NEW.kind='workspace' AND NEW.owner='system' AND NEW.state='success'
 BEGIN SELECT RAISE(ABORT,'storage busy'); END`)
	must(t, err)
	must(t, s.reconcile(t.Context()))
	if f.states[h.ID] != "" || f.states[keep.ID] != "running" {
		t.Fatal("wrong space removed by manager")
	}
	// The physical files are gone. A durable deletion intent is still
	// needed to record completion, even across a subsequent service restart.
	saved, err := s.workspaceHost(h.ID)
	must(t, err)
	if saved.Workspace.State != "deleting" {
		t.Fatal("failed audit lost the deletion intent")
	}
	u, err := s.tokenActor(t.Context(), "id", g.ID)
	must(t, err)
	if !slices.Equal(u.Hosts, []string{keep.ID}) {
		t.Fatalf("expired grant persisted or other grant removed: %v", u.Hosts)
	}
	must(t, s.db.Close())
	restarted := testAdminServer(t, s.dir, nil)
	restarted.manager, restarted.channels = f, f.root
	must(t, restarted.reconcile(t.Context()))
	must(t, restarted.reconcile(t.Context()))
	spaces, err := restarted.workspaceHosts(t.Context())
	must(t, err)
	if len(spaces) != 1 || spaces[0].ID != keep.ID {
		t.Fatal("cleanup was not completed after restart")
	}
	var written int
	must(t, restarted.db.QueryRow(`SELECT count(*) FROM events e JOIN audit_pending p ON p.event_id=e.id
 WHERE e.target=? AND e.kind='workspace' AND e.owner='system' AND p.state='success'`, h.ID).Scan(&written))
	if written != 1 {
		t.Fatalf("expected one automatic cleanup record, got %d", written)
	}
}

func TestWorkspaceCreationWaitDoesNotConsumeTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := workspaceServer(t)
		// Hold the only DB connection until the request is waiting for admission.
		conn, err := s.db.Conn(t.Context())
		must(t, err)
		go func() {
			synctest.Wait()
			time.Sleep(10 * time.Second)
			conn.Close()
		}()
		h := s.space("短期", 1)
		if h.Workspace.Created != now() || h.Workspace.Expires != now()+60000 {
			t.Fatal("time spent waiting to create the workspace reduced its lifetime")
		}
	})
}

func TestWorkspaceExpiresWhileManagerBusy(t *testing.T) {
	for _, action := range []string{"restart", "list", "restart expired"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := workspaceServer(t)
				h := s.space("短期", 1)
				time.Sleep(59 * time.Second)
				if action == "list" {
					f.delayAction = action
					must(t, s.reconcile(t.Context()))
				} else {
					f.delayAction = "restart"
					f.expiredOnRestart = action == "restart expired"
					s.call("POST", "workspaces/"+h.ID+"/restart", object{}, "", 410)
				}
				var failed int
				must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='workspace' AND target=? AND owner='system' AND state='failed'", h.ID).Scan(&failed))
				if failed != 0 {
					t.Error("healthy manager was marked unavailable during cleanup")
				}
				list, err := s.workspaceHosts(t.Context())
				must(t, err)
				if len(list) != 0 || f.states[h.ID] != "" {
					t.Fatal("workspace expired during manager call but stayed active")
				}
			})
		})
	}
}

func TestWorkspaceExpiryDuringManagerFailure(t *testing.T) {
	for _, action := range []string{"list", "restart", "delete"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := workspaceServer(t)
				h := s.space("temporary", 1)
				g := s.grant(h.ID, false)
				var job Event
				if action == "list" {
					must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: h.ID, Command: "pwd"}, g.Token, 200), &job))
				}
				time.Sleep(59 * time.Second)
				before := len(f.calls)
				f.delayAction, f.offline = action, true
				switch action {
				case "list":
					var e apiError
					if err := s.reconcile(t.Context()); !errors.As(err, &e) || e.status != 503 {
						t.Fatalf("expected list error, got %v", err)
					}
				case "restart":
					s.call("POST", "workspaces/"+h.ID+"/restart", object{}, "", 410)
				case "delete":
					s.call("DELETE", "workspaces/"+h.ID, object{"confirm": h.Name}, "", 503)
				}
				if n := len(f.calls) - before; n != 1 {
					t.Fatalf("immediately called the unavailable manager %d times", n)
				}
				got, err := s.workspaceHost(h.ID)
				must(t, err)
				if got.Workspace.State != "deleting" {
					t.Fatalf("expired workspace left in %q after manager failure", got.Workspace.State)
				}
				s.call("GET", "hosts", nil, g.Token, 401)
				if job.ID != 0 {
					var state string
					var cleared bool
					must(t, s.db.QueryRow("SELECT state,secret IS NULL FROM events WHERE id=?", job.ID).Scan(&state, &cleared))
					if state != "rejected" || !cleared {
						t.Fatalf("pending request: %s, cleared=%t", state, cleared)
					}
				}
				f.offline = false
				must(t, s.reconcile(t.Context()))
				list, err := s.workspaceHosts(t.Context())
				must(t, err)
				if len(list) != 0 || f.states[h.ID] != "" {
					t.Fatal("cleanup did not complete after recovery")
				}
			})
		})
	}
}

func TestWorkspaceReconcileAfterServiceRestart(t *testing.T) {
	s, f := workspaceServer(t)
	persistent := s.space("持久", 0)
	temporary := s.space("临时", 60)
	elapsed := s.space("到期", 1)
	g := s.grant(elapsed.ID, false)

	// A stop and a create completed in the manager before the Web service
	// saved their results. The manager also swept a space while Web was down.
	must(t, s.state(persistent, "updating"))
	f.states[persistent.ID] = "stopped"
	pin := temporary.Fingerprint
	temporary.Fingerprint = ""
	must(t, s.state(temporary, "creating"))
	elapsed.Workspace.Expires = now() - 1
	must(t, s.state(elapsed, "running"))
	must(t, s.db.Close())
	delete(f.states, elapsed.ID)

	restarted := testAdminServer(t, s.dir, nil)
	restarted.manager, restarted.channels = f, f.root
	must(t, restarted.reconcile(t.Context()))
	restarted.call("GET", "hosts", nil, g.Token, 401)
	stopped, err := restarted.workspaceHost(persistent.ID)
	must(t, err)
	if stopped.Workspace.State != "stopped" || stopped.Workspace.Expires != 0 || stopped.Fingerprint != persistent.Fingerprint {
		t.Fatal("persistent state or identity changed")
	}
	running, err := restarted.host(temporary.ID)
	must(t, err)
	if running.Workspace.Expires != temporary.Workspace.Expires || running.Fingerprint != pin {
		t.Fatal("temporary deadline or identity changed")
	}
}

func TestStandaloneResumeUncommittedCreation(t *testing.T) {
	s, f := workspaceServer(t)
	s.standalone = true
	known := s.space("existing", 0)
	delete(f.states, known.ID)
	// Web committed the request but the supervisor stopped before committing
	// the identity. Preserve the exact original deadline, ID and resources.
	in := workspaceInput{Name: "resume", Mode: "temporary", TTL: 50, Memory: 1024, CPU: 2, Network: true}
	h, err := in.host()
	must(t, err)
	_, err = s.db.Exec("INSERT INTO hosts(id,name,public,secret) VALUES(?,?,?,X'')", h.ID, h.Name, jsonBytes(h))
	must(t, err)
	f.calls = nil
	for range 2 {
		must(t, s.reconcile(t.Context()))
	}
	recovered, err := s.workspaceHost(h.ID)
	must(t, err)
	if recovered.Workspace.State != "running" || recovered.Fingerprint == "" ||
		recovered.Workspace.resources != h.Workspace.resources || recovered.Workspace.Created != h.Workspace.Created {
		t.Fatal("creation was not resumed with its original parameters")
	}
	if len(f.calls) != 3 || f.calls[1].Action != "create" || f.calls[1].ID != h.ID || *f.calls[1].Spec != h.Workspace.resources {
		t.Fatalf("unexpected recovery requests: %+v", f.calls)
	}
	missing, err := s.workspaceHost(known.ID)
	must(t, err)
	if missing.Workspace.State != "missing" || missing.Fingerprint != known.Fingerprint {
		t.Fatal("an existing workspace was silently recreated")
	}
	var logged int
	must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE target=? AND owner='system' AND kind='workspace' AND state='success'", h.ID).Scan(&logged))
	if logged != 1 {
		t.Fatalf("expected one audited recovery, got %d", logged)
	}
}

func TestWorkspaceValidationAndRollback(t *testing.T) {
	s, f := workspaceServer(t)
	s.call("POST", "workspaces/cloud/restart", object{}, "", 404)
	s.call("DELETE", "workspaces/cloud", object{"confirm": "CloudShell"}, "", 404)
	for _, in := range []object{
		{"name": "cloudShell", "mode": "persistent"},
		{"name": "../bad", "mode": "persistent"},
		{"name": "bad\u202e", "mode": "temporary", "ttlMinutes": 2},
		{"name": "ok", "mode": "temporary", "ttlMinutes": 0},
		{"name": "ok", "mode": "temporary", "ttlMinutes": 10081},
		{"name": "ok", "mode": "persistent", "ttlMinutes": 1},
		{"name": "ok", "mode": "persistent", "cpu": 12},
		{"name": "ok", "mode": "persistent", "memory": 128},
		{"name": "ok", "mode": "persistent", "image": "not-allowed"},
		{"name": "ok", "mode": "persistent", "workspace": object{}},
	} {
		s.call("POST", "workspaces", in, "", 400)
	}
	if len(f.calls) != 0 {
		t.Fatal("invalid request reached manager")
	}
	f.offline = true
	in := workspaceInput{Name: "test", Mode: "persistent"}
	s.call("POST", "workspaces", in, "", 503)
	f.offline = false
	must(t, s.reconcile(context.Background()))
	list, err := s.workspaceHosts(t.Context())
	must(t, err)
	if len(list) != 0 {
		t.Fatal("failed creation left orphan record")
	}
	for i := range maxWorkspaces {
		s.space("test-"+strconv.Itoa(i), 0)
	}
	s.call("POST", "workspaces", in, "", 409)
}

func TestManagerContract(t *testing.T) {
	m := &dockerManager{project: "fixture"}
	id := "cs-0123456789abcdef01234567"
	spec := resources{CPU: 1.5, Memory: 4096, Expires: time.Now().Add(time.Hour).UnixMilli()}
	for _, r := range []managerRequest{
		{Action: "delete", ID: "cloud"},
		{Action: "start", ID: id, Spec: &spec},
		{Action: "create", ID: "../" + id, Spec: &spec},
		{Action: "create", ID: id, Spec: &resources{CPU: 1, Memory: 2048, Expires: now() - 1}},
		{Action: "create", ID: id, Spec: &resources{CPU: 99, Memory: 2048}},
		{Action: "exec", ID: id},
		{Action: "list", ID: id},
	} {
		if r.validate() == nil {
			t.Fatal("manager accepted invalid operation")
		}
	}
	r := httptest.NewRequest("POST", "http://manager/workspaces", strings.NewReader(`{"action":"list","image":"other"}`))
	w := httptest.NewRecorder()
	m.handle(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatal("unknown input accepted")
	}
	cfg := m.config(id, "trusted", spec)
	hc := cfg["HostConfig"].(object)
	mounts := hc["Mounts"].([]object)
	if cfg["Image"] != "trusted" || !slices.Equal(cfg["Cmd"].([]string), []string{"cloud"}) ||
		len(mounts) != 2 || mounts[1]["VolumeOptions"].(object)["Subpath"] != id ||
		mounts[1]["Source"] != "fixture_channels" || mounts[0]["Source"] != "fixture-"+id+"-home" ||
		hc["Memory"] != int64(4096)<<20 || hc["NetworkMode"] != "none" || hc["ReadonlyRootfs"] != true ||
		!slices.Contains(hc["SecurityOpt"].([]string), "no-new-privileges:true") ||
		hc["RestartPolicy"].(object)["Name"] != "no" || strings.Contains(string(jsonBytes(cfg)), "docker.sock") {
		t.Fatal("unsafe workspace profile")
	}
	spec.Network = true
	net := m.config(id, "trusted", spec)["HostConfig"].(object)["NetworkMode"]
	if net != "fixture-"+id+"-net" {
		t.Fatal("unexpected network")
	}
}

func testDockerClient(t *testing.T, handler http.HandlerFunc) *http.Client {
	t.Helper()
	api := httptest.NewServer(handler)
	t.Cleanup(api.Close)
	client := api.Client()
	transport := client.Transport.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", api.Listener.Addr().String())
	}
	client.Transport = transport
	return client
}

func TestManagerImage(t *testing.T) {
	const ref = "cppla/aissh:latest"
	const entry = "/usr/local/bin/aissh"
	id := "sha256:" + strings.Repeat("a", 64)
	t.Setenv("AISSH_IMAGE", ref)
	for _, tc := range []struct {
		name, label, entrypoint, imageID string
		valid                            bool
	}{
		{"unified", "1", entry, id, true},
		{"legacy", "", entry, id, false},
		{"wrong role dispatcher", "1", "/bin/sh", id, false},
		{"invalid ID", "1", entry, "sha256:abc", false},
		{"missing", "", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := testDockerClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/v1.45/images/"+ref+"/json" {
					t.Error("unexpected Docker operation")
				}
				if tc.imageID == "" {
					http.NotFound(w, r)
					return
				}
				_ = reply(w, object{"Id": tc.imageID, "Config": object{
					"Labels": labels{"io.aissh.runtime": tc.label}, "Entrypoint": []string{tc.entrypoint},
				}})
			})
			manager := dockerManager{project: "project", docker: client}
			got, err := manager.image(t.Context())
			if tc.valid {
				if err != nil || got != id {
					t.Fatalf("image ID = %q, err = %v", got, err)
				}
			} else {
				var rejected apiError
				if got != "" || !errors.As(err, &rejected) || rejected.status != 503 {
					t.Fatalf("unexpected acceptance of incompatible image: %q, %v", got, err)
				}
			}
		})
	}
}

func TestDockerResourceOwnership(t *testing.T) {
	id := "cs-123456789012345678901234"
	var calls int
	client := testDockerClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("unexpected Docker mutation")
		}
		calls++
		switch r.URL.Path {
		case "/v1.45/volumes":
			_ = reply(w, object{"Volumes": []volumeInfo{
				{Name: "project-" + id + "-home", Driver: "local", Labels: labels{labelWorkspace: id, labelProject: "different"}},
			}})
		case "/v1.45/containers/json":
			_ = reply(w, []containerInfo{{ID: strings.Repeat("a", 64), Names: []string{"/project-" + id}, Labels: labels{labelWorkspace: id, labelProject: "other"}}})
		default:
			t.Error("unexpected Docker request")
		}
	})
	m := dockerManager{project: "project", docker: client}
	_, err := m.operate(context.Background(), managerRequest{Action: "stop", ID: id})
	var rejected apiError
	if !errors.As(err, &rejected) || rejected.status != 409 || calls != 2 {
		t.Fatal("foreign resources accepted")
	}
}
