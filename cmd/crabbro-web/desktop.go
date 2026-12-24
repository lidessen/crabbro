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

type desktopOptions struct {
	enableTray bool
	quitApp    func()
}

func defaultDesktopOptions() desktopOptions {
	return desktopOptions{
		enableTray: runtime.GOOS == "darwin",
		quitApp:    mygo.App.Quit,
	}
}

func mainWindowOptions(url string) mygo.WindowOptions {
	return mygo.WindowOptions{
		Title:                "Crabbro",
		URL:                  url,
		Width:                1280,
		Height:               820,
		MinWidth:             900,
		MinHeight:            580,
		TitleBarStyle:        mygo.TitleBarHidden,
		TitleBarHeight:       42,
		TrafficLightPosition: &mygo.Point{X: 14, Y: 15},
	}
}

type desktopHost struct {
	bridge            *Bridge
	daemonMu          sync.Mutex
	captureMu         sync.Mutex
	captureWindows    []*mygo.Window
	quitting          bool
	tray              *mygo.Tray
	trayMenu          *mygo.Menu
	quitApp           func()
	newCaptureSession func(proxyURL string) (*mygo.Session, error)
	secretValues      []string
	logf              func(format string, args ...any)
}

func (h *desktopHost) ensureDaemon() {
	h.daemonMu.Lock()
	defer h.daemonMu.Unlock()
	if err := h.bridge.client.EnsureDaemon(h.bridge.ctx); err != nil {
		log.Printf("start daemon: %v", err)
	}
}

func (h *desktopHost) requestQuit() {
	h.captureMu.Lock()
	quitApp := h.quitApp
	h.captureMu.Unlock()
	if quitApp == nil {
		quitApp = mygo.App.Quit
	}
	quitApp()
}

func (h *desktopHost) quit() {
	h.captureMu.Lock()
	h.quitting = true
	h.captureMu.Unlock()
	h.closeCaptureWindows()
	h.requestQuit()
}

func (h *desktopHost) showMainWindow(w *mygo.Window) {
	mygo.App.Dock.Show()
	if w.IsMinimized() {
		w.Restore()
	}
	w.Show()
}

func (h *desktopHost) handleWindowClose(e *mygo.CloseEvent, w *mygo.Window) {
	if !h.isQuitting() {
		e.PreventDefault()
		w.Hide()
	}
}

func (h *desktopHost) handleBeforeQuit(e *mygo.QuitEvent, w *mygo.Window) {
	if !h.isQuitting() {
		e.PreventDefault()
		w.Hide()
		mygo.App.Dock.Hide()
	}
}

func (h *desktopHost) handleActivate(visible bool, w *mygo.Window) {
	if !visible {
		h.showMainWindow(w)
	}
}

func (h *desktopHost) handleWillQuit() {
	h.closeCaptureWindows()
	h.captureMu.Lock()
	tray := h.tray
	h.tray = nil
	h.trayMenu = nil
	h.captureMu.Unlock()
	if tray != nil {
		tray.Destroy()
	}
}

func (h *desktopHost) setup(w *mygo.Window) {
	_ = h.setupWithOptions(w, defaultDesktopOptions())
}

func (h *desktopHost) setupWithOptions(w *mygo.Window, opts desktopOptions) func() {
	quitApp := opts.quitApp
	if quitApp == nil {
		quitApp = mygo.App.Quit
	}
	h.captureMu.Lock()
	h.quitApp = quitApp
	h.captureMu.Unlock()

	var offs []func()
	offs = append(offs, w.Page().OnConsoleMessage(h.handleConsoleMessage))
	offs = append(offs, w.OnClosed(func() { h.requestQuit() }))
	offs = append(offs, mygo.App.OnWillQuit(func(*mygo.QuitEvent) { h.handleWillQuit() }))

	cleanup := func() {
		for _, off := range offs {
			if off != nil {
				off()
			}
		}
		h.handleWillQuit()
	}

	// macOS uses the app bundle’s .icns for the Dock.
	if !opts.enableTray {
		_ = w.SetIcon(logoPNG)
		return cleanup
	}
	tray, err := mygo.NewTray(mygo.TrayOptions{ID: "crabbro.status", Icon: trayPNG, ToolTip: "Crabbro"})
	if err != nil {
		log.Printf("menu bar: %v", err)
		return cleanup
	}
	menu := mygo.NewMenu([]*mygo.MenuItem{
		{Label: "Open Crabbro", Click: func(*mygo.MenuItem, *mygo.Window) { h.showMainWindow(w) }},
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
	})
	tray.SetMenu(menu)
	h.captureMu.Lock()
	h.tray = tray
	h.trayMenu = menu
	h.captureMu.Unlock()

	offs = append(offs, w.OnClose(func(e *mygo.CloseEvent) { h.handleWindowClose(e, w) }))
	offs = append(offs, mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) { h.handleBeforeQuit(e, w) }))
	offs = append(offs, mygo.App.OnActivate(func(visible bool) { h.handleActivate(visible, w) }))
	return cleanup
}
