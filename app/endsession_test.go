package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// "End session" as a guest: the party stays, this guest stops watching the host's session until the host
// opens another one or Watch again. The host's end travels to guests in the state message.
func TestEndSession(t *testing.T) {
	closed := 0
	old := closeSession
	closeSession = func() { closed++ } // never the real MultiViewer
	oldRest := closeRest
	closeRest = func() {}
	defer func() { closeSession, closeRest = old, oldRest }()

	p := &Party{st: Status{Mode: "guest"}, host: &FeedState{ContentID: "1000001"}}
	if err := p.EndSession(); err != nil {
		t.Fatal(err)
	}
	if closed != 1 {
		t.Fatalf("streams closed %d times, want 1", closed)
	}
	if v := p.Session(); v == nil || !v.Stopped {
		t.Fatalf("guest after End session: %+v, want stopped", v)
	}
	p.host.ContentID = "1000002" // the host opened another session: watching again by itself
	if v := p.Session(); v != nil && v.Stopped {
		t.Fatal("still stopped after the host switched sessions")
	}
	p.host.ContentID = "1000001"
	p.WatchAgain()
	if v := p.Session(); v != nil && v.Stopped {
		t.Fatal("still stopped after Watch again")
	}

	none := &Party{st: Status{Mode: "guest"}}
	if none.EndSession() == nil {
		t.Fatal("End session without a host session should say so")
	}

	b, _ := json.Marshal(FeedState{T: "state", None: true, Ended: true})
	if !strings.Contains(string(b), `"ended":true`) {
		t.Fatalf("host's end missing in %s", b)
	}
}

// A guest's own pause or play becomes a request to the host that rides on the guest's status; a skip doesn't.
func TestAskHost(t *testing.T) {
	p := &Party{st: Status{Mode: "guest"}, host: &FeedState{T: "state"}}
	p.askHost("p")
	if p.req != "p1" {
		t.Fatalf("pause request %q", p.req)
	}
	p.askHost("r")
	if p.req != "r2" {
		t.Fatalf("play request %q", p.req)
	}
	p.SetAutoSync(false)
	if !p.autoOff || p.st.AutoSync {
		t.Fatal("auto-sync still on")
	}
	p.SetAutoSync(true)
	if p.autoOff || !p.forceSync {
		t.Fatal("auto-sync back on should catch up at once")
	}
}

// The host hands the party to a guest by id; the id rides on the state until that guest takes over.
func TestMakeHost(t *testing.T) {
	p := &Party{st: Status{Mode: "host", Members: []Member{{Role: "host", Name: "Stan"}, {Role: "guest", Name: "Sam", ID: "aaaaaaaaaaaa"}}}}
	if p.MakeHost("bbbbbbbbbbbb") == nil {
		t.Fatal("handed to someone who isn't in the party")
	}
	if err := p.MakeHost("aaaaaaaaaaaa"); err != nil || p.handover != "aaaaaaaaaaaa" {
		t.Fatalf("handover %q err %v", p.handover, err)
	}
	g := &Party{st: Status{Mode: "guest"}}
	if g.MakeHost("aaaaaaaaaaaa") == nil {
		t.Fatal("a guest handed the party over")
	}
}

// Planned parties start five minutes early, live and replay (the F1 intro).
func TestPlanLead(t *testing.T) {
	if planLead(plan{}) != 5*time.Minute || planLead(plan{Replay: true}) != 5*time.Minute {
		t.Fatal("a planned party should start five minutes early")
	}
	if minutesText(introLead) != "5 minutes" || minutesText(startLead) != "1 minute" {
		t.Fatalf("lead texts: %q %q", minutesText(introLead), minutesText(startLead))
	}
}
