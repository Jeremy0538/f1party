package main

// Updates: checks the latest GitHub release now and then. On Windows and Linux the app updates itself: it
// downloads the new F1Party-windows.exe or F1Party-linux, checks it against the release's checksums.txt, puts
// it in place of the running program and starts again (and rejoins the party it was in). On Linux only when
// F1 Party may write its own folder (not for a package install in /usr). Elsewhere the update is a link.

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const releasesAPI = "https://api.github.com/repos/Jeremy0538/f1party/releases/latest"

// ReleasesPage is where the update link points (also allowed by /api/openurl).
const ReleasesPage = "https://github.com/Jeremy0538/f1party/releases/latest"

// The release files the self-update uses.
const updateChecksums = "checksums.txt"

var updateExe = map[string]string{"windows": "F1Party-windows.exe", "linux": "F1Party-linux"}[runtime.GOOS]

type Update struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	Auto    bool   `json:"auto"`            // this app can install it itself
	Busy    string `json:"busy,omitempty"`  // installing: what it is doing
	Error   string `json:"error,omitempty"` // the last install failed
	exe     string // download URL of the new exe
	sums    string // download URL of checksums.txt
	setup   string // download URL of the Windows installer (for an install the app can't write to itself)
	Test    bool   `json:"test,omitempty"` // a test build (X.Y.Z-test.N from dev)
	forced  bool   // Install the newest test build: also when it's the running version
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

// watchUpdates: look for a new version when F1 Party starts and when it's opened again from the tray (and
// on Settings → Updates → Check for updates), not on a timer.
func (p *Party) watchUpdates() {
	check := func() { _, _ = p.checkUpdate() }
	check()
	for range updateCheckNow {
		check()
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

// releasesList: every release, test builds (pre-releases) included, newest first.
const releasesList = "https://api.github.com/repos/Jeremy0538/f1party/releases?per_page=30"

// isTestBuild: X.Y.Z-test.N is a test build made from dev; every X.Y.Z is a release for everyone (the same
// rule as Clipper). Up to 1.22 test builds were X.Y.N; GitHub's pre-release mark tells those apart.
func isTestBuild(v string) bool { return strings.Contains(v, "-test.") }

// baseVersion: the X.Y.Z a build belongs to ("1.23.0-test.4" -> "1.23.0").
func baseVersion(v string) string { b, _, _ := strings.Cut(v, "-"); return b }

// testBuildsOn: Settings → Updates → Get test builds.
func testBuildsOn() bool { return loadConfig().TestBuilds }

type ghRelease struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

// newestRelease: the newest stable release, or with test builds on the newest release of any kind.
func newestRelease(test bool) (*Update, error) { return newestReleaseOf(test, false) }

// newestReleaseOf: with onlyTest just the test builds (pre-releases), also when a newer release is out.
func newestReleaseOf(test, onlyTest bool) (*Update, error) {
	c := &http.Client{Timeout: 10 * time.Second}
	url := releasesAPI
	if test {
		url = releasesList
	}
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "F1Party/"+version)
	res, err := c.Do(req)
	if err != nil {
		return nil, errors.New("couldn't reach GitHub: check your internet connection")
	}
	defer res.Body.Close()
	if res.StatusCode == 403 || res.StatusCode == 429 {
		return nil, errors.New("GitHub asks to wait a bit before checking again: try again in a few minutes")
	}
	var list []ghRelease
	if test {
		err = json.NewDecoder(res.Body).Decode(&list)
	} else {
		var r ghRelease
		if err = json.NewDecoder(res.Body).Decode(&r); err == nil {
			list = []ghRelease{r}
		}
	}
	if res.StatusCode != 200 || err != nil {
		return nil, fmt.Errorf("GitHub didn't answer as expected (%d): try again later", res.StatusCode)
	}
	var best *ghRelease
	for i := range list {
		r := &list[i]
		if r.Draft || (r.Prerelease && !test) || (onlyTest && !r.Prerelease) {
			continue
		}
		if best == nil || compareVersions(strings.TrimPrefix(r.Tag, "v"), strings.TrimPrefix(best.Tag, "v")) > 0 {
			best = r
		}
	}
	if best == nil {
		return nil, nil
	}
	v := strings.TrimPrefix(best.Tag, "v")
	u := &Update{Version: v, URL: ReleasesPage, Test: best.Prerelease || isTestBuild(v)}
	if u.Test {
		u.URL = "https://github.com/Jeremy0538/f1party/releases/tag/" + best.Tag
	}
	for _, a := range best.Assets {
		if !strings.HasPrefix(a.URL, "https://github.com/") {
			continue
		}
		switch a.Name {
		case updateExe:
			u.exe = a.URL
		case updateChecksums:
			u.sums = a.URL
		case updateSetup:
			u.setup = a.URL
		}
	}
	u.Auto = updateExe != "" && u.exe != "" && u.sums != "" &&
		(selfWritable() || (runtime.GOOS == "windows" && u.setup != ""))
	return u, nil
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

// checkUpdate looks up the newest release on GitHub. A newer one becomes p.update: the Update button and one
// notification; it installs only on a click. Returns the newest version.
func (p *Party) checkUpdate() (latest string, err error) {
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
	u, err := newestRelease(test)
	if err != nil || u == nil {
		return "", err
	}
	latest = u.Version
	if !wantUpdate(u.Version, version, test) {
		p.mu.Lock()
		if p.update != nil && p.update.Busy == "" && !p.update.forced {
			p.update = nil // e.g. test builds were switched off again
		}
		p.mu.Unlock()
		return latest, nil
	}
	p.mu.Lock()
	// a new version, or the same one whose files are there now (the release is published before its
	// files are all uploaded)
	fresh := p.update == nil || p.update.Version != u.Version
	if fresh || (u.Auto && !p.update.Auto && p.update.Busy == "") {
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
	u, err := newestReleaseOf(true, true)
	if err != nil {
		return err
	}
	if u == nil || !u.Test {
		return errors.New("there is no test build yet")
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
		if !selfWritable() && runtime.GOOS == "windows" && u.setup != "" {
			// Program Files: the installer does it (Windows asks for permission once)
			if err := runSetupUpdate(u); err != nil {
				set("", "Update failed: "+err.Error())
				return
			}
			set("Installing…", "")
			if restartAfterUpdate != nil {
				restartAfterUpdate()
			}
			return
		}
		self, err := swapExe(u)
		if err != nil {
			set("", "Update failed: "+err.Error())
			return
		}
		set("Restarting…", "")
		cmd := exec.Command(self, "--after-update")
		cmd.Dir = filepath.Dir(self)
		detach(cmd)
		if err := cmd.Start(); err != nil {
			set("", "Update installed; start F1 Party again")
			return
		}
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
func runSetupUpdate(u *Update) error {
	want, err := expectedSum(u.sums, updateSetup)
	if err != nil {
		return err
	}
	self, err := selfPath()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "f1party-update")
	if err != nil {
		return err
	}
	setup := filepath.Join(dir, updateSetup)
	f, err := os.Create(setup)
	if err != nil {
		return err
	}
	c := &http.Client{Timeout: 5 * time.Minute}
	res, err := c.Get(u.setup)
	if err != nil {
		f.Close()
		return err
	}
	defer res.Body.Close()
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(res.Body, 300<<20))
	f.Close()
	if err != nil || res.StatusCode != 200 {
		return fmt.Errorf("download failed (%d)", res.StatusCode)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		os.Remove(setup)
		return errors.New("the download doesn't match the release's checksum")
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

// swapExe downloads the new program next to the running one, checks its SHA-256, and swaps them: the running
// one becomes .old (Windows lets a running exe be renamed, Linux keeps running the old file) and is removed on
// the next start. Returns the path to start the new version from (on Linux os.Executable now names the .old).
func swapExe(u *Update) (string, error) {
	want, err := expectedSum(u.sums, updateExe)
	if err != nil {
		return "", err
	}
	self, err := selfPath()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(self)
	tmp := filepath.Join(dir, ".F1Party.new.exe")
	f, err := os.Create(tmp)
	if err != nil {
		return "", fmt.Errorf("can't write to %s (run the installer from the release page instead)", dir)
	}
	c := &http.Client{Timeout: 5 * time.Minute}
	res, err := c.Get(u.exe)
	if err != nil {
		f.Close()
		os.Remove(tmp)
		return "", err
	}
	defer res.Body.Close()
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(res.Body, 200<<20))
	f.Close()
	if err != nil || res.StatusCode != 200 {
		os.Remove(tmp)
		return "", fmt.Errorf("download failed (%d)", res.StatusCode)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		os.Remove(tmp)
		return "", errors.New("the download doesn't match the release's checksum")
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		os.Remove(tmp)
		return "", err
	}
	old := self + ".old"
	os.Remove(old)
	if err := os.Rename(self, old); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, self); err != nil {
		os.Rename(old, self) // put the running version back
		return "", err
	}
	return self, nil
}

// expectedSum reads the line for name from the release's checksums.txt ("<sha256>  <name>").
func expectedSum(url, name string) (string, error) {
	c := &http.Client{Timeout: 20 * time.Second}
	res, err := c.Get(url)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("checksums.txt: %s", res.Status)
	}
	sc := bufio.NewScanner(io.LimitReader(res.Body, 1<<20))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			return strings.ToLower(f[0]), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", errors.New("the release has no checksum for " + name)
}

// afterUpdate runs first in the new exe: wait for the old one to close, and clean up what it left.
func afterUpdate(args []string) {
	self, err := os.Executable()
	if err == nil {
		defer os.Remove(self + ".old")
	}
	for _, a := range args {
		if a == "--after-update" {
			time.Sleep(3 * time.Second) // the old app is quitting and still holds the single-instance lock
			return
		}
	}
}
