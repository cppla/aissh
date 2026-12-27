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
