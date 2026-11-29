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
