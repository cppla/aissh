package main

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Inspection requests always identify exact inventory IDs. No shell options.
const maxInspectionTargets = 10
const maxInspectionDisks = 8

type InspectionRequest struct {
	Targets   []string `json:"targets" jsonschema:"One to ten distinct authorized Linux SSH host IDs from list_hosts, in result order."`
	RequestID string   `json:"request_id,omitempty" jsonschema:"For manual approval, reuse a unique key when retrying the same batch."`
}

// A host name is never resolved into an ID for inspections. Authorization
// and inventory membership are checked by the API for the entire batch.
var inspectionHostID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func checkInspectionInput(in InspectionRequest) error {
	if len(in.Targets) < 1 || len(in.Targets) > maxInspectionTargets {
		return fmt.Errorf("请指定 1 至 %d 个 SSH 主机 ID", maxInspectionTargets)
	}
	seen := make(map[string]bool, len(in.Targets))
	for _, id := range in.Targets {
		if !inspectionHostID.MatchString(id) || !isSSHHostID(id) || seen[id] {
			return errors.New("请使用授权列表中互不重复的 SSH 主机 ID")
		}
		seen[id] = true
	}
	if len(in.RequestID) > 100 || !utf8.ValidString(in.RequestID) || strings.TrimSpace(in.RequestID) != in.RequestID {
		return errors.New("巡检请求标识不能超过 100 字节或含首尾空白")
	}
	return nil
}

type InspectionResponse struct {
	Results []InspectionResult `json:"results"`
}
type InspectionResult struct {
	Target      string    `json:"target"`
	Name        string    `json:"name"`
	State       string    `json:"state"`
	Reason      string    `json:"reason,omitempty" jsonschema:"Failure category. For host_key_mismatch stop and ask the administrator to verify the host identity."`
	Message     string    `json:"message,omitempty"`
	CollectedAt int64     `json:"collected_at,omitempty"`
	Cached      bool      `json:"cached,omitempty"`
	Info        *HostInfo `json:"info,omitempty"`
	TaskID      int64     `json:"task_id,omitempty"`
	ReviewURL   string    `json:"review_url,omitempty"`
}

// Treat diagnostics as data from an untrusted peer. Only these categories
// and locally defined messages may reach the caller, never raw SSH output.
func (v *InspectionResult) setFailure(reason string) {
	v.State, v.Reason = "failed", reason
	switch reason {
	case "host_key_mismatch":
		v.Message = errFingerprint.Error()
	case "ssh_unreachable":
		v.Message = errSSHUnreachable.Error()
	case "ssh_login_failed":
		v.Message = errSSHLogin.Error()
	case "host_changed":
		v.Message = "主机配置已变化，请重新核对目标"
	case "metrics_unavailable":
		v.Message = "无法读取系统指标，请确认目标为 Linux 且允许巡检"
	default:
		v.Reason, v.Message = "", "巡检失败"
	}
}

type HostInfo struct {
	OS              string     `json:"os,omitempty"`
	Arch            string     `json:"arch,omitempty"`
	UptimeSeconds   *int64     `json:"uptime_seconds,omitempty"`
	CPUCores        int        `json:"cpu_cores,omitempty"`
	CPUPercent      *float64   `json:"cpu_percent,omitempty"`
	MemoryTotal     int64      `json:"memory_total,omitempty"`
	MemoryAvailable *int64     `json:"memory_available,omitempty"`
	Disks           []DiskInfo `json:"disks,omitempty"`
	Load            []float64  `json:"load,omitempty"`
	LatencyMS       *int64     `json:"latency_ms,omitempty"`
	DisksTruncated  bool       `json:"disks_truncated,omitempty"`
}
type DiskInfo struct {
	Mount string `json:"mount"`
	Total int64  `json:"total"`
	Used  int64  `json:"used"`
}

// Keep mount validation identical for SSH output and decoded API responses.
func (h HostInfo) validDisks() bool {
	if len(h.Disks) > maxInspectionDisks || h.DisksTruncated && len(h.Disks) != maxInspectionDisks {
		return false
	}
	seen := make(map[string]bool)
	for i, d := range h.Disks {
		if d.Total <= 0 || d.Used < 0 || d.Used > d.Total || seen[d.Mount] || i == 0 && d.Mount != "/" ||
			!inspectionText(d.Mount, 512) || !path.IsAbs(d.Mount) || path.Clean(d.Mount) != d.Mount {
			return false
		}
		seen[d.Mount] = true
	}
	return true
}
