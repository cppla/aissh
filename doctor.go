package main

import (
	"net/http"
	"runtime/debug"
)

// Source archives and Docker builds need no Git checkout. A VCS stamp,
// when available, distinguishes local builds of the same release.
const releaseVersion = "3.0.0"

var appVersion = buildVersion()

func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return releaseVersion
	}
	var rev, dirty string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = ".dirty"
			}
		}
	}
	if len(rev) >= 12 {
		return releaseVersion + "+" + rev[:12] + dirty
	}
	return releaseVersion
}

var agentFeatures = []string{"task_filters", "task_wait", "output_pages", "output_tail", "cancel_retry"}

type agentStatus struct {
	Version  string   `json:"version"`
	Features []string `json:"features"`
	Approval string   `json:"approval"`
	Expires  int64    `json:"expires"`
	Targets  int      `json:"targets"`
	Inactive int      `json:"inactive"`
}

// Only report the current grant. No SSH connection, account name, host
// details, task submission or writes to the usage/audit tables.
func (a *App) doctorStatus(w http.ResponseWriter, r *http.Request) error {
	u, err := a.bearerActor(r)
	if err != nil {
		return err
	}
	hosts, err := a.hosts(r.Context(), u)
	if err != nil {
		return err
	}
	return reply(w, grantStatus(u, hosts))
}

func grantStatus(u Actor, hosts []hostRecord) agentStatus {
	v := agentStatus{Version: appVersion, Features: agentFeatures, Approval: "manual", Expires: u.Expires, Targets: len(hosts)}
	if u.Auto {
		v.Approval = "automatic"
	}
	for _, h := range hosts {
		if h.Workspace != nil && h.Workspace.State != "running" {
			v.Inactive++
		}
	}
	return v
}
