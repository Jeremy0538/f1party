package main

// The "F1" virtual desktop that the F1 Race Control Stream Deck plugin sets up for MultiViewer. When it
// exists, F1 Party goes there before it opens a setup or a stream, so the new windows land on it instead
// of on the desktop F1 Party happens to be on. Without such a desktop nothing changes.
//
// Windows keeps the list of desktops, the current one and their names in the registry; switching uses the
// same Ctrl+Win+Left/Right shortcut a person would press (the same way the plugin does it).

import (
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const vdKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\VirtualDesktops`

// desktops: every desktop id in order, and the index of the current one.
func desktops() ([]string, int) {
	k, err := registry.OpenKey(registry.CURRENT_USER, vdKey, registry.QUERY_VALUE)
	if err != nil {
		return nil, 0
	}
	defer k.Close()
	raw, _, err := k.GetBinaryValue("VirtualDesktopIDs")
	if err != nil {
		return nil, 0
	}
	var ids []string
	for i := 0; i+16 <= len(raw); i += 16 {
		ids = append(ids, guidString(raw[i:i+16]))
	}
	cur := 0
	c, _, err := k.GetBinaryValue("CurrentVirtualDesktop") // Windows 11
	if err != nil || len(c) != 16 {
		c = currentDesktopWin10()
	}
	if len(c) == 16 {
		for i, id := range ids {
			if id == guidString(c) {
				cur = i
			}
		}
	}
	return ids, cur
}

// currentDesktopWin10: Windows 10 keeps the current desktop per sign-in session, under SessionInfo.
func currentDesktopWin10() []byte {
	var sid uint32
	if windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &sid) != nil {
		return nil
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Explorer\SessionInfo\`+
		strconv.FormatUint(uint64(sid), 10)+`\VirtualDesktops`, registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	c, _, err := k.GetBinaryValue("CurrentVirtualDesktop")
	if err != nil {
		return nil
	}
	return c
}

// guidString writes 16 raw GUID bytes the way the registry names them: {xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx}.
func guidString(b []byte) string {
	const hex = "0123456789ABCDEF"
	order := []int{3, 2, 1, 0, -1, 5, 4, -1, 7, 6, -1, 8, 9, -1, 10, 11, 12, 13, 14, 15}
	var sb strings.Builder
	sb.WriteByte('{')
	for _, i := range order {
		if i < 0 {
			sb.WriteByte('-')
			continue
		}
		sb.WriteByte(hex[b[i]>>4])
		sb.WriteByte(hex[b[i]&15])
	}
	sb.WriteByte('}')
	return sb.String()
}

func desktopName(id string) string {
	k, err := registry.OpenKey(registry.CURRENT_USER, vdKey+`\Desktops\`+id, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	name, _, _ := k.GetStringValue("Name")
	return name
}

var procKeybdEvt = user32.NewProc("keybd_event") // user32: screen_windows.go

const (
	vkLControl  = 0xA2
	vkLWin      = 0x5B
	vkLeft      = 0x25
	vkRight     = 0x27
	vkD         = 0x44
	vkF4        = 0x73
	keyExtended = 0x1
	keyUp       = 0x2
)

func keyEvent(vk uintptr, flags uintptr) { procKeybdEvt.Call(vk, 0, flags, 0) }

// ctrlWin presses Ctrl+Win+arrow: one desktop to the left or right.
func ctrlWin(arrow uintptr) {
	keyEvent(vkLControl, 0)
	keyEvent(vkLWin, keyExtended)
	keyEvent(arrow, keyExtended)
	keyEvent(arrow, keyExtended|keyUp)
	keyEvent(vkLWin, keyExtended|keyUp)
	keyEvent(vkLControl, keyUp)
}

// toF1Desktop goes to the desktop for watching (setting, "F1" by default) and sets the taskbar the way the
// settings say. Without that desktop a new one is made and named (Task View may show the name only after the
// next sign-in; F1 Party finds it by it right away). Returns once Windows shows that desktop.
//
// One at a time: setups, streams and Ultimate F1 Viewer all call this, often at once, and each used to make
// its own new desktop. The desktop made here is remembered by id too (its name may not be readable yet), and
// no second one is made within 20 seconds of the first.
func toF1Desktop() {
	c := loadConfig()
	taskbarForWatching()
	if c.DesktopOff {
		return
	}
	vdMu.Lock()
	defer vdMu.Unlock()
	name := strings.TrimSpace(c.DesktopName)
	if name == "" {
		name = f1DesktopName
	}
	ids, cur := desktops()
	target := -1
	for i, id := range ids {
		// never the first desktop: that is where you work; a name left on it would make F1 open there
		if i > 0 && (id == vdMade || strings.EqualFold(strings.TrimSpace(desktopName(id)), name)) {
			target = i
			break
		}
	}
	if target < 0 {
		if time.Since(vdMadeAt) < 20*time.Second {
			return // just made one that doesn't show in the list yet: don't make another
		}
		vdMadeAt = time.Now()
		vdMade = newDesktop(name, len(ids))
		return
	}
	shellNameDesktop(ids[target], name) // Task View shows "F1", not "Desktop 2" until the next sign-in
	switchDesktop(cur, target)
}

// switchDesktop goes from desktop cur to desktop target (Ctrl+Win+arrows) and waits until it shows.
func switchDesktop(cur, target int) bool {
	if target == cur {
		return true
	}
	arrow, steps := uintptr(vkRight), target-cur
	if steps < 0 {
		arrow, steps = vkLeft, -steps
	}
	for i := 0; i < steps; i++ {
		ctrlWin(arrow)
		time.Sleep(350 * time.Millisecond)
	}
	for i := 0; i < 20; i++ {
		if _, now := desktops(); now == target {
			time.Sleep(300 * time.Millisecond) // the switch animation
			return true
		}
		time.Sleep(150 * time.Millisecond)
	}
	return false
}

// vdMu: one desktop switch at a time. vdMade: the id of the desktop made here (and when).
var (
	vdMu     sync.Mutex
	vdMade   string
	vdMadeAt time.Time
)

// newDesktop makes a desktop at the end (Windows switches to it), writes its name where Windows keeps it and
// returns its id ("" when it didn't show up).
func newDesktop(name string, had int) string {
	if had == 0 {
		return "" // no desktop list to read: leave the desktops alone
	}
	keyEvent(vkLControl, 0)
	keyEvent(vkLWin, keyExtended)
	keyEvent(vkD, 0)
	keyEvent(vkD, keyUp)
	keyEvent(vkLWin, keyExtended|keyUp)
	keyEvent(vkLControl, keyUp)
	for i := 0; i < 15; i++ {
		time.Sleep(200 * time.Millisecond)
		if ids, _ := desktops(); len(ids) > had {
			// the new desktop is the last one (never name another desktop when the current one can't be read)
			if k, _, err := registry.CreateKey(registry.CURRENT_USER, vdKey+`\Desktops\`+ids[len(ids)-1], registry.SET_VALUE); err == nil {
				_ = k.SetStringValue("Name", name)
				k.Close()
			}
			shellNameDesktop(ids[len(ids)-1], name)
			time.Sleep(300 * time.Millisecond)
			return ids[len(ids)-1]
		}
	}
	return ""
}

// leaveF1Desktop (End session): back to the first desktop; with remove, the watching desktop is removed (one,
// never the first; Ctrl+Win+F4 as a person would: anything still on it moves to the desktop next to it, nothing
// closes). Starting a session makes at most one desktop, so ending one removes at most one.
func leaveF1Desktop(remove bool) {
	c := loadConfig()
	if c.DesktopOff {
		return
	}
	name := strings.TrimSpace(c.DesktopName)
	if name == "" {
		name = f1DesktopName
	}
	vdMu.Lock()
	defer vdMu.Unlock()
	for round := 0; remove && round < 1; round++ { // one: the F1 desktop this session made, never more
		ids, cur := desktops()
		if len(ids) < 2 || cur >= len(ids) {
			break
		}
		target := -1
		for i, id := range ids {
			if i > 0 && strings.EqualFold(strings.TrimSpace(desktopName(id)), name) {
				target = i // never the first desktop: that is where everything goes back to
				break
			}
		}
		if target < 0 || !switchDesktop(cur, target) {
			break
		}
		keyEvent(vkLControl, 0)
		keyEvent(vkLWin, keyExtended)
		keyEvent(vkF4, 0)
		keyEvent(vkF4, keyUp)
		keyEvent(vkLWin, keyExtended|keyUp)
		keyEvent(vkLControl, keyUp)
		for i := 0; i < 10; i++ {
			time.Sleep(200 * time.Millisecond)
			if now, _ := desktops(); len(now) < len(ids) {
				break
			}
		}
		vdMade = ""
	}
	if _, cur := desktops(); cur > 0 {
		switchDesktop(cur, 0)
	}
}

// desktopsSupported / placesSupported: whether the settings for these show on this computer.
func desktopsSupported() bool { return true }
func placesSupported() bool   { return true }

// ---------------------------------------------------------------- the desktop's name, shown at once

// Windows shows a desktop's name in Task View and the taskbar from what its shell holds, not from the
// registry (that is read only at the next sign-in). The shell's own interface for desktops sets it right
// away; it is internal to Windows, so this is the Windows 11 24H2+ layout (the one the F1 Race Control
// Stream Deck plugin uses as well). When it isn't there, the registry name stays the only one.
var (
	clsidImmersiveShell  = windows.GUID{Data1: 0xC2F03A33, Data2: 0x21F5, Data3: 0x47FA, Data4: [8]byte{0xB4, 0xBB, 0x15, 0x63, 0x62, 0xA2, 0xF2, 0x39}}
	sidVDManagerInternal = windows.GUID{Data1: 0xC5E0CDCA, Data2: 0x7B6E, Data3: 0x41B2, Data4: [8]byte{0x9F, 0xC4, 0xD9, 0x39, 0x75, 0xCC, 0x46, 0x7B}}
	iidVDManagerInternal = windows.GUID{Data1: 0x53F5CA0B, Data2: 0x158F, Data3: 0x4124, Data4: [8]byte{0x90, 0x0C, 0x05, 0x71, 0x58, 0x06, 0x0B, 0x27}}
	iidIServiceProvider  = windows.GUID{Data1: 0x6D5140C1, Data2: 0x7436, Data3: 0x11CE, Data4: [8]byte{0x80, 0x34, 0x00, 0xAA, 0x00, 0x60, 0x09, 0xFA}}
	ole32                = windows.NewLazySystemDLL("ole32.dll")
	combase              = windows.NewLazySystemDLL("combase.dll")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	procWindowsCreateStr = combase.NewProc("WindowsCreateString")
	procWindowsDeleteStr = combase.NewProc("WindowsDeleteString")
	shellNamed           = map[string]string{} // desktop id → the name set in the shell during this run
	shellNamedMu         sync.Mutex
)

// comCall calls method index i of the COM object obj (its vtable), returning the HRESULT.
func comCall(obj unsafe.Pointer, i int, args ...uintptr) uintptr {
	vtbl := *(**[32]uintptr)(obj)
	r, _, _ := syscall.SyscallN(vtbl[i], append([]uintptr{uintptr(obj)}, args...)...)
	return r
}

func comRelease(obj unsafe.Pointer) {
	if obj != nil {
		comCall(obj, 2)
	}
}

// shellNameDesktop gives desktop id (registry form, {…}) its name in the shell, once per name and run.
// Returns whether the shell took it.
func shellNameDesktop(id, name string) bool {
	shellNamedMu.Lock()
	defer shellNamedMu.Unlock()
	if shellNamed[id] == name {
		return true
	}
	guid, err := windows.GUIDFromString(id)
	if err != nil {
		return false
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err == nil {
		defer windows.CoUninitialize()
	}
	var sp unsafe.Pointer
	if hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidImmersiveShell)), 0, 4, // CLSCTX_LOCAL_SERVER
		uintptr(unsafe.Pointer(&iidIServiceProvider)), uintptr(unsafe.Pointer(&sp))); hr != 0 || sp == nil {
		return false
	}
	defer comRelease(sp)
	var mgr unsafe.Pointer // IServiceProvider::QueryService = 3
	if comCall(sp, 3, uintptr(unsafe.Pointer(&sidVDManagerInternal)), uintptr(unsafe.Pointer(&iidVDManagerInternal)),
		uintptr(unsafe.Pointer(&mgr))) != 0 || mgr == nil {
		return false
	}
	defer comRelease(mgr)
	var desk unsafe.Pointer // IVirtualDesktopManagerInternal::FindDesktop = 14
	if comCall(mgr, 14, uintptr(unsafe.Pointer(&guid)), uintptr(unsafe.Pointer(&desk))) != 0 || desk == nil {
		return false
	}
	defer comRelease(desk)
	u, _ := windows.UTF16FromString(name)
	var hs uintptr
	if hr, _, _ := procWindowsCreateStr.Call(uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(&hs))); hr != 0 {
		return false
	}
	defer procWindowsDeleteStr.Call(hs)
	if comCall(mgr, 16, uintptr(desk), hs) != 0 { // SetDesktopName = 16
		return false
	}
	shellNamed[id] = name
	return true
}
