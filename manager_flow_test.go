package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type managerFlowTransport http.HandlerFunc

func (f managerFlowTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	w := httptest.NewRecorder()
	f(w, r)
	return w.Result(), nil
}

func TestManagerWorkspaceFlow(t *testing.T) {
	const id = "cs-123456789012345678901234"
	const name = "project-" + id
	const ref = "registry.example:5000/team/aissh:v2"
	t.Setenv("AISSH_IMAGE", ref)
	oldID := strings.Repeat("a", 64)
	image := "sha256:" + strings.Repeat("b", 64)
	newID := strings.Repeat("c", 64)
	spec := resources{CPU: 1.5, Memory: 768, Expires: time.Now().Add(time.Hour).UnixMilli(), Network: true}
	expiry := strconv.FormatInt(spec.Expires, 10)
	volume := volumeInfo{Name: name + "-home", Driver: "local", Labels: labels{
		labelProject: "project", labelWorkspace: id, labelExpires: expiry, "io.aissh.spec": string(jsonBytes(spec)),
	}}
	for _, tc := range []struct {
		name, action, state, failure string
		want                         []string
	}{
		{"already running", "start", "running", "", nil},
		{"start existing image", "start", "exited", "", []string{"start old"}},
		{"restart existing image", "restart", "running", "", []string{"stop", "start old"}},
		{"restart stopped container", "restart", "exited", "stopped", nil},
		{"exit between list and stop", "restart", "running", "stopped", []string{"stop"}},
		{"missing image", "rebuild", "running", "image", []string{"image"}},
		{"network unavailable", "rebuild", "running", "network", []string{"image", "network"}},
		{"channel unavailable", "rebuild", "running", "channel", []string{"image", "network"}},
		{"incomplete workspace marker", "rebuild", "running", "marker", []string{"image", "network"}},
		{"wrong workspace marker", "rebuild", "running", "wrong-id", []string{"image", "network"}},
		{"switch image", "rebuild", "running", "", []string{"image", "network", "remove", "create", "start new"}},
		{"recover missing container", "rebuild", "", "", []string{"image", "network", "create", "start new"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			channels := t.TempDir()
			dir := filepath.Join(channels, id)
			sock := filepath.Join(dir, "ssh.sock")
			if tc.failure == "channel" {
				must(t, os.WriteFile(dir, nil, 0600))
			} else {
				must(t, os.Mkdir(dir, 0711))
				marker := id
				switch tc.failure {
				case "marker":
					marker = ""
				case "wrong-id":
					marker = "cs-000000000000000000000000"
				}
				must(t, os.WriteFile(filepath.Join(dir, ".workspace"), []byte(marker), 0600))
				must(t, os.WriteFile(filepath.Join(dir, "id"), []byte("existing identity"), 0600))
				must(t, os.WriteFile(sock, nil, 0600))
			}
			m := dockerManager{project: "project", channels: channels}
			old := containerInfo{ID: oldID, State: tc.state, Names: []string{"/" + name},
				Labels: labels{labelProject: "project", labelWorkspace: id, labelExpires: expiry}}
			engine := managerFlowTransport(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /v1.45/volumes":
					must(t, reply(w, object{"Volumes": []volumeInfo{volume}}))
				case "GET /v1.45/containers/json":
					var containers []containerInfo
					if tc.state != "" {
						containers = append(containers, old)
					}
					must(t, reply(w, containers))
				case "GET /v1.45/images/" + ref + "/json":
					calls = append(calls, "image")
					if tc.failure == "image" {
						http.NotFound(w, r)
						return
					}
					must(t, reply(w, object{"Id": image, "Config": object{
						"Labels": labels{"io.aissh.runtime": "1"}, "Entrypoint": []string{"/usr/local/bin/aissh"},
					}}))
				case "GET /v1.45/networks/" + name + "-net":
					calls = append(calls, "network")
					if tc.failure == "network" {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					must(t, reply(w, networkInfo{ID: strings.Repeat("d", 64), Name: name + "-net", Driver: "bridge", Labels: old.Labels}))
				case "DELETE /v1.45/containers/" + oldID:
					calls = append(calls, "remove")
				case "POST /v1.45/containers/" + oldID + "/stop":
					calls = append(calls, "stop")
					if tc.failure == "stopped" {
						w.WriteHeader(http.StatusNotModified)
					}
				case "POST /v1.45/containers/create":
					calls = append(calls, "create")
					body, err := io.ReadAll(r.Body)
					must(t, err)
					if r.URL.Query().Get("name") != name || !bytes.Equal(body, jsonBytes(m.config(id, image, spec))) {
						t.Fatalf("expected pinned image and original workspace config, got %s", body)
					}
					must(t, reply(w, object{"Id": newID}))
				case "POST /v1.45/containers/" + oldID + "/start", "POST /v1.45/containers/" + newID + "/start":
					if _, err := os.Stat(sock); !os.IsNotExist(err) {
						t.Fatal("stale socket remained on start")
					}
					if strings.Contains(r.URL.Path, oldID) {
						calls = append(calls, "start old")
					} else {
						calls = append(calls, "start new")
					}
				default:
					t.Fatalf("unexpected request %s %s", r.Method, r.URL)
				}
			})
			m.docker = &http.Client{Transport: engine}
			states, err := m.operate(t.Context(), managerRequest{Action: tc.action, ID: id})
			if !slices.Equal(calls, tc.want) {
				t.Fatalf("Docker operations = %v, want %v", calls, tc.want)
			}
			if tc.failure == "stopped" {
				if err != errRestartNotRunning {
					t.Fatalf("expected stopped workspace conflict, got %v", err)
				}
			} else if tc.failure != "" {
				if err == nil {
					t.Fatal("expected rebuild to fail")
				}
			} else if err != nil || states[id] != "running" {
				t.Fatalf("states = %v, err = %v", states, err)
			}
			if tc.failure != "channel" {
				b, err := os.ReadFile(filepath.Join(dir, "id"))
				if err != nil || string(b) != "existing identity" {
					t.Fatal("existing identity was lost")
				}
				if len(calls) == 0 || tc.failure != "" {
					_, err = os.Stat(sock)
					must(t, err)
				}
			}
		})
	}
}

// Another cleanup may have removed the network after the lookup. That
// should not postpone deletion of the workspace's other resources.
func TestManagerNetworkGoneDuringRemoval(t *testing.T) {
	const id = "cs-123456789012345678901234"
	m := dockerManager{project: "project"}
	n := networkInfo{ID: strings.Repeat("d", 64), Name: m.name(id) + "-net", Driver: "bridge", Labels: labels{labelProject: m.project, labelWorkspace: id}}
	status := http.StatusNotFound
	m.docker = &http.Client{Transport: managerFlowTransport(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1.45/networks/" + n.Name:
			must(t, reply(w, n))
		case "DELETE /v1.45/networks/" + n.ID:
			w.WriteHeader(status)
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	})}
	must(t, m.network(t.Context(), id, false))
	status = http.StatusServiceUnavailable
	if err := m.network(t.Context(), id, false); err == nil {
		t.Fatal("network deletion failure was ignored")
	}
}
