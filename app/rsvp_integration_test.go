package main

import (
	"os"
	"testing"
	"time"
)

// Planned parties and RSVP (#24), against a local relay:
//
//	F1PARTY_TEST_RELAY=ws://localhost:8787/f1party/ws go test -run TestPlanRSVP
func TestPlanRSVP(t *testing.T) {
	relay := os.Getenv("F1PARTY_TEST_RELAY")
	if relay == "" {
		t.Skip("set F1PARTY_TEST_RELAY to a local relay")
	}
	old := relayURL
	relayURL = relay
	defer func() { relayURL = old }()
	dirA, dirB, dirC := t.TempDir(), t.TempDir(), t.TempDir()
	as := func(dir, name string) {
		t.Setenv("XDG_CONFIG_HOME", dir)
		t.Setenv("APPDATA", dir)
		t.Setenv("HOME", dir)
		updateConfig(func(c *config) { c.Name = name })
		peopleNow.mu.Lock()
		peopleNow.people, peopleNow.teams, peopleNow.plans = nil, nil, nil
		peopleNow.mu.Unlock()
	}
	p := &Party{}
	idOf := func(dir, name string) string { as(dir, name); return persistentID() }
	idA, idB := idOf(dirA, "Anna"), idOf(dirB, "Bram")
	idOf(dirC, "Cas")
	at := time.Now().Add(48 * time.Hour).Unix()

	// A and B are friends; A plans a party
	as(dirA, "Anna")
	updateConfig(func(c *config) {
		c.Friends = []Friend{{ID: idB, Name: "Bram"}}
		c.Plans = []plan{{ID: "PLAN1", Session: 9999, Title: "Test GP · Race", At: at, Code: "ABCDE"}}
	})
	p.checkPeople()
	as(dirB, "Bram")
	updateConfig(func(c *config) { c.Friends = []Friend{{ID: idA, Name: "Anna"}} })
	p.checkPeople()
	sp := sharedPlans()
	if len(sp) != 1 || sp[0].Owner != idA || sp[0].Session != 9999 || sp[0].OwnerName != "Anna" || sp[0].Mine {
		t.Fatalf("B doesn't see A's plan: %+v", sp)
	}

	// B answers; a stranger can't
	if err := p.planAnswer(idA, "PLAN1", "going"); err != nil {
		t.Fatal("rsvp:", err)
	}
	if sp := sharedPlans(); len(sp[0].RSVP) != 1 || sp[0].RSVP[0].A != "going" || !sp[0].RSVP[0].Me {
		t.Fatalf("B's answer missing: %+v", sp[0].RSVP)
	}
	as(dirC, "Cas")
	if err := p.planAnswer(idA, "PLAN1", "going"); err == nil {
		t.Fatal("someone who isn't invited could answer")
	}

	// A sees the answer; B changes it (no duplicate)
	as(dirA, "Anna")
	p.checkPeople()
	if sp := sharedPlans(); len(sp) != 1 || !sp[0].Mine || len(sp[0].RSVP) != 1 || sp[0].RSVP[0].Name != "Bram" {
		t.Fatalf("A doesn't see B's answer: %+v", sp)
	}
	as(dirB, "Bram")
	if err := p.planAnswer(idA, "PLAN1", "maybe"); err != nil {
		t.Fatal("change:", err)
	}
	if sp := sharedPlans(); len(sp[0].RSVP) != 1 || sp[0].RSVP[0].A != "maybe" {
		t.Fatalf("changed answer: %+v", sp[0].RSVP)
	}

	// A cancels: gone for B
	as(dirA, "Anna")
	Unplan("PLAN1")
	p.checkPeople()
	as(dirB, "Bram")
	p.checkPeople()
	if sp := sharedPlans(); len(sp) != 0 {
		t.Fatalf("cancelled plan still there: %+v", sp)
	}
}
