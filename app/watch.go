package main

// Opening a session the way the F1 Race Control Stream Deck plugin does, without the plugin. Every part is
// optional (Settings):
//   - a MultiViewer setup per session type (Race, Qualifying, Practice), chosen by name or by hand
//   - "best of the rest": the setup's onboards of drivers outside the top teams show the best-placed of
//     them, kept up to date during the session
//   - the Ultimate F1 Viewer layout that belongs to the setup, after the timing has loaded
//   - battle mode in the viewer: left the race's top places, right the championship top (or the next places),
//     as many drivers per window as set, kept up to date
//   - Live Timing zoomed to fill its window
//   - Close F1: MultiViewer and the viewer closed, the desktop removed, lights and taskbar back

import (
	"encoding/json"
	"fmt"
	"log"
	"os/exec"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// setupAuto: the setup choice "a setup per session type" (the default); setupLive: F1 Live only.
const (
	setupAuto = "@auto"
	setupLive = "@live"
)

// setupChoice: what the saved "open sessions with" setting means for the party ("" there = F1 Live only).
func setupChoice(saved string) string {
	switch saved {
	case "", setupAuto:
		return setupAuto
	case setupLive:
		return ""
	}
	return saved
}

// openWithOf: the saved setting as the Settings window shows it.
func openWithOf(saved string) string {
	if saved == "" {
		return setupAuto
	}
	return saved
}

// defaultTopTeams: the teams whose onboards a setup keeps; "best of the rest" fills the others.
var defaultTopTeams = []string{"McLaren", "Ferrari", "Mercedes", "Red Bull Racing"}

// knownTeams: the grid's teams as the timing names them (2026), for the Settings tick boxes; the teams in
// the timing of the session that is open are added to them.
var knownTeams = []string{"McLaren", "Ferrari", "Mercedes", "Red Bull Racing", "Aston Martin", "Alpine", "Williams",
	"Racing Bulls", "Haas F1 Team", "Audi", "Cadillac"}

// knownDrivers: the grid's drivers (2026) by team: the Settings list when there's no line-up from the latest
// session yet (see lineup.go). Code is the three letters the timing and MultiViewer use.
type driverInfo struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Team string `json:"team"`
}

var knownDrivers = []driverInfo{
	{"NOR", "Norris", "McLaren"}, {"PIA", "Piastri", "McLaren"},
	{"LEC", "Leclerc", "Ferrari"}, {"HAM", "Hamilton", "Ferrari"},
	{"RUS", "Russell", "Mercedes"}, {"ANT", "Antonelli", "Mercedes"},
	{"VER", "Verstappen", "Red Bull Racing"}, {"HAD", "Hadjar", "Red Bull Racing"},
	{"ALO", "Alonso", "Aston Martin"}, {"STR", "Stroll", "Aston Martin"},
	{"GAS", "Gasly", "Alpine"}, {"COL", "Colapinto", "Alpine"},
	{"ALB", "Albon", "Williams"}, {"SAI", "Sainz", "Williams"},
	{"LAW", "Lawson", "Racing Bulls"}, {"LIN", "Lindblad", "Racing Bulls"},
	{"CAM", "Camara", "Haas F1 Team"}, {"BEA", "Bearman", "Haas F1 Team"},
	{"HUL", "Hülkenberg", "Audi"}, {"BOR", "Bortoleto", "Audi"},
	{"PER", "Pérez", "Cadillac"}, {"BOT", "Bottas", "Cadillac"},
}

// allDrivers: the line-up the Settings show: the open session's (also an older season's) while one is open,
// else the latest session's, else the built-in one. Chosen drivers who aren't in it come last, without a
// team (the Settings put them under Other drivers), so they can be kept for older sessions or unticked.
func allDrivers() []driverInfo {
	var out []driverInfo
	if t, ok := timingNow(); ok && len(t.DriverList) >= 10 {
		for _, d := range t.DriverList {
			if d.Tla != "" {
				out = append(out, driverInfo{strings.ToUpper(d.Tla), d.LastName, d.TeamName})
			}
		}
	} else if l := savedLineup(); len(l.Drivers) >= 10 {
		out = append(out, l.Drivers...)
	} else {
		out = append(out, knownDrivers...)
	}
	put := func(d driverInfo) {
		if d.Code == "" {
			return
		}
		for i := range out {
			if strings.EqualFold(out[i].Code, d.Code) {
				if d.Team != "" {
					out[i].Team = d.Team
				}
				if d.Name != "" {
					out[i].Name = d.Name
				}
				return
			}
		}
		if d.Name == "" {
			d.Name = d.Code
		}
		out = append(out, d)
	}
	for _, code := range keepDrivers() {
		put(driverInfo{Code: code}) // only adds one that's in neither list; never renames
	}
	return out
}

func keepDrivers() []string { return append([]string{}, loadConfig().KeepDrivers...) }

// keepBy: whether whole teams or single drivers keep their onboards ("teams" unless drivers was chosen).
func keepBy() string {
	if loadConfig().KeepBy == "drivers" {
		return "drivers"
	}
	return "teams"
}

// keptNow: the teams and the drivers whose onboards stay, as the switch in Settings says: one of the two.
func keptNow() (top, keep []string) {
	if keepBy() == "drivers" {
		return nil, keepDrivers()
	}
	return topTeams(), nil
}

// kept: an onboard that always stays: its team is one of the top teams, or its driver is chosen.
func kept(team, code string, top, keep []string) bool {
	eq := func(v string) func(string) bool {
		return func(x string) bool { return v != "" && strings.EqualFold(x, v) }
	}
	return slices.ContainsFunc(top, eq(team)) || slices.ContainsFunc(keep, eq(code))
}

// allTeams: the known teams, the teams in the open session's timing and the chosen ones, without doubles.
func allTeams() []string {
	out := append([]string{}, knownTeams...)
	add := func(t string) {
		if t != "" && !slices.ContainsFunc(out, func(x string) bool { return strings.EqualFold(x, t) }) {
			out = append(out, t)
		}
	}
	if t, ok := timingNow(); ok {
		for _, d := range t.DriverList {
			add(d.TeamName)
		}
	}
	for _, d := range savedLineup().Drivers {
		add(d.Team)
	}
	for _, t := range topTeams() {
		add(t)
	}
	return out
}

// battleLaps: every how many laps battle mode follows the race (0 = only when its layout opens; 5 unless set).
func battleLaps() int {
	switch n := loadConfig().BattleLaps; {
	case n < 0:
		return 0
	case n == 0:
		return 5
	default:
		return n
	}
}

func topTeams() []string {
	if c := loadConfig(); c.TopTeamsSet || len(c.TopTeams) > 0 {
		return append([]string{}, c.TopTeams...)
	}
	return defaultTopTeams
}

// kindOf: "race", "quali" or "practice" for a session type or name ("Sprint Qualifying", "Practice 2" …).
func kindOf(sessionType string) string {
	switch k := sessionKind(sessionType); k {
	case "quali", "practice":
		return k
	}
	return "race"
}

// setupForKind: the MultiViewer setup for a session kind: chosen in Settings, else found by its name.
func setupForKind(kind string) string {
	c := loadConfig()
	names := []string{}
	for _, s := range mvSetups() {
		names = append(names, s.Name)
	}
	chosen := map[string]string{"race": c.SetupRace, "quali": c.SetupQuali, "practice": c.SetupPractice}[kind]
	if chosen != "" && slices.Contains(names, chosen) {
		return chosen
	}
	has := func(n, part string) bool { return strings.Contains(strings.ToLower(n), part) }
	for _, n := range names {
		switch {
		case kind == "practice" && (has(n, "practice") || has(n, "training")),
			kind == "quali" && has(n, "qual"),
			kind == "race" && strings.EqualFold(n, "race"):
			return n
		}
	}
	if kind == "race" {
		for _, n := range names {
			if has(n, "race") {
				return n
			}
		}
	}
	return ""
}

// resolveSetup: the MultiViewer setup a choice means for a session ("" = none).
func resolveSetup(choice, sessionType string) string {
	if choice == setupAuto {
		return setupForKind(kindOf(sessionType))
	}
	return choice
}

// openChosenSetup opens what the setup choice means for this session (a setup per session type, or one
// setup), with the best of the rest filled in when that is on; the rest follows in afterSetup.
func openChosenSetup(choice, contentID, sessionType string) error {
	if sessionType == "" {
		sessionType = mvSessionType()
	}
	name := resolveSetup(choice, sessionType)
	if name == "" {
		return fmt.Errorf("no MultiViewer setup for %s sessions: choose one in Settings", kindOf(sessionType))
	}
	kind := kindOf(sessionType)
	watchNow.mu.Lock()
	watchNow.kind, watchNow.setup, watchNow.active, watchNow.lastWanted = kind, name, false, nil
	watchNow.changeLap, watchNow.swapLap = 0, 0 // laps of another session don't hold back this one's swaps
	watchNow.mu.Unlock()
	var rest []int
	c := loadConfig()
	if c.RestOn && kind != "practice" {
		if t, ok := timingNow(); ok {
			rest = t.bestOfRest(keptNow())
		}
	}
	if err := mvOpenSetupRest(name, contentID, rest); err != nil {
		return err
	}
	watchNow.mu.Lock()
	watchNow.active = true
	watchNow.mu.Unlock()
	return nil
}

// watchNow: what F1 Party opened, for the updates during the session.
var watchNow struct {
	mu         sync.Mutex
	kind       string // race | quali | practice
	setup      string
	active     bool  // a setup was opened here: only then are its onboards swapped (never ones placed by hand)
	lastWanted []int // best of the rest at the last check (a change must hold for two checks)
	changeLap  int   // race: lap a new order was first seen (0 = none)
	swapLap    int   // race: lap of the last swap
	loopOnce   sync.Once
}

// setupGen: counts setups opened and sessions closed; the work after a setup stops when it changed.
var setupGen atomic.Int64

// afterSetup runs once a setup is opening: wait for the timing, then the onboards, Live Timing, Ultimate F1
// Viewer and battle mode (in the background; each part only when it is on).
func afterSetup(setup, contentID string, expected []expPlayer) {
	gen := setupGen.Add(1)
	go func() {
		checkSetupPlayers(expected, contentID) // steps 2 and 3: every stream in its place, then F1 Live fullscreen
		c := loadConfig()
		timing := false
		for i := 0; i < 25 && !timing; i++ {
			if t, ok := timingNow(); ok && len(t.byPosition()) >= 8 {
				timing = true
				break
			}
			time.Sleep(time.Second)
		}
		if timing && c.RestOn {
			updateRestSlots(true)
		}
		if c.FitTiming {
			fitLiveTiming(true)
		}
		if setupGen.Load() != gen {
			return // the session was ended (or another setup opened) in the meantime: don't reopen the viewer
		}
		if id := uf1LayoutFor(setup); id != "" && uf1Installed() {
			if c.Uf1CloseFirst {
				uf1CloseExtra()
			}
			if err := uf1Open(id, contentID); err != nil {
				log.Printf("ultimate f1 viewer: %v", err)
			} else {
				for i := 0; i < 8; i++ { // battle mode and crash detection open in move mode: switch it off
					time.Sleep(time.Second)
					if uf1LockWindows() == 0 {
						break
					}
				}
				uf1FitWindows() // no scroll bars in the small windows
				watchNow.mu.Lock()
				race := watchNow.kind == "race"
				watchNow.mu.Unlock()
				if race && c.BattleOn {
					for i := 0; i < 10 && !updateBattle(); i++ {
						if i == 3 {
							uf1ReloadBattle()
							time.Sleep(3 * time.Second)
							uf1LockWindows()
						}
						time.Sleep(1500 * time.Millisecond)
					}
				}
			}
		}
		if setupGen.Load() != gen {
			return
		}
		afterSetupWindows()
		watchNow.loopOnce.Do(func() { go watchLoop() })
	}()
}

// expPlayer: one stream of a setup as it was opened: its title ("F1 LIVE", "NOR" …), where it belongs and
// whether it is fullscreen there (restoreJS writes the list).
type expPlayer struct {
	Title string `json:"title"`
	B     mvRect `json:"b"`
	FS    bool   `json:"fs"`
}

// checkSetupPlayers checks, after MultiViewer opened a setup, that each step happened, and fixes what didn't:
//  1. every stream of the setup is there (waits up to 45 s for the last ones);
//  2. every stream that isn't fullscreen is where the setup has it (else it is put there, checked again);
//  3. a stream the setup has fullscreen (F1 Live): first in its own place (bottom right), then fullscreen,
//     checked until it is.
func checkSetupPlayers(exp []expPlayer, contentID string) {
	if len(exp) == 0 {
		return
	}
	// only this session's players (another session's F1 Live may still be open)
	find := func(ps []Player, title string) *Player {
		for i := range ps {
			if sd := ps[i].StreamData; sd != nil && strings.EqualFold(sd.Title, title) && (contentID == "" || sd.ContentID == contentID) {
				return &ps[i]
			}
		}
		return nil
	}
	missing := func(ps []Player) []string {
		var out []string
		for _, e := range exp {
			if e.Title != "" && find(ps, e.Title) == nil {
				out = append(out, e.Title)
			}
		}
		return out
	}
	var ps []Player
	for i := 0; i < 45; i++ {
		ps, _ = players()
		if len(missing(ps)) == 0 {
			break
		}
		time.Sleep(time.Second)
	}
	if m := missing(ps); len(m) > 0 {
		log.Printf("setup check: streams not opened: %s", strings.Join(m, ", "))
	}
	setBounds := func(id string, b mvRect) {
		_ = gql(`mutation($id: ID!, $x: Int!, $y: Int!, $w: Int!, $h: Int!) { playerSetBounds(id: $id, bounds: { x: $x, y: $y, width: $w, height: $h }) }`,
			map[string]any{"id": id, "x": int(b.X), "y": int(b.Y), "w": int(b.Width), "h": int(b.Height)}, nil)
	}
	near := func(a *mvRect, b mvRect) bool {
		d := func(x, y float64) bool { return x-y <= 16 && y-x <= 16 }
		return a != nil && d(a.X, b.X) && d(a.Y, b.Y) && d(a.Width, b.Width) && d(a.Height, b.Height)
	}
	for round := 0; round < 1; round++ { // once: the setup should have it right; this only catches a miss
		ps, _ = players()
		var off []string
		for _, e := range exp {
			p := find(ps, e.Title)
			if e.FS || p == nil || near(p.Bounds, e.B) {
				continue
			}
			off = append(off, e.Title)
			setBounds(p.ID, e.B)
		}
		if len(off) == 0 {
			break
		}
		log.Printf("setup check: put back in place: %s", strings.Join(off, ", "))
		time.Sleep(1500 * time.Millisecond)
	}
	// the fullscreen stream (F1 Live): the setup itself opens it in its place, fullscreen and on top
	// (restoreJS); here it is only checked, and made fullscreen once if MultiViewer didn't
	for _, e := range exp {
		if !e.FS {
			continue
		}
		ps, _ = players()
		p := find(ps, e.Title)
		if p == nil || p.Fullscreen {
			continue
		}
		log.Printf("setup check: %s wasn't fullscreen", e.Title)
		_ = gql(`mutation($id: ID!) { playerSetFullscreen(id: $id, fullscreen: true) }`, map[string]any{"id": p.ID}, nil)
	}
}

// mainCornerDIP: F1 Live's place on the main monitor: the right half's width at 16:9, at the bottom of the work area in MultiViewer's own coordinates
// (Electron's, scaled: 2560x1392 on a 3840x2160 monitor at 150 %), read from MultiViewer's main window, which
// is on the main monitor (left half).
func mainCornerDIP() (mvRect, bool) {
	pages, err := cdpPages()
	if err != nil {
		return mvRect{}, false
	}
	for _, p := range pages {
		if p.Type != "page" || !isMainWindow(p) {
			continue
		}
		v, err := cdpEval(p, "JSON.stringify([screen.availLeft, screen.availTop, screen.availWidth, screen.availHeight])", 3*time.Second)
		if err != nil {
			continue
		}
		var js string
		var a [4]float64
		if json.Unmarshal(v, &js) != nil || json.Unmarshal([]byte(js), &a) != nil || a[2] < 400 || a[3] < 300 {
			continue
		}
		// the right half's full width at 16:9, down at the bottom (Ultimate F1 Viewer fills the rest above)
		w := float64(int(a[2] / 2))
		h := float64(int(w * 9 / 16))
		return mvRect{X: a[0] + a[2] - w, Y: a[1] + a[3] - h, Width: w, Height: h}, true
	}
	return mvRect{}, false
}

// showAppsChecked: MultiViewer's main window visible on the left half of the main monitor and Ultimate F1
// Viewer's on the right above F1 Live's place (when it runs), checked and tried again up to tries times.
func showAppsChecked(tries int) {
	if runtime.GOOS != "windows" {
		return
	}
	wantMV, wantUf1 := mvRunning(), false
	if _, ok := uf1Main(); ok {
		wantUf1 = true
	}
	if !wantMV && !wantUf1 {
		return
	}
	mvOK, uf1OK := false, false
	for i := 0; i < tries; i++ {
		main := ""
		if pages, err := cdpPages(); err == nil {
			for _, p := range pages {
				if p.Type == "page" && isMainWindow(p) && p.Title != "" {
					main = p.Title
					break
				}
			}
		}
		m, u := winShowApps(main)
		mvOK, uf1OK = mvOK || m, uf1OK || u
		if (mvOK || !wantMV) && (uf1OK || !wantUf1) {
			return
		}
		time.Sleep(time.Second)
	}
	log.Printf("app windows: MultiViewer shown=%v, Ultimate F1 Viewer shown=%v", mvOK || !wantMV, uf1OK || !wantUf1)
}

// mvMainTitle: the title of MultiViewer's main window ("" when it can't be read).
func mvMainTitle() string {
	if pages, err := cdpPages(); err == nil {
		for _, p := range pages {
			if p.Type == "page" && isMainWindow(p) && p.Title != "" {
				return p.Title
			}
		}
	}
	return ""
}

// placeSoon: a stream opened without a setup still gets the saved window places, once its window is there.
func placeSoon() {
	go func() {
		time.Sleep(6 * time.Second)
		afterSetupWindows()
	}()
}

// afterSetupWindows: the windows tidied up (window placement, when available on this system).
var afterSetupWindows = func() {}

// watchLoop keeps the best of the rest and battle mode current during the session.
func watchLoop() {
	var restAt time.Time
	battleLap := 0 // lap of the last battle mode update
	for {
		time.Sleep(5 * time.Second)
		uf1FitWindows() // viewer windows opened again (battle mode reloads) fit their content too
		c := loadConfig()
		if c.RestOn && c.RestLive && time.Since(restAt) >= 10*time.Second {
			restAt = time.Now()
			updateRestSlots(false)
		}
		watchNow.mu.Lock()
		race, active := watchNow.kind == "race", watchNow.active
		watchNow.mu.Unlock()
		if every := battleLaps(); active && race && c.BattleOn && every > 0 {
			if t, ok := timingNow(); ok {
				switch lap := t.LapCount.CurrentLap; {
				case lap < battleLap: // another race, or a replay went back
					battleLap = lap
				case lap >= battleLap+every:
					if updateBattle() {
						battleLap = lap // failed (a window not ready): tried again on the next tick
					}
				}
			}
		}
	}
}

// ---------------------------------------------------------------- timing

// timing: the parts of MultiViewer's live timing used here.
type timing struct {
	TimingData struct {
		Lines map[string]struct {
			Position json.RawMessage `json:"Position"`
			Retired  bool            `json:"Retired"`
			Stopped  bool            `json:"Stopped"`
			InPit    bool            `json:"InPit"`
		} `json:"Lines"`
	} `json:"TimingData"`
	DriverList map[string]struct {
		TeamName   string `json:"TeamName"`
		Tla        string `json:"Tla"`
		LastName   string `json:"LastName"`
		TeamColour string `json:"TeamColour"`
	} `json:"DriverList"`
	ChampionshipPrediction struct {
		Drivers map[string]struct {
			CurrentPosition json.RawMessage `json:"CurrentPosition"`
		} `json:"Drivers"`
	} `json:"ChampionshipPrediction"`
	LapCount struct {
		CurrentLap int `json:"CurrentLap"`
	} `json:"LapCount"`
	TrackStatus struct {
		Status string `json:"Status"`
	} `json:"TrackStatus"`
}

func timingNow() (*timing, bool) {
	var out struct {
		T *timing `json:"f1LiveTimingState"`
	}
	if err := gql(`{ f1LiveTimingState { TimingData DriverList ChampionshipPrediction LapCount TrackStatus } }`, nil, &out); err != nil || out.T == nil {
		return nil, false
	}
	return out.T, true
}

// rawInt reads a number that may come as a number or a string ("3").
func rawInt(r json.RawMessage) (int, bool) {
	s := strings.Trim(string(r), `"`)
	n, err := strconv.Atoi(s)
	return n, err == nil
}

// byPosition: driver numbers by session position, best first.
func (t *timing) byPosition() []int {
	type dp struct{ num, pos int }
	var l []dp
	for k, v := range t.TimingData.Lines {
		n, ok1 := strconv.Atoi(k)
		p, ok2 := rawInt(v.Position)
		if ok1 == nil && ok2 && p > 0 {
			l = append(l, dp{n, p})
		}
	}
	sort.Slice(l, func(i, j int) bool { return l[i].pos < l[j].pos })
	out := make([]int, len(l))
	for i, x := range l {
		out[i] = x.num
	}
	return out
}

// byChampionship: driver numbers by championship position (races), best first.
func (t *timing) byChampionship() []int {
	type dp struct{ num, pos int }
	var l []dp
	for k, v := range t.ChampionshipPrediction.Drivers {
		n, err := strconv.Atoi(k)
		p, ok := rawInt(v.CurrentPosition)
		if err == nil && ok && p > 0 {
			l = append(l, dp{n, p})
		}
	}
	sort.Slice(l, func(i, j int) bool { return l[i].pos < l[j].pos })
	out := make([]int, len(l))
	for i, x := range l {
		out[i] = x.num
	}
	return out
}

// bestOfRest: the best-placed drivers outside the top teams and the chosen drivers (still running), best first.
func (t *timing) bestOfRest(top, keep []string) []int {
	var out []int
	for _, n := range t.byPosition() {
		line := t.TimingData.Lines[strconv.Itoa(n)]
		d := t.DriverList[strconv.Itoa(n)]
		if line.Retired || line.Stopped || kept(d.TeamName, d.Tla, top, keep) {
			continue
		}
		out = append(out, n)
	}
	return out
}

// ---------------------------------------------------------------- best of the rest during the session

type slotPlayer struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	DriverData *struct {
		DriverNumber *int   `json:"driverNumber"`
		TeamName     string `json:"teamName"`
		Tla          string `json:"tla"`
	} `json:"driverData"`
	StreamData *struct {
		ContentID string `json:"contentId"`
	} `json:"streamData"`
	State *struct {
		Muted  bool    `json:"muted"`
		Volume float64 `json:"volume"`
	} `json:"state"`
	Bounds struct{ X, Y, Width, Height float64 } `json:"bounds"`
}

// updateRestSlots swaps the onboards of the setup's best-of-the-rest slots when the best drivers outside the
// top teams change: at once when force (right after opening), otherwise only when the change holds (race:
// 3 laps, at most one swap per 5 laps, never under a safety car or red flag; qualifying: only a driver back
// in the pits is swapped). Practice keeps the setup's drivers.
func updateRestSlots(force bool) {
	watchNow.mu.Lock()
	defer watchNow.mu.Unlock()
	if !watchNow.active || watchNow.kind == "practice" {
		return
	}
	var out struct {
		Players []slotPlayer `json:"players"`
	}
	if gql(`{ players { id type state { muted volume } driverData { driverNumber teamName tla } streamData { contentId } bounds { x y width height } } }`, nil, &out) != nil {
		return
	}
	top, keep := keptNow()
	var slots []slotPlayer
	for _, p := range out.Players {
		if p.Type == "OBC" && p.DriverData != nil && p.DriverData.DriverNumber != nil &&
			!kept(p.DriverData.TeamName, p.DriverData.Tla, top, keep) {
			slots = append(slots, p)
		}
	}
	if len(slots) == 0 {
		return
	}
	sort.Slice(slots, func(i, j int) bool {
		if slots[i].Bounds.Y != slots[j].Bounds.Y {
			return slots[i].Bounds.Y < slots[j].Bounds.Y
		}
		return slots[i].Bounds.X < slots[j].Bounds.X
	})
	t, ok := timingNow()
	if !ok {
		return
	}
	wanted := t.bestOfRest(top, keep)
	if len(wanted) < len(slots) {
		watchNow.lastWanted, watchNow.changeLap = nil, 0
		return
	}
	wanted = wanted[:len(slots)]
	same := func(a, b []int) bool {
		if len(a) != len(b) {
			return false
		}
		for _, x := range a {
			if !slices.Contains(b, x) {
				return false
			}
		}
		return true
	}
	stable := force || (watchNow.lastWanted != nil && same(watchNow.lastWanted, wanted))
	watchNow.lastWanted = wanted
	if !stable {
		watchNow.changeLap = 0
		return
	}
	shown := make([]int, len(slots))
	for i, s := range slots {
		shown[i] = *s.DriverData.DriverNumber
	}
	if same(shown, wanted) {
		watchNow.changeLap = 0
		return
	}
	if !force && watchNow.kind == "race" {
		lap := t.LapCount.CurrentLap
		switch t.TrackStatus.Status {
		case "4", "5", "6", "7":
			return
		}
		if watchNow.changeLap == 0 {
			watchNow.changeLap = lap
			return
		}
		if lap < watchNow.changeLap+3 || (watchNow.swapLap > 0 && lap < watchNow.swapLap+5) {
			return
		}
		watchNow.swapLap = lap
	}
	watchNow.changeLap = 0
	// a driver still wanted keeps their slot; only a slot whose driver dropped out gets a newcomer
	var newcomers []int
	for _, w := range wanted {
		if !slices.Contains(shown, w) {
			newcomers = append(newcomers, w)
		}
	}
	for i, s := range slots {
		if slices.Contains(wanted, shown[i]) || len(newcomers) == 0 {
			continue
		}
		if !force && watchNow.kind == "quali" && !t.TimingData.Lines[strconv.Itoa(shown[i])].InPit {
			continue // qualifying: never during a lap
		}
		swapDriver(s, newcomers[0])
		newcomers = newcomers[1:]
	}
}

// swapDriver replaces an onboard with another driver's in exactly the same place, at the same moment and
// with the same sound.
func swapDriver(old slotPlayer, driver int) {
	if old.StreamData == nil {
		return
	}
	var out struct {
		ID string `json:"playerCreate"`
	}
	err := gql(`mutation($c: ID!, $d: Int, $x: Int, $y: Int, $w: Int, $h: Int) { playerCreate(input: { contentId: $c, driverNumber: $d,
		bounds: { x: $x, y: $y, width: $w, height: $h }, maintainAspectRatio: true }) }`,
		map[string]any{"c": old.StreamData.ContentID, "d": driver, "x": int(old.Bounds.X), "y": int(old.Bounds.Y),
			"w": int(old.Bounds.Width), "h": int(old.Bounds.Height)}, &out)
	if err != nil || out.ID == "" {
		log.Printf("best of the rest: new onboard not made: %v", err)
		return
	}
	time.Sleep(1500 * time.Millisecond)
	if ps, err := players(); err == nil {
		for _, p := range ps {
			if p.ID == old.ID {
				if at, ok := p.Time(); ok {
					_ = playerSeek(out.ID, at)
				}
			}
		}
	}
	if old.State != nil {
		_ = gql(`mutation($id: ID!, $m: Boolean) { playerSetMuted(id: $id, muted: $m) }`, map[string]any{"id": out.ID, "m": old.State.Muted}, nil)
		_ = gql(`mutation($id: ID!, $v: Float) { playerSetVolume(id: $id, volume: $v) }`, map[string]any{"id": out.ID, "v": old.State.Volume}, nil)
	}
	_ = gql(`mutation($id: ID!) { playerDelete(id: $id) }`, map[string]any{"id": old.ID}, nil)
}

// ---------------------------------------------------------------- Live Timing, battle mode

const fitTimingJS = `(() => {
  const root = document.documentElement;
  root.style.zoom = '1';
  const h = innerHeight;
  for (const bar of document.querySelectorAll('.MuiToolbar-root'))
    if (bar.getBoundingClientRect().top > h / 2) bar.style.display = 'none';
  let bottom = 0;
  for (const el of document.body.querySelectorAll('*')) {
    if (el.children.length) continue;
    const r = el.getBoundingClientRect();
    if (r.width > 0 && r.height > 0 && r.height < h / 2 && (el.textContent || '').trim()) bottom = Math.max(bottom, r.bottom);
  }
  if (bottom < h / 2) return 'empty';
  const z = Math.min(1.4, Math.max(1, (h - 4) / bottom));
  root.style.zoom = String(z);
  return 'zoom ' + z.toFixed(3);
})()`

const unfitTimingJS = `(() => { document.documentElement.style.zoom = '1';
  for (const bar of document.querySelectorAll('.MuiToolbar-root')) bar.style.display = ''; return 'normal'; })()`

// fitLiveTiming zooms MultiViewer's Live Timing windows until the rows reach the bottom (at most 40% larger);
// fit false undoes it.
func fitLiveTiming(fit bool) {
	pages, err := cdpPages()
	if err != nil {
		return
	}
	js := fitTimingJS
	if !fit {
		js = unfitTimingJS
	}
	for _, p := range pages {
		if strings.HasPrefix(p.Title, "Live Timing") || strings.HasPrefix(p.Title, "Replay Live Timing") {
			_, _ = cdpEval(p, js, 5*time.Second)
		}
	}
}

// battleMax: the most drivers a battle mode window gets (first window, next ones): 4 unless set lower. A
// window shows fewer when they don't fit in it.
func battleMax() (first, next int) {
	c := loadConfig()
	m := func(n int) int {
		if n <= 0 {
			return 4
		}
		return min(4, n)
	}
	return m(c.BattleMax1), m(c.BattleMax2)
}

// updateBattle: the first battle mode window (from the left) shows the top of the race, as many as fit (up
// to 4). A next window carries on where that one stopped (the next places), or shows the top of the
// championship. False while its windows haven't loaded their driver list yet.
func updateBattle() bool {
	t, ok := timingNow()
	if !ok {
		return false
	}
	pos := t.byPosition()
	if len(pos) < 2 {
		return false
	}
	champ := t.byChampionship()
	useChamp := loadConfig().BattleRight != "p5to8" && len(champ) >= 2
	max1, max2 := battleMax()
	upTo := func(l []int, from, n int) []int {
		from = min(from, len(l))
		return l[from:min(len(l), from+n)]
	}
	return uf1SetBattle(func(i, shown int) []int {
		if i == 0 {
			return upTo(pos, 0, max1)
		}
		if useChamp {
			return upTo(champ, 0, max2)
		}
		return upTo(pos, shown, max2)
	})
}

// ---------------------------------------------------------------- Close F1

// closeF1: MultiViewer and Ultimate F1 Viewer closed (as set), the watching desktop removed or left, the
// lights and the taskbar back.
func closeF1() {
	setupGen.Add(1) // what still runs after the last setup opened stops (no viewer reopened after this)
	sessionEnds.Add(1)
	c := loadConfig()
	stopLights()
	if !c.CloseUf1Off && !c.Uf1Off {
		killApp(uf1Process)
	}
	if !c.CloseMVOff {
		mvQuit(false)
	}
	time.Sleep(500 * time.Millisecond)
	leaveF1Desktop(c.CloseDesktop)
	taskbarRestore()
	watchNow.mu.Lock()
	watchNow.active = false
	watchNow.mu.Unlock()
}

// stopLights: the Hue lights back as they were (when lights are available).
var stopLights = func() {}

func killApp(process string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		// asked to close first; an app that stays (Ultimate F1 Viewer keeps running in the background) is
		// ended after 3 seconds, with everything it started
		ask := exec.Command("taskkill", "/IM", process+".exe")
		detach(ask)
		_ = ask.Run()
		for i := 0; i < 15 && processRunning(process); i++ {
			time.Sleep(200 * time.Millisecond)
		}
		if !processRunning(process) {
			return
		}
		cmd = exec.Command("taskkill", "/F", "/T", "/IM", process+".exe")
	case "darwin":
		cmd = exec.Command("osascript", "-e", `quit app "`+process+`"`)
	default:
		if process == uf1Process {
			signalProgram(uf1Pattern, syscall.SIGTERM)
			return
		}
		cmd = exec.Command("pkill", "-f", strings.ToLower(process))
	}
	detach(cmd)
	_ = cmd.Run()
}
