package main

import (
	_ "embed"
	"errors"
	"log"
	"runtime"
	"sync"

	"github.com/egoist/mygo"
	"github.com/lidessen/crabbro/internal/daemonctl"
)

//go:embed tray.png
var trayPNG []byte

//go:embed logo.png
var logoPNG []byte

type desktopHost struct {
	bridge         *Bridge
	daemonMu       sync.Mutex
	captureMu      sync.Mutex
	captureWindows []*mygo.Window
	quitting       bool
}

func (h *desktopHost) ensureDaemon() {
	h.daemonMu.Lock()
	defer h.daemonMu.Unlock()
	if err := h.bridge.client.EnsureDaemon(h.bridge.ctx); err != nil {
		log.Printf("start daemon: %v", err)
	}
}

func (h *desktopHost) quit() {
	h.captureMu.Lock()
	h.quitting = true
	h.captureMu.Unlock()
	h.closeCaptureWindows()
	mygo.App.Quit()
}

func (h *desktopHost) setup(w *mygo.Window) {
	w.OnClosed(func() { mygo.App.Quit() })
	// macOS uses the app bundle’s .icns for the Dock.
	if runtime.GOOS != "darwin" {
		_ = w.SetIcon(logoPNG)
		return
	}
	tray, err := mygo.NewTray(mygo.TrayOptions{ID: "crabbro.status", Icon: trayPNG, ToolTip: "Crabbro"})
	if err != nil {
		log.Printf("menu bar: %v", err)
		return
	}
	show := func() {
		mygo.App.Dock.Show()
		if w.IsMinimized() {
			w.Restore()
		}
		w.Show()
	}
	tray.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
		{Label: "Open Crabbro", Click: func(*mygo.MenuItem, *mygo.Window) { show() }},
		{Label: "Open Capture Browser", Click: func(*mygo.MenuItem, *mygo.Window) {
			go func() {
				if _, err := h.bridge.OpenCaptureBrowser(""); err != nil {
					log.Printf("capture browser: %v", err)
				}
			}()
		}},
		mygo.Separator(),
		{Label: "Quit & stop daemon", Click: func(*mygo.MenuItem, *mygo.Window) {
			go func() {
				h.daemonMu.Lock()
				_, err := daemonctl.Stop(h.bridge.udsPath, func() (int, error) {
					status, err := h.bridge.client.Status(h.bridge.ctx)
					return status.PID, err
				})
				h.daemonMu.Unlock()
				if err != nil && !errors.Is(err, daemonctl.ErrManaged) {
					log.Printf("stop daemon: %v", err)
					return
				}
				mygo.RunOnMain(h.quit)
			}()
		}},
		{Label: "Quit UI (keep daemon)", Click: func(*mygo.MenuItem, *mygo.Window) { h.quit() }},
	}))
	w.OnClose(func(e *mygo.CloseEvent) {
		if !h.isQuitting() {
			e.PreventDefault()
			w.Hide()
		}
	})
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		if !h.isQuitting() {
			e.PreventDefault()
			w.Hide()
			mygo.App.Dock.Hide()
		}
	})
	mygo.App.OnActivate(func(visible bool) {
		if !visible {
			show()
		}
	})
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) { tray.Destroy() })
}
