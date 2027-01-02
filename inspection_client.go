package main

import (
	"context"
	"errors"
	"fmt"
	"time"
)

func (p profile) inspect(ctx context.Context, in InspectionRequest) (InspectionResponse, error) {
	if err := checkInspectionInput(in); err != nil {
		return InspectionResponse{}, err
	}
	generated := in.RequestID == ""
	if generated {
		in.RequestID = randomID(16)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var out InspectionResponse
	err := p.request(ctx, "inspect", in, &out)
	if err == nil {
		if p.checkInspectionResults(in.Targets, out.Results) {
			return out, nil
		}
		err = errors.New("AiSSH 返回的巡检信息不完整或目标顺序不符")
	}
	if requestRejected(err) {
		return InspectionResponse{}, err
	}
	// A manual grant may already have created approvals. Never submit twice.
	return InspectionResponse{}, fmt.Errorf("无法确认巡检结果（%w）。重试同一批巡检时请沿用 %s", err, p.retryKey(in.RequestID, generated))
}

func (p profile) checkInspectionResults(targets []string, results []InspectionResult) bool {
	if len(results) == 0 || len(results) != len(targets) {
		return false
	}
	manual := results[0].TaskID != 0
	if manual && p.bridge != nil && p.bridge.inspectOnly {
		return false
	}
	seen := make(map[int64]bool)
	for i := range results {
		v := &results[i]
		if v.Target != targets[i] || !validName(v.Name) || (v.TaskID != 0) != manual {
			return false
		}
		// Never take a URL or a raw SSH error from the response.
		reason := v.Reason
		v.ReviewURL, v.Message, v.Reason = "", "", ""
		if (manual || v.State != "success") && (v.CollectedAt != 0 || v.Cached) {
			return false
		}
		if manual {
			// A retry returns the original receipts at their current states.
			// Even a completed task's output belongs to the task endpoint.
			if v.TaskID <= 0 || seen[v.TaskID] || taskStates[v.State] == "" || v.Info != nil {
				return false
			}
			seen[v.TaskID] = true
			if v.State == "pending" {
				v.ReviewURL = p.reviewURL(v.TaskID)
			}
			if p.bridge != nil {
				v.Message = fmt.Sprintf(`请用 get_task({"id":%d}) 查看任务详情`, v.TaskID)
			} else {
				v.Message = fmt.Sprintf("请用 aissh task %d 查看任务详情", v.TaskID)
			}
			continue
		}
		if (v.Info != nil) != (v.State == "success") {
			return false
		}
		switch v.State {
		case "success":
			if v.CollectedAt < 0 || v.Cached && v.CollectedAt == 0 || !v.Info.validMetrics() {
				return false
			}
		case "failed":
			v.setFailure(reason)
		case "timeout":
			v.Message = "巡检超时"
		case "canceled":
			v.Message = "巡检已取消"
		default:
			return false
		}
	}
	return true
}

// Preserve partial samples and true zeroes. Reject contradictory readings
// instead of passing them to an operator or an automated client as success.
func (h HostInfo) validMetrics() bool {
	if h.OS != "" && !inspectionText(h.OS, 160) || h.Arch != "" && !inspectionArch.MatchString(h.Arch) ||
		h.UptimeSeconds != nil && *h.UptimeSeconds < 0 || h.LatencyMS != nil && *h.LatencyMS < 0 ||
		h.CPUCores < 0 || h.CPUCores > 1<<20 || h.CPUPercent != nil && (*h.CPUPercent < 0 || *h.CPUPercent > 100) ||
		h.MemoryTotal < 0 || h.MemoryAvailable != nil && (h.MemoryTotal == 0 || *h.MemoryAvailable < 0 || *h.MemoryAvailable > h.MemoryTotal) {
		return false
	}
	if len(h.Load) != 0 && (len(h.Load) != 3 || h.Load[0] < 0 || h.Load[1] < 0 || h.Load[2] < 0) {
		return false
	}
	hasData := h.OS != "" || h.Arch != "" || h.UptimeSeconds != nil || h.LatencyMS != nil ||
		h.CPUCores > 0 || h.CPUPercent != nil || h.MemoryTotal > 0 || len(h.Disks) > 0 || len(h.Load) > 0
	return hasData && h.validDisks()
}
