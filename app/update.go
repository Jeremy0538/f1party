package main

// Updates, the same way Clipper does them. The check reads github.com itself (the release feed, the "latest"
// redirect and the release's checksums.txt) and not GitHub's API, which allows only 60 requests an hour per
// internet connection. On Windows and Linux the app updates itself: it downloads the new F1Party-windows.exe or
// F1Party-linux, checks its SHA-256, tries it (Linux), puts it in place of the running program and starts it (it
// rejoins the party). When the new one can't start, the old one goes back. On Linux only when F1 Party may write
// its own folder (not for a package install in /usr). Elsewhere the update is a link.

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// githubRepo: where the releases are (a variable for the tests).
var githubRepo = "https://github.com/Jeremy0538/f1party"

// ReleasesPage is where the update link points (also allowed by /api/openurl).
const ReleasesPage = "https://github.com/Jeremy0538/f1party/releases/latest"

// The release files the self-update uses.
const updateChecksums = "checksums.txt"

var updateExe = map[string]string{"windows": "F1Party-windows.exe", "linux": "F1Party-linux"}[runtime.GOOS]

type Update struct {
	Version  string `json:"version"`
	URL      string `json:"url"`
	Auto     bool   `json:"auto"`            // this app can install it itself
	Busy     string `json:"busy,omitempty"`  // installing: what it is doing
	Error    string `json:"error,omitempty"` // the last install failed
	exeSum   string // SHA-256 of the new program, from checksums.txt
	setupSum string // and of the Windows installer (for an install the app can't write to itself)
	Test     bool   `json:"test,omitempty"` // a test build (X.Y.Z-test.N from dev)
	forced   bool   // Install the newest test build: also when it's the running version
}

// updateSetup: the Windows installer in a release. It's used when F1 Party sits where it can't replace
// itself (Program Files, where that installer puts it): Windows asks once for permission, then it installs
// silently and F1 Party starts again. Nobody has to download anything by hand.
const updateSetup = "F1Party-windows-setup.exe"

var updating atomic.Bool

// UpdateCheck: the answer to Settings → Updates → Check for updates.
type UpdateCheck struct {
	Version string  `json:"version"`          // this app
	Latest  string  `json:"latest,omitempty"` // the newest release
	Update  *Update `json:"update,omitempty"` // a newer one is there
	Checked int64   `json:"checked,omitempty"`
	Error   string  `json:"error,omitempty"`
	Test    bool    `json:"test,omitempty"`       // this app is a test build
	Tests   bool    `json:"testBuilds,omitempty"` // Get test builds is on
}

// lastCheck: when updates were last looked up, and what came out (for Settings → Updates).
var lastCheck struct {
	sync.Mutex
	at     time.Time
	latest string
	err    string
}

// watchUpdates: look for a new version when F1 Party starts, when it's opened again from the tray (and on
// Settings → Updates → Check for updates), and every 6 hours: it can run in the tray for days.
func (p *Party) watchUpdates() {
	for {
		if _, err := p.checkUpdate(); err != nil {
			log.Printf("update check: %v", err)
		}
		select {
		case <-updateCheckNow:
		case <-time.After(6 * time.Hour):
		}
	}
}

// CheckUpdateNow: look up the newest release right away and say what came out.
func (p *Party) CheckUpdateNow() UpdateCheck {
	latest, err := p.checkUpdate()
	out := UpdateCheck{Version: version, Latest: latest, Checked: time.Now().Unix(), Test: isTestBuild(version), Tests: testBuildsOn()}
	if err != nil {
		out.Error = err.Error()
	}
	p.mu.Lock()
	if p.update != nil {
		u := *p.update
		out.Update = &u
	}
	p.mu.Unlock()
	return out
}

// LastUpdateCheck: what the last check found, without checking again.
func (p *Party) LastUpdateCheck() UpdateCheck {
	lastCheck.Lock()
	out := UpdateCheck{Version: version, Latest: lastCheck.latest, Error: lastCheck.err, Test: isTestBuild(version), Tests: testBuildsOn()}
	if !lastCheck.at.IsZero() {
		out.Checked = lastCheck.at.Unix()
	}
	lastCheck.Unlock()
	p.mu.Lock()
	if p.update != nil {
		u := *p.update
		out.Update = &u
	}
	p.mu.Unlock()
	return out
}

// isTestBuild: X.Y.Z-test.N is a test build made from dev; every X.Y.Z is a release for everyone (the same
// rule as Clipper). Up to 1.22 test builds were X.Y.N; GitHub's pre-release mark tells those apart.
func isTestBuild(v string) bool { return strings.Contains(v, "-test.") }

// baseVersion: the X.Y.Z a build belongs to ("1.23.0-test.4" -> "1.23.0").
func baseVersion(v string) string { b, _, _ := strings.Cut(v, "-"); return b }

// testBuildsOn: Settings → Updates → Get test builds.
func testBuildsOn() bool { return loadConfig().TestBuilds }

var releaseTag = regexp.MustCompile(`^v?(\d+\.\d+\.\d+(?:-test\.\d+)?)$`)

// tagVersion: ".../releases/tag/v1.23.0" or the feed's "tag:github.com,2008:Repository/1/v1.23.0" -> "1.23.0".
func tagVersion(s string) string {
	if m := releaseTag.FindStringSubmatch(s[strings.LastIndex(s, "/")+1:]); m != nil {
		return m[1]
	}
	return ""
}

func githubGet(c *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "F1Party/"+version)
	res, err := c.Do(req)
	if err != nil {
		return nil, errors.New("couldn't reach GitHub: check your internet connection")
	}
	return res, nil
}

func githubStatus(res *http.Response) error {
	return fmt.Errorf("GitHub didn't answer as expected (%d): try again later", res.StatusCode)
}

// latestRelease: the version GitHub's "latest" link goes to (never a test build).
func latestRelease() (string, error) {
	c := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := githubGet(c, githubRepo+"/releases/latest")
	if err != nil {
		return "", err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusFound {
		return "", githubStatus(res)
	}
	return tagVersion(res.Header.Get("Location")), nil
}

// feedVersions: the 10 newest releases of any kind, from the release feed.
func feedVersions() ([]string, error) {
	res, err := githubGet(&http.Client{Timeout: 20 * time.Second}, githubRepo+"/releases.atom")
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, githubStatus(res)
	}
	var feed struct {
		Entries []struct {
			ID string `xml:"id"`
		} `xml:"entry"`
	}
	if err := xml.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&feed); err != nil {
		return nil, errors.New("GitHub's release list can't be read: try again later")
	}
	var out []string
	for _, e := range feed.Entries {
		if v := tagVersion(e.ID); v != "" {
			out = append(out, v)
		}
	}
	return out, nil
}

// newestVersion: the newest release, with test builds on the newest of any kind ("" = none). The latest release
// counts there too: more than 10 test builds can push it out of the feed. With onlyTest just the test builds.
func newestVersion(test, onlyTest bool) (string, error) {
	var all []string
	if test {
		feed, err := feedVersions()
		if err != nil {
			return "", err
		}
		all = feed
	}
	if !onlyTest {
		v, err := latestRelease()
		if err != nil {
			return "", err
		}
		all = append(all, v)
	}
	best := ""
	for _, v := range all {
		if v != "" && (!onlyTest || isTestBuild(v)) && (best == "" || compareVersions(v, best) > 0) {
			best = v
		}
	}
	return best, nil
}

// updateTo: the update to version v, with the checksums of its files. Without them (still uploading) it is only
// a link for now.
func updateTo(v string) (*Update, error) {
	u := &Update{Version: v, URL: ReleasesPage, Test: isTestBuild(v)}
	if u.Test {
		u.URL = githubRepo + "/releases/tag/v" + v
	}
	sums, err := releaseSums(v)
	if err != nil {
		return nil, err
	}
	u.exeSum, u.setupSum = sums[updateExe], sums[updateSetup]
	u.Auto = updateExe != "" && u.exeSum != "" && (selfWritable() || (runtime.GOOS == "windows" && u.setupSum != ""))
	return u, nil
}

func releaseFile(v, name string) string { return githubRepo + "/releases/download/v" + v + "/" + name }

// releaseSums reads a release's checksums.txt ("<sha256>  <name>" per line); empty when it isn't there yet.
func releaseSums(v string) (map[string]string, error) {
	res, err := githubGet(&http.Client{Timeout: 20 * time.Second}, releaseFile(v, updateChecksums))
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	sums := map[string]string{}
	if res.StatusCode == http.StatusNotFound {
		return sums, nil
	}
	if res.StatusCode != http.StatusOK {
		return nil, githubStatus(res)
	}
	sc := bufio.NewScanner(io.LimitReader(res.Body, 1<<20))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && len(f[0]) == 64 {
			sums[strings.TrimPrefix(f[1], "*")] = strings.ToLower(f[0])
		}
	}
	return sums, sc.Err()
}

// wantUpdate: whether found should be offered over the running version. With test builds off, a test build
// goes back to the newest stable release, also when that has a lower number.
func wantUpdate(found, running string, test bool) bool {
	if c := compareVersions(found, running); c > 0 {
		return true
	} else if c == 0 {
		return false
	}
	return !test && isTestBuild(running)
}

var checkMu sync.Mutex

// checkUpdate looks up the newest release on GitHub. A newer one becomes p.update: the Update button and one
// notification; it installs only on a click. Returns the newest version.
func (p *Party) checkUpdate() (latest string, err error) {
	checkMu.Lock() // one check at a time: an older answer can't replace a newer one
	defer checkMu.Unlock()
	defer func() {
		lastCheck.Lock()
		lastCheck.at = time.Now()
		if latest != "" || err != nil {
			lastCheck.latest = latest
		}
		lastCheck.err = ""
		if err != nil {
			lastCheck.err = err.Error()
		}
		lastCheck.Unlock()
	}()
	test := testBuildsOn()
	latest, err = newestVersion(test, false)
	if err != nil || latest == "" {
		return "", err
	}
	if !wantUpdate(latest, version, test) {
		p.mu.Lock()
		if p.update != nil && p.update.Busy == "" && !p.update.forced {
			p.update = nil // e.g. test builds were switched off again
		}
		p.mu.Unlock()
		return latest, nil
	}
	u, err := updateTo(latest)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	// also the same version again: its files may be there now, or its last install failed and can be tried again
	fresh := p.update == nil || p.update.Version != u.Version
	if p.update == nil || p.update.Busy == "" {
		p.update = u
	}
	p.mu.Unlock()
	// Nothing installs by itself (a half-finished swap is worse than an old version): the Update button
	// at the top waits for a click, and a notification says once per version that it's there.
	if fresh && sendNotification != nil {
		if u.Test {
			_ = sendNotification("F1 Party test build "+latest+" is ready", "Open F1 Party and click Update at the top.")
		} else {
			_ = sendNotification("F1 Party "+latest+" is out", "Open F1 Party and click Update at the top.")
		}
	}
	return latest, nil
}

// InstallTestBuild (Settings → Updates): install the newest test build, also when it's the version running
// now (to test an install again).
func (p *Party) InstallTestBuild() error {
	v, err := newestVersion(true, true)
	if err != nil {
		return err
	}
	if v == "" {
		return errors.New("there is no test build yet")
	}
	u, err := updateTo(v)
	if err != nil {
		return err
	}
	if !u.Auto {
		return errors.New("F1 Party can't install it by itself here: download it from the release page")
	}
	u.forced = true
	p.mu.Lock()
	if p.update == nil || p.update.Busy == "" {
		p.update = u
	}
	p.mu.Unlock()
	return p.InstallUpdate()
}

// updateCheckNow: check for an update right away (opened again from the tray); at most once a minute.
var updateCheckNow = make(chan struct{}, 1)
var updateCheckedAt atomic.Int64

func checkUpdateSoon() {
	if now := time.Now().Unix(); now-updateCheckedAt.Load() >= 60 {
		updateCheckedAt.Store(now)
		select {
		case updateCheckNow <- struct{}{}:
		default:
		}
	}
}

// restartAfterUpdate is set by main: quit this app (the new one is already starting).
var restartAfterUpdate func()

// InstallUpdate (Windows, Linux): download, check, swap and restart. Runs in the background; progress shows on the
// update button.
func (p *Party) InstallUpdate() error {
	p.mu.Lock()
	u := p.update
	p.mu.Unlock()
	if u == nil || !u.Auto {
		return errors.New("no update to install here")
	}
	if !updating.CompareAndSwap(false, true) {
		return nil
	}
	set := func(busy, e string) {
		p.mu.Lock()
		if p.update != nil {
			p.update.Busy, p.update.Error = busy, e
		}
		p.mu.Unlock()
	}
	go func() {
		defer updating.Store(false)
		set("Downloading…", "")
		progress := func(pct int) { set(fmt.Sprintf("Downloading… %d%%", pct), "") }
		if !selfWritable() && runtime.GOOS == "windows" && u.setupSum != "" {
			// Program Files: the installer does it (Windows asks for permission once)
			if err := runSetupUpdate(u, progress); err != nil {
				set("", "Update failed: "+err.Error())
				return
			}
			set("Installing…", "")
			if restartAfterUpdate != nil {
				restartAfterUpdate()
			}
			return
		}
		self, err := selfPath()
		if err == nil {
			err = swapExe(u, self, progress)
		}
		if err != nil {
			set("", "Update failed: "+err.Error())
			return
		}
		set("Restarting…", "")
		if restartAfterUpdate != nil {
			restartAfterUpdate()
		}
	}()
	return nil
}

// selfPath: the running program's file (through a symlink such as ~/.local/bin/f1party).
func selfPath() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if s, err := filepath.EvalSymlinks(self); err == nil {
		self = s
	}
	return self, nil
}

// selfWritable: the program's folder can take the new version (not a package install in /usr).
func selfWritable() bool {
	self, err := selfPath()
	if err != nil {
		return false
	}
	f, err := os.CreateTemp(filepath.Dir(self), ".F1Party.check")
	if err != nil {
		return false
	}
	f.Close()
	os.Remove(f.Name())
	return true
}

// runSetupUpdate downloads the release's installer, checks its SHA-256 against the release's checksums, and
// hands over to a small hidden PowerShell script: it waits for F1 Party to quit, runs the installer silently
// (Windows shows its permission prompt) and starts F1 Party again, also when the prompt is declined.
func runSetupUpdate(u *Update, progress func(int)) error {
	self, err := selfPath()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "f1party-update")
	if err != nil {
		return err
	}
	setup := filepath.Join(dir, updateSetup)
	if err := download(releaseFile(u.Version, updateSetup), u.setupSum, setup, progress); err != nil {
		os.RemoveAll(dir)
		return err
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	script := fmt.Sprintf(`$ErrorActionPreference = 'SilentlyContinue'
Wait-Process -Id %d -Timeout 30
try { Start-Process -FilePath %s -ArgumentList '/S' -Verb RunAs -Wait } catch {}
Start-Process -FilePath %s -ArgumentList '--after-update'
Remove-Item -LiteralPath %s -Recurse -Force
`, os.Getpid(), q(setup), q(self), q(dir))
	ps1 := filepath.Join(dir, "update.ps1")
	if err := os.WriteFile(ps1, []byte(script), 0o644); err != nil {
		return err
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-WindowStyle", "Hidden", "-File", ps1)
	detach(cmd)
	return cmd.Start()
}

// download puts url in the file dest and checks its SHA-256; dest is gone when that fails. progress gets whole
// percentages.
func download(url, sum, dest string, progress func(int)) (err error) {
	f, err := os.Create(dest)
	if err != nil {
		return fmt.Errorf("can't write to %s (run the installer from the release page instead)", filepath.Dir(dest))
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr // a full disk can show only here
		}
		if err != nil {
			os.Remove(dest)
		}
	}()
	res, err := githubGet(&http.Client{Timeout: 5 * time.Minute}, url)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed (%d)", res.StatusCode)
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h, &percent{total: res.ContentLength, tell: progress}), io.LimitReader(res.Body, 300<<20)); err != nil {
		return fmt.Errorf("the download stopped halfway: %v", err)
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return errors.New("the download doesn't match the release's checksum")
	}
	return nil
}

// percent counts what is written to it and tells each new whole percentage.
type percent struct {
	done, total int64
	last        int
	tell        func(int)
}

func (p *percent) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if p.total > 0 {
		if n := int(p.done * 100 / p.total); n != p.last {
			p.last = n
			p.tell(n)
		}
	}
	return len(b), nil
}

const updateNew = ".F1Party.new.exe" // the download, next to the program

// swapExe downloads the new program next to the running one (self), swaps them and starts the new one, which
// waits until this one has quit. The running one becomes .old (Windows lets a running exe be renamed, Linux keeps
// running the old file) and is removed on the next start. When anything fails, self is the old program again.
func swapExe(u *Update, self string, progress func(int)) error {
	dir := filepath.Dir(self)
	tmp, old := filepath.Join(dir, updateNew), self+".old"
	if err := download(releaseFile(u.Version, updateExe), u.exeSum, tmp, progress); err != nil {
		return err
	}
	defer os.Remove(tmp) // after the swap it isn't there any more
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	if err := tryNew(tmp, u.Version); err != nil {
		return err
	}
	os.Remove(old)
	if err := os.Rename(self, old); err != nil {
		return err
	}
	err := os.Rename(tmp, self)
	if err == nil {
		cmd := exec.Command(self, "--after-update", strconv.Itoa(os.Getpid()))
		cmd.Dir = dir
		detach(cmd)
		if err = cmd.Start(); err == nil {
			return nil
		}
		err = fmt.Errorf("the new version can't be started, so the old one is back (%v)", err)
		os.Rename(self, tmp)
	}
	if back := os.Rename(old, self); back != nil {
		return fmt.Errorf("the old version couldn't be put back either: download F1 Party again from the release page (%v)", back)
	}
	return err
}

// tryNew (Linux): not every system can run the new program (a missing or older library), so it has to say its
// version before it replaces this one. Versions before 1.23 don't know --version and would open their window.
func tryNew(exe, v string) error {
	if runtime.GOOS != "linux" || compareVersions(baseVersion(v), "1.23.0") < 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, exe, "--version").Output()
	if got := strings.TrimSpace(string(out)); err != nil || got != v {
		log.Printf("update: %s --version says %q (%v)", exe, got, err)
		return errors.New("the new version doesn't run on this system, so nothing was changed")
	}
	return nil
}

// afterUpdate runs first in the new program: wait until the old one has quit (it holds the single-instance
// lock), and remove that one. Not updateNew: every start comes here, also one while F1 Party is downloading it.
func afterUpdate(args []string) {
	if self, err := selfPath(); err == nil {
		defer os.Remove(self + ".old")
	}
	for i, a := range args {
		if a != "--after-update" {
			continue
		}
		if i+1 < len(args) {
			if pid, err := strconv.Atoi(args[i+1]); err == nil {
				waitForExit(pid, 20*time.Second)
				return
			}
		}
		time.Sleep(3 * time.Second) // started by a version before 1.23, which doesn't say its process id
		return
	}
}

// waitForExit waits until process pid is gone, at most as long as given.
func waitForExit(pid int, most time.Duration) {
	p, err := os.FindProcess(pid)
	if err != nil {
		return // Windows: gone already
	}
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		if runtime.GOOS == "windows" {
			p.Wait()
			return
		}
		for p.Signal(syscall.Signal(0)) == nil { // (Wait only works for our own children there)
			time.Sleep(100 * time.Millisecond)
		}
	}()
	select {
	case <-gone:
	case <-time.After(most):
	}
}
