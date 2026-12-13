package main

import "testing"

// A finished Open counts once for the guest loop: after End session and Watch again the old Open doesn't make
// the guest wait for streams that never come.
func TestTakeSetupDone(t *testing.T) {
	p := &Party{setupDone: "C"}
	if _, opened := p.takeSetupDone("D"); opened {
		t.Fatal("an Open for another session counted")
	}
	if _, opened := p.takeSetupDone("C"); !opened {
		t.Fatal("the Open for this session didn't count")
	}
	if _, opened := p.takeSetupDone("C"); opened {
		t.Fatal("the same Open counted twice")
	}
	p.setupBusy = true
	if busy, _ := p.takeSetupDone("C"); !busy {
		t.Fatal("busy not reported")
	}
}
