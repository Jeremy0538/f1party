package main

import "testing"

// A guest whose last report is old shows as unknown, not with its old gap (#25).
func TestStaleMembers(t *testing.T) {
	d := 0.4
	now := nowMs()
	p := &Party{samples: []clockSample{{}}}
	p.st.Members = []Member{
		{Role: "guest", Name: "fresh", Drift: &d, At: now - 1000},
		{Role: "guest", Name: "old", Drift: &d, At: now - 10000},
		{Role: "guest", Name: "older relay", Drift: &d},
	}
	s := p.Snapshot()
	if s.Members[0].Stale || s.Members[0].Drift == nil {
		t.Fatal("a fresh report counted as stale")
	}
	if !s.Members[1].Stale || s.Members[1].Drift != nil {
		t.Fatal("an old report still shows its gap")
	}
	if s.Members[2].Stale {
		t.Fatal("a relay without report times made everyone stale")
	}
	if p.st.Members[1].Drift == nil {
		t.Fatal("the snapshot changed the party's own list")
	}
}
