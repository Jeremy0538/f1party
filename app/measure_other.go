//go:build !windows

package main

// Measurement mode on Linux (and macOS, where the load isn't read): CPU and memory of F1 Party and the
// processes it started (WebKitGTK's web and network processes), from /proc.

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const clockTicks = 100 // USER_HZ: 100 on every Linux F1 Party runs on

// procStat: parent, CPU time and resident memory of one process.
func procStat(pid int) (ppid int, cpu time.Duration, mem float64, ok bool) {
	ppid, cpu, mem, _, ok = procStatName(pid)
	return
}

// procStatName: procStat plus the process name (comm, at most 15 characters).
func procStatName(pid int) (ppid int, cpu time.Duration, mem float64, name string, ok bool) {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, 0, 0, "", false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')') // the name may hold spaces
	if i < 0 {
		return 0, 0, 0, "", false
	}
	if j := strings.IndexByte(s, '('); j >= 0 && j < i {
		name = s[j+1 : i]
	}
	f := strings.Fields(s[i+1:]) // f[0] is field 3 (state)
	if len(f) < 22 {
		return 0, 0, 0, "", false
	}
	ppid, _ = strconv.Atoi(f[1])
	ut, _ := strconv.ParseInt(f[11], 10, 64)
	st, _ := strconv.ParseInt(f[12], 10, 64)
	rss, _ := strconv.ParseInt(f[21], 10, 64)
	return ppid, time.Duration(ut+st) * time.Second / clockTicks, float64(rss * int64(os.Getpagesize())), name, true
}

func procTreeCPU() procCPU {
	var out procCPU
	self := os.Getpid()
	_, cpu, mem, ok := procStat(self)
	if !ok {
		return out
	}
	out.ok, out.self, out.memSelf = true, cpu, mem
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	type info struct {
		ppid int
		cpu  time.Duration
		mem  float64
		name string
	}
	all := map[int]info{}
	for _, d := range dirs {
		pid, err := strconv.Atoi(filepath.Base(d))
		if err != nil {
			continue
		}
		if pp, c, m, n, ok := procStatName(pid); ok {
			all[pid] = info{pp, c, m, n}
		}
	}
	for pid, in := range all {
		p, seen := in.ppid, 0
		for p != 0 && p != self && seen < 6 {
			p, seen = all[p].ppid, seen+1
		}
		switch {
		case p != self || pid == self:
		case strings.HasPrefix(in.name, "WebKit"): // the window's WebKitGTK processes (web, network, GPU)
			out.children += in.cpu
			out.memChildren += in.mem
			out.nChildren++
		default: // a program F1 Party started: MultiViewer
			out.apps += in.cpu
			out.memApps += in.mem
			out.nApps++
		}
	}
	return out
}

func osVersion() string {
	if f, err := os.Open("/etc/os-release"); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if v, ok := strings.CutPrefix(sc.Text(), "PRETTY_NAME="); ok {
				return strings.Trim(v, `"`)
			}
		}
	}
	return ""
}

func cpuName() string {
	return procField("/proc/cpuinfo", "model name")
}

func totalMemory() float64 {
	kb, _ := strconv.ParseFloat(strings.TrimSuffix(procField("/proc/meminfo", "MemTotal"), " kB"), 64)
	return kb * 1024
}

// procField: the value after "name:" in a /proc file.
func procField(path, name string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), ":"); ok && strings.TrimSpace(k) == name {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
