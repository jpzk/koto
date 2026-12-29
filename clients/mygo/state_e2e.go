//go:build e2e && js

package main

import (
	"encoding/base64"
	"encoding/json"
	"syscall/js"
	"time"

	"koto/clients/mygo/shell"
)

// exposeState publishes the UI for clients/mygo/e2e: window.__kotoState()
// resolves to the shell.Snapshot as JSON (plus the login screen's state),
// and window.__kotoE2E holds actions that do what the matching widget
// does. Every call runs on the UI thread through post; each returns a
// Promise. Only in e2e builds: release builds carry none of it.
func exposeState(app func() *shell.App, login func() *shell.Login, zoom *shell.Zoom, post func(func())) {
	// onUI runs fn on the UI thread and resolves the Promise with its result.
	onUI := func(fn func() any) js.Value {
		var exec js.Func
		exec = js.FuncOf(func(_ js.Value, p []js.Value) any {
			resolve := p[0]
			go post(func() {
				resolve.Invoke(fn())
			})
			exec.Release()
			return nil
		})
		return js.Global().Get("Promise").New(exec)
	}
	state := func() any {
		out := map[string]any{"screen": "connecting", "zoom": zoom.Value()}
		if l := login(); l != nil {
			out["screen"], out["login_busy"], out["login_error"] = "login", l.Busy(), l.Err()
			out["login_scan"] = l.Scanning()
			r := l.Field()
			out["login_field"] = [4]float32{r.X, r.Y, r.W, r.H}
		}
		if a := app(); a != nil {
			out["screen"] = "app"
			out["app"] = a.Snapshot()
		}
		b, _ := json.Marshal(out)
		return string(b)
	}
	withApp := func(fn func(a *shell.App, args []js.Value) any) js.Func {
		return js.FuncOf(func(_ js.Value, args []js.Value) any {
			return onUI(func() any {
				a := app()
				if a == nil {
					return "no app"
				}
				return fn(a, args)
			})
		})
	}
	js.Global().Set("__kotoState", js.FuncOf(func(js.Value, []js.Value) any { return onUI(state) }))
	e := js.Global().Get("Object").New()
	e.Set("login", js.FuncOf(func(_ js.Value, args []js.Value) any {
		code := args[0].String()
		return onUI(func() any {
			l := login()
			if l == nil {
				return "no login screen"
			}
			l.SetCode(code)
			l.Submit()
			return "ok"
		})
	}))
	e.Set("select", withApp(func(a *shell.App, args []js.Value) any {
		a.Select(shell.Ref{Group: args[0].String(), Session: args[1].String()})
		a.OpenChat()
		return "ok"
	}))
	e.Set("send", withApp(func(a *shell.App, args []js.Value) any {
		a.SetDraft(args[0].String())
		a.Submit()
		return "ok"
	}))
	e.Set("setDraft", withApp(func(a *shell.App, args []js.Value) any {
		a.SetDraft(args[0].String())
		return "ok"
	}))
	e.Set("attach", withApp(func(a *shell.App, args []js.Value) any {
		data, err := base64.StdEncoding.DecodeString(args[1].String())
		if err != nil {
			return err.Error()
		}
		if err := a.Attach(args[0].String(), data); err != nil {
			return err.Error()
		}
		return "ok"
	}))
	e.Set("click", withApp(func(a *shell.App, args []js.Value) any {
		if !a.ClickLink(args[0].String()) {
			return "not a link"
		}
		return "ok"
	}))
	e.Set("inbox", withApp(func(a *shell.App, _ []js.Value) any { a.ToggleInbox(); return "ok" }))
	e.Set("stretchUndo", withApp(func(a *shell.App, _ []js.Value) any { a.StretchUndo(10 * time.Minute); return "ok" }))
	e.Set("closeViewer", withApp(func(a *shell.App, _ []js.Value) any { a.CloseViewer(); return "ok" }))
	e.Set("back", withApp(func(a *shell.App, _ []js.Value) any { a.Back(); return "ok" }))
	e.Set("measureLayout", withApp(func(a *shell.App, _ []js.Value) any { a.MeasureLayout(); return "ok" }))
	e.Set("togglePanel", withApp(func(a *shell.App, _ []js.Value) any { a.TogglePanel(); return "ok" }))
	e.Set("layoutProblems", withApp(func(a *shell.App, _ []js.Value) any {
		s := a.Snapshot()
		b, _ := json.Marshal(map[string]any{"marks": len(s.Rects), "layout": s.Layout, "width": s.Width, "problems": shell.LayoutProblems(s)})
		return string(b)
	}))
	e.Set("openAll", withApp(func(a *shell.App, _ []js.Value) any { a.OpenAll(); return "ok" }))
	e.Set("openSheet", withApp(func(a *shell.App, _ []js.Value) any { a.OpenSheet(); return "ok" }))
	e.Set("tab", withApp(func(a *shell.App, args []js.Value) any { a.MobileTabSet(args[0].String()); return "ok" }))
	e.Set("toggleShell", withApp(func(a *shell.App, _ []js.Value) any {
		if !a.CanShell() {
			return "no shell backend"
		}
		a.ToggleShell()
		return "ok"
	}))
	e.Set("term", withApp(func(a *shell.App, _ []js.Value) any {
		b, _ := json.Marshal(map[string]any{"open": a.ShellOpen(), "status": a.TermStatus(), "text": a.TermText()})
		return string(b)
	}))
	e.Set("termType", withApp(func(a *shell.App, args []js.Value) any {
		if !a.TermType(args[0].String()) {
			return "terminal not live"
		}
		return "ok"
	}))
	js.Global().Set("__kotoE2E", e)
}
