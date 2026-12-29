package main

// Party session: relay connection, clock sync, host broadcast and guest follow logic.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// Feed state as sent by the host. At = relay-clock milliseconds of the moment Time was read.
type FeedState struct {
	T         string  `json:"t"`
	None      bool    `json:"none,omitempty"`
	ContentID string  `json:"contentId,omitempty"`
	Title     string  `json:"title,omitempty"`
	Live      bool    `json:"live,omitempty"`
	Paused    bool    `json:"paused,omitempty"`
	Time      float64 `json:"time,omitempty"`
	At        float64 `json:"at,omitempty"`
	// Session type from the host's timing ("Race", "Qualifying", …): tells a guest's Stream Deck plugin
	// which layout to open.
	SessionType string `json:"sessionType,omitempty"`
	// Track: real-world time (UTC ms) of the frame the host shows at At, from MultiViewer's live timing
	// clock. Live streams are compared on this, since their player positions differ per computer.
	Track float64 `json:"track,omitempty"`
	// Frame: the same from the picture itself (frame.go), since 1.23. Exact; Track is only for when a player
	// can't tell its frame's time.
	Frame float64 `json:"frame,omitempty"`
	// CountdownAt: relay time (ms) at which everyone starts playing together ("Start together").
	CountdownAt float64 `json:"countdown,omitempty"`
	// Resync: goes up each time the host asks everyone to sync to them now.
	Resync int `json:"resync,omitempty"`
	// Friends: the members the host sent a friend request (first characters of their ids).
	Friends []string `json:"friends,omitempty"`
	// Ended: the host closed the session on purpose ("End session"); guests close theirs too. The party stays.
	Ended bool `json:"ended,omitempty"`
	// NewHost: the host hands the party over to this member (their id); that guest connects as the host, the
	// relay then replaces the old host's connection and the old host carries on as a guest.
	NewHost string `json:"newHost,omitempty"`
	// Seek: sent by hosts up to 1.17, which took guests' seek requests ("s…@", "t…@") and moved the party.
	// Only the host skips now (#30): hosts no longer send it, so older guests don't ask either.
	Seek bool `json:"seek,omitempty"`
	// Plans: what the host planned for this party (planparty.go); PlanDone: guests' proposals the host
	// answered (member id + "." + request number).
	Plans    []PartyPlan `json:"plans,omitempty"`
	PlanDone []string    `json:"planDone,omitempty"`
}

type Member struct {
	Role   string   `json:"role"`
	Name   string   `json:"name"`
	ID     string   `json:"id,omitempty"`     // random id per app, sent as "name#id" (picks a new host)
	V      bool     `json:"v,omitempty"`      // the relay checked the id (the app proved it with its secret)
	Req    string   `json:"-"`                // request riding on the status: a plan proposal ("q3.<session>.<time>")
	Offers []string `json:"-"`                // friend requests riding on the status (first characters of ids)
	Me     bool     `json:"me,omitempty"`     // this app
	Friend bool     `json:"friend,omitempty"` // a friend already
	Sent   bool     `json:"sent,omitempty"`   // we asked them, no answer yet
	Asked  bool     `json:"asked,omitempty"`  // they asked us
	Drift  *float64 `json:"drift,omitempty"`
	At     float64  `json:"at,omitempty"`    // relay time (ms) of their last report
	Stale  bool     `json:"stale,omitempty"` // no report for a while: their drift is unknown (#25)
	Status string   `json:"status,omitempty"`
}

type Status struct {
	AutoSync   bool      `json:"autoSync"` // guest: follow the host by itself (on by default)
	Mode       string    `json:"mode"`     // idle | host | guest
	Code       string    `json:"code,omitempty"`
	Name       string    `json:"name"`
	Connected  bool      `json:"connected"`
	HostOnline bool      `json:"hostOnline"`
	Members    []Member  `json:"members"`
	Status     string    `json:"status"`
	Drift      *float64  `json:"drift,omitempty"`
	MVOnline   bool      `json:"mvOnline"`
	Feed       *FeedInfo `json:"feed,omitempty"`
	Note       string    `json:"note,omitempty"`
	Welcome    *Welcome  `json:"welcome,omitempty"`   // set by /api/status
	Countdown  float64   `json:"countdown,omitempty"` // seconds until "Start together" plays
	Update     *Update   `json:"update,omitempty"`
	Version    string    `json:"version"`
	Plans      []PartyPlan `json:"plans,omitempty"`     // guest: what the host planned for the party
	Proposed   *PartyPlan  `json:"proposed,omitempty"`  // guest: your proposal, waiting for the host
	Proposals  []Proposal  `json:"proposals,omitempty"` // host: the guests' open proposals
}

type FeedInfo struct {
	Title  string  `json:"title"`
	Time   float64 `json:"time"`
	Paused bool    `json:"paused"`
	Live   bool    `json:"live"`
}

type Party struct {
	mu     sync.Mutex
	st     Status
	cancel context.CancelFunc
	conn   *websocket.Conn

	// clock: relay time ≈ local time + offset (ms); best sample = lowest round trip
	offset   float64
	clockRTT float64
	samples  []clockSample

	host     *FeedState // guest: latest state from the host
	hostWhen time.Time

	setup      string // MultiViewer setup a guest opens on joining ("" = none)
	ended      bool   // host: "End session" closed the session; told to guests until another one is open
	noteText   string // the note as last shown, and since when (notes go away after a while)
	noteAt     time.Time
	handover   string    // host: member id the party is being handed to
	handoverAt time.Time // when (asked for 15 s, then given up)
	autoOff    bool      // guest: auto-sync off: only "Sync to host" moves this guest to the host
	skip       string    // guest: content id this guest stopped watching ("End session"); the party goes on
	setupBusy  bool      // the Open button is starting MultiViewer and opening a setup: the guest loop waits
	setupDone  string    // content id the Open button opened a setup for: the guest loop doesn't open it again
	forceSync  bool      // guest: correct the drift now, whatever its size
	forceWhy   string    // and what asked for it (measurement mode, measure.go)
	loopDone   chan struct{} // closed when the last host or guest loop has stopped (a guest's: target latency put back)

	id          string  // this app's member id
	countdownAt float64 // host: relay ms at which "Start together" plays
	resync      int     // host: number of "everyone sync to me" requests

	// Pausing from the Stream Deck (F1 Race Control's Pause key).
	hold          bool              // paused just for you: the party plays on (guest: no syncing; host: guests keep going)
	holdMV        bool              // guest: the hold started with a pause in MultiViewer (playing there ends it)
	holdAt        time.Time         // when the hold started
	req           string            // guest: last request to the host (a plan proposal, planparty.go)
	reqN          int               // guest: request counter
	proposed      *PartyPlan        // guest: the proposal in req, for the window
	planDone      []string          // host: proposals answered (planned or turned down)
	propSeen      map[string]bool   // host: proposals a notification went out for
	hostSince     time.Time         // when this app started hosting this party
	hostOffAt     time.Time         // guest: since when the host has been offline
	switches      switchLimit       // guest: how often the host changed the session lately (spam guard)
	update        *Update           // a newer release, when there is one
	jumping       string            // a jump to a moment of the session in progress ("" = none)
	offers        map[string]bool   // friend requests we sent (member ids)
	askedSeen     map[string]bool   // friend requests to us we notified about
	declined      map[string]bool   // friend requests to us we turned down (this party)
	friendsSeenAt time.Time
	rejoinHost    bool // guest: rejoined a party we hosted; host again if nobody hosts it
}

type clockSample struct{ offset, rtt float64 }

func nowMs() float64 { return float64(time.Now().UnixNano()) / 1e6 }

// jumpSize: how much further the wall clock moved than the time that really passed (seconds; the monotonic
// clock is what really passed while awake, so a sleep counts too). clockJumped: more than a second.
func jumpSize(from, to time.Time) float64 {
	return (float64(to.UnixNano()-from.UnixNano()) - float64(to.Sub(from))) / 1e9
}

func clockJumped(from, to time.Time) bool { return math.Abs(jumpSize(from, to)) > 1 }

func NewParty(name, setup string) *Party {
	off := loadConfig().AutoSyncOff
	return &Party{st: Status{Mode: "idle", Name: name, Version: version, AutoSync: !off}, setup: setup, id: persistentID(), autoOff: off}
}

func newMemberID() string {
	const hex = "0123456789abcdef"
	b := make([]byte, 6)
	for i := range b {
		b[i] = hex[rand.Intn(16)]
	}
	return string(b)
}

// Pause (F1 Race Control's Pause key, which pauses your own MultiViewer itself). Only the host pauses the
// party: the host with everyone pauses or plays for all, otherwise just for themselves (guests play on). A
// guest's pause is always just theirs: the party plays on, and they catch up when they play again.
func (p *Party) Pause(paused, everyone bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch p.st.Mode {
	case "idle":
		return errors.New("not in a party")
	case "host":
		p.hold = paused && !everyone
	case "guest":
		p.hold, p.holdMV, p.holdAt = paused, false, time.Now()
		if !paused {
			p.forceSync, p.forceWhy = true, "pause just for you ended"
		}
	}
	return nil
}

// ResyncAll (host): every guest syncs to the host right now (and the host's own onboards follow its world feed).
func (p *Party) ResyncAll() error {
	p.mu.Lock()
	host := p.st.Mode == "host"
	if host {
		p.resync++
	}
	p.mu.Unlock()
	if !host {
		return errors.New("only the host can sync everyone")
	}
	if ps, err := players(); err == nil {
		if feed := mainFeed(ps, ""); feed != nil {
			_ = playerSync(feed.ID)
		}
	}
	return nil
}

var errNotConnected = errors.New("not connected to the party yet")

// errNoSession: Start together without a session open; the window sends you to the calendar to pick one.
var errNoSession = errors.New("pick a session in the calendar first")

// SetAutoSync (guest): follow the host by itself (default) or only on "Sync to host".
func (p *Party) SetAutoSync(on bool) {
	p.mu.Lock()
	p.autoOff = !on
	p.st.AutoSync = on
	if on && p.st.Mode == "guest" {
		p.forceSync, p.forceWhy = true, "auto-sync back on" // back on: catch up now
	}
	p.mu.Unlock()
}

// StartTogether (host): pause on the current frame, count down 5 seconds, then everyone plays at once.
func (p *Party) StartTogether() error {
	p.mu.Lock()
	host := p.st.Mode == "host"
	p.mu.Unlock()
	if !host {
		return errors.New("only the host can start the party")
	}
	if _, ok := p.relayNow(); !ok {
		return errNotConnected
	}
	if !mvRunning() {
		return errNoSession // nothing open: pick a session first (never start the apps for nothing)
	}
	ps, err := players()
	if err != nil {
		return err
	}
	feed := mainFeed(ps, "")
	if feed == nil {
		return errNoSession
	}
	// The countdown only starts once the host is really paused on its frame.
	if err := playerPause(feed.ID, true); err != nil {
		return err
	}
	_ = playerSync(feed.ID)
	// Relay time after the MultiViewer calls, so slow calls don't eat into the five seconds.
	at, ok := p.relayNow()
	if !ok {
		return errNotConnected
	}
	p.mu.Lock()
	p.countdownAt = at + 5000
	p.mu.Unlock()
	return nil
}

// SetNote shows a short message under the party status (e.g. "Invite sent to Discord").
func (p *Party) SetNote(note string) { p.mu.Lock(); p.st.Note = note; p.mu.Unlock() }

func (p *Party) SetSetup(name string) { p.mu.Lock(); p.setup = name; p.mu.Unlock() }

func (p *Party) Setup() string { p.mu.Lock(); defer p.mu.Unlock(); return p.setup }

// OpenSetup: how a session opens right now. The Stream Deck plugin only when it answers; without it
// (not installed, or Stream Deck isn't running) F1 Party opens everything itself, per session type.
func (p *Party) OpenSetup() string { return effectiveSetup(p.Setup()) }

// SyncNow: a guest jumps to the host right away and takes the onboards along; otherwise (host, or not in
// a party) MultiViewer's own sync pulls the onboards to the world feed.
func (p *Party) SyncNow() error {
	p.mu.Lock()
	guest := p.st.Mode == "guest"
	if guest {
		p.forceSync, p.forceWhy = true, "sync to host"
	}
	p.mu.Unlock()
	if guest {
		return nil
	}
	ps, err := players()
	if err != nil {
		return err
	}
	feed := mainFeed(ps, "")
	if feed == nil {
		return errors.New("open F1 Live in MultiViewer first")
	}
	return playerSync(feed.ID)
}

func (p *Party) Snapshot() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	// A note shows for 12 seconds; one that says something is under way ("…") stays until it is replaced.
	if p.st.Note != p.noteText {
		p.noteText, p.noteAt = p.st.Note, time.Now()
	} else if p.st.Note != "" && !strings.HasSuffix(p.st.Note, "…") && time.Since(p.noteAt) > 12*time.Second {
		p.st.Note, p.noteText = "", ""
	}
	s := p.st
	s.Members = append([]Member(nil), p.st.Members...)
	if len(p.samples) > 0 {
		now := nowMs() + p.offset
		for i, m := range s.Members {
			if m.Role == "guest" && m.At > 0 && now-m.At > 6000 { // guests report every 2 s
				s.Members[i].Stale, s.Members[i].Drift = true, nil
			}
		}
	}
	p.markFriends(&s)
	if p.update != nil {
		u := *p.update
		s.Update = &u
	}
	return s
}

func (p *Party) set(f func(s *Status)) { p.mu.Lock(); f(&p.st); p.mu.Unlock() }

// relayWSClient: the relay connections carry our id and secret, so they never follow a redirect elsewhere
// (Go would send those headers along). The relay itself never redirects.
var relayWSClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (p *Party) Start(mode, code, name string) {
	log.Printf("party: %s of %s", mode, code)
	p.Leave()
	ctx, cancel := context.WithCancel(context.Background())
	p.mu.Lock()
	if p.cancel != nil {
		p.cancel() // a Start that ran at the same time: only one party keeps running
	}
	p.cancel = cancel
	p.st = Status{Mode: mode, Code: code, Name: name, Status: "Connecting…", Version: version, AutoSync: !p.autoOff}
	p.samples, p.host = nil, nil
	p.ended, p.skip, p.handover = false, "", ""
	p.hostOffAt, p.countdownAt = time.Time{}, 0
	p.hold, p.holdMV, p.req, p.proposed, p.planDone, p.propSeen = false, false, "", nil, nil, map[string]bool{}
	p.hostSince = time.Time{}
	p.rejoinHost = false
	p.offers, p.askedSeen, p.declined = map[string]bool{}, map[string]bool{}, map[string]bool{}
	if mode == "host" {
		p.hostSince = time.Now()
	}
	p.mu.Unlock()
	go p.connLoop(ctx, mode, code, name)
	go func() { // measurement mode: a header with the role and the members, once they are known
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			measurePartyStarted()
		}
	}()
	if mode == "host" {
		go p.hostLoop(ctx)
	} else {
		go p.guestLoop(ctx)
	}
}

func (p *Party) Leave() {
	log.Printf("party: left")
	p.mu.Lock()
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	name := p.st.Name
	p.st = Status{Mode: "idle", Name: name, Version: version}
	p.mu.Unlock()
}

// Quit: the app is closing. The party loops stop (the party itself is kept for the next start) and a guest
// gets the time to put MultiViewer's target latency back (at most 3 s).
func (p *Party) Quit() {
	log.Printf("app closing")
	p.mu.Lock()
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	done := p.loopDone
	p.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
}

// ---------------------------------------------------------------- relay connection

func (p *Party) connLoop(ctx context.Context, mode, code, name string) {
	backoff := time.Second
	pause := func() { // before connecting again: longer each time
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 15*time.Second)
	}
	for ctx.Err() == nil {
		u := relayURL + "?" + url.Values{"room": {code}, "role": {mode}, "name": {name + "#" + p.id}}.Encode()
		// id + secret: the relay checks who we are (no one else can show up as us or take over our party)
		h := http.Header{}
		h.Set("X-F1P-Id", p.id)
		h.Set("X-F1P-Secret", presenceSecret())
		dctx, dcancel := context.WithTimeout(ctx, 10*time.Second)
		c, _, err := websocket.Dial(dctx, u, &websocket.DialOptions{HTTPHeader: h, HTTPClient: relayWSClient})
		dcancel()
		if err != nil {
			p.set(func(s *Status) { s.Connected = false; s.Status = "Can't reach the party server, retrying…" })
			log.Printf("relay dial: %v", err)
			pause()
			continue
		}
		upSince := time.Now()
		c.SetReadLimit(1 << 16)
		p.mu.Lock()
		if ctx.Err() != nil { // this party was left meanwhile
			p.mu.Unlock()
			c.CloseNow()
			return
		}
		p.conn = c
		p.st.Connected = true
		p.mu.Unlock()
		closed := p.readLoop(ctx, c)
		replaced := closed == 4001
		p.mu.Lock()
		if p.conn == c { // only our own connection: a newer party may have its own by now
			p.conn = nil
			p.st.Connected = false
		}
		p.mu.Unlock()
		c.CloseNow()
		if closed == 4003 && mode == "host" {
			// someone else hosts this party: follow them instead of knocking on the door again
			s := p.Snapshot()
			go func() {
				p.Start("guest", s.Code, s.Name)
				p.SetNote("Someone else is hosting this party, so you joined as a guest")
			}()
			return
		}
		if closed == 4004 { // too many wrong party codes from this network: wait before trying again
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Minute):
			}
			continue
		}
		if replaced {
			// another member took over hosting (the host had left, or came back): don't reconnect as host
			// (that would push them out again), carry on as a guest
			s := p.Snapshot()
			go func() {
				p.Start("guest", s.Code, s.Name)
				p.SetNote("Someone else is hosting now; you follow them")
			}()
			return
		}
		// a relay that hangs up at once (a full party) isn't asked again without a pause
		if time.Since(upSince) > 30*time.Second {
			backoff = time.Second
		}
		pause()
	}
}

func (p *Party) send(v any) {
	p.mu.Lock()
	c := p.conn
	p.mu.Unlock()
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = wsjson.Write(ctx, c, v)
}

// relayQuiet: the relay answers a ping every 5 s; nothing at all for this long means the line is dead (sleep,
// another network), which the system itself may only notice after minutes. A variable for the tests.
var relayQuiet = 15 * time.Second

// readLoop handles relay messages until the connection ends. It returns the relay's close code: 4001 this host
// connection was replaced by another host, 4003 someone else hosts the party, 4004 too many wrong codes.
func (p *Party) readLoop(ctx context.Context, c *websocket.Conn) int {
	pctx, pcancel := context.WithCancel(ctx)
	defer pcancel()
	go func() { // clock pings: fast at first, then every 5 s
		last := time.Now()
		for i := 0; pctx.Err() == nil; i++ {
			// The computer's clock jumped (Windows time sync, the clock set by hand) or it slept: the samples
			// measured against the old clock are wrong now. Start over with fast pings; until the first new
			// one answers nobody acts on the clock (#25).
			if t := time.Now(); clockJumped(last, t) {
				log.Printf("clock: jumped or slept (%.1f s), measuring again", jumpSize(last, t))
				p.mu.Lock()
				p.samples = nil
				p.mu.Unlock()
				i = 0
				last = t
			} else {
				last = t
			}
			p.send(map[string]any{"t": "ping", "c": nowMs()})
			d := 5 * time.Second
			if i < 6 {
				d = 300 * time.Millisecond
			}
			select {
			case <-pctx.Done():
				return
			case <-time.After(d):
			}
		}
	}()
	for {
		rctx, rcancel := context.WithTimeout(ctx, relayQuiet)
		_, data, err := c.Read(rctx)
		rcancel()
		if err != nil {
			return int(websocket.CloseStatus(err))
		}
		var head struct {
			T string `json:"t"`
		}
		if json.Unmarshal(data, &head) != nil {
			continue
		}
		switch head.T {
		case "pong":
			var m struct{ C, S float64 }
			if json.Unmarshal(data, &m) == nil {
				p.addClockSample(m.C, m.S, nowMs())
			}
		case "state":
			var fs FeedState
			if json.Unmarshal(data, &fs) == nil && cleanHostState(&fs) {
				p.mu.Lock()
				if p.host == nil || p.host.ContentID == fs.ContentID || p.switches.allow(time.Now()) {
					p.host, p.hostWhen = &fs, time.Now()
				}
				p.mu.Unlock()
				p.guestPlans()
			}
		case "host":
			var m struct{ Online bool }
			if json.Unmarshal(data, &m) == nil {
				p.mu.Lock()
				p.st.HostOnline = m.Online
				if m.Online {
					p.hostOffAt = time.Time{}
				} else if p.hostOffAt.IsZero() {
					p.hostOffAt = time.Now()
				}
				p.mu.Unlock()
			}
		case "members":
			var m struct{ Members []Member }
			if json.Unmarshal(data, &m) == nil {
				for i := range m.Members {
					if n, id, ok := strings.Cut(m.Members[i].Name, "#"); ok {
						m.Members[i].Name, m.Members[i].ID = n, id
					}
					if parts := strings.Split(m.Members[i].Status, "|"); len(parts) > 1 {
						m.Members[i].Status, m.Members[i].Req = parts[0], parts[1]
						if len(parts) > 2 && parts[2] != "" {
							m.Members[i].Offers = strings.Split(parts[2], ",")
						}
					}
				}
				p.set(func(s *Status) {
					s.Members = m.Members
					if s.Mode == "host" {
						s.HostOnline = true
					}
				})
			}
		case "error":
			var m struct{ Message string }
			if json.Unmarshal(data, &m) == nil {
				p.set(func(s *Status) { s.Status = m.Message })
			}
		}
	}
}

func (p *Party) addClockSample(sent, server, recv float64) {
	rtt := recv - sent
	if rtt < 0 || rtt > 5000 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.samples = append(p.samples, clockSample{offset: server - (sent + rtt/2), rtt: rtt})
	if len(p.samples) > 12 {
		p.samples = p.samples[len(p.samples)-12:]
	}
	best := p.samples[0]
	for _, s := range p.samples {
		if s.rtt < best.rtt {
			best = s
		}
	}
	p.offset, p.clockRTT = best.offset, best.rtt
}

func (p *Party) relayNow() (float64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return nowMs() + p.offset, len(p.samples) > 0
}

// ---------------------------------------------------------------- host

// afterLastLoop: a new host or guest loop waits until the previous one has stopped (it may be in the middle of
// a MultiViewer call when its party is left), at most 8 s. Close the returned channel when this loop stops.
func (p *Party) afterLastLoop() chan struct{} {
	done := make(chan struct{})
	p.mu.Lock()
	prev := p.loopDone
	p.loopDone = done
	p.mu.Unlock()
	if prev != nil {
		select {
		case <-prev:
		case <-time.After(8 * time.Second):
		}
	}
	return done
}

func (p *Party) hostLoop(ctx context.Context) {
	done := p.afterLastLoop()
	defer close(done)
	var lastSent FeedState
	var lastSentAt time.Time
	var sessionType string
	var typeAt time.Time
	var typeFor string     // the session sessionType belongs to
	var startedFor float64 // countdown that has been started
	var held *FeedState    // pause just for the host: the party's position when it started
	var frames frameClock  // live: the time of the frame on screen
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		ps, err := players()
		at, clockOK := p.relayNow()
		atLocal := nowMs() // the same moment on this computer's clock (for the live track time)
		if err != nil {
			p.set(func(s *Status) { s.MVOnline = false; s.Feed = nil; s.Status = err.Error() })
			// MultiViewer isn't running (yet): the guests still hear about the plans and proposals. The last
			// state goes again with them (or "no stream" when nothing was sent yet), only when they change; the
			// relay keeps it for guests who join later.
			p.hostProposals()
			fs := lastSent
			p.mu.Lock()
			ended := p.ended
			p.mu.Unlock()
			if fs.T == "" || ended {
				// After End session (which can close MultiViewer) the guests still have to hear it ended.
				fs = FeedState{T: "state", None: true, Ended: ended}
			}
			p.mu.Lock()
			fs.PlanDone = append([]string(nil), p.planDone...)
			p.mu.Unlock()
			fs.Plans = hostPlans()
			if clockOK && (plansKey(fs) != plansKey(lastSent) || lastSent.T == "" || fs.Ended != lastSent.Ended || fs.None != lastSent.None) {
				p.send(fs)
				lastSent, lastSentAt = fs, time.Now()
			}
			continue
		}
		feed := mainFeed(ps, "")
		p.hostProposals()
		fs := FeedState{T: "state", None: true}
		p.mu.Lock()
		if feed != nil {
			p.ended = false
		}
		fs.Ended = p.ended
		if p.handover != "" {
			if time.Since(p.handoverAt) < 15*time.Second {
				fs.NewHost = p.handover
			} else {
				// Still the host after 15 s: the member didn't take over (an older F1 Party, or gone).
				p.handover = ""
				if strings.HasPrefix(p.st.Note, "Handing the party to ") {
					p.st.Note = "They didn't take over. They may need to update F1 Party."
				}
			}
		}
		p.mu.Unlock()
		if feed != nil {
			if id := feed.StreamData.ContentID; id != typeFor {
				typeFor, sessionType, typeAt = id, "", time.Time{} // another session: don't send the old type
			}
			if t, ok := contentTypes.Load(typeFor); ok {
				sessionType = t.(string) // opened from the calendar: known at once
			} else if time.Since(typeAt) > 5*time.Second || (sessionType == "" && time.Since(typeAt) > time.Second) {
				sessionType, typeAt = mvSessionType(), time.Now()
			}
			tm, ok := feed.Time()
			if !ok {
				// still loading: no time yet, and sending 0 would move the guests to the beginning
				p.set(func(s *Status) { s.MVOnline = true; s.Feed = nil; s.Status = "Loading stream…" })
				continue
			}
			fs = FeedState{T: "state", ContentID: feed.StreamData.ContentID, Title: feed.StreamData.Title,
				Live: feed.State != nil && feed.State.Live, Paused: feed.State != nil && feed.State.Paused, Time: tm, At: at,
				SessionType: sessionType, NewHost: fs.NewHost, Ended: fs.Ended}
			if fs.Live {
				if track, ok := trackAt(atLocal); ok {
					fs.Track = track
				}
				if f, ok := frames.read(feed); ok {
					fs.Frame = f.at(atLocal)
				}
			}
			// partyGoesOn: where the party is while (and right after) the host is paused just for themselves
			partyGoesOn := func() {
				d := at - held.At
				fs.Paused, fs.Time, fs.At = false, held.Time+d/1000, at
				if fs.Track, fs.Frame = 0, 0; held.Track > 0 {
					fs.Track = held.Track + d
				}
				if held.Frame > 0 {
					fs.Frame = held.Frame + d
				}
			}
			// Paused just for the host: guests keep going from where the party was; on play the host catches up.
			p.mu.Lock()
			hold := p.hold
			p.mu.Unlock()
			switch {
			case hold && held == nil && !fs.Paused:
				h := fs
				held = &h
			case hold && held != nil:
				partyGoesOn()
			case !hold && held != nil:
				before := tm
				partyGoesOn()
				catchUp := fs.Time
				held = nil
				_ = playerSeek(feed.ID, catchUp+0.3)
				measureCorrection("seek", "host's pause just for them ended", catchUp+0.3-before, fs.Live, map[string]any{"host": true})
			}

			// Start together: hold the frame until the moment, then play (guests do the same at that moment)
			p.mu.Lock()
			cd := p.countdownAt
			fs.Resync = p.resync
			p.mu.Unlock()
			if cd > 0 && clockOK {
				fs.CountdownAt = cd
				if at >= cd && startedFor != cd {
					startedFor = cd
					_ = playerPause(feed.ID, false)
					fs.Paused = false
				}
				if at > cd+3000 {
					p.mu.Lock()
					if p.countdownAt == cd {
						p.countdownAt = 0
					}
					p.mu.Unlock()
				}
			}
		}
		p.set(func(s *Status) {
			s.MVOnline = true
			if feed == nil {
				s.Feed = nil
				s.Status = "Open F1 Live in MultiViewer"
				if fs.Ended {
					s.Status = "Session ended: pick another one in the calendar"
				}
			} else {
				s.Feed = &FeedInfo{Title: fs.Title, Time: fs.Time, Paused: fs.Paused, Live: fs.Live}
				if s.Connected {
					s.Status = "Hosting: guests follow your main stream"
				}
			}
			s.Countdown = 0
			if fs.CountdownAt > at {
				s.Countdown = (fs.CountdownAt - at) / 1000
				s.Status = "Starting together…"
			}
		})
		if o := p.offerWire(20); o != "" {
			fs.Friends = strings.Split(o, ",")
		}
		p.mu.Lock()
		fs.PlanDone = append([]string(nil), p.planDone...)
		p.mu.Unlock()
		fs.Plans = hostPlans()
		if !clockOK {
			continue
		}
		// send on any discontinuity (pause/play, seek, new stream) right away, otherwise once a second
		changed := fs.None != lastSent.None || fs.ContentID != lastSent.ContentID || fs.Paused != lastSent.Paused || fs.Title != lastSent.Title ||
			fs.CountdownAt != lastSent.CountdownAt || fs.Resync != lastSent.Resync || fs.Ended != lastSent.Ended || fs.NewHost != lastSent.NewHost ||
			strings.Join(fs.Friends, ",") != strings.Join(lastSent.Friends, ",") || plansKey(fs) != plansKey(lastSent)
		if !changed && !fs.None && !fs.Paused && lastSent.At > 0 {
			expected := lastSent.Time + (fs.At-lastSent.At)/1000
			changed = math.Abs(fs.Time-expected) > 0.5
		}
		if changed || time.Since(lastSentAt) >= time.Second {
			measureHostEvent(lastSent, fs)
			p.send(fs)
			lastSent, lastSentAt = fs, time.Now()
		}
	}
}

// ---------------------------------------------------------------- guest

const (
	tolerance   = 0.30 // seconds of drift we accept before correcting (replays)
	liveTol     = 0.50 // live: how close a correction aims, right after joining or the host moving
	// Live, while nothing happens: MultiViewer holds both streams at their target latency, so they don't drift
	// apart on their own; the gap measured between them is noisy (its timing clock updates every ~20 s, and
	// computers' clocks differ by a second or so). So once in sync it is left alone: only a gap over liveDrift
	// that lasts liveDriftFor is corrected, at most once per liveCorrEvery; a gap of liveJump or more (a
	// rebuffer, a restarted stream) at once.
	liveDrift     = 3.0
	liveDriftFor  = time.Minute
	liveCorrEvery = 2 * time.Minute
	liveJump      = 10.0
	liveEventFor  = 30 * time.Second // after joining or a host pause/play/skip: corrected to liveTol for this long
	seekSettle  = 2500 * time.Millisecond
	createRetry = 8 * time.Second
)

func (p *Party) guestLoop(ctx context.Context) {
	var (
		lead         = 0.20 // seconds added to seek targets to cover the stream's seek/rebuffer time
		settleUntil  time.Time
		pendingSync  bool
		measureLead  bool
		creatingAt   time.Time
		lastReport   time.Time
		setupFor     string    // content id the chosen setup was opened (or tried) for
		pluginUntil  time.Time // the Stream Deck plugin is opening the host's session until then
		mvStartTried bool      // MultiViewer was closed and has been started (once per party)
		mvStartErr   string    // starting it failed: shown, and tried again after a while
		mvStartAt    time.Time // when it was last started
		restAt       time.Time // ask the Stream Deck plugin for its best of the rest then (after syncing)
		pluginErr    string    // the Stream Deck plugin couldn't be asked (shown; asked again later)
		hostContent  string    // the host's session last seen (a change = the party switched sessions)
		switchAt     time.Time // when it was first seen
		pluginRetry  time.Time
		startedFor   float64 // "Start together" countdown this guest has already started playing on
		resyncSeen   = -1    // host's resync number last acted on (-1: none seen yet)
		sentReq      string  // request last sent to the host
		sentOffers   string  // friend requests last sent
		// what this guest's stream did last tick, to tell their own pause/play/skip from ours
		prevLocal      float64
		prevAt         time.Time
		prevPaused     bool
		prevHostPaused bool
		prevFeed       string    // the player those were read from (another one: nothing to compare)
		mirroredAt     time.Time // we last paused/played to match the host
		onboardsAt     time.Time // last check of the onboards against the main stream
		skipNoteUntil  time.Time // this guest skipped: say only the host can, until then
		// live: the guest follows the host by MultiViewer's target latency (see mvSetTargetLatency)
		latencyOK   = true // it can be read and set (MultiViewer's debug port); false: seek instead
		origLatency float64 // the target latency before this party changed it, put back on leaving
		latencyBusy bool    // MultiViewer is still moving to a target latency we set
		effPrev     float64 // own latency to the real world (s) last tick, to see when it stops changing
		effAt       time.Time
		effSteady   int
		latencyCap  time.Time // give up waiting for it then
		syncLater   bool      // a Sync to host came while it was still moving: done once it is there
		// live: correct on events, then leave it running (see liveDrift)
		liveEventAt   = time.Now() // joined, or the host paused/played/skipped: an exact correction may follow
		liveOverSince time.Time    // the gap has been over liveDrift since then (zero: it isn't)
		liveLastCorr  time.Time    // last latency correction
		liveVerify    bool         // check, once MultiViewer is there, that the gap moved with that correction
		liveGapBefore float64      // the gap that correction was for
		liveStep      float64      // the step MultiViewer took (at its limit it can be less than the gap)
		liveBlind     bool         // it didn't: the timing clock can't see small steps, so none until an event
		liveVerifyAt  time.Time    // not before then (a seek: the timing clock needs ~20 s to show it)
		verifyFeed    string       // the player that correction was for
		eventPending  bool         // an event came while a correction was still running: its window starts after
		trackSeen     bool         // the gap has been measured in this party (the first time counts as an event)
		loggedKind  string    // the status last written to the log (see report), and when
		setupAt     time.Time // the chosen setup was opened (for setupFor): its streams may take a while
		debugWait   time.Time // waiting since then for MultiViewer's debug port, to open the setup
		debugFor    string    // the session that wait is for
		loggedAt    time.Time
		frames      frameClock   // live: the time of the frame on screen (frame.go); without it the timing clock
		follow      liveFollow   // live, on the frame: when to correct
		gm          guestMeasure // measurement mode: the gap every second and the corrections (measure.go)
		laterWhy    string
		frameSeen   bool // live: the gap has been measured on the picture in this party
		frameSeenAt time.Time
	)
	// the previous loop finishes first (a guest's puts its target latency back, so this one doesn't take
	// that as the original)
	done := p.afterLastLoop()
	defer func() {
		if origLatency > 0 {
			if cur, err := mvTargetLatency(); err == nil && cur != origLatency {
				_, _ = mvSetTargetLatency(origLatency)
			}
		}
		close(done)
	}()
	// keepForce: a Sync to host that couldn't be done this tick is done on the next one
	keepForce := func(force bool, why string) {
		if force {
			p.mu.Lock()
			p.forceSync, p.forceWhy = true, why
			p.mu.Unlock()
		}
	}
	// askPlugin hands the opening of the host's session to the Stream Deck plugin (at most every 10 s).
	askPlugin := func(host *FeedState) {
		if time.Now().Before(pluginRetry) {
			return
		}
		if err := pluginOpen(sessionKind(host.SessionType), host.ContentID); err != nil {
			log.Printf("stream deck: %v", err)
			pluginErr, pluginRetry = err.Error(), time.Now().Add(10*time.Second)
			return
		}
		setupFor, pluginErr, pluginUntil = host.ContentID, "", time.Now().Add(90*time.Second)
	}
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		status := ""
		var drift *float64
		var mLive, mTrack, mPaused bool // for the measurement log: what this tick saw
		mAuto := true
		p.mu.Lock()
		req := p.req
		p.mu.Unlock()
		report := func() {
			p.set(func(s *Status) { s.Status = status; s.Drift = drift })
			gm.tick(status, drift, mLive, mTrack, mPaused, mAuto)
			// the log: every change of status, and every 30 s where the guest is
			if k := statusKind(status); k != loggedKind || time.Since(loggedAt) > 30*time.Second {
				ds := "no gap"
				if drift != nil {
					ds = fmt.Sprintf("gap %+.2f s", *drift)
				}
				log.Printf("guest: %s (%s)", status, ds)
				loggedKind, loggedAt = k, time.Now()
			}
			if time.Since(lastReport) > 2*time.Second || req != sentReq || p.offerWire(3) != sentOffers {
				st := status
				offers := p.offerWire(3)
				rest := ""
				if offers != "" {
					rest = "|" + req + "|" + offers // friend requests ride on the status too
				} else if req != "" {
					rest = "|" + req // a plan proposal for the host rides on the status
				}
				// the relay keeps 64 characters of a status: room for the requests behind it
				if r := []rune(st); rest != "" && len(r)+len(rest) > 64 {
					st = string(r[:max(0, 63-len(rest))]) + "…"
				}
				st += rest
				p.send(map[string]any{"t": "report", "drift": drift, "status": st})
				lastReport, sentReq, sentOffers = time.Now(), req, offers
			}
		}

		ps, err := players()
		if err != nil {
			p.set(func(s *Status) { s.MVOnline = false; s.Feed = nil })
			status = err.Error()
			p.mu.Lock()
			host, setup := p.host, p.setup
			hostGone := p.st.Connected && !p.st.HostOnline
			p.mu.Unlock()
			setup = effectiveSetup(setup)
			// no host (also back after a restart as the old host): take over, with or without MultiViewer
			if hostGone && p.takeOverHost() {
				return
			}
			// MultiViewer is closed: once the host's session is known, the Stream Deck plugin (which starts
			// MultiViewer itself) or F1 Party starts it.
			known := host != nil && !host.None && host.ContentID != ""
			switch {
			case setup == setupStreamDeck:
				// only the plugin starts MultiViewer then, on F1's own desktop (never F1 Party itself)
				if known && setupFor != host.ContentID {
					askPlugin(host)
				}
				if pluginErr != "" {
					status = pluginErr
				} else if time.Now().Before(pluginUntil) {
					status = "Your Stream Deck is starting MultiViewer…"
				}
			case known && (!mvStartTried || (mvStartErr != "" && time.Since(mvStartAt) > 30*time.Second)):
				mvStartTried, mvStartAt, mvStartErr = true, time.Now(), ""
				if err := mvStart(); err != nil {
					mvStartErr = err.Error()
				}
			}
			if mvStartTried && status == errMVOffline.Error() {
				status = "Starting MultiViewer…"
				if mvStartErr != "" {
					status = mvStartErr
				}
			}
			report()
			continue
		}
		p.set(func(s *Status) { s.MVOnline = true })

		p.mu.Lock()
		host, hostWhen, online, connected, setup := p.host, p.hostWhen, p.st.HostOnline, p.st.Connected, p.setup
		force := p.forceSync // cleared once this tick gets to the sync itself (kept while not connected or loading)
		why := p.forceWhy    // what asked for it (measurement mode)
		p.mu.Unlock()
		setup = effectiveSetup(setup)
		now, clockOK := p.relayNow()
		nowLocal := nowMs() // the same moment on this computer's clock (for the live track time)
		switch {
		case !connected:
			status = "Connecting to the party…"
		case !online:
			status = "Waiting for the host"
			if p.takeOverHost() {
				return
			}
		case host == nil || !clockOK || time.Since(hostWhen) > 10*time.Second:
			status = "Waiting for the host's stream"
		case host != nil && host.NewHost != "" && host.NewHost == p.id:
			// the host handed the party to us: connect as the host (the relay moves the old host to guest)
			code, name := p.Snapshot().Code, p.Snapshot().Name
			go func() {
				p.Start("host", code, name)
				p.SetNote("You're the host now")
			}()
			return
		case host.None && host.Ended:
			status = "The host ended the session"
			if hostContent != "" {
				mvCloseOthers("", setup != "")
				hostContent, setupFor, pluginUntil, pluginRetry, creatingAt = "", "", time.Time{}, time.Time{}, time.Time{}
			}
		case host.None:
			status = "The host has no stream open"
		}
		if status != "" {
			feed := mainFeed(ps, "")
			p.set(func(s *Status) { s.Feed = feedInfo(feed) })
			report()
			continue
		}

		if host.ContentID != hostContent {
			if hostContent != "" {
				// the host switched to another session: close the old one first (with a setup or the Stream
				// Deck also its timing windows), then the new one opens below, with the layout for its type
				mvCloseOthers(host.ContentID, setup != "")
				setupFor, pluginUntil, pluginRetry, creatingAt = "", time.Time{}, time.Time{}, time.Time{}
				status = "The host switched to another session…"
				report()
			}
			hostContent, switchAt = host.ContentID, time.Now()
			continue
		}
		p.mu.Lock()
		skipped := p.skip != "" && p.skip == host.ContentID
		p.mu.Unlock()
		if skipped {
			// "End session": this guest stopped watching; the next session the host opens brings it back.
			// Forget what was opened for it, so Watch again opens the setup (or the plugin) again.
			setupFor, pluginUntil, pluginRetry, creatingAt = "", time.Time{}, time.Time{}, time.Time{}
			p.mu.Lock()
			p.setupDone = "" // its streams closed: an Open from before doesn't count for Watch again
			p.mu.Unlock()
			p.set(func(s *Status) { s.Feed = nil })
			status = "You stopped watching this session"
			report()
			continue
		}
		feed := mainFeed(ps, host.ContentID)
		p.set(func(s *Status) { s.Feed = feedInfo(feed) })
		if setup == setupStreamDeck && host.SessionType == "" && time.Since(switchAt) < 10*time.Second {
			// the Stream Deck opens the layout for the session's type: wait a moment for the host to know it
			status = "Waiting for the host's session…"
			report()
			continue
		}
		if setup == setupStreamDeck && setupFor != host.ContentID {
			// the Stream Deck plugin opens everything: its desktop, MultiViewer, setup and the viewer's layout
			// (also when the session is open already: it skips what is in place)
			askPlugin(host)
		}
		if setup == setupStreamDeck && pluginErr != "" && feed == nil {
			// no world feed of our own on whatever desktop shows: wait for the plugin (asked again every 10 s)
			status = pluginErr
			report()
			continue
		}
		// While the plugin opens its layout, leave MultiViewer alone (no pause or seek in between): its
		// players are starting and the viewer waits for the session to run. Then sync once.
		if !pluginUntil.IsZero() {
			if time.Now().Before(pluginUntil) && (pluginBusy() || feed == nil) {
				status = "Your Stream Deck is opening the host's session…"
				if feed != nil {
					status = "Your Stream Deck is opening your layout…"
				}
				report()
				continue
			}
			pluginUntil = time.Time{}
			force, why = true, "Stream Deck opened the session"
		}
		if force && setup == setupStreamDeck {
			// the replay's time changes with the sync, and with it who the best of the rest are
			restAt = time.Now().Add(seekSettle + 3*time.Second)
		}
		if !restAt.IsZero() && time.Now().After(restAt) {
			restAt = time.Time{}
			go pluginRefreshRest()
		}
		busy, opened := p.takeSetupDone(host.ContentID)
		if opened {
			setupFor, setupAt = host.ContentID, time.Now() // the Open button opened it: its streams still appear one by one
		}
		if feed == nil && !busy && setup != "" && setup != setupStreamDeck && setupFor != host.ContentID {
			if debugFor != host.ContentID {
				debugFor, debugWait = host.ContentID, time.Now()
			}
			if mvDebugReady() {
				// the chosen MultiViewer setup opens the host's session with all its windows (tried once)
				setupFor, setupAt = host.ContentID, time.Time{}
				status = "Opening your setup “" + resolveSetup(setup, host.SessionType) + "”…"
				report()
				log.Printf("guest: opening setup %q for %s", setup, host.ContentID)
				if err := openChosenSetup(setup, host.ContentID, host.SessionType); err != nil {
					log.Printf("setup %q: %v", setup, err)
					status = "Setup didn't open (" + err.Error() + "), opening F1 Live"
					report()
				} else {
					setupAt = time.Now()
				}
				creatingAt = time.Now() // give the setup's players time to appear before opening one ourselves
				continue
			}
			// MultiViewer is still starting (its debug port comes a little after its API): wait for it, or only
			// F1 Live would open and the setup never (no onboards, no timing)
			if time.Since(debugWait) < 45*time.Second {
				status = "Waiting for MultiViewer, to open your setup…"
				report()
				continue
			}
			if setupFor != "nodebug:"+host.ContentID {
				setupFor = "nodebug:" + host.ContentID
				log.Printf("guest: MultiViewer has no debug port: only F1 Live, not setup %q", setup)
			}
		}
		if feed == nil && busy {
			// the Open button is starting MultiViewer and opening its setup: no F1 Live of our own next to it
			status = "Opening your setup…"
			report()
			continue
		}
		if feed == nil {
			status = "Opening the host's session…"
			if setupFor == host.ContentID && !setupAt.IsZero() && time.Since(setupAt) < 60*time.Second {
				// the setup opened: its streams appear one by one (MultiViewer loads the session first); opening
				// F1 Live ourselves now would give a second one
				status = "Opening your setup…"
				report()
				continue
			}
			if time.Since(creatingAt) > createRetry {
				log.Printf("guest: no stream of the host's session: opening F1 Live")
				creatingAt = time.Now()
				// always F1 LIVE (with commentary); INTERNATIONAL only for sessions without it
				if _, err := playerCreate(host.ContentID, mainTitle); err != nil {
					if _, err2 := playerCreate(host.ContentID, "INTERNATIONAL"); err2 != nil {
						status = "Can't open the host's session: " + err.Error()
					} else {
						placeSoon()
					}
				} else {
					placeSoon()
				}
			}
			report()
			continue
		}

		local, ok := feed.Time()
		if !ok || feed.State == nil {
			status = "Loading stream…"
			report()
			continue
		}

		// Paused just for you: leave your stream alone. Played again in MultiViewer: catch up with the party.
		p.mu.Lock()
		hold, auto := p.hold, !p.autoOff
		mAuto, mPaused = auto, feed.State.Paused
		if hold && p.holdMV && !feed.State.Paused && time.Since(p.holdAt) > 1500*time.Millisecond {
			p.hold, p.holdMV, hold, force = false, false, false, true
			why = "played again after pausing just for you"
			prevAt = time.Time{}
		}
		p.mu.Unlock()
		if hold {
			status = "Paused just for you; the party plays on"
			report()
			continue
		}
		// Did this guest pause in MultiViewer itself (not us following the host)? Only the host pauses the
		// party: the guest's pause is just theirs, the party plays on (they catch up on play). Playing while
		// the host paused is taken back. A skip only the host may do: ours is taken back to the host's moment
		// at once (#30). With auto-sync off it stays your own: your stream runs on its own, so your pause or
		// skip is only yours (Sync to host brings you back).
		acted := false
		if auto && prevFeed == feed.ID && !prevAt.IsZero() && time.Since(prevAt) < 1500*time.Millisecond && time.Now().After(settleUntil) &&
			time.Since(mirroredAt) > 1500*time.Millisecond && host.CountdownAt == 0 {
			expected := prevLocal
			if !prevPaused {
				expected += time.Since(prevAt).Seconds()
			}
			switch {
			case feed.State.Paused != prevPaused && host.Paused == prevHostPaused && feed.State.Paused != host.Paused:
				if feed.State.Paused {
					p.mu.Lock()
					p.hold, p.holdMV, p.holdAt = true, true, time.Now()
					p.mu.Unlock()
					acted = true
				} else {
					skipNoteUntil = time.Now().Add(4 * time.Second) // played while the host paused: back to paused
				}
			case math.Abs(local-expected) > 3:
				force, skipNoteUntil = true, time.Now().Add(4*time.Second)
				why = "own skip taken back"
			}
		}
		prevLocal, prevAt, prevPaused, prevHostPaused, prevFeed = local, time.Now(), feed.State.Paused, host.Paused, feed.ID
		if acted {
			status = "Paused just for you; the party plays on"
			report()
			continue
		}

		// The host asked everyone to sync to them now.
		if host.Resync != resyncSeen {
			if resyncSeen >= 0 {
				force, why = true, "host synced everyone"
			}
			resyncSeen = host.Resync
		}

		// Start together: during the countdown stay paused on the host's frame; at the moment, play.
		h := *host
		if h.CountdownAt > 0 {
			switch {
			case now < h.CountdownAt:
				if !feed.State.Paused {
					_ = playerPause(feed.ID, true)
					mirroredAt = time.Now()
				}
				if math.Abs(local-h.Time) > tolerance && time.Now().After(settleUntil) {
					_ = playerSeek(feed.ID, h.Time)
					measureCorrection("seek", "start together", h.Time-local, false, nil)
					settleUntil = time.Now().Add(seekSettle)
				}
				left := (h.CountdownAt - now) / 1000
				p.set(func(s *Status) { s.Countdown = left })
				status = "Starting together…"
				report()
				continue
			case startedFor != h.CountdownAt && now < h.CountdownAt+3000:
				startedFor = h.CountdownAt
				_ = playerPause(feed.ID, false)
				measureCorrection("play", "start together", 0, false, nil)
				mirroredAt = time.Now()
				settleUntil, pendingSync, measureLead = time.Now().Add(seekSettle), true, false
			}
			if h.Paused && startedFor == h.CountdownAt && now < h.CountdownAt+3000 {
				// the host's "playing" state may still be on its way: it plays from the countdown moment
				h.Paused, h.At = false, h.CountdownAt
			}
		}
		p.set(func(s *Status) { s.Countdown = 0 })
		host = &h
		if force {
			p.mu.Lock()
			p.forceSync, p.forceWhy = false, ""
			p.mu.Unlock()
		}

		target := host.Time
		if !host.Paused {
			target += (now - host.At) / 1000
		}
		d := local - target
		autoWhy := gm.hostMoved(target, host.Paused) // why an automatic correction comes (also for measurement mode)
		if autoWhy != "gap too big" || force { // the host paused, played or skipped, or a Sync to host
			// a new situation: a correction still being checked was for the old one
			liveEventAt, liveBlind, liveOverSince, liveVerify, eventPending = time.Now(), false, time.Time{}, false, true
		}
		gm.seen(target, host.Paused)
		// Live: player positions differ per computer, so compare the real-world time on screen instead: of the
		// picture itself, or else from the timing clock.
		liveTrack, onFrame := false, false
		if host.Live && host.Frame > 0 {
			if own, ok := frames.read(feed); ok {
				hostFrame := host.Frame
				if !host.Paused {
					hostFrame += now - host.At
				}
				d, liveTrack, onFrame = (own.at(nowLocal)-hostFrame)/1000, true, true
				if autoWhy != "gap too big" || force || !frameSeen {
					follow.moved()
				}
				follow.asked = follow.asked || force
				frameSeenAt = time.Now()
				frameSeen, latencyBusy, liveVerify, liveOverSince = true, false, false, time.Time{}
			}
		}
		// (the picture's time is out for a moment: wait for it, rather than correct on the less exact clock)
		if !onFrame && host.Live && host.Track > 0 && (frameSeenAt.IsZero() || time.Since(frameSeenAt) > 30*time.Second) {
			if own, ok := trackAt(nowLocal); ok {
				hostTrack := host.Track
				if !host.Paused {
					hostTrack += now - host.At
				}
				d, liveTrack = (own-hostTrack)/1000, true
				if latencyBusy {
					// MultiViewer's timing clock is only updated every 20 s or so (in between it just runs on),
					// so compare over 30 s: still moving at 0.95 or 1.05 speed shows as 1.5 s
					eff := (now - own) / 1000
					switch dt := time.Since(effAt).Seconds(); {
					case effAt.IsZero():
						effPrev, effAt = eff, time.Now()
					case dt >= 30:
						if math.Abs(eff-effPrev)/dt < 0.015 {
							effSteady++
						} else {
							effSteady = 0
						}
						effPrev, effAt = eff, time.Now()
					}
					if effSteady >= 1 || time.Now().After(latencyCap) {
						latencyBusy = false
					}
				}
			}
		}
		if liveTrack && !trackSeen {
			// the first measurement (MultiViewer and the host's timing just came up); later timing dropouts aren't
			trackSeen, liveEventAt, eventPending = true, time.Now(), true
		}
		if eventPending && !latencyBusy && liveTrack {
			// the event's exact-correction window starts once a correction still running is done and the gap
			// can be measured
			liveEventAt, eventPending = time.Now(), false
		}
		if liveVerify && feed.ID != verifyFeed {
			// another player now (also while its timing is out): its gap says nothing about the old one's
			// correction
			liveVerify = false
		}
		if liveTrack && !onFrame {
			if liveVerify && !latencyBusy && time.Now().After(liveVerifyAt) {
				// MultiViewer is at the new target: the gap should have moved by about the step. If it
				// barely moved, the measurement doesn't follow small steps: correcting again would only push the
				// stream further away (latency 44 -> 16 s in 1 s steps while the gap stayed at -1 s, 2026-12-06).
				liveVerify = false
				// moved/liveStep: the part of the step that shows, in its direction (the wrong way counts as none)
				// (any size: blind only stops small corrections, big ones stay allowed)
				if moved := liveGapBefore - d; liveStep != 0 && moved/liveStep < 0.5 {
					liveBlind = true
					log.Printf("live: the gap went %.1f -> %.1f s after a %.1f s step: no more small corrections until the host moves", liveGapBefore, d, liveStep)
					if measureOn.Load() {
						measure(map[string]any{"t": "blind", "gap": round2(d), "before": round2(liveGapBefore), "step": round2(liveStep)})
					}
				}
			}
			switch {
			case latencyBusy || math.Abs(d) <= liveDrift:
				liveOverSince = time.Time{}
			case liveOverSince.IsZero():
				liveOverSince = time.Now()
			}
		}
		// liveAuto: whether the gap calls for an automatic latency correction now (see liveDrift)
		liveAuto := func() bool {
			ad := math.Abs(d)
			switch {
			case ad <= liveTol:
				return false
			case time.Since(liveEventAt) < liveEventFor && !liveBlind:
				// just joined, or the host moved: line up exactly (one seek per event: the clock lags behind it)
				return latencyOK || time.Since(liveLastCorr) >= liveEventFor
			case ad >= liveJump:
				// a rebuffer or restarted stream: at once, once the previous correction shows in the gap (latency:
				// !latencyBusy; a seek: the timing clock had liveEventFor to catch up)
				return latencyOK || time.Since(liveLastCorr) >= liveEventFor
			case liveBlind || liveOverSince.IsZero():
				return false
			}
			return time.Since(liveOverSince) >= liveDriftFor && time.Since(liveLastCorr) >= liveCorrEvery
		}
		mLive, mTrack = host.Live || feed.State.Live, liveTrack
		gm.onFrame = onFrame
		if !host.Live || liveTrack {
			drift = &d // live without timing: positions differ per computer, so no number rather than a wrong one
		}

		if syncLater && (!latencyBusy || !liveTrack || !latencyOK) {
			force, syncLater, why = true, false, laterWhy
		}
		corrWhy := autoWhy // why a correction this tick comes: asked for (Sync key…), or the host / the gap
		if force {
			corrWhy = why
			if corrWhy == "" {
				corrWhy = "sync to host"
			}
		}
		// mirror pause / play (not while a live hold is pausing us on purpose)
		// (auto-sync off: only "Sync to host" does it)
		if (auto || force) && feed.State.Paused != host.Paused {
			pauseAll(ps, host.ContentID, host.Paused)
			mirroredAt, prevPaused = time.Now(), host.Paused
			how, mwhy := "play", "host played"
			if host.Paused {
				how, mwhy = "pause", "host paused"
			}
			if force {
				mwhy = corrWhy
			}
			measureCorrection(how, mwhy, 0, host.Live || feed.State.Live, nil)
		}

		live := host.Live || feed.State.Live
		// a Sync to host while MultiViewer still moves to our last target: kept until it is there (taken up
		// again before the pause/play mirror above, so that one runs with it)
		if live && liveTrack && !onFrame && latencyOK && force && latencyBusy {
			force, syncLater, laterWhy = false, true, corrWhy
		}
		switch {
		case live && onFrame && (host.Paused || feed.State.Paused):
			// nothing to move while it stands still: play lines it up (hostMoved is an event)
			status = "Paused with the host"
		case live && onFrame && (auto || follow.asked) && follow.due(time.Now(), d):
			// MultiViewer holds a live stream at its target latency (a seek would be undone): give it the one that
			// puts the picture where the host's is. It plays a bit faster or slower, or skips for a big gap.
			if origLatency == 0 {
				origLatency = frames.last.Base // (asking MultiViewer again can fail, or it has none saved yet)
			}
			set, limit, err := frames.follow(d)
			follow.did(time.Now(), d)
			if err != nil {
				log.Printf("live: can't set the target latency: %v", err)
				status = "Syncing…"
				break
			}
			measureCorrection("latency", corrWhy, -d, true, map[string]any{"gap": round2(d), "to": round2(set), "frame": true})
			log.Printf("live: %.2f s off the host's picture, target latency %.1f s (%s)", d, set, corrWhy)
			settleUntil, pendingSync, measureLead = time.Now().Add(3*time.Second), false, false
			status = "Syncing…"
			if limit {
				status = fmt.Sprintf("%.1f s off the host (target latency at its limit)", math.Abs(d))
			}
		case live && onFrame:
			switch {
			case math.Abs(d) <= 2*frameTol:
				status = "In sync (live)"
			case follow.travelling(time.Now()):
				status = "Syncing…"
			case !auto:
				status = fmt.Sprintf("%.1f s off the host · auto-sync is off", math.Abs(d))
			default:
				status = fmt.Sprintf("%.1f s off the host", math.Abs(d))
			}
		case ((force && math.Abs(d) > liveTol/2) || (auto && liveAuto() && time.Now().After(settleUntil) && !pendingSync)) &&
			live && liveTrack && latencyOK && !latencyBusy:
			// live: MultiViewer holds the stream at its target latency (a seek would be undone), so move that
			// target by the difference: ahead of the host = more latency. It slows down or speeds up (or seeks,
			// for a big step) until it is there.
			cur, err := mvTargetLatency()
			if err != nil {
				latencyOK = false // no debug port: seek instead (below, next tick)
				keepForce(force, corrWhy)
				status = "Syncing…"
				break
			}
			if origLatency == 0 {
				origLatency = cur
			}
			set, err := mvSetTargetLatency(cur + d)
			if err != nil {
				latencyOK = false
				keepForce(force, corrWhy)
				status = "Syncing…"
				break
			}
			if set == cur { // at MultiViewer's limit: nothing more to move
				settleUntil = time.Now().Add(15 * time.Second)
				status = fmt.Sprintf("%.1f s off the host (target latency at its limit)", math.Abs(d))
				break
			}
			// MultiViewer slows down or speeds up (a step over 10 s: seeks) until it is there; watch our own
			// latency until it stops changing before measuring again (the target already holds the new value)
			measureCorrection("latency", corrWhy, cur-set, true, map[string]any{"gap": round2(d), "from": round2(cur), "to": round2(set)})
			latencyBusy, effSteady, effAt, latencyCap = true, 0, time.Time{}, time.Now().Add(4*time.Minute)
			liveLastCorr, liveVerify, liveGapBefore, liveStep, liveOverSince = time.Now(), true, d, set-cur, time.Time{}
			liveVerifyAt, verifyFeed = time.Now(), feed.ID
			settleUntil, pendingSync, measureLead = time.Now().Add(3*time.Second), false, false
			log.Printf("live: %.1f s off the host, target latency %.1f -> %.1f s", d, cur, set)
			status = fmt.Sprintf("Syncing… (target latency %.1f s)", set)
		case !latencyOK && ((force && live && liveTrack) || (auto && live && liveTrack && liveAuto() && time.Now().After(settleUntil) && !pendingSync)):
			// live without MultiViewer's debug port: move by the difference in real-world time (forward stops
			// at the live edge; MultiViewer's own latency target may pull it back)
			rel := -d
			if !host.Paused {
				rel += lead
			}
			if err := playerSeekBy(feed.ID, rel); err != nil {
				status = "Seek failed: " + err.Error()
			} else {
				measureCorrection("seekBy", corrWhy, rel, true, map[string]any{"gap": round2(d)})
				// checked like a latency step: the gap should grow by rel (step = -rel), once the clock shows it
				liveLastCorr, liveOverSince = time.Now(), time.Time{}
				liveVerify, liveGapBefore, liveStep, liveVerifyAt, verifyFeed = true, d, -rel, time.Now().Add(liveEventFor), feed.ID
				settleUntil, pendingSync, measureLead = time.Now().Add(seekSettle), true, !force
				status = "Syncing…"
			}
		case force && live:
			// live without timing: can't be compared exactly, just take the onboards along
			_ = playerSync(feed.ID)
			measureCorrection("onboards", corrWhy, 0, true, nil)
			status = "In sync (live)"
		case force:
			seekTo := target
			if !host.Paused {
				seekTo += lead
			}
			if err := playerSeek(feed.ID, math.Max(0, seekTo)); err != nil {
				status = "Seek failed: " + err.Error()
			} else {
				measureCorrection("seek", corrWhy, math.Max(0, seekTo)-local, false, map[string]any{"gap": round2(d), "lead": round2(lead)})
				settleUntil, pendingSync, measureLead = time.Now().Add(seekSettle), true, false
				status = "Syncing…"
			}
		case time.Now().Before(settleUntil):
			status = "Syncing…"
		case pendingSync:
			// first steady reading after a seek: let the onboards follow, then learn the seek delay
			pendingSync = false
			_ = playerSync(feed.ID)
			if measureLead && !host.Paused {
				lead = math.Max(0, math.Min(2, lead-d*0.7))
			}
			if measureOn.Load() { // where the seek landed: shows whether it overshoots (back and forth)
				measure(map[string]any{"t": "settled", "gap": round2(d), "lead": round2(lead)})
			}
			measureLead = false
			status = "In sync"
		case live && liveTrack && latencyBusy:
			status = "Syncing…"
		case live && liveTrack:
			status = "In sync (live)"
		case live:
			// live without timing data: player positions differ per computer, so the gap can't be measured;
			// pausing on them would hold a guest back who shows the same moment as the host
			status = "Live: the gap to the host can't be measured (no live timing)"
		case !auto && math.Abs(d) > tolerance:
			status = fmt.Sprintf("%.1f s off the host · auto-sync is off", math.Abs(d))
		case math.Abs(d) > tolerance:
			seekTo := target
			if !host.Paused {
				seekTo += lead
			}
			if err := playerSeek(feed.ID, math.Max(0, seekTo)); err != nil {
				status = "Seek failed: " + err.Error()
			} else {
				measureCorrection("seek", corrWhy, math.Max(0, seekTo)-local, false, map[string]any{"gap": round2(d), "lead": round2(lead)})
				settleUntil, pendingSync, measureLead = time.Now().Add(seekSettle), true, true
				status = "Syncing…"
			}
		default:
			status = "In sync"
			// every 15 s: onboards that drifted from the main stream follow it again (replays; live onboards
			// have timelines of their own, MultiViewer keeps those together)
			if auto && !live && time.Since(onboardsAt) > 15*time.Second {
				onboardsAt = time.Now()
				for _, o := range ps {
					if o.ID == feed.ID || o.StreamData == nil || o.StreamData.ContentID != host.ContentID {
						continue
					}
					if ot, ok := o.Time(); ok && math.Abs(ot-local) > 1 {
						_ = playerSync(feed.ID)
						measureCorrection("onboards", "onboards drifted", 0, false, map[string]any{"onboardGap": round2(ot - local)})
						settleUntil = time.Now().Add(seekSettle)
						break
					}
				}
			}
		}
		if time.Now().Before(skipNoteUntil) {
			status = "Only the host can skip or play the party"
		}
		report()
	}
}

// pauseAll pauses or plays every player of a session (world feed, onboards, tracker), not just the world feed.
func pauseAll(ps []Player, contentID string, paused bool) {
	for _, pl := range ps {
		if pl.StreamData != nil && pl.StreamData.ContentID == contentID && (pl.State == nil || pl.State.Paused != paused) {
			_ = playerPause(pl.ID, paused)
		}
	}
}

func feedInfo(f *Player) *FeedInfo {
	if f == nil || f.State == nil || f.StreamData == nil {
		return nil
	}
	tm, _ := f.Time()
	return &FeedInfo{Title: f.StreamData.Title, Time: tm, Paused: f.State.Paused, Live: f.State.Live}
}

// takeOverHost: the host has been gone for 20 seconds. The guest with the lowest member id becomes the host
// (every guest picks the same one), so the party carries on. Returns true when this app took over.
// Rejoin: back in the party you were in before the app closed. You come back as a guest, so a guest who took
// over as host meanwhile stays host; if nobody hosts it and you were the host, you host it again.
func (p *Party) Rejoin(code, name string, wasHost bool) {
	p.Start("guest", code, name)
	p.mu.Lock()
	p.rejoinHost = wasHost
	p.st.Note = "Back in your last party"
	p.mu.Unlock()
}

func (p *Party) takeOverHost() bool {
	p.mu.Lock()
	off, code, name, me := p.hostOffAt, p.st.Code, p.st.Name, p.id
	if p.rejoinHost && !off.IsZero() && time.Since(off) > 5*time.Second {
		p.mu.Unlock()
		go func() {
			p.Start("host", code, name)
			p.SetNote("Back in your last party, hosting again")
		}()
		return true
	}
	var lowest string
	for _, m := range p.st.Members {
		if m.Role == "guest" && m.ID != "" && (lowest == "" || m.ID < lowest) {
			lowest = m.ID
		}
	}
	p.mu.Unlock()
	if off.IsZero() || time.Since(off) < 20*time.Second || lowest != me {
		return false
	}
	go func() {
		p.Start("host", code, name)
		p.SetNote("The host left, so you're hosting now")
	}()
	return true
}

// closeSession closes every stream and timing window; closeRest then the rest of F1 the way Settings → Close
// says (MultiViewer, Ultimate F1 Viewer, the watching desktop, lights and taskbar). A guest only closes the
// streams: MultiViewer stays up for the host's next session. Variables so tests never touch a real
// MultiViewer.
var (
	closeSession = func() { mvCloseOthers("", true) }
	closeRest    = closeF1
)

// EndSession: stop watching the session without leaving the party. The host closes it for everyone (the
// party stays, ready for the next session from the calendar); a guest stops watching just for themself
// until the host opens another session, or until WatchAgain.
func (p *Party) EndSession() error {
	// what still runs for the session stops: the work after its setup, a planned party waiting for its stream
	setupGen.Add(1)
	sessionEnds.Add(1)
	switch p.Snapshot().Mode {
	case "guest":
		id, _ := p.HostSession()
		if id == "" {
			return errors.New("the host has no session open")
		}
		p.mu.Lock()
		p.skip = id
		p.mu.Unlock()
		closeSession()
	case "host":
		closeSession()
		closeRest()
		p.mu.Lock()
		p.ended = true // after closing: the host loop clears it as soon as a stream is open again
		p.mu.Unlock()
		p.SetNote("Session ended for everyone; the party stays. Pick another session in the calendar.")
	default:
		closeSession()
		closeRest()
	}
	return nil
}

// MakeHost (host): hand the party to another member. They become the host within a few seconds; this app
// then carries on as a guest (see the 4001 "replaced" close in run).
func (p *Party) MakeHost(id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.st.Mode != "host" {
		return errors.New("only the host can hand over the party")
	}
	for _, m := range p.st.Members {
		if m.Role == "guest" && m.ID != "" && m.ID == id {
			p.handover, p.handoverAt = id, time.Now()
			p.st.Note = "Handing the party to " + m.Name + "…"
			return nil
		}
	}
	return errors.New("that member isn't in the party any more (or runs an older F1 Party)")
}

// WatchAgain (guest): undo "End session": the host's session opens again.
func (p *Party) WatchAgain() {
	p.mu.Lock()
	p.skip = ""
	p.mu.Unlock()
}

// HostSession: the content id and session type the host is watching (guest), or "".
func (p *Party) HostSession() (contentID, sessionType string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.host == nil {
		return "", ""
	}
	return p.host.ContentID, p.host.SessionType
}

// cleanHostState checks what a host sent before a guest acts on it: anyone who hosts can send anything, so
// only sane values get through (a content id is a short plain id, times are real numbers in range). Text is cut
// to size. Returns false for a state that can't be right; the guest then keeps the last good one.
func cleanHostState(fs *FeedState) bool {
	finite := func(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 }
	if !finite(fs.Time) || fs.Time > 7*24*3600 || !finite(fs.At) || !finite(fs.Track) || !finite(fs.Frame) || !finite(fs.CountdownAt) {
		return false
	}
	if fs.ContentID != "" && !plainID(fs.ContentID, 40) {
		return false
	}
	// A state with a stream needs its id (an empty one would close every stream) and the moment it was read.
	if !fs.None && (fs.ContentID == "" || fs.At <= 0) {
		return false
	}
	if fs.NewHost != "" && !plainID(fs.NewHost, 16) {
		fs.NewHost = ""
	}
	clip := func(s string, n int) string {
		s = strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return -1
			}
			return r
		}, s)
		if r := []rune(s); len(r) > n {
			s = string(r[:n])
		}
		return s
	}
	fs.Title, fs.SessionType = clip(fs.Title, 200), clip(fs.SessionType, 40)
	if len(fs.Friends) > 50 {
		fs.Friends = fs.Friends[:50]
	}
	ok := fs.Friends[:0]
	for _, f := range fs.Friends {
		if plainID(f, 16) {
			ok = append(ok, f)
		}
	}
	fs.Friends = ok
	cleanPlans(fs, clip)
	return true
}

// plainID: letters, digits, - and _ only, at most n long.
func plainID(s string, n int) bool {
	if s == "" || len(s) > n {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// switchLimit: a host may change the session a few times a minute (browsing the calendar); more than that is
// ignored, so nobody can make everyone's MultiViewer open and close streams non-stop.
type switchLimit struct{ at []time.Time }

func (l *switchLimit) allow(now time.Time) bool {
	recent := l.at[:0]
	for _, t := range l.at {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	l.at = recent
	if len(l.at) >= 6 {
		return false
	}
	l.at = append(l.at, now)
	return true
}

// takeSetupDone: whether the Open button is still opening a setup (busy), and whether it finished opening one
// for content (opened). A finished Open counts once: taken here, so the grace for its streams to appear starts
// only for that Open, not again for an old one after End session and Watch again.
func (p *Party) takeSetupDone(content string) (busy, opened bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if content != "" && p.setupDone == content {
		p.setupDone, opened = "", true
	}
	return p.setupBusy, opened
}
