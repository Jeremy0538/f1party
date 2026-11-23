package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// Who may host and who is who in a party (issue #22), against a local relay:
//
//	F1PARTY_TEST_RELAY=ws://localhost:8787/f1party/ws go test -run TestPartyRules
func TestPartyRules(t *testing.T) {
	relay := os.Getenv("F1PARTY_TEST_RELAY")
	if relay == "" {
		t.Skip("set F1PARTY_TEST_RELAY to a local relay")
	}
	old := relayURL
	relayURL = relay
	defer func() { relayURL = old }()
	p := &Party{}
	type app struct{ id, secret string }
	register := func(name string) app {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		updateConfig(func(c *config) { c.Name = name })
		p.checkPeople() // the first check-in makes the id known to the relay
		return app{persistentID(), presenceSecret()}
	}
	ann, bob := register("Ann"), register("Bob")
	code := "T" + strings.ToUpper(newMemberID()[:5])
	dial := func(role, name string, who *app) (*websocket.Conn, error) {
		h := http.Header{}
		if who != nil {
			h.Set("X-F1P-Id", who.id)
			h.Set("X-F1P-Secret", who.secret)
		}
		u := relay + "?" + url.Values{"room": {code}, "role": {role}, "name": {name}}.Encode()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPHeader: h})
		return c, err
	}
	// closed: the close code once the relay ends the connection (0 = still open after a moment)
	closed := func(c *websocket.Conn) int {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		for {
			if _, _, err := c.Read(ctx); err != nil {
				return int(websocket.CloseStatus(err))
			}
		}
	}
	members := func(c *websocket.Conn) []Member {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var last []Member
		for {
			var m struct {
				T       string
				Members []Member
			}
			if wsjson.Read(ctx, c, &m) != nil {
				return last
			}
			if m.T == "members" {
				last = m.Members
			}
		}
	}

	host, err := dial("host", "Ann#"+ann.id, &ann)
	if err != nil {
		t.Fatal(err)
	}
	defer host.CloseNow()
	// a stranger (no secret) asking to host is refused, the real host stays
	thief, err := dial("host", "Mallory#abcd1234", nil)
	if err != nil {
		t.Fatal(err)
	}
	if code := closed(thief); code != 4003 {
		t.Fatalf("a stranger could host: close %d", code)
	}
	// someone showing up with Ann's id and no secret loses the id
	fake, _ := dial("guest", "Ann#"+ann.id, nil)
	defer fake.CloseNow()
	guest, _ := dial("guest", "Bob#"+bob.id, &bob)
	defer guest.CloseNow()
	for _, m := range members(guest) {
		n, id, _ := strings.Cut(m.Name, "#")
		if m.Role == "guest" && n == "Ann" && (id == ann.id || m.V) {
			t.Errorf("the fake Ann kept Ann's id: %+v", m)
		}
		if n == "Bob" && (id != bob.id || !m.V) {
			t.Errorf("Bob isn't checked: %+v", m)
		}
	}
	// Ann reconnects (same app): allowed, the old connection is replaced
	host2, err := dial("host", "Ann#"+ann.id, &ann)
	if err != nil {
		t.Fatal(err)
	}
	defer host2.CloseNow()
	if code := closed(host); code != 4001 {
		t.Errorf("Ann's reconnect didn't replace her old connection: close %d", code)
	}
	// Ann hands the party to Bob: Bob may host now
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = wsjson.Write(ctx, host2, map[string]any{"t": "state", "none": true, "newHost": bob.id})
	cancel()
	time.Sleep(300 * time.Millisecond)
	bobHost, _ := dial("host", "Bob#"+bob.id, &bob)
	defer bobHost.CloseNow()
	if code := closed(host2); code != 4001 {
		t.Errorf("the handover to Bob didn't go through: Ann's close %d", code)
	}
}
