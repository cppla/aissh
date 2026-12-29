package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestTaskOutputPages(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	owner := s.grant("cloud", false)
	other := s.grant("cloud", false)
	actor, err := s.tokenActor(t.Context(), "id", owner.ID)
	must(t, err)
	id, err := s.event(actor, "task", *s.cloud, "printf data", "running", 0)
	must(t, err)
	expected := strings.Repeat("中文🙂a\n<&>", 5137)
	code := 0
	must(t, s.finish(id, "success", "", &code, []byte(expected)))
	path := fmt.Sprintf("tasks/%d", id)
	var full Event
	must(t, json.Unmarshal(s.call("GET", path, nil, owner.Token, 200), &full))
	if full.Output != expected {
		t.Fatal("default full response changed")
	}
	s.call("GET", path+"?offset=0", nil, other.Token, 404)
	var got strings.Builder
	for {
		var v struct {
			Event
			OutputBytes int `json:"output_bytes"`
			Next        int `json:"next_offset"`
			Offset      int `json:"offset"`
		}
		b := s.call("GET", fmt.Sprintf("%s?offset=%d", path, got.Len()), nil, owner.Token, 200)
		must(t, json.Unmarshal(b, &v))
		if v.OutputBytes != len(expected) || v.Offset != got.Len() || v.Code == nil || *v.Code != 0 || v.State != "success" || len(b) > 16<<10 || v.Output == "" {
			t.Fatalf("bad page length=%d at %d of %d", len(b), v.Offset, v.OutputBytes)
		}
		got.WriteString(v.Output)
		if v.Next == 0 {
			break
		}
		if v.Next != got.Len() {
			t.Fatalf("expected byte offset %d, got %d", got.Len(), v.Next)
		}
	}
	if got.String() != expected {
		t.Fatal("output missing or repeated")
	}
	for _, pos := range []string{"", "-1", "1", "2", "invalid", "12345678", "9999999999999999999999999", "0&offset=1"} {
		s.call("GET", path+"?offset="+pos, nil, owner.Token, 400)
	}
	s.call("GET", path+"?offset=0", nil, owner.Token, 200)
}

func TestReadTaskOutputBackwards(t *testing.T) {
	for _, full := range []string{
		"1\n2\n3\n", "1\n\n三", "末行\n\n", "单行", "\n",
		strings.Repeat("中文🙂\t<&>", 3000) + "\nerror\r\n",
	} {
		v := Event{Output: full}
		var pages []string
		before := len(full)
		for {
			p, err := tailPage(v, 1, before)
			must(t, err)
			if p.OutputBytes != len(full) || p.Output == "" || len(jsonBytes(p.Output))-2 > outputBudget ||
				p.Offset+len(p.Output) != before ||
				strings.Contains(strings.TrimSuffix(p.Output, "\n"), "\n") {
				t.Fatalf("incorrect tail at %d of %d", p.Offset, len(full))
			}
			pages = append(pages, p.Output)
			if p.Offset == 0 {
				break
			}
			before = p.Offset
		}
		var got strings.Builder
		for i := len(pages) - 1; i >= 0; i-- {
			got.WriteString(pages[i])
		}
		if got.String() != full {
			t.Fatal("reverse pages lost or duplicated data")
		}
	}
}

func TestTaskTailAPI(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	owner := s.grant("cloud", false)
	other := s.grant("cloud", false)
	actor, err := s.tokenActor(t.Context(), "id", owner.ID)
	must(t, err)
	id, err := s.event(actor, "task", *s.cloud, "fixture", "running", 0)
	must(t, err)
	const output = "你好\n2\n3\n4\n"
	must(t, s.finish(id, "failed", "", nil, []byte(output)))
	path := fmt.Sprintf("tasks/%d?", id)
	s.call("GET", path+"tail=2", nil, other.Token, 404)
	var page, prev taskPage
	must(t, json.Unmarshal(s.call("GET", path+"tail=2", nil, owner.Token, 200), &page))
	must(t, json.Unmarshal(s.call("GET", path+fmt.Sprintf("tail=2&before=%d", page.Offset), nil, owner.Token, 200), &prev))
	if page.Output != "3\n4\n" || prev.Offset != 0 || prev.Output+page.Output != output || page.OutputBytes != len(output) {
		t.Fatal("bad tail or cursor")
	}
	for _, q := range []string{"tail=", "tail=-1", "tail=0", "tail=1&tail=2", "tail=1&offset=0",
		"before=1", "tail=2&before=1", "tail=1&before=0", "tail=2&before=9876", "tail=1&before=3&before=6"} {
		s.call("GET", path+q, nil, owner.Token, 400)
	}
}

// A newline expands by just one byte in JSON. It should not halve the
// amount of log a client can read per request, in either direction.
func TestLogPageUtilization(t *testing.T) {
	v := Event{Output: strings.Repeat("2026-01-01 01:02:03   编译完成 🙂\n", 800)}
	first, e := outputPage(v, 0)
	must(t, e)
	last, e := tailPage(v, 800, 0)
	must(t, e)
	for _, p := range []taskPage{first, last} {
		size := len(jsonBytes(p.Output)) - 2
		if size < outputBudget*9/10 || size > outputBudget || !strings.HasPrefix(v.Output[p.Offset:], p.Output) {
			t.Errorf("got %d of %d encoded bytes at offset %d", size, outputBudget, p.Offset)
		}
	}
}

func TestTaskOutputOmissionDetails(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	owner := s.grant("cloud", false)
	actor, err := s.tokenActor(t.Context(), "id", owner.ID)
	must(t, err)
	var output limitedOutput
	_, err = output.Write([]byte(strings.Repeat("row\n", outputHalf/2)))
	must(t, err)
	for _, omitted := range []bool{false, true} {
		if omitted {
			_, err = output.Write([]byte("last\n"))
			must(t, err)
		}
		saved, _ := output.snapshot(-1)
		id, err := s.event(actor, "task", *s.cloud, "print rows", "running", 0)
		must(t, err)
		must(t, s.finish(id, "success", "", nil, saved))
		for _, endpoint := range []string{"events/%d", "tasks/%d", "tasks/%d?offset=0", "tasks/%d?tail=1"} {
			var result taskPage
			must(t, json.Unmarshal(s.call("GET", fmt.Sprintf(endpoint, id), nil, "", 200), &result))
			if result.MiddleOmitted != omitted || !strings.Contains(endpoint, "?") && result.Output != string(saved) {
				t.Fatalf("wrong output or omission flag on %s (omitted=%t)", endpoint, omitted)
			}
		}
	}
}
