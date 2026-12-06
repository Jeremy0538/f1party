package main

// Measurement mode on Windows: CPU and memory of F1 Party and its WebView2 processes (msedgewebview2.exe,
// started by F1 Party and their children), and what this computer is.

import (
	"os"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	measureKernel32   = windows.NewLazySystemDLL("kernel32.dll")
	procMemInfo       = measureKernel32.NewProc("K32GetProcessMemoryInfo")
	procGlobalMemStat = measureKernel32.NewProc("GlobalMemoryStatusEx")
)

type processMemoryCounters struct {
	cb                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

// procStats: CPU time (kernel + user) and working set of one process.
func procStats(pid uint32) (time.Duration, float64, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, 0, false
	}
	defer windows.CloseHandle(h)
	var c, e, k, u windows.Filetime
	if windows.GetProcessTimes(h, &c, &e, &k, &u) != nil {
		return 0, 0, false
	}
	ft := func(f windows.Filetime) time.Duration {
		return time.Duration((int64(f.HighDateTime)<<32 | int64(f.LowDateTime)) * 100)
	}
	var m processMemoryCounters
	m.cb = uint32(unsafe.Sizeof(m))
	mem := 0.0
	if r, _, _ := procMemInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&m)), uintptr(m.cb)); r != 0 {
		mem = float64(m.WorkingSetSize)
	}
	return ft(k) + ft(u), mem, true
}

// procTreeCPU: F1 Party itself, its WebView2 (msedgewebview2.exe), and the other programs it started.
func procTreeCPU() procCPU {
	self := uint32(os.Getpid())
	var out procCPU
	cpu, mem, ok := procStats(self)
	if !ok {
		return out
	}
	out.ok, out.self, out.memSelf = true, cpu, mem
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return out
	}
	defer windows.CloseHandle(snap)
	parent := map[uint32]uint32{}
	webview := map[uint32]bool{} // msedgewebview2.exe: the window's WebView2; anything else: a started program
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err := windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		parent[e.ProcessID] = e.ParentProcessID
		webview[e.ProcessID] = strings.EqualFold(windows.UTF16ToString(e.ExeFile[:]), "msedgewebview2.exe")
	}
	for pid := range parent {
		// a descendant of F1 Party (at most a few levels: WebView2's browser process and its children)
		p, seen := pid, 0
		for p != 0 && p != self && seen < 6 {
			p, seen = parent[p], seen+1
		}
		if p != self || pid == self {
			continue
		}
		if c, m, ok := procStats(pid); ok {
			if webview[pid] {
				out.children += c
				out.memChildren += m
				out.nChildren++
			} else { // a program F1 Party started (MultiViewer and its processes)
				out.apps += c
				out.memApps += m
				out.nApps++
			}
		}
	}
	return out
}

func osVersion() string {
	v := windows.RtlGetVersion()
	return "Windows " + strconv.Itoa(int(v.MajorVersion)) + "." + strconv.Itoa(int(v.MinorVersion)) + "." + strconv.Itoa(int(v.BuildNumber))
}

func cpuName() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\CentralProcessor\0`, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	s, _, _ := k.GetStringValue("ProcessorNameString")
	return strings.TrimSpace(s)
}

func totalMemory() float64 {
	var m struct {
		Length               uint32
		MemoryLoad           uint32
		TotalPhys            uint64
		AvailPhys            uint64
		TotalPageFile        uint64
		AvailPageFile        uint64
		TotalVirtual         uint64
		AvailVirtual         uint64
		AvailExtendedVirtual uint64
	}
	m.Length = uint32(unsafe.Sizeof(m))
	if r, _, _ := procGlobalMemStat.Call(uintptr(unsafe.Pointer(&m))); r == 0 {
		return 0
	}
	return float64(m.TotalPhys)
}
