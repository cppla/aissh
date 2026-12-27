package main

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Operations can start while a space is still valid and lose its last
// second while waiting for the Engine. Do not start an expired container.
func TestManagerExpiryBeforeStart(t *testing.T) {
	for _, action := range []string{"restart", "rebuild"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const id = "cs-123456789012345678901234"
				m := dockerManager{project: "project", channels: t.TempDir()}
				spec := resources{CPU: 1, Memory: 512, Expires: now() + 1000}
				l := labels{labelProject: m.project, labelWorkspace: id, labelExpires: strconv.FormatInt(spec.Expires, 10), "io.aissh.spec": string(jsonBytes(spec))}
				vol := volumeInfo{Name: m.name(id) + "-home", Driver: "local", Labels: l}
				old := containerInfo{ID: strings.Repeat("a", 64), State: "running", Names: []string{"/" + m.name(id)}, Labels: l}
				t.Setenv("AISSH_IMAGE", "fixture")
				started := false
				m.docker = &http.Client{Transport: managerFlowTransport(func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "GET /v1.45/volumes":
						must(t, reply(w, object{"Volumes": []volumeInfo{vol}}))
					case "GET /v1.45/containers/json":
						must(t, reply(w, []containerInfo{old}))
					case "GET /v1.45/images/fixture/json":
						must(t, reply(w, object{"Id": "sha256:" + strings.Repeat("b", 64), "Config": object{"Labels": labels{"io.aissh.runtime": "1"}, "Entrypoint": []string{"/usr/local/bin/aissh"}}}))
					case "DELETE /v1.45/containers/" + old.ID:
					case "POST /v1.45/containers/" + old.ID + "/stop":
						time.Sleep(time.Second)
					case "POST /v1.45/containers/create":
						time.Sleep(time.Second)
						must(t, reply(w, object{"Id": strings.Repeat("c", 64)}))
					case "POST /v1.45/containers/" + old.ID + "/start", "POST /v1.45/containers/" + strings.Repeat("c", 64) + "/start":
						started = true
					default:
						t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
					}
				})}
				states, err := m.operate(t.Context(), managerRequest{Action: action, ID: id})
				var ae apiError
				if !spec.expired() || started || !errors.As(err, &ae) || ae.status != 410 {
					t.Fatalf("expired=%t attemptedStart=%t states=%v err=%v", spec.expired(), started, states, err)
				}
			})
		})
	}
}
