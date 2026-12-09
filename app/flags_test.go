package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeFinish: a MultiViewer whose timing has a session with `finishes` chequered-flag messages, and a Hue
// bridge with one colour light whose PUTs fail while bridgeDown is set. The flags loop is driven by hand.
type fakeFinish struct {
	session    atomic.Value // string
	finishes   atomic.Int32
	bridgeDown atomic.Bool
	puts       atomic.Int32
}

func newFakeFinish(t *testing.T) *fakeFinish {
	t.Helper()
	d := t.TempDir()
	t.Setenv("APPDATA", d)
	t.Setenv("XDG_CONFIG_HOME", d)
	t.Setenv("HOME", d)
	f := &fakeFinish{}
	f.session.Store("Qualifying")

	mv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		msgs := []any{}
		for i := int32(0); i < f.finishes.Load(); i++ {
			msgs = append(msgs, map[string]any{"Flag": "CHEQUERED", "Message": "CHEQUERED FLAG"})
		}
		name := f.session.Load().(string)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"f1LiveTimingState": map[string]any{
			"TrackStatus": map[string]any{"Status": "1"}, "SessionStatus": map[string]any{"Status": "Started"},
			"SessionInfo":         map[string]any{"Name": name, "Type": name},
			"RaceControlMessages": map[string]any{"Messages": msgs},
		}}})
	}))
	t.Cleanup(mv.Close)
	oldMV := mvURL
	mvURL = mv.URL
	t.Cleanup(func() { mvURL = oldMV })

	bridge := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "PUT":
			f.puts.Add(1)
			if f.bridgeDown.Load() {
				http.Error(w, "busy", 503)
				return
			}
			w.Write([]byte(`[{"success":{}}]`))
		case strings.HasSuffix(r.URL.Path, "/lights"):
			w.Write([]byte(`{"1":{"state":{"on":true,"bri":100,"xy":[0.3,0.3],"colormode":"xy"}}}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(bridge.Close)
	client := bridge.Client()
	tr := client.Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, bridge.Listener.Addr().String())
	}
	t.Cleanup(tr.CloseIdleConnections)
	client.Transport = tr
	oldHTTP := hueHTTP
	hueHTTP = client
	t.Cleanup(func() { hueHTTP = oldHTTP })

	if err := saveHue(func(s *HueSettings) {
		*s = hueDefaults()
		s.Enabled, s.BridgeIP, s.AppKey, s.Group = true, "127.0.0.1", "key", hueAllLights
	}); err != nil {
		t.Fatal(err)
	}
	hueStopped.Store(false)
	hueFlags.Lock()
	hueFlags.scene, hueFlags.current, hueFlags.until, hueFlags.seen, hueFlags.session = nil, hueGreen, time.Time{}, -1, ""
	hueFlags.lastFinish = time.Time{}
	hueFlags.Unlock()
	hueNextPoll = time.Time{}
	return f
}

// run drives the flags loop every 200 ms from `from` for `dur`.
func runFlags(from time.Time, dur time.Duration) time.Time {
	for t := time.Duration(0); t <= dur; t += 200 * time.Millisecond {
		hueTick(from.Add(t))
	}
	return from.Add(dur)
}

func flagNow() hueFlag {
	hueFlags.Lock()
	defer hueFlags.Unlock()
	return hueFlags.current
}

// In every session (qualifying waited for all cars in the pits before: up to 5 minutes) the chequered flag
// flashes finishFlash and the lights go back.
func TestFinishFlashIsShort(t *testing.T) {
	for _, session := range []string{"Qualifying", "Practice", "Race"} {
		t.Run(session, func(t *testing.T) {
			f := newFakeFinish(t)
			f.session.Store(session)
			now := runFlags(time.Now(), 2*time.Second) // seen: no finish yet
			f.finishes.Store(1)
			now = runFlags(now.Add(200*time.Millisecond), time.Second)
			if flagNow() != hueChequered {
				t.Fatal("no chequered flag")
			}
			now = runFlags(now, finishFlash-2*time.Second)
			if flagNow() != hueChequered {
				t.Fatal("stopped too soon")
			}
			runFlags(now, 2*time.Second)
			hueFlags.Lock()
			current, scene := hueFlags.current, hueFlags.scene
			hueFlags.Unlock()
			if current != hueGreen || scene != nil {
				t.Fatalf("still flashing after %v: flag %v, lights not put back: %v", finishFlash+time.Second, current, scene != nil)
			}
		})
	}
}

// When the bridge can't put the lights back, the flashing still stops by finishMax.
func TestFinishFlashStopsWhenBridgeBusy(t *testing.T) {
	f := newFakeFinish(t)
	now := runFlags(time.Now(), 2*time.Second)
	f.finishes.Store(1)
	start := now.Add(200 * time.Millisecond)
	runFlags(start, 400*time.Millisecond)
	if flagNow() != hueChequered {
		t.Fatal("no chequered flag")
	}
	f.bridgeDown.Store(true)
	now = runFlags(start, finishMax+200*time.Millisecond)
	if flagNow() == hueChequered {
		t.Fatal("still chequered after finishMax")
	}
	// no more pulses: only the restore attempts (one PUT per tick for the one light)
	before := f.puts.Load()
	runFlags(now.Add(200*time.Millisecond), 2*time.Second)
	if got := f.puts.Load() - before; got > 11 {
		t.Errorf("%d PUTs in 2 s: still pulsing", got)
	}
	f.bridgeDown.Store(false)
	runFlags(now.Add(3*time.Second), time.Second)
	hueFlags.Lock()
	defer hueFlags.Unlock()
	if hueFlags.scene != nil {
		t.Error("lights not put back once the bridge answers")
	}
}
