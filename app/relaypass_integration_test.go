package main

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// What the relay forwards without knowing it: new party features need no relay change.
//
//	F1PARTY_TEST_RELAY=ws://localhost:8787/ws go test -run TestRelayPassThrough
func TestRelayPassThrough(t *testing.T) {
	relay := os.Getenv("F1PARTY_TEST_RELAY")
	if relay == "" {
		t.Skip("set F1PARTY_TEST_RELAY to a local relay")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	code := "T" + strings.ToUpper(newMemberID()[:5])
	dial := func(role, name string) *websocket.Conn {
		c, _, err := websocket.Dial(ctx, relay+"?"+url.Values{"room": {code}, "role": {role}, "name": {name}}.Encode(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.CloseNow() })
		return c
	}
	// next: the first message that matches
	next := func(c *websocket.Conn, match func(map[string]any) bool) map[string]any {
		t.Helper()
		for {
			var m map[string]any
			if err := wsjson.Read(ctx, c, &m); err != nil {
				t.Fatalf("no such message: %v", err)
			}
			if match(m) {
				return m
			}
		}
	}
	kind := func(want string) func(map[string]any) bool {
		return func(m map[string]any) bool { return m["t"] == "msg" && m["k"] == want }
	}
	send := func(c *websocket.Conn, v any) {
		t.Helper()
		if err := wsjson.Write(ctx, c, v); err != nil {
			t.Fatal(err)
		}
	}
	host, ann, bob := dial("host", "Host#hhhhhhhh"), dial("guest", "Ann#aaaaaaaa"), dial("guest", "Bob#bbbbbbbb")
	// a field this relay has never heard of, in the host's state
	send(host, map[string]any{"t": "state", "none": true, "frame": 123.5, "brandNew": map[string]any{"a": 1}})
	m := next(ann, func(m map[string]any) bool { return m["t"] == "state" })
	if b, _ := json.Marshal(m["brandNew"]); m["frame"] != 123.5 || string(b) != `{"a":1}` {
		t.Errorf("state lost fields: %v", m)
	}
	// a guest's own data in its report reaches everyone; too much is dropped
	report := func(status string, want bool) func(map[string]any) bool {
		return func(m map[string]any) bool {
			b, _ := json.Marshal(m)
			return m["t"] == "members" && strings.Contains(string(b), `"status":"`+status+`"`) && strings.Contains(string(b), `"x":`) == want
		}
	}
	send(ann, map[string]any{"t": "report", "status": "small", "x": map[string]any{"late": 41.5}})
	next(bob, report("small", true))
	send(ann, map[string]any{"t": "report", "status": "big", "x": strings.Repeat("y", 1100)})
	next(bob, report("big", false))
	// messages: to one member, to the host, to everyone; the relay fills in who sent it
	send(ann, map[string]any{"t": "msg", "k": "for-bob", "d": 7, "to": "bbbbbbbb", "from": "hhhhhhhh"})
	if m := next(bob, kind("for-bob")); m["from"] != "aaaaaaaa" || m["role"] != "guest" || m["d"] != 7.0 {
		t.Errorf("message to Bob: %v", m)
	}
	send(ann, map[string]any{"t": "msg", "k": "for-host", "to": "host"})
	send(ann, map[string]any{"t": "msg", "k": "for-all"})
	next(host, func(m map[string]any) bool {
		if kind("for-bob")(m) {
			t.Error("the host got Bob's message")
		}
		return kind("for-host")(m)
	})
	next(host, kind("for-all"))
	next(bob, func(m map[string]any) bool {
		if kind("for-host")(m) {
			t.Error("Bob got the host's message")
		}
		return kind("for-all")(m)
	})
}
