package main

// Measurement mode (#34): Settings → System check → Record measurements. While on, F1 Party writes a small log
// on this computer only (nothing is sent anywhere): the guest's gap to the host every second, every correction
// and why, the host's pauses and skips, and every 10 s the load of F1 Party itself (with its WebView) and how
// often it reads MultiViewer. The logs are summarised by hand to tune sync (#25) and load (#29).
//
// One JSON object per line, in f1party/measurements/measure-YYYY-MM-DD_HHMMSS.jsonl next to the config. Kept
// 14 days; a log stops at measureMaxBytes. Recording only appends a line to a buffered file: it never waits on
// MultiViewer or the relay, so the sync timing stays the same.

import (
	"bufio"
	"encoding/json"
	"errors"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	measureMaxBytes = 5 << 20 // a log never grows past this
	measureKeep     = 14 * 24 * time.Hour
	measureEvery    = 10 * time.Second // load sample
)

var (
	measureOn  atomic.Bool
	mvReads    atomic.Int64 // GraphQL reads of MultiViewer (queries), counted always: an add costs nothing
	mvWrites   atomic.Int64 // GraphQL mutations (seek, pause, sync…)
	windowHide atomic.Bool  // the window is closed to the tray (main.go)
	// windowMinimised: whether the window is minimised (set in main.go once the window exists)
	windowMinimised func() bool
	measureParty    *Party // the party, for the members and the mode in each sample (set in main.go)
)

type measureLog struct {
	mu      sync.Mutex
	f       *os.File
	w       *bufio.Writer
	path    string
	size    int64
	full    bool
	stop    chan struct{}
	selfDur time.Duration // time spent recording since the last load sample (its own cost)
}

var mlog measureLog

func measureDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "f1party", "measurements"), nil
}

// measureSet turns recording on or off (Settings, and at start from the config).
func measureSet(on bool) {
	if on == measureOn.Load() {
		return
	}
	if on {
		if err := mlog.open(); err != nil {
			log.Printf("measure: %v", err)
			return
		}
		measureOn.Store(true)
		return
	}
	measureOn.Store(false)
	mlog.close()
}

func (m *measureLog) open() error {
	dir, err := measureDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	measureClean(dir)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.path = filepath.Join(dir, "measure-"+time.Now().Format("2006-01-02_150405")+".jsonl")
	f, err := os.OpenFile(m.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	m.f, m.w, m.size, m.full, m.selfDur = f, bufio.NewWriterSize(f, 16<<10), 0, false, 0
	m.writeLocked(measureHeader("start"))
	m.stop = make(chan struct{})
	go m.sampler(m.stop)
	return nil
}

func (m *measureLog) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.f == nil {
		return
	}
	close(m.stop)
	m.writeLocked(map[string]any{"t": "stop"})
	_ = m.w.Flush()
	_ = m.f.Close()
	m.f, m.w = nil, nil
}

// writeLocked appends one line (with the time) and stops the log once it is full.
func (m *measureLog) writeLocked(v map[string]any) {
	if m.f == nil || m.full {
		return
	}
	v["ts"] = time.Now().Format("15:04:05.000")
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	if m.size+int64(len(b))+1 > measureMaxBytes-200 {
		b, _ = json.Marshal(map[string]any{"t": "full", "ts": v["ts"]})
		m.full = true
	}
	n, _ := m.w.Write(append(b, '\n'))
	m.size += int64(n)
}

// measure records one line when recording is on (does nothing, and costs nothing, when it is off).
func measure(v map[string]any) {
	if !measureOn.Load() {
		return
	}
	start := time.Now()
	mlog.mu.Lock()
	mlog.writeLocked(v)
	mlog.selfDur += time.Since(start)
	mlog.mu.Unlock()
}

// sampler: every 10 s the load and the party, and the file is flushed (so a crash loses at most 10 s).
func (m *measureLog) sampler(stop chan struct{}) {
	t := time.NewTicker(measureEvery)
	defer t.Stop()
	prevCPU, prevAt := procTreeCPU(), time.Now()
	prevR, prevW := mvReads.Load(), mvWrites.Load()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		start := time.Now()
		cpu, at := procTreeCPU(), time.Now()
		r, w := mvReads.Load(), mvWrites.Load()
		secs := at.Sub(prevAt).Seconds()
		v := map[string]any{"t": "load", "window": windowState(),
			"mvReadsPerSec": round2(float64(r-prevR) / secs), "mvWritesPerSec": round2(float64(w-prevW) / secs),
			"goroutines": runtime.NumGoroutine()}
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		v["goHeapMB"] = round2(float64(ms.HeapAlloc) / (1 << 20))
		if cpu.ok && prevCPU.ok {
			// percent of one core; per process group: F1 Party itself and its WebView (renderer, GPU…)
			v["cpuPct"] = round2((cpu.self - prevCPU.self).Seconds() / secs * 100)
			v["cpuWebviewPct"] = round2(cpuSince(cpu.childCPU, prevCPU.childCPU).Seconds() / secs * 100)
			v["cpuStartedAppsPct"] = round2(cpuSince(cpu.appCPU, prevCPU.appCPU).Seconds() / secs * 100)
		}
		if cpu.ok {
			v["memMB"], v["memWebviewMB"], v["webviewProcs"] = round2(cpu.memSelf/(1<<20)), round2(cpu.memChildren/(1<<20)), cpu.nChildren
			v["memStartedAppsMB"], v["startedAppsProcs"] = round2(cpu.memApps/(1<<20)), cpu.nApps
		}
		addPartyFields(v)
		prevCPU, prevAt, prevR, prevW = cpu, at, r, w
		m.mu.Lock()
		v["recordMs"] = round2(float64(m.selfDur+time.Since(start)) / float64(time.Millisecond)) // the recorder's own cost
		m.selfDur = 0
		m.writeLocked(v)
		if m.w != nil {
			_ = m.w.Flush()
		}
		m.mu.Unlock()
	}
}

// addPartyFields: mode, members and, for the host, every guest's reported gap (what the host sees in the list).
func addPartyFields(v map[string]any) {
	if measureParty == nil {
		return
	}
	s := measureParty.Snapshot()
	v["mode"] = s.Mode
	if s.Mode == "idle" {
		return
	}
	v["members"] = len(s.Members)
	if s.Mode == "host" {
		gaps := map[string]any{}
		for _, m := range s.Members {
			if m.Role != "guest" {
				continue
			}
			switch {
			case m.Stale:
				gaps[m.Name] = "stale"
			case m.Drift != nil:
				gaps[m.Name] = round2(*m.Drift)
			default:
				gaps[m.Name] = nil
			}
		}
		v["guestGaps"] = gaps
	}
}

// measureHeader: what this computer and build are, written at the start of a log and when a party starts.
func measureHeader(kind string) map[string]any {
	v := map[string]any{"t": "header", "why": kind, "version": version, "commit": buildCommit(),
		"os": runtime.GOOS + "/" + runtime.GOARCH, "osVersion": osVersion(), "cpu": cpuName(), "cores": runtime.NumCPU(),
		"memGB": round2(totalMemory() / (1 << 30)), "window": windowState()}
	addPartyFields(v)
	return v
}

// measurePartyStarted: a new header line, so the log shows the role and the members of this party.
func measurePartyStarted() {
	if measureOn.Load() {
		measure(measureHeader("party"))
	}
}

func windowState() string {
	switch {
	case windowHide.Load():
		return "tray"
	case windowMinimised != nil && windowMinimised():
		return "minimised"
	}
	return "visible"
}

func buildCommit() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 7 {
				return s.Value[:7]
			}
		}
	}
	return ""
}

func round2(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return 0
	}
	return math.Round(x*100) / 100
}

// measureClean removes logs older than 14 days.
func measureClean(dir string) {
	old, _ := filepath.Glob(filepath.Join(dir, "measure-*.jsonl"))
	sort.Strings(old)
	for _, f := range old {
		if fi, err := os.Stat(f); err == nil && time.Since(fi.ModTime()) > measureKeep {
			_ = os.Remove(f)
		}
	}
}

// measureOpenFolder opens the folder with the logs in the file manager.
func measureOpenFolder() error {
	dir, err := measureDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer", dir)
	case "darwin":
		cmd = exec.Command("open", dir)
	default:
		cmd = exec.Command("xdg-open", dir)
	}
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return errors.New("couldn't open the folder: " + dir)
	}
	go func() { _ = cmd.Wait() }() // explorer exits with 1 even when it opened the folder
	return nil
}

// measureInfo: for Settings, where the logs are and how big the current one is.
func measureInfo() map[string]any {
	dir, _ := measureDir()
	v := map[string]any{"on": measureOn.Load(), "dir": dir}
	mlog.mu.Lock()
	if mlog.f != nil {
		v["file"], v["kb"], v["full"] = filepath.Base(mlog.path), mlog.size/1024, mlog.full
	}
	mlog.mu.Unlock()
	return v
}

// ---------------------------------------------------------------- what the guest loop records

// guestMeasure: the guest's per-second gap and its corrections. Its fields are only touched from the guest loop.
type guestMeasure struct {
	lastAt     time.Time
	prevTarget float64   // the host's position last tick, to tell a host skip from our own drift
	prevAt     time.Time // when it was read
	prevPaused bool
	prevHostOK bool
	onFrame    bool // live: this tick's gap is from the picture itself (frame.go), not the timing clock
}

// tick: once a second, the gap to the host (nil: can't be measured) and what the guest is doing.
func (g *guestMeasure) tick(status string, drift *float64, live, liveTrack, paused, auto bool) {
	if !measureOn.Load() || time.Since(g.lastAt) < time.Second {
		return
	}
	g.lastAt = time.Now()
	v := map[string]any{"t": "gap", "status": statusKind(status), "auto": auto, "paused": paused}
	if live {
		v["kind"] = "live"
		v["track"] = liveTrack
		v["frame"] = g.onFrame
	} else {
		v["kind"] = "replay"
	}
	if drift != nil {
		v["gap"] = round2(*drift)
	} else {
		v["gap"] = nil
	}
	measure(v)
}

// hostMoved: why a correction is needed when nothing asked for it: the host paused or played, the host
// skipped (its position jumped), or the gap simply grew.
func (g *guestMeasure) hostMoved(target float64, hostPaused bool) string {
	why := "gap too big"
	if g.prevHostOK {
		expected := g.prevTarget
		if !g.prevPaused {
			expected += time.Since(g.prevAt).Seconds()
		}
		switch {
		case hostPaused != g.prevPaused && hostPaused:
			why = "host paused"
		case hostPaused != g.prevPaused:
			why = "host played"
		case math.Abs(target-expected) > 2:
			why = "host skipped"
		}
	}
	return why
}

// seen: the host's position this tick (after hostMoved was asked).
func (g *guestMeasure) seen(target float64, hostPaused bool) {
	g.prevTarget, g.prevAt, g.prevPaused, g.prevHostOK = target, time.Now(), hostPaused, true
}

// correction: the guest's stream was moved. how: seek, seekBy, latency, pause, play, onboards; jump: seconds
// the stream jumps (positive = forward), why: what caused it.
func measureCorrection(how, why string, jump float64, live bool, extra map[string]any) {
	if !measureOn.Load() {
		return
	}
	v := map[string]any{"t": "correction", "how": how, "why": why, "jump": round2(jump), "live": live}
	for k, x := range extra {
		v[k] = x
	}
	measure(v)
}

// measureHostEvent (host): a pause, play, skip or other session, as the host loop sends it.
func measureHostEvent(prev, cur FeedState) {
	if !measureOn.Load() || cur.None {
		return
	}
	switch {
	case prev.ContentID != cur.ContentID:
		measure(map[string]any{"t": "host", "event": "session", "live": cur.Live, "sessionType": cur.SessionType})
	case prev.Paused != cur.Paused:
		ev := "play"
		if cur.Paused {
			ev = "pause"
		}
		measure(map[string]any{"t": "host", "event": ev, "pos": round2(cur.Time)})
	case !cur.Paused && prev.At > 0:
		expected := prev.Time + (cur.At-prev.At)/1000
		if d := cur.Time - expected; math.Abs(d) > 0.5 {
			measure(map[string]any{"t": "host", "event": "skip", "jump": round2(d), "pos": round2(cur.Time)})
		}
	}
	if cur.CountdownAt != prev.CountdownAt && cur.CountdownAt > 0 {
		measure(map[string]any{"t": "host", "event": "start together"})
	}
	if cur.Resync != prev.Resync {
		measure(map[string]any{"t": "host", "event": "sync everyone"})
	}
}

// procCPU: CPU time and memory of F1 Party itself and of its child processes (the WebView).
type procCPU struct {
	ok                   bool
	self, children       time.Duration
	memSelf, memChildren float64 // bytes (working set / resident)
	nChildren            int
	// other programs F1 Party started (MultiViewer and its processes): counted apart, so a heavy MultiViewer
	// doesn't show as F1 Party's WebView
	apps    time.Duration
	memApps float64
	nApps   int
	// lifetime CPU per process id, so a sample counts only what each process used since the last one (a
	// process that ends would otherwise take its whole lifetime off the total)
	childCPU, appCPU map[int]time.Duration
}

// add counts one process: in the WebView group or the started programs.
func (c *procCPU) add(pid int, webview bool, cpu time.Duration, mem float64) {
	if c.childCPU == nil {
		c.childCPU, c.appCPU = map[int]time.Duration{}, map[int]time.Duration{}
	}
	if webview {
		c.children += cpu
		c.memChildren += mem
		c.nChildren++
		c.childCPU[pid] = cpu
	} else {
		c.apps += cpu
		c.memApps += mem
		c.nApps++
		c.appCPU[pid] = cpu
	}
}

// cpuSince: CPU the processes in now used since prev (a new process: all of it; one that ended: not counted).
func cpuSince(now, prev map[int]time.Duration) time.Duration {
	var sum time.Duration
	for pid, c := range now {
		if d := c - prev[pid]; d > 0 {
			sum += d
		}
	}
	return sum
}
