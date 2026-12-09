# F1 Party: rules for working on this repo

## Opening a session: the setup itself must be right

When the way a session opens has to change (a window's place or size, fullscreen, always on top, which
stream goes where), change **the setup MultiViewer opens**, never what happens after it opened.

- F1 Party opens a MultiViewer setup with `window.f1mv.setupManager.restoreSetup(copy, payload)` in
  `restoreJS` (`app/mvapp.go`). Set the change on that `copy` before the restore: `windowState.bounds`,
  `isFullScreen`, `isAlwaysOnTop`, `displayId`, the stream in `state.streamData`. MultiViewer then opens
  every window right the first time.
- Do not add steps that run after the setup has opened to move, resize, re-fullscreen or re-stack its
  windows. Each such step went wrong before: streams moved to the main monitor, F1 Live taken out of
  fullscreen and back, Ultimate F1 Viewer jumping over F1 Live.
- Checks afterwards are fine (`checkSetupPlayers` in `app/watch.go`): they log what didn't happen and fix it
  once, only when it truly didn't happen.
- Only the two app windows are placed by F1 Party, because they aren't part of a setup: MultiViewer's main
  window (left half of the main monitor) and Ultimate F1 Viewer's (right, above F1 Live), before the setup
  opens (`showAppsChecked`, `winShowApps`).

What still runs after a setup opened, and why it is allowed:

- `checkSetupPlayers`: checks every stream is there and in its place; puts one back once if MultiViewer
  missed it, and makes F1 Live fullscreen once if it isn't. Logs what it fixed.
- `afterSetupWindows`: checks the two app windows once more (the viewer's layout can move its main window),
  then Tidy up (`winTidy`: square corners, no borders, no seams), which the user wants after every setup.
- Ultimate F1 Viewer's own layout (`uf1Open`, move mode off, battle mode) and fitting the content of its
  small windows and of Live Timing (`uf1FitWindows`, `fitLiveTiming`): inside windows, nothing is moved.
- During the session: best of the rest and battle mode follow the race (`watchLoop`).

Nothing else may move, resize, re-fullscreen or re-stack windows after the setup. F1 Live stays in front
because the setup opens it always on top, not because something pushes other windows back.

The same holds for the F1 Race Control Stream Deck plugin, which opens the same setups.

## General notes

Notes for anyone (human or AI agent) working on this repo. Read README.md first for what the app does and how sync works.

### What it is

Two parts:

- app/: one Go program (module f1party, Go 1.27, only dependency github.com/coder/websocket). It serves a local page at http://127.0.0.1:47821 (ui.html, embedded with go:embed) and talks to the MultiViewer running on the same computer through its GraphQL API at http://localhost:10101/api/graphql.
- relay/: Cloudflare Worker plus one Durable Object (class Room) per party code. TypeScript, deployed with wrangler to the route jeremyklootwijk.nl/f1party/*. Live endpoint: wss://jeremyklootwijk.nl/f1party/ws.

### Files

- app/main.go: HTTP server for the local page, /api endpoints (including /api/quit), party code generator, opens the browser, config in the user config dir (f1party/config.json).
- app/mv.go: MultiViewer GraphQL calls (players, playerCreate, playerSeek, playerPause, playerSync) and picking the world feed (INTERNATIONAL, else F1 LIVE).
- app/party.go: websocket connection with backoff, clock sync (ping/pong, lowest round trip of the last 12 samples), hostLoop (reads and broadcasts the feed state) and guestLoop (follows the host). The tuning constants (tolerance, liveAhead, seekSettle, lead) are at the top of guestLoop.
- app/ui.html: the whole UI, plain HTML and JS, no build step.
- relay/src/index.ts: message types ping, state, report. Messages over 4096 bytes are dropped.

### Rules

- The app must stay a single static binary per platform with no installer and no runtime dependencies. Build with CGO_ENABLED=0 (build.sh does this). Do not add GUI toolkits or cgo.
- It has to work on Windows, macOS and Linux. Anything platform specific (opening the browser, paths) goes through runtime.GOOS or os.UserConfigDir, never hardcoded Linux paths.
- Users are non-technical friends. UI text is short, plain English.
- The app and the relay must stay compatible. If you change a message shape, keep the old one working or bump the version and release both together.
- Never commit dist/, relay/node_modules/ or relay/.wrangler/ (already in .gitignore).
- README.md is plain text: no emoji or decorative symbols.

### Build and test

    ./build.sh                  # all four binaries into dist/
    cd app && go vet ./...

Local test without touching the live relay:

    cd relay && npx wrangler dev --port 8787 --local
    F1PARTY_RELAY=ws://localhost:8787/f1party/ws F1PARTY_NOBROWSER=1 F1PARTY_PORT=47821 ./dist/F1Party-linux

Use a second F1PARTY_PORT (for example 47822) to run a host and a guest on one machine. Real sync testing needs MultiViewer open and signed in with F1 TV.

Known gap: sync during a real live session has not been tested yet (only replays). Be careful with changes to the live branch of guestLoop and say so if you can't test them.

### Releases and deploy

- Releases are automatic: every push to master (except pushes that only touch docs/, relay/ or Markdown) runs .github/workflows/build.yml, which takes the newest vX.Y.Z tag plus one minor (1.5.0 -> 1.6.0), builds Windows and Linux with that version baked in, and publishes the GitHub release. Do not create releases by hand. For a specific version (a major bump), push a tag like v2.0.0 instead. var version in app/main.go is only the fallback for local builds. The README download links point to releases/latest, so the file names must stay the same.
- Two relays, each its own Worker with its own data (people, teams, parties):
  - live: `f1party-relay` at wss://jeremyklootwijk.nl/f1party/ws, used by releases (from master);
  - test: `f1party-relay-test` at wss://jeremyklootwijk.nl/f1party-test/ws, used by test builds (from dev; build.yml
    sets `main.relayDefault`). A test build only meets other test builds: parties, friends' status and teams
    are separate. The app keeps the live relay's teams while it is on the test relay.
- Relay deploys are automatic (.github/workflows/relay.yml), nobody deploys by hand: a push to dev that changes
  relay/ runs the type check and the integration tests against `wrangler dev`, then deploys the test relay; a
  push to master does the same for the live relay. A failing test deploys nothing. Roll back: Actions -> Relay
  -> Run workflow -> rollback (test or live), which puts the previous version back.
- It needs the repository secrets CLOUDFLARE_API_TOKEN (a token from the "Edit Cloudflare Workers" template,
  limited to this account and the zone jeremyklootwijk.nl) and CLOUDFLARE_ACCOUNT_ID. Locally, test against
  `wrangler dev` (add `--env test` for the test relay, and `--var SKIP_WEBHOOK_CHECK:1 --var SKIP_LIMITS:1` so tests
  can make teams; never set those two on a deployed relay).

### Branches

Three levels, each one a step closer to your friends:

1. Your own branch, named after you (for example `jeremy`, `stan`). Every change starts here. Push it as often as
   you like; nothing is built from it.
2. `dev`: shared by everyone. Merge your branch into dev only when it builds, `go vet` and the tests pass (and
   the integration tests against `wrangler dev` when the relay changed). Every push to dev publishes a test
   build (pre-release). Always `git fetch` and merge the newest dev first: other people push to it too.
3. `master`: every push publishes a release to everyone. Merge dev into master only after the change has been
   tried in a test build from dev and works there, and only with the repo owner's go-ahead. Never commit
   straight to master.

- Never push to someone else's own branch. An agent works on the branch of the person it works for.
- CodeRabbit review is required for everyone, people and agents alike. Code reaches dev and master only
  through a pull request: your branch into dev, and dev into master. Never push or merge into dev or master
  directly, also not with a local `git merge` + push, because that skips the review and still publishes a
  build.
- Wait until CodeRabbit has finished its review before you merge. A pull request merged while the review is
  still running gets no review ("Review failed: the pull request is closed"). Check each of its points
  against the code, fix the real ones on your branch, answer it in the pull request, and merge only when
  every point is fixed or answered.
- The app checks (tests and a build on Windows and Linux) run on a pull request only once it has the label
  `ready`. Add it when CodeRabbit is done and every point is fixed or answered (`gh pr edit <n> --add-label
  ready`), then merge when the checks pass. Run `go vet` and `go test` yourself before every push.
- Review rounds: fix real bugs that CodeRabbit finds. A new round of edge cases on code that was just fixed
  is answered in the pull request, not fixed again and again; after two rounds, only fix what is clearly a bug.
- Only when CodeRabbit is down or does not review at all may the repo owner allow a merge without it. Say so
  in the pull request.
- GitHub enforces this on master (branch protection, admins included): a push to master is refused, and a
  pull request into master can only be merged once the CodeRabbit check has passed.
- The relay deploys itself with the branch (see Releases and deploy): dev -> test relay, master -> live relay.
  Relay changes must keep older apps working, because a release only follows later.

- Per platform (Linux, Windows, cloud): read PLATFORMS.md first; PARITY.md says what works where.
