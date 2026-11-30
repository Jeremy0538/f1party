package main

// System check (Settings → Check): is everything F1 Party uses there and answering? Every check only looks
// (nothing is started, closed, sent or switched), runs at the same time as the others with its own time
// limit, and says ok, problem, not set up or not tested, with what to do about it (#23). Runs only when asked.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

type checkResult struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	State  string `json:"state"` // ok | problem | off (not set up, optional) | skip (not tested)
	Detail string `json:"detail"`
	Action string `json:"action,omitempty"` // what to do about a problem
}

type checkReport struct {
	At      int64         `json:"at"` // unix ms
	Results []checkResult `json:"results"`
}

var sysCheck struct {
	sync.Mutex
	running bool
	report  *checkReport
}

// runSystemCheck: one check at a time; a second request while one runs gets the last report.
func runSystemCheck() *checkReport {
	sysCheck.Lock()
	if sysCheck.running {
		r := sysCheck.report
		sysCheck.Unlock()
		return r
	}
	sysCheck.running = true
	sysCheck.Unlock()

	checks := []func(context.Context) checkResult{checkMV, checkRelay, checkF1TV, checkPlugin, checkUf1, checkHue, checkDiscord}
	out := make([]checkResult, len(checks))
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Add(1)
		go func(i int, c func(context.Context) checkResult) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan checkResult, 1)
			go func() { done <- c(ctx) }()
			select {
			case r := <-done:
				out[i] = r
			case <-ctx.Done():
				out[i] = checkResult{ID: fmt.Sprint(i), Name: "Check", State: "problem", Detail: "Didn't answer within 5 seconds"}
				if r := c(nil); r.ID != "" { // nil: only the name, no work
					out[i].ID, out[i].Name = r.ID, r.Name
				}
			}
		}(i, c)
	}
	wg.Wait()
	r := &checkReport{At: time.Now().UnixMilli(), Results: out}
	sysCheck.Lock()
	sysCheck.running, sysCheck.report = false, r
	sysCheck.Unlock()
	return r
}

// reachable: does this https address answer at all (any HTTP status counts)?
func reachable(ctx context.Context, url string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	return nil
}

func checkMV(ctx context.Context) checkResult {
	r := checkResult{ID: "mv", Name: "MultiViewer"}
	if ctx == nil {
		return r
	}
	if !mvInstalled() {
		r.State, r.Detail, r.Action = "problem", "Not found on this computer", "Install MultiViewer (Settings → Downloads)"
		return r
	}
	v := mvInstalledVersion()
	ver := ""
	if v != "" {
		ver = " " + v
	}
	if !mvRunning() {
		r.State, r.Detail = "ok", "Installed"+ver+", not running now (F1 Party starts it when you watch)"
		return r
	}
	ps, err := players()
	if err != nil {
		r.State, r.Detail, r.Action = "problem", "Running"+ver+", but its API doesn't answer", "Restart MultiViewer"
		return r
	}
	r.State, r.Detail = "ok", fmt.Sprintf("Running%s, %d stream(s) open", ver, len(ps))
	if !mvDebugReady() {
		r.Detail += "; setups can't be opened (MultiViewer was started without F1 Party)"
		r.Action = "Close MultiViewer and let F1 Party start it"
	}
	return r
}

func checkRelay(ctx context.Context) checkResult {
	r := checkResult{ID: "relay", Name: "F1 Party server"}
	if ctx == nil {
		return r
	}
	base := strings.TrimSuffix(relayURL, "/ws")
	base = strings.Replace(strings.Replace(base, "wss://", "https://", 1), "ws://", "http://", 1)
	start := time.Now()
	if err := reachable(ctx, base+"/"); err != nil {
		r.State, r.Detail, r.Action = "problem", "Can't be reached", "Check your internet connection"
		return r
	}
	r.State, r.Detail = "ok", fmt.Sprintf("Reachable (%d ms)", time.Since(start).Milliseconds())
	return r
}

func checkF1TV(ctx context.Context) checkResult {
	r := checkResult{ID: "f1tv", Name: "F1 TV"}
	if ctx == nil {
		return r
	}
	if err := reachable(ctx, "https://f1tv.formula1.com/"); err != nil {
		r.State, r.Detail, r.Action = "problem", "Can't be reached", "Check your internet connection"
		return r
	}
	r.State, r.Detail = "ok", "Reachable (your subscription is checked by MultiViewer, not here)"
	return r
}

func checkPlugin(ctx context.Context) checkResult {
	r := checkResult{ID: "plugin", Name: "Stream Deck plugin"}
	if ctx == nil {
		return r
	}
	info := pluginInfo()
	switch {
	case info.Running:
		r.State, r.Detail = "ok", "Answering"
		if info.Version != "" {
			r.Detail += ", version " + info.Version
		}
	case info.Installed:
		r.State, r.Detail, r.Action = "problem", "Installed, but not answering", "Start Stream Deck or OpenDeck"
	default:
		r.State, r.Detail = "off", "Not installed (optional)"
	}
	return r
}

func checkUf1(ctx context.Context) checkResult {
	r := checkResult{ID: "uf1", Name: "Ultimate F1 Viewer"}
	if ctx == nil {
		return r
	}
	switch {
	case loadConfig().Uf1Off:
		r.State, r.Detail = "off", "Switched off in Settings"
	case !uf1Installed():
		r.State, r.Detail = "off", "Not installed (optional)"
	default:
		if _, ok := uf1Main(); ok {
			r.State, r.Detail = "ok", "Installed and running"
		} else {
			r.State, r.Detail = "ok", "Installed, not running now"
		}
	}
	return r
}

func checkHue(ctx context.Context) checkResult {
	r := checkResult{ID: "hue", Name: "Philips Hue"}
	if ctx == nil {
		return r
	}
	s, err := hueRead()
	if err != nil || !s.Enabled || s.BridgeIP == "" || s.AppKey == "" {
		r.State, r.Detail = "off", "Not set up (optional)"
		return r
	}
	var cfg struct {
		Name string `json:"name"`
	}
	if err := hueRequestContext(ctx, s, "GET", "/config", nil, &cfg); err != nil {
		r.State, r.Detail, r.Action = "problem", "The bridge at "+s.BridgeIP+" doesn't answer", "Check that the bridge is on and on this network (Settings → Lights)"
		return r
	}
	r.State, r.Detail = "ok", "Bridge answers"
	if cfg.Name != "" {
		r.Detail += " (" + cfg.Name + ")"
	}
	return r
}

func checkDiscord(ctx context.Context) checkResult {
	r := checkResult{ID: "discord", Name: "Discord"}
	if ctx == nil {
		return r
	}
	c := loadConfig()
	own := validWebhook(c.Webhook)
	if !own && len(*c.teams()) == 0 {
		r.State, r.Detail = "off", "No channel or team set up (optional)"
		return r
	}
	parts := []string{}
	if len(*c.teams()) > 0 {
		parts = append(parts, fmt.Sprintf("%d team(s): their channels are checked when something is sent", len(*c.teams())))
	}
	if own {
		req, _ := http.NewRequestWithContext(ctx, "GET", c.Webhook, nil) // reading a webhook sends nothing
		res, err := http.DefaultClient.Do(req)
		switch {
		case err != nil:
			r.State, r.Detail, r.Action = "problem", "Discord can't be reached", "Check your internet connection"
			return r
		case res.StatusCode != 200:
			res.Body.Close()
			r.State, r.Detail, r.Action = "problem", "Your channel's webhook doesn't work anymore (deleted?)", "Set it again under Settings → You and party"
			return r
		}
		res.Body.Close()
		parts = append([]string{"your channel works"}, parts...)
	}
	r.State, r.Detail = "ok", strings.Join(parts, "; ")
	if !own {
		r.State = "skip"
	}
	return r
}
