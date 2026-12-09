package main

import (
	"testing"
	"time"
)

// A remembered reading serves recentPlayers while it is young and no player was changed; its times count on.
func TestRecentPlayers(t *testing.T) {
	ct := 100.0
	p := Player{ID: "1"}
	p.State = &struct {
		Paused                  bool     `json:"paused"`
		Live                    bool     `json:"live"`
		CurrentTime             *float64 `json:"currentTime"`
		InterpolatedCurrentTime *float64 `json:"interpolatedCurrentTime"`
	}{CurrentTime: &ct}
	lastPlayers.Lock()
	lastPlayers.ps, lastPlayers.at, lastPlayers.gen = []Player{p}, time.Now().Add(-200*time.Millisecond), mvGen.Load()
	lastPlayers.Unlock()

	ps, err := recentPlayers(time.Second)
	if err != nil || len(ps) != 1 {
		t.Fatalf("remembered reading not used: %v %v", ps, err)
	}
	if tm, _ := ps[0].Time(); tm < 100.19 || tm > 100.5 {
		t.Fatalf("time %.3f should count on from the reading", tm)
	}
	if tm, _ := p.Time(); tm != 100 {
		t.Fatalf("a fresh reading's time changed: %.3f", tm)
	}
	ps[0].State.Paused = true
	if tm, _ := ps[0].Time(); tm != 100 {
		t.Fatalf("paused time moved: %.3f", tm)
	}
	ps[0].State.Paused = false

	mvGen.Add(1) // a command to a player: the reading is out of date
	lastPlayers.Lock()
	stale := lastPlayers.gen != mvGen.Load()
	lastPlayers.Unlock()
	if !stale {
		t.Fatal("a command didn't make the reading stale")
	}
}
