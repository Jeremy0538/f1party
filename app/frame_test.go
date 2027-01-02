package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestPlayerPage(t *testing.T) {
	ch := func(n int) *int { return &n }
	feed := func(content, title string, channel *int) *Player {
		p := &Player{}
		_ = json.Unmarshal([]byte(`{"streamData":{}}`), p)
		p.StreamData.ContentID, p.StreamData.Title, p.StreamData.ChannelID = content, title, channel
		return p
	}
	u := func(route string) cdpPage {
		return cdpPage{URL: "http://localhost:10101/main_window#" + route, WS: route}
	}
	pages := []cdpPage{u("/content/100"), u("/player/100/1001?x=/1"), u("/player/100/1025?playerData=1"), u("/player/200/1025"), u("/player/100")}
	for _, c := range []struct {
		feed *Player
		want string
	}{
		{feed("100", "F1 LIVE", ch(1025)), "/player/100/1025?playerData=1"},
		{feed("100", "HAMILTON", ch(1001)), "/player/100/1001?x=/1"},
		{feed("100", "INTERNATIONAL", nil), "/player/100"},
		{feed("100", "F1 LIVE", ch(7)), ""}, // not sure: none, never another stream
		{feed("300", "F1 LIVE", ch(1025)), ""},
	} {
		if got, _ := playerPage(pages, c.feed); got.WS != c.want {
			t.Errorf("%s %s: %q, want %q", c.feed.StreamData.ContentID, c.feed.StreamData.Title, got.WS, c.want)
		}
	}
	if p, ok := playerPage([]cdpPage{u("/player-v2/100/1025")}, feed("100", "F1 LIVE", ch(1025))); !ok || p.WS == "" {
		t.Error("the newer player window isn't found")
	}
}

// The race of 2026-12-06: the picture doesn't move with a correction. The target must stay put, not run away.
func TestFollowTargetNeverRunsAway(t *testing.T) {
	f := playerFrame{Latency: 44, Offset: 1.5, Base: 40}
	first, _ := followTarget(f, -1)
	for i := 0; i < 30; i++ {
		f.Base = first
		if got, _ := followTarget(f, -1); got != first {
			t.Fatalf("correction %d moved the target from %.1f to %.1f", i+2, first, got)
		}
	}
	if first != 41.5 { // 44 - 1 behind real time, of which 1.5 is this stream's own offset
		t.Errorf("target %.1f", first)
	}
	if set, limit := followTarget(playerFrame{Latency: 20}, -30); set != minTargetLatency || !limit {
		t.Errorf("below the limit: %.1f %v", set, limit)
	}
}

func TestLiveFollow(t *testing.T) {
	now := time.Unix(1000, 0)
	// count: corrections in secs seconds of this gap
	count := func(l *liveFollow, secs int, gap func(i int) float64) (n int) {
		for i := 0; i < secs*4; i++ {
			now = now.Add(250 * time.Millisecond)
			if g := gap(i); l.due(now, g) {
				l.did(now, g)
				n++
			}
		}
		return n
	}
	var l liveFollow
	if n := count(&l, 600, func(i int) float64 { return 0.35 * math.Sin(float64(i)) }); n != 0 {
		t.Errorf("%d corrections while in sync", n)
	}
	if n := count(&l, 60, func(i int) float64 { return []float64{0, 0, 0, 1.5}[i%4] }); n != 0 {
		t.Errorf("%d corrections for single odd readings", n)
	}
	l.moved()
	if n := count(&l, 1, func(int) float64 { return 2 }); n != 1 {
		t.Errorf("%d corrections right after the host moved, want 1", n)
	}
	l = liveFollow{}
	if n := count(&l, 1200, func(int) float64 { return -1 }); n > 13 {
		t.Errorf("%d corrections in 20 minutes on a gap that doesn't move", n)
	}
}

// fakeMV: a MultiViewer with one live stream, as far as F1 Party sees it: GraphQL, a debug port with the player's
// window, and a player that holds the target latency the way MultiViewer does (10 to 20% faster or slower, a jump
// for more than 10 s). Its timing clock lies like the real one did: it only follows the picture every 45 s.
type fakeMV struct {
	mu       sync.Mutex
	latency  float64 // s behind real time
	target   float64
	paused   bool
	at       time.Time
	clockLat float64
	clockAt  time.Time
	sets     []float64
	noFrame  bool
	loading  bool // the player has no state yet
}

func (m *fakeMV) step() {
	now := time.Now()
	dt := now.Sub(m.at).Seconds()
	m.at = now
	off := m.latency - m.target
	switch {
	case m.paused:
		m.latency += dt
	case math.Abs(off) > 10:
		m.latency = m.target
	case math.Abs(off) > 0.075:
		rate := 0.2
		if math.Abs(off) < 0.5 {
			rate = 0.1
		}
		m.latency -= math.Copysign(math.Min(dt*rate, math.Abs(off)), off)
	}
	if now.Sub(m.clockAt) > 45*time.Second {
		m.clockAt, m.clockLat = now, m.latency+1
	}
}

func (m *fakeMV) get() (latency float64, sets int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.step()
	return m.latency, len(m.sets)
}

var setRe = regexp.MustCompile(`baseTargetLatency: ([0-9.]+)`)

func (m *fakeMV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/json/list":
		fmt.Fprintf(w, `[{"type":"page","url":"http://localhost:10101/main_window#/player/100/1025","webSocketDebuggerUrl":"ws://%s/ws"}]`, r.Host)
	case r.URL.Path == "/ws":
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		var req struct {
			ID     int
			Params struct{ Expression string }
		}
		if wsjson.Read(r.Context(), c, &req) != nil {
			return
		}
		m.mu.Lock()
		m.step()
		var v any = true
		if s := setRe.FindStringSubmatch(req.Params.Expression); s != nil {
			m.target, _ = strconv.ParseFloat(s[1], 64)
			m.sets = append(m.sets, m.target)
		} else if strings.Contains(req.Params.Expression, "getPlayheadTimeAsDate") {
			rate := 1.0
			if m.paused {
				rate = 0
			}
			v = map[string]any{"now": nowMs(), "frame": nowMs() - m.latency*1000, "rate": rate, "latency": m.latency, "offset": 0, "base": m.target}
			if m.noFrame {
				v = map[string]any{"error": "no frame time"}
			}
		} else if v = m.target; len(m.sets) == 0 {
			v = nil // never changed: MultiViewer has no target latency saved
		}
		m.mu.Unlock()
		_ = wsjson.Write(r.Context(), c, map[string]any{"id": req.ID, "result": map[string]any{"result": map[string]any{"value": v}}})
	default:
		var q struct {
			Query     string
			Variables map[string]any
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.step()
		switch {
		case strings.Contains(q.Query, "playerSetPaused"):
			m.paused, _ = q.Variables["p"].(bool)
			fmt.Fprint(w, `{"data":{}}`)
		case strings.Contains(q.Query, "f1LiveTimingClock"):
			fmt.Fprintf(w, `{"data":{"f1LiveTimingClock":{"paused":false,"systemTime":"%.0f","trackTime":"%.0f"}}}`, nowMs(), nowMs()-m.clockLat*1000)
		case strings.Contains(q.Query, "players") && m.loading:
			fmt.Fprint(w, `{"data":{"players":[{"id":"1","type":"ADDITIONAL","state":null,"streamData":{"contentId":"100","channelId":1025,"title":"F1 LIVE"}}]}}`)
		case strings.Contains(q.Query, "players"):
			fmt.Fprintf(w, `{"data":{"players":[{"id":"1","type":"ADDITIONAL","state":{"paused":%v,"live":true,"currentTime":%f},"streamData":{"contentId":"100","channelId":1025,"title":"F1 LIVE"}}]}}`,
				m.paused, 5000+nowMs()/1000-1.79e9-m.latency)
		default:
			fmt.Fprint(w, `{"data":{}}`)
		}
	}
}

// startFakeMV points this app at a fake MultiViewer.
func startFakeMV(t *testing.T, latency, target float64) *fakeMV {
	m := &fakeMV{latency: latency, target: target, at: time.Now(), clockLat: latency + 1, clockAt: time.Now()}
	srv := httptest.NewServer(m)
	testConfig(t)
	if err := os.MkdirAll(mvConfigDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	if err := os.WriteFile(filepath.Join(mvConfigDir(), "DevToolsActivePort"), []byte(port+"\n/x"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := mvURL
	mvURL = srv.URL + "/api/graphql"
	t.Cleanup(func() { mvURL = old; srv.Close() })
	return m
}

// A live party from start to end with a guest whose MultiViewer has the bad timing clock.
func TestLiveGuestFollowsPicture(t *testing.T) {
	if testing.Short() {
		t.Skip("takes over a minute")
	}
	m := startFakeMV(t, 44, 44)
	const skew = 5000.0 // the relay's clock is 5 s ahead of this computer's
	host := struct {
		sync.Mutex
		latency  float64
		paused   bool
		pausedAt float64
	}{latency: 41}
	p := NewParty("Guest", "")
	p.st.Mode, p.st.Connected, p.st.HostOnline = "guest", true, true
	p.offset, p.samples = skew, []clockSample{{offset: skew, rtt: 10}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { // the host's state, twice a second
		for ctx.Err() == nil {
			host.Lock()
			now := nowMs()
			frame := now - host.latency*1000
			if host.paused {
				frame = host.pausedAt - host.latency*1000
			}
			fs := &FeedState{T: "state", ContentID: "100", Title: "F1 LIVE", Live: true, Paused: host.paused, Time: frame/1000 - 1.79e9, At: now + skew,
				Frame: frame, Track: frame - 700}
			host.Unlock()
			p.mu.Lock()
			p.host, p.hostWhen = fs, time.Now()
			p.mu.Unlock()
			time.Sleep(500 * time.Millisecond)
		}
	}()
	go p.guestLoop(ctx)
	// inSync: the picture is at the host's within limit, and stays there
	inSync := func(what string, limit time.Duration, hostLatency func() float64) {
		t.Helper()
		start := time.Now()
		var since time.Time
		for {
			lat, _ := m.get()
			if gap := hostLatency() - lat; math.Abs(gap) > 0.5 {
				since = time.Time{}
				if time.Since(start) > limit {
					t.Fatalf("%s: still %.2f s off after %v (status %q)", what, gap, limit, p.Snapshot().Status)
				}
			} else if since.IsZero() {
				since = time.Now()
			} else if time.Since(since) > 4*time.Second {
				t.Logf("%s: in sync after %.0f s", what, time.Since(start).Seconds()-4)
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	at := func() float64 { host.Lock(); defer host.Unlock(); return host.latency }
	inSync("joined 3 s behind", 25*time.Second, at)
	_, before := m.get()
	if before != 1 {
		t.Errorf("%d corrections for joining, want 1", before)
	}
	time.Sleep(10 * time.Second)
	if _, n := m.get(); n != before {
		t.Errorf("%d corrections while in sync", n-before)
	}
	if s := p.Snapshot().Status; s != "In sync (live)" {
		t.Errorf("status %q", s)
	}
	// the picture's time is out for a moment: nothing happens on the bad clock
	m.mu.Lock()
	m.noFrame = true
	m.mu.Unlock()
	time.Sleep(7 * time.Second)
	m.mu.Lock()
	m.noFrame = false
	m.mu.Unlock()
	if _, n := m.get(); n != before {
		t.Errorf("%d corrections while the picture's time was out", n-before)
	}
	time.Sleep(5 * time.Second)
	// the host pauses 4 s and plays on from there
	host.Lock()
	host.paused, host.pausedAt = true, nowMs()
	host.Unlock()
	time.Sleep(4 * time.Second)
	host.Lock()
	host.latency += (nowMs() - host.pausedAt) / 1000
	host.paused = false
	host.Unlock()
	inSync("host paused 4 s", 30*time.Second, at)
	// the host jumps back 25 s
	host.Lock()
	host.latency += 25
	host.Unlock()
	inSync("host 25 s back", 20*time.Second, at)
	_, n := m.get()
	t.Logf("%d corrections in all: %v", n, m.sets)
	if n > 6 {
		t.Errorf("%d corrections, too many", n)
	}
	cancel()
	time.Sleep(time.Second)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.target != 44 {
		t.Errorf("the guest's own target latency isn't put back: %.1f", m.target)
	}
}

// The host sends its picture's time, also while it is paused just for itself (the party plays on).
func TestHostSendsFrame(t *testing.T) {
	m := startFakeMV(t, 40, 40)
	states := make(chan FeedState, 100)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			var fs FeedState
			if wsjson.Read(r.Context(), c, &fs) != nil {
				return
			}
			states <- fs
		}
	}))
	defer relay.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, _, err := websocket.Dial(ctx, relay.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := NewParty("Host", "")
	p.st.Mode, p.st.Connected, p.conn = "host", true, c
	p.samples = []clockSample{{rtt: 10}}
	go p.hostLoop(ctx)
	check := func(what string) {
		t.Helper()
		for end := time.After(6 * time.Second); ; {
			select {
			case fs := <-states:
				if fs.Frame > 0 && !fs.Paused && nowMs()-fs.At < 500 {
					if late := (fs.At - fs.Frame) / 1000; math.Abs(late-40) > 0.1 {
						t.Errorf("%s: the frame sent is %.2f s behind real time, want 40", what, late)
					}
					return
				}
			case <-end:
				t.Fatalf("%s: no frame time sent", what)
			}
		}
	}
	check("playing")
	// the stream loads again: nothing goes out (a time of 0 would send the guests to the beginning)
	setLoading := func(on bool) { m.mu.Lock(); m.loading = on; m.mu.Unlock() }
	setLoading(true)
	time.Sleep(500 * time.Millisecond) // a reading from just before may still be on its way
	for len(states) > 0 {
		<-states
	}
	time.Sleep(1500 * time.Millisecond)
	if n := len(states); n > 0 {
		t.Errorf("%d states sent while the stream was loading, the first at %.1f s", n, (<-states).Time)
	}
	setLoading(false)
	check("loaded again")
	p.mu.Lock()
	p.hold = true
	p.mu.Unlock()
	time.Sleep(600 * time.Millisecond)
	m.mu.Lock()
	m.step()
	m.paused = true
	m.mu.Unlock()
	time.Sleep(2 * time.Second)
	for len(states) > 0 {
		<-states
	}
	check("paused just for the host")
}
