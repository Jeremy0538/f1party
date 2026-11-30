package main

import "testing"

// testConfig: a temporary config folder on every platform (os.UserConfigDir: XDG_CONFIG_HOME on Linux,
// AppData on Windows, HOME/Library/Application Support on macOS), so the real settings are never touched.
func testConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	t.Setenv("HOME", dir)
}

// A planned party's time: it is offered (not started), and Not now removes it without opening anything.
func TestPlanOfferNotNow(t *testing.T) {
	testConfig(t)
	updateConfig(func(c *config) { c.Plans = []plan{{ID: "P1", Title: "Test GP · Race", At: 1}, {ID: "P2", Title: "Other", At: 2}} })
	pl := loadConfig().Plans[0]
	offerPlan(&pl)
	defer offerPlan(nil)
	if r := planReady(); r == nil || r.ID != "P1" {
		t.Fatalf("not offered: %+v", r)
	}
	p := &Party{}
	if err := p.AnswerPlan("P1", 99, false); err == nil {
		t.Fatal("an answer for another time (a moved plan) was taken")
	}
	if err := p.AnswerPlan("P1", 1, false); err != nil {
		t.Fatal(err)
	}
	if r := planReady(); r != nil {
		t.Fatalf("still offered after Not now: %+v", r)
	}
	if ps := loadConfig().Plans; len(ps) != 1 || ps[0].ID != "P2" {
		t.Fatalf("plans after Not now: %+v", ps)
	}
	if err := p.AnswerPlan("P1", 1, false); err == nil {
		t.Fatal("answering a plan that is gone should fail")
	}
}

// A plan answered (or moved) after the scheduler read it isn't asked about again.
func TestPlanOfferGone(t *testing.T) {
	testConfig(t)
	updateConfig(func(c *config) { c.Plans = []plan{{ID: "P1", Title: "Test", At: 1}} })
	gone := plan{ID: "P1", Title: "Test", At: 2} // read before it moved to another time
	offerPlan(&gone)
	defer offerPlan(nil)
	if r := planReady(); r != nil {
		t.Fatalf("offered a plan that isn't stored like that: %+v", r)
	}
}

// On the test relay the app uses its own secret and teams: the live ones never go there.
func TestTestRelayOwnSecretAndTeams(t *testing.T) {
	testConfig(t)
	old := relayURL
	defer func() { relayURL = old }()
	updateConfig(func(c *config) { c.Teams = []TeamRef{{Key: "f1p_AAAAAAAAbbbbbbbbbbbbbbbbbbbbbbbb", Name: "Live"}} })
	relayURL = "wss://jeremyklootwijk.nl/f1party/ws"
	live := presenceSecret()
	relayURL = "wss://jeremyklootwijk.nl/f1party-test/ws"
	if s := presenceSecret(); s == live || len(s) < 20 {
		t.Fatalf("test relay secret %q, live %q", s, live)
	}
	if ts := *cfgTeams(); len(ts) != 0 {
		t.Fatalf("live teams on the test relay: %+v", ts)
	}
	relayURL = "wss://jeremyklootwijk.nl/f1party/ws"
	if s := presenceSecret(); s != live {
		t.Fatal("the live secret changed")
	}
}

// A fresh config notifies for no session at all: notifications are something you turn on yourself.
func TestNoNotificationsByDefault(t *testing.T) {
	testConfig(t)
	c := loadConfig()
	for _, s := range []CalSession{{Key: 1, Type: "Race", Name: "Race"}, {Key: 2, Type: "Qualifying", Name: "Qualifying"}, {Key: 3, Type: "Practice", Name: "Practice 1"}} {
		if notifies(c, s) {
			t.Fatalf("a fresh config notifies for %s", s.Name)
		}
	}
}
