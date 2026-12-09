package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"unsafe"
)

var wpUser = syscall.NewLazyDLL("user32.dll")
var wpDwm = syscall.NewLazyDLL("dwmapi.dll")
var wpKernel = syscall.NewLazyDLL("kernel32.dll")

type wpMonitor struct {
	Size          uint32
	Monitor, Work wpRect
	Flags         uint32
	Device        [32]uint16
}
type wpPlacement struct {
	Length, Flags, Show uint32
	Min, Max            [2]int32
	Normal              wpRect
}
type wpWindow struct {
	h              uintptr
	title, exe     string
	outer, visible wpRect
	mon            wpMonitor
}

func wpCall(name string, args ...uintptr) uintptr {
	r, _, _ := wpUser.NewProc(name).Call(args...)
	return r
}
func wpDPI() func() {
	runtime.LockOSThread()
	old := wpCall("SetThreadDpiAwarenessContext", ^uintptr(3))
	return func() { wpCall("SetThreadDpiAwarenessContext", old); runtime.UnlockOSThread() }
}
func wpMon(h uintptr) wpMonitor {
	m := wpMonitor{Size: uint32(unsafe.Sizeof(wpMonitor{}))}
	wpCall("GetMonitorInfoW", h, uintptr(unsafe.Pointer(&m)))
	return m
}

// Windows callbacks are never freed and a process may only make about 2000, so each enumeration callback
// is made once and fills a package variable (every caller holds wpMu).
var (
	wpEnumOut    []wpWindow
	wpEnumHidden bool // wpAllWindows: hidden windows too
	wpEnumMons   []wpMonitor
	wpWindowsCB  = syscall.NewCallback(wpWindowsEach)
	wpMonitorsCB = syscall.NewCallback(func(h, dc, r, d uintptr) uintptr { wpEnumMons = append(wpEnumMons, wpMon(h)); return 1 })
)

func wpWindows() []wpWindow {
	wpEnumOut = nil
	wpCall("EnumWindows", wpWindowsCB, 0)
	out := wpEnumOut
	wpEnumOut = nil
	return out
}
func wpWindowsEach(h, _ uintptr) uintptr {
	if !wpEnumHidden && wpCall("IsWindowVisible", h) == 0 {
		return 1
	}
	var pid uint32
	wpCall("GetWindowThreadProcessId", h, uintptr(unsafe.Pointer(&pid)))
	p, _, _ := wpKernel.NewProc("OpenProcess").Call(0x1000, 0, uintptr(pid))
	if p == 0 {
		return 1
	}
	defer wpKernel.NewProc("CloseHandle").Call(p)
	buf := make([]uint16, 32768)
	n := uint32(len(buf))
	ok, _, _ := wpKernel.NewProc("QueryFullProcessImageNameW").Call(p, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if ok == 0 {
		return 1
	}
	exe := strings.ToLower(filepath.Base(syscall.UTF16ToString(buf[:n])))
	if exe != "multiviewer.exe" && exe != "ultimate-f1viewer-with-f1mv.exe" {
		return 1
	}
	var title [1024]uint16
	wpCall("GetWindowTextW", h, uintptr(unsafe.Pointer(&title[0])), 1024)
	w := wpWindow{h: h, title: syscall.UTF16ToString(title[:]), exe: exe}
	if wpCall("GetWindowRect", h, uintptr(unsafe.Pointer(&w.outer))) == 0 {
		return 1
	}
	w.visible = w.outer
	wpDwm.NewProc("DwmGetWindowAttribute").Call(h, 9, uintptr(unsafe.Pointer(&w.visible)), unsafe.Sizeof(w.visible))
	w.mon = wpMon(wpCall("MonitorFromWindow", h, 2))
	wpEnumOut = append(wpEnumOut, w)
	return 1
}
func wpMain(w wpWindow, titles []string) bool {
	return wpMainTitle(w.exe == "multiviewer.exe", w.title, titles)
}
func winSavePlaces() error {
	wpMu.Lock()
	defer wpMu.Unlock()
	done := wpDPI()
	defer done()
	p, e := wpPath()
	if e != nil {
		return e
	}
	var s wpSettings
	b, e := os.ReadFile(p)
	if e == nil {
		if e = json.Unmarshal(b, &s); e != nil {
			return e
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	titles, online := wpTitles()
	for _, w := range wpWindows() {
		if w.exe == "multiviewer.exe" && !online && w.title != "MultiViewer" {
			continue
		}
		if !wpMain(w, titles) {
			continue
		}
		n := wpPlacement{Length: uint32(unsafe.Sizeof(wpPlacement{}))}
		if wpCall("GetWindowPlacement", w.h, uintptr(unsafe.Pointer(&n))) == 0 {
			continue
		}
		r := w.outer
		if n.Show == 3 || n.Show == 2 {
			r = n.Normal
			dx := w.mon.Work.L - w.mon.Monitor.L
			dy := w.mon.Work.T - w.mon.Monitor.T
			r.L += dx
			r.R += dx
			r.T += dy
			r.B += dy
		}
		place := &wpPlace{r.L - w.mon.Monitor.L, r.T - w.mon.Monitor.T, r.R - r.L, r.B - r.T, n.Show == 3, syscall.UTF16ToString(w.mon.Device[:])}
		if w.exe == "multiviewer.exe" {
			s.PlaceMultiViewer = place
		} else {
			s.PlaceUf1 = place
		}
	}
	return hueWrite(p, s)
}
func wpMonitors() []wpMonitor {
	wpEnumMons = nil
	wpCall("EnumDisplayMonitors", 0, 0, wpMonitorsCB, 0)
	ms := wpEnumMons
	wpEnumMons = nil
	return ms
}
func winPlaceApps() {
	wpMu.Lock()
	defer wpMu.Unlock()
	done := wpDPI()
	defer done()
	p, e := wpPath()
	if e != nil {
		return
	}
	b, e := os.ReadFile(p)
	if e != nil {
		return
	}
	var s wpSettings
	if json.Unmarshal(b, &s) != nil {
		return
	}
	titles, online := wpTitles()
	ms := wpMonitors()
	for _, w := range wpWindows() {
		if w.exe == "multiviewer.exe" && !online && w.title != "MultiViewer" {
			continue
		}
		if !wpMain(w, titles) {
			continue
		}
		p := s.PlaceUf1
		if w.exe == "multiviewer.exe" {
			p = s.PlaceMultiViewer
		}
		if p == nil || p.Width <= 0 || p.Height <= 0 {
			continue
		}
		m := w.mon
		for _, v := range ms {
			if syscall.UTF16ToString(v.Device[:]) == p.Monitor {
				m = v
				break
			}
		}
		x, y := m.Monitor.L+p.X, m.Monitor.T+p.Y
		if x+p.Width <= m.Work.L || x >= m.Work.R || y+p.Height <= m.Work.T || y >= m.Work.B {
			x, y = m.Work.L, m.Work.T
		}
		wpCall("ShowWindow", w.h, 9)
		wpCall("SetWindowPos", w.h, 0, uintptr(x), uintptr(y), uintptr(p.Width), uintptr(p.Height), 0x14)
		if p.Maximized {
			wpCall("ShowWindow", w.h, 3)
		}
	}
}
func winTidy() int {
	wpMu.Lock()
	defer wpMu.Unlock()
	done := wpDPI()
	defer done()
	titles, online := wpTitles()
	moved := map[uintptr]bool{}
	wins := wpWindows()
	sort.Slice(wins, func(i, j int) bool {
		if wins[i].outer.T == wins[j].outer.T {
			return wins[i].outer.L > wins[j].outer.L
		}
		return wins[i].outer.T > wins[j].outer.T
	})
	for _, w := range wins {
		if w.exe == "multiviewer.exe" && online && !wpMain(w, titles) {
			if wpCall("SetWindowPos", w.h, 0, 0, 0, 0, 0, 0x213) != 0 {
				moved[w.h] = true
			}
		}
		square := int32(1)
		none := uint32(0xfffffffe)
		wpDwm.NewProc("DwmSetWindowAttribute").Call(w.h, 33, uintptr(unsafe.Pointer(&square)), 4)
		wpDwm.NewProc("DwmSetWindowAttribute").Call(w.h, 34, uintptr(unsafe.Pointer(&none)), 4)
	}
	for pass := 0; pass < 2; pass++ {
		wins = wpWindows()
		var active []wpWindow
		for _, w := range wins {
			var cloaked uint32
			wpDwm.NewProc("DwmGetWindowAttribute").Call(w.h, 14, uintptr(unsafe.Pointer(&cloaked)), 4)
			if wpOverlay(w.title) || cloaked != 0 || wpCall("IsIconic", w.h) != 0 {
				continue
			}
			if w.title == "Ultimate Formula 1 Viewer" {
				w.visible.L += 2
				w.visible.R -= 2
				w.visible.B -= 2
			}
			active = append(active, w)
		}
		targets := make([]wpRect, len(active))
		for i, w := range active {
			targets[i] = w.visible
		}
		cur := make([]wpRect, len(active))
		for i, w := range active {
			cur[i] = w.visible
		}
		for _, m := range wpMonitors() {
			wpSnap(cur, targets, m.Work)
		}
		changed := false
		for i, w := range active {
			t := targets[i]
			if t == w.visible || t.R <= t.L || t.B <= t.T {
				continue
			}
			x, y := w.outer.L+t.L-w.visible.L, w.outer.T+t.T-w.visible.T
			r, b := w.outer.R+t.R-w.visible.R, w.outer.B+t.B-w.visible.B
			if wpCall("SetWindowPos", w.h, 0, uintptr(x), uintptr(y), uintptr(r-x), uintptr(b-y), 0x14) != 0 {
				moved[w.h] = true
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	return len(moved)
}
func winBattleOnTop() {
	wpMu.Lock()
	defer wpMu.Unlock()
	wins := wpWindows()
	flags := map[uintptr]bool{}
	for _, w := range wins {
		if w.exe == "ultimate-f1viewer-with-f1mv.exe" && w.title == "Flag Display" {
			flags[w.h] = true
		}
	}
	for _, w := range wins {
		if w.exe != "ultimate-f1viewer-with-f1mv.exe" || w.title != "Battle mode" {
			continue
		}
		for h := wpCall("GetWindow", w.h, 3); h != 0; h = wpCall("GetWindow", h, 3) {
			if flags[h] {
				wpCall("SetWindowPos", w.h, ^uintptr(0), 0, 0, 0, 0, 0x213)
				break
			}
		}
	}
}

// winPlacesSaved: whether a position is saved for MultiViewer and for Ultimate F1 Viewer.

// ---------------------------------------------------------------- the app windows on the main monitor

// wpAllWindows: every top-level window of MultiViewer and Ultimate F1 Viewer, hidden ones too (a hidden
// MultiViewer main window is exactly what has to be shown).
func wpAllWindows() []wpWindow {
	wpEnumHidden = true
	defer func() { wpEnumHidden = false }()
	return wpWindows()
}

// wpShowAt shows a window (also a hidden or minimized one, without taking the focus) and puts its visible
// part exactly on r. Returns whether it is visible there afterwards (within 4 px).
func wpShowAt(h uintptr, r wpRect) bool {
	if wpCall("IsIconic", h) != 0 {
		wpCall("ShowWindow", h, 4) // SW_SHOWNOACTIVATE also restores
		wpCall("ShowWindow", h, 9) // SW_RESTORE
	} else if wpCall("IsWindowVisible", h) == 0 {
		wpCall("ShowWindow", h, 4)
	}
	var p wpPlacement
	p.Length = uint32(unsafe.Sizeof(p))
	if wpCall("GetWindowPlacement", h, uintptr(unsafe.Pointer(&p))) != 0 && p.Show == 3 {
		wpCall("ShowWindow", h, 9) // maximized: back to normal first, else the size can't be set
	}
	measure := func() (outer, vis wpRect) {
		wpCall("GetWindowRect", h, uintptr(unsafe.Pointer(&outer)))
		vis = outer
		wpDwm.NewProc("DwmGetWindowAttribute").Call(h, 9, uintptr(unsafe.Pointer(&vis)), unsafe.Sizeof(vis))
		return
	}
	near := func(a, b wpRect) bool {
		d := func(x, y int32) bool { return x-y <= 4 && y-x <= 4 }
		return d(a.L, b.L) && d(a.T, b.T) && d(a.R, b.R) && d(a.B, b.B)
	}
	for i := 0; i < 3; i++ {
		outer, vis := measure()
		if near(vis, r) && wpCall("IsWindowVisible", h) != 0 {
			return true
		}
		// the invisible resize border around the visible part stays the same
		x, y := r.L-(vis.L-outer.L), r.T-(vis.T-outer.T)
		w := (r.R - r.L) + (vis.L - outer.L) + (outer.R - vis.R)
		hh := (r.B - r.T) + (vis.T - outer.T) + (outer.B - vis.B)
		wpCall("SetWindowPos", h, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(hh), 0x14) // NOZORDER|NOACTIVATE
	}
	_, vis := measure()
	return near(vis, r) && wpCall("IsWindowVisible", h) != 0
}

// winShowApps shows MultiViewer's main window on the left half of the main monitor and Ultimate F1 Viewer's
// main window on the right above F1 Live's place, and checks that they are there. mvMain is the main window's title
// ("" = any MultiViewer window that is no player, Live Timing or overlay). The results: found and in place.
func winShowApps(mvMain string) (mvOK, uf1OK bool) {
	wpMu.Lock()
	defer wpMu.Unlock()
	done := wpDPI()
	defer done()
	m := wpMon(wpCall("MonitorFromPoint", 0, 1)) // (0,0) is on the main monitor; 1 = default to the primary
	wk := m.Work
	midX, midY := wk.L+(wk.R-wk.L)/2, wk.T+(wk.B-wk.T)/2
	left := wpRect{wk.L, wk.T, midX, wk.B}
	// above F1 Live, which takes the right half's width at 16:9 at the bottom: the viewer gets the rest
	liveH := (wk.R - midX) * 9 / 16
	topRight := wpRect{midX, wk.T, wk.R, wk.B - liveH}
	if wk.B-liveH-wk.T < 200 {
		topRight = wpRect{midX, wk.T, wk.R, midY}
	}
	titles, _ := wpTitles()
	for _, w := range wpAllWindows() {
		switch {
		case w.exe == "multiviewer.exe" && !mvOK:
			if (mvMain != "" && w.title == mvMain) || (mvMain == "" && w.title != "" && wpMainTitle(true, w.title, titles) &&
				!wpTimingTitle(w.title)) {
				mvOK = wpShowAt(w.h, left)
			}
		case w.exe == "ultimate-f1viewer-with-f1mv.exe" && !uf1OK && w.title == "Ultimate Formula 1 Viewer":
			// the viewer draws a 2 px border of its own inside its window (left, right, bottom; winTidy knows
			// it too): the window that much bigger, so its content meets MultiViewer and F1 Live without a seam
			r := topRight
			r.L, r.R, r.B = r.L-2, r.R+2, r.B+2
			uf1OK = wpShowAt(w.h, r)
		}
	}
	return mvOK, uf1OK
}

// wpTimingTitle: one of MultiViewer's Live Timing windows (their titles don't say "Live Timing").
func wpTimingTitle(t string) bool {
	for _, s := range []string{"Live Timing", "Tyre Stints", "Race Control", "Race Trace", "Track Limits", "Investigations",
		"Track Map", "Driver Tracker", "Timing", "Weather", "Lap Chart", "Team Radio", "Data Channels", "Championship"} {
		if strings.Contains(t, s) {
			return true
		}
	}
	return false
}
