package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
)

func (p *mcpBridge) request(ctx context.Context, path string, in, out any) error {
	method := "GET"
	var body io.Reader
	if in != nil {
		method = "POST"
		body = bytes.NewReader(jsonBytes(in))
	}
	req, e := http.NewRequestWithContext(ctx, method, p.origin+"/api/"+path, body)
	if e != nil {
		return e
	}
	req.Header.Set("Content-Type", "application/json")
	resp, e := p.call(req)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	bodyLimit := &io.LimitedReader{R: resp.Body, N: (10 << 20) + 1}
	d := json.NewDecoder(bodyLimit)
	d.UseNumber()
	if resp.StatusCode != 200 {
		var j struct{ Error string }
		if d.Decode(&j) == nil && j.Error != "" {
			return fail(resp.StatusCode, j.Error)
		}
		return fail(resp.StatusCode, fmt.Sprintf("AiSSH HTTP %d", resp.StatusCode))
	}
	// Decode into the supplied pointer, retaining a top-level null as nil.
	if e = d.Decode(&out); e != nil {
		return e
	}
	e = d.Decode(&struct{}{})
	if out == nil || e == nil || bodyLimit.N == 0 {
		return errors.New("AiSSH 响应内容错误或过长")
	}
	if e != io.EOF {
		return e
	}
	return nil
}

func (p *mcpBridge) hosts(ctx context.Context) ([]Host, error) {
	var v []Host
	if err := p.request(ctx, "hosts", nil, &v); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(v))
	for _, h := range v {
		if h.ID == "" || h.Name == "" || seen[h.ID] {
			return nil, errors.New("AiSSH 返回的目标列表不完整或编号重复")
		}
		seen[h.ID] = true
	}
	return v, nil
}

func requestRejected(err error) bool {
	var api apiError
	return errors.As(err, &api) && api.status >= 400 && api.status < 500 && api.status != http.StatusRequestTimeout
}

func (p *mcpBridge) run(ctx context.Context, input TaskSpec) (taskPage, error) {
	if err := input.validate(); err != nil {
		return taskPage{}, err
	}
	var v taskPage
	generated := input.RequestID == ""
	if generated {
		input.RequestID = randomID(16)
	}
	// Waiting is a query option, not part of the recorded submission.
	path := "tasks"
	if !input.NoWait {
		path += "?wait=true"
	}
	input.NoWait = false
	err := p.request(ctx, path, input, &v)
	if err == nil {
		if validTaskResponse(v.Event) && v.Target == input.Target {
			p.reviewLink(&v.Event)
			return v, nil
		}
		err = errors.New("AiSSH 返回的任务信息不完整或目标不符")
	}
	if requestRejected(err) {
		return taskPage{}, err
	}
	// The server may already have executed the command. Never replay it
	// automatically or echo an arbitrary caller-provided key.
	hint := "request_id"
	if generated {
		hint += "=" + strconv.Quote(input.RequestID)
	}
	return taskPage{}, fmt.Errorf("无法确认任务是否已提交（%w）。请先用 list_tasks 核对，重试同一任务时沿用 %s", err, hint)
}

// Never forward a link supplied by a server or taken from command output.
func (p *mcpBridge) reviewLink(v *Event) {
	v.ReviewURL = ""
	if v.State == "pending" {
		v.ReviewURL = p.origin + "/#tasks/" + strconv.FormatInt(v.ID, 10)
	}
}

func (p *mcpBridge) requestTask(ctx context.Context, id int64, suffix string, in any) (taskPage, error) {
	if id <= 0 {
		return taskPage{}, errors.New("任务编号须为正整数")
	}
	var v taskPage
	if err := p.request(ctx, "tasks/"+strconv.FormatInt(id, 10)+suffix, in, &v); err != nil {
		return taskPage{}, err
	}
	if v.ID != id || !validTaskResponse(v.Event) {
		return taskPage{}, errors.New("AiSSH 返回的任务信息不完整或编号不符")
	}
	p.reviewLink(&v.Event)
	return v, nil
}

func (p *mcpBridge) cancelTask(ctx context.Context, id int64) (Event, error) {
	v, err := p.requestTask(ctx, id, "/cancel", struct{}{})
	if err == nil {
		if v.State == "canceling" || v.State == "canceled" {
			return v.Event, nil
		}
		err = errors.New("AiSSH 返回的任务状态与取消请求不符")
	}
	if id <= 0 || requestRejected(err) {
		return Event{}, err
	}
	return Event{}, fmt.Errorf("无法确认任务 #%d 的取消结果（%w）。请用 get_task({\"id\":%d}) 核对状态", id, err, id)
}
