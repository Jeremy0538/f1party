package main

import (
	"strconv"
	"encoding/json"
	"strings"
	"testing"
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

// Only the host pauses the party: a guest's pause, also "for everyone" from the Stream Deck, is just theirs.
// A guest's proposal rides on their status and reads back the same.
func TestGuestPauseAndProposal(t *testing.T) {
	p := &Party{st: Status{Mode: "guest"}, host: &FeedState{T: "state"}}
	if err := p.Pause(true, true); err != nil || !p.hold || p.req != "" {
		t.Fatalf("guest pause: hold %v, request %q, %v", p.hold, p.req, err)
	}
	if p.Pause(false, true); p.hold || !p.forceSync {
		t.Fatal("guest play should end the hold and catch up")
	}
	if n, k, at, ok := parseProposal("q3.9876." + strconv.FormatInt(1800000000, 36)); !ok || n != "3" || k != 9876 || at != 1800000000 {
		t.Fatalf("proposal read as %q %d %d %v", n, k, at, ok)
	}
	if _, _, at, ok := parseProposal("q4.9876.0"); !ok || at != 0 {
		t.Fatal("a live proposal (time 0) should read")
	}
	for _, bad := range []string{"p3", "q3.x.1", "q3.9876", "", "q1234567.1.1"} {
		if _, _, _, ok := parseProposal(bad); ok {
			t.Fatalf("%q read as a proposal", bad)
		}
	}
	fs := FeedState{None: true, Plans: []PartyPlan{{Session: 1, At: 5, Title: "x"}, {Session: 0, At: 5}}, PlanDone: []string{"abc.3", "bad id.1", "nodot"}}
	if !cleanHostState(&fs) || len(fs.Plans) != 1 || len(fs.PlanDone) != 1 {
		t.Fatalf("host plans not checked: %+v", fs)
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
