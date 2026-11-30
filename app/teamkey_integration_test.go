package main

import (
	"os"
	"testing"
)

// Removing someone from a team gives it a new key (#9): members who stay get it at check-in, the removed one
// loses the team, and the old key gets nobody else in (also not under a new identity) and makes no links.
//
//	F1PARTY_TEST_RELAY=ws://localhost:8787/f1party/ws go test -run TestTeamKeyAfterKick
//	(relay: wrangler dev --var SKIP_WEBHOOK_CHECK:1)
func TestTeamKeyAfterKick(t *testing.T) {
	relay := os.Getenv("F1PARTY_TEST_RELAY")
	if relay == "" {
		t.Skip("set F1PARTY_TEST_RELAY to a local relay")
	}
	old := relayURL
	relayURL = relay
	defer func() { relayURL = old }()
	dirA, dirB, dirC, dirD := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	as := func(dir, name string) {
		t.Setenv("XDG_CONFIG_HOME", dir)
		updateConfig(func(c *config) { c.Name = name })
		peopleNow.mu.Lock()
		peopleNow.people, peopleNow.teams = nil, nil
		peopleNow.mu.Unlock()
	}
	p := &Party{}

	as(dirA, "Anna")
	if err := createTeam("Kick Test", "https://discord.com/api/webhooks/1/testtesttest"); err != nil {
		t.Fatal("create team:", err)
	}
	oldKey := loadConfig().Teams[0].Key
	tid := teamID(oldKey)
	p.checkPeople()
	for _, x := range []struct{ dir, name string }{{dirB, "Bram"}, {dirC, "Cas"}} {
		as(x.dir, x.name)
		if err := joinTeamByKey(oldKey); err != nil {
			t.Fatal(x.name, "join:", err)
		}
		p.checkPeople()
	}
	as(dirC, "Cas")
	idC := persistentID()

	// A removes C
	as(dirA, "Anna")
	if err := teamCall("/team/kick", tid, "member", idC); err != nil {
		t.Fatal("kick:", err)
	}
	p.checkPeople()
	newKey := loadConfig().Teams[0].Key
	if newKey == oldKey || teamID(newKey) != tid {
		t.Fatalf("owner didn't get a new key: %q (old %q)", newKey, oldKey)
	}

	// B, still in the team with the old key, gets the new one
	as(dirB, "Bram")
	p.checkPeople()
	if c := loadConfig(); len(c.Teams) != 1 || c.Teams[0].Key != newKey {
		t.Fatalf("B didn't get the new key: %+v", c.Teams)
	}

	// C (removed) loses the team and can't make a team link with the old key. (On the test relay the app
	// keeps teams it can't use there, so it doesn't lose the live relay's: only the relay's refusal counts.)
	as(dirC, "Cas")
	p.checkPeople()
	if c := loadConfig(); len(c.Teams) != 0 && !onTestRelay() {
		t.Fatalf("C still has the team: %+v", c.Teams)
	}
	var out struct{ URL string }
	if err := relayJSON("/group/invite", map[string]string{"key": oldKey}, &out); err == nil {
		t.Fatal("the old key still makes team links")
	}

	// D, a new identity with the old key, doesn't get in
	as(dirD, "Dirk")
	updateConfig(func(c *config) { c.Teams = []TeamRef{{Key: oldKey, Name: "Kick Test"}} })
	p.checkPeople()
	if c := loadConfig(); len(c.Teams) != 0 && !onTestRelay() {
		t.Fatalf("a new identity with the old key kept the team: %+v", c.Teams)
	}
	if err := relayJSON("/group/invite", map[string]string{"key": oldKey}, &out); err == nil {
		t.Fatal("a new identity can make team links with the old key")
	}
	peopleNow.mu.Lock()
	for _, ti := range peopleNow.teams {
		if ti.ID == tid {
			t.Fatalf("a new identity with the old key is shown the team: %+v", ti)
		}
	}
	peopleNow.mu.Unlock()
}
