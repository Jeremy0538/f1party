package main

import (
	"testing"
	"time"
)

// The delayed sync never runs while the main stream is paused (it would play the others again), and it isn't
// lost by a pause either: it runs once the main stream plays.
func TestResyncDue(t *testing.T) {
	now := time.Now()
	at := now.Add(-time.Second)
	if resyncDue(time.Time{}, now, false) {
		t.Fatal("no sync pending, yet due")
	}
	if resyncDue(at, now, true) {
		t.Fatal("ran while the main stream is paused")
	}
	if !resyncDue(at, now, false) {
		t.Fatal("not run once the main stream plays")
	}
	if resyncDue(now.Add(time.Second), now, false) {
		t.Fatal("ran before its time")
	}
}
