package main

import (
	"math"
	"testing"
	"time"
)

func TestCleanHostState(t *testing.T) {
	good := FeedState{ContentID: "1000005123", Title: "Race\x07 replay", Time: 1234.5, At: 1e12, SessionType: "Race", Friends: []string{"abcd1234", "bad id!"}, NewHost: "abcdef123456"}
	if !cleanHostState(&good) || good.Title != "Race replay" || len(good.Friends) != 1 || good.NewHost == "" {
		t.Errorf("a good state was changed or refused: %+v", good)
	}
	for name, fs := range map[string]FeedState{
		"NaN time":      {Time: math.NaN()},
		"negative time": {Time: -5},
		"huge time":     {Time: 1e9},
		"odd content":   {ContentID: "../../etc"},
		"long content":  {ContentID: "1234567890123456789012345678901234567890123"},
		"inf countdown": {CountdownAt: math.Inf(1)},
		"stream, no id": {Title: "Race", Time: 10, At: 1e12},
		"stream, no at": {ContentID: "1000005123", Time: 10},
	} {
		if cleanHostState(&fs) {
			t.Errorf("%s got through", name)
		}
	}
	if none := (FeedState{None: true, Ended: true}); !cleanHostState(&none) {
		t.Error("the end of a session was refused")
	}
	bad := FeedState{None: true, NewHost: "x y"}
	if !cleanHostState(&bad) || bad.NewHost != "" {
		t.Errorf("a bad newHost wasn't dropped: %+v", bad)
	}
}

func TestSwitchLimit(t *testing.T) {
	var l switchLimit
	now := time.Now()
	for i := 0; i < 6; i++ {
		if !l.allow(now) {
			t.Fatalf("switch %d refused", i+1)
		}
	}
	if l.allow(now) {
		t.Error("a seventh switch in a minute got through")
	}
	if !l.allow(now.Add(61 * time.Second)) {
		t.Error("still refused a minute later")
	}
}

// Time that just passes is not a clock jump (a real jump can't be faked in a test: Go keeps both clocks).
func TestClockJumped(t *testing.T) {
	a := time.Now()
	if clockJumped(a, a.Add(5*time.Second)) || clockJumped(a, time.Now()) {
		t.Fatal("normal time counted as a jump")
	}
}
