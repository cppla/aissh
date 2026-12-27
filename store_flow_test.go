package main

import "testing"

func TestStorePagesAfterWorkspaceRemoval(t *testing.T) {
	a := testServer(t)
	u := Actor{ID: "tool", IP: "192.0.2.1", Hosts: []string{"current"}}
	var visible []int64
	for range 51 {
		id, err := a.event(u, "task", Host{ID: "current"}, "echo test", "success", 0)
		must(t, err)
		visible = append(visible, id)
	}
	// A removed workspace can account for all 50 most recent tasks.
	for range 50 {
		must(t, a.record(u, "task", Host{ID: "removed"}, "echo test", "success", 0))
	}
	first, err := a.events(u, "task", "", "", "", 0)
	must(t, err)
	if len(first) != 50 {
		t.Fatalf("first page has %d visible tasks, want 50", len(first))
	}
	for i, v := range first {
		if v.ID != visible[50-i] || v.IP != "" {
			t.Fatalf("unexpected task at index %d: %+v", i, v)
		}
	}
	second, err := a.events(u, "task", "", "", "", first[49].ID)
	must(t, err)
	if len(second) != 1 || second[0].ID != visible[0] {
		t.Fatalf("unexpected second page: %+v", second)
	}
}
