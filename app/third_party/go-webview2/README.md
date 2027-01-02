github.com/wailsapp/go-webview2 v1.0.22 (MIT, see LICENSE), only the packages Wails v2 uses, with one change:
`Chromium.Focus` (pkg/edge/chromium.go) logs a refused focus request instead of ending the app. Windows gives
the window focus while a file dialog still blocks it, so choosing a picture closed F1 Party.

Drop this folder and the `replace` in app/go.mod once a Wails v2 release has the fix
(https://github.com/wailsapp/go-webview2/pull/41 or https://github.com/wailsapp/wails/pull/6748).
