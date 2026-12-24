package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/apptest"
	"github.com/lidessen/crabbro/pkg/client"
)

func TestMain(m *testing.M) {
	os.Exit(apptest.Run(m))
}

func startLoopbackProxyListener(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func newTestDesktopHost(t *testing.T, enableTray bool, proxyPort int) (*desktopHost, *mygo.Window, *atomic.Int32) {
	t.Helper()
	apptest.Reset()

	var quits atomic.Int32
	b := &Bridge{
		ctx: context.Background(),
		client: client.New(client.Options{
			BaseURL: "http://crabbrod.test",
			Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
				fmt.Fprintf(w, `{"proxyAddr":"127.0.0.1:%d"}`, proxyPort)
			}),
		}),
	}
	h := &desktopHost{
		bridge: b,
		// mygo v1.0.0-beta.15 binds openProxyStore directly to the platform
		// store constructor, bypassing apptest's fake.Backend.NewDataStore.
		// Use an ephemeral session in headless tests while still validating
		// proxyURL normalization and NewSessionWithOptions in capture_browser_test.go.
		newCaptureSession: func(proxyURL string) (*mygo.Session, error) {
			if _, _, err := normalizeCaptureProxyURL(proxyURL); err != nil {
				return nil, err
			}
			return mygo.NewEphemeralSession(), nil
		},
	}
	b.launchCapture = h.openCaptureBrowserWindow

	w := mygo.NewWindow(mainWindowOptions("/#settings"))
	cleanup := h.setupWithOptions(w, desktopOptions{
		enableTray: enableTray,
		quitApp:    func() { quits.Add(1) },
	})
	t.Cleanup(func() {
		for _, cw := range mygo.Windows() {
			cw.Destroy()
		}
	})
	// Registered after window destroy so LIFO order unregisters handlers first
	// and destroys the tray cleanly without triggering mygo.App.Quit.
	t.Cleanup(cleanup)

	return h, w, &quits
}

func findMenuItem(menu *mygo.Menu, label string) *mygo.MenuItem {
	if menu == nil {
		return nil
	}
	for _, item := range menu.Items() {
		if item.Label == label {
			return item
		}
	}
	return nil
}

func TestDesktopMainWindowCreationAndConsoleWiring(t *testing.T) {
	h, w, _ := newTestDesktopHost(t, false, 0)

	wins := apptest.Windows()
	if len(wins) != 1 || wins[0] != w {
		t.Fatalf("expected 1 created main window, got %d", len(wins))
	}
	if w.Title() != "Crabbro" {
		t.Fatalf("unexpected window title: %q", w.Title())
	}
	if got := mygo.Windows(); len(got) != 1 || got[0] != w {
		t.Fatalf("expected main window in open windows, got %d", len(got))
	}

	// Verify Page.OnConsoleMessage listener is wired via handleConsoleMessage.
	var logs []string
	h.logf = func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	h.handleConsoleMessage(mygo.ConsoleMessage{Level: mygo.ConsoleWarn, Text: "drop me"})
	h.handleConsoleMessage(mygo.ConsoleMessage{
		Level: mygo.ConsoleError,
		Text:  "Uncaught Error: boom Authorization: Bearer secret123",
		URL:   "mygo://app/index.js?token=abc#top",
		Line:  12,
	})
	if len(logs) != 1 || !strings.Contains(logs[0], "level=error") || strings.Contains(logs[0], "secret123") {
		t.Fatalf("unexpected console logs: %v", logs)
	}
}

func TestDesktopCloseToHideAndTrayActivation(t *testing.T) {
	h, w, quits := newTestDesktopHost(t, true, 0)
	if h.tray == nil || h.trayMenu == nil {
		t.Fatal("expected tray and tray menu when tray is enabled")
	}

	openItem := findMenuItem(h.trayMenu, "Open Crabbro")
	if openItem == nil || openItem.Click == nil {
		t.Fatal("missing Open Crabbro tray menu item")
	}
	for _, label := range []string{"Open Capture Browser", "Quit & stop daemon", "Quit UI (keep daemon)"} {
		if findMenuItem(h.trayMenu, label) == nil {
			t.Fatalf("missing tray menu item %q", label)
		}
	}

	// Closing main window while not quitting hides it instead of closing/quitting.
	w.Close()
	if quits.Load() != 0 {
		t.Fatalf("close-to-hide must not quit app, got %d quits", quits.Load())
	}
	if len(mygo.Windows()) != 1 {
		t.Fatalf("close-to-hide must keep window alive, got %d open windows", len(mygo.Windows()))
	}
	if w.IsVisible() {
		t.Fatal("expected main window to be hidden after close")
	}

	// BeforeQuit while not quitting prevents quit and hides the window.
	ev := &mygo.QuitEvent{}
	h.handleBeforeQuit(ev, w)
	if !ev.DefaultPrevented() {
		t.Fatal("expected handleBeforeQuit to prevent quit while not quitting")
	}

	// Tray activation restores/shows the window (including from minimized state).
	w.Minimize()
	openItem.Click(openItem, nil)
	if !w.IsVisible() {
		t.Fatal("expected tray Open Crabbro click to show window")
	}
	if w.IsMinimized() {
		t.Fatal("expected tray Open Crabbro click to restore minimized window")
	}

	// App activation when no windows are visible also shows the main window.
	w.Hide()
	if w.IsVisible() {
		t.Fatal("expected window to be hidden before activate")
	}
	h.handleActivate(false, w)
	if !w.IsVisible() {
		t.Fatal("expected activate(false) to show hidden main window")
	}
}

func TestDesktopQuitAndShutdownCleanup(t *testing.T) {
	proxyPort := startLoopbackProxyListener(t)
	h, w, quits := newTestDesktopHost(t, true, proxyPort)

	if _, err := h.bridge.OpenCaptureBrowser("https://example.com/check"); err != nil {
		t.Fatalf("OpenCaptureBrowser failed: %v", err)
	}
	if len(mygo.Windows()) != 2 {
		t.Fatalf("expected main + capture windows, got %d", len(mygo.Windows()))
	}

	quitItem := findMenuItem(h.trayMenu, "Quit UI (keep daemon)")
	if quitItem == nil || quitItem.Click == nil {
		t.Fatal("missing Quit UI (keep daemon) menu item")
	}
	quitItem.Click(quitItem, nil)

	if !h.isQuitting() {
		t.Fatal("expected quitting flag to be set")
	}
	if quits.Load() != 1 {
		t.Fatalf("expected quit callback to be invoked once, got %d", quits.Load())
	}
	h.captureMu.Lock()
	remaining := len(h.captureWindows)
	h.captureMu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected capture windows cleaned up on quit, got %d", remaining)
	}
	if len(mygo.Windows()) != 1 {
		t.Fatalf("expected only main window remaining before it closes, got %d", len(mygo.Windows()))
	}

	// BeforeQuit and Close no longer prevent quitting once quitting is set.
	ev := &mygo.QuitEvent{}
	h.handleBeforeQuit(ev, w)
	if ev.DefaultPrevented() {
		t.Fatal("handleBeforeQuit must not prevent quit after host.quit()")
	}
	w.Close()
	if len(mygo.Windows()) != 0 {
		t.Fatalf("expected main window closed after quit, got %d", len(mygo.Windows()))
	}

	// WillQuit cleans up tray.
	h.handleWillQuit()
	h.captureMu.Lock()
	trayCleared := h.tray == nil
	h.captureMu.Unlock()
	if !trayCleared {
		t.Fatal("expected tray destroyed and cleared on will-quit")
	}

	// New capture windows must be rejected after shutdown starts.
	if _, err := h.bridge.OpenCaptureBrowser("https://example.com"); err == nil || !strings.Contains(err.Error(), "shutting down") {
		t.Fatalf("expected shutdown error opening capture browser after quit, got %v", err)
	}
}

func TestDesktopCaptureBrowserLaunchAndCloseCleanup(t *testing.T) {
	proxyPort := startLoopbackProxyListener(t)
	h, mainWin, quits := newTestDesktopHost(t, true, proxyPort)

	var gotProxies []string
	origNewSession := h.newCaptureSession
	h.newCaptureSession = func(proxyURL string) (*mygo.Session, error) {
		gotProxies = append(gotProxies, proxyURL)
		return origNewSession(proxyURL)
	}

	res, err := h.bridge.OpenCaptureBrowser("example.com/inspect")
	if err != nil {
		t.Fatalf("OpenCaptureBrowser failed: %v", err)
	}
	wantProxy := fmt.Sprintf("http://127.0.0.1:%d", proxyPort)
	if res.URL != "https://example.com/inspect" || res.ProxyURL != wantProxy {
		t.Fatalf("unexpected capture browser result: %+v", res)
	}
	if len(gotProxies) != 1 || gotProxies[0] != wantProxy {
		t.Fatalf("unexpected capture session proxy URLs: %v, want [%q]", gotProxies, wantProxy)
	}

	var captureWin *mygo.Window
	for _, w := range mygo.Windows() {
		if w != mainWin {
			captureWin = w
		}
	}
	if captureWin == nil {
		t.Fatal("expected capture browser window to be created")
	}
	if captureWin.Title() != "Crabbro Capture Browser" {
		t.Fatalf("unexpected capture window title: %q", captureWin.Title())
	}

	h.captureMu.Lock()
	tracked := len(h.captureWindows)
	h.captureMu.Unlock()
	if tracked != 1 {
		t.Fatalf("expected 1 tracked capture window, got %d", tracked)
	}

	// Closing the capture window removes it from tracking without quitting the app.
	captureWin.Close()
	h.captureMu.Lock()
	tracked = len(h.captureWindows)
	h.captureMu.Unlock()
	if tracked != 0 {
		t.Fatalf("expected capture window removed on close, got %d", tracked)
	}
	if quits.Load() != 0 {
		t.Fatalf("closing capture window must not quit app, got %d quits", quits.Load())
	}
	if len(mygo.Windows()) != 1 || mygo.Windows()[0] != mainWin {
		t.Fatalf("expected only main window open after capture close, got %d", len(mygo.Windows()))
	}

	// Launch another capture window and verify quit cleans it up automatically.
	if _, err := h.bridge.OpenCaptureBrowser("https://example.com/second"); err != nil {
		t.Fatalf("second OpenCaptureBrowser failed: %v", err)
	}
	if len(mygo.Windows()) != 2 {
		t.Fatalf("expected 2 open windows after second capture launch, got %d", len(mygo.Windows()))
	}
	h.quit()
	h.captureMu.Lock()
	tracked = len(h.captureWindows)
	h.captureMu.Unlock()
	if tracked != 0 {
		t.Fatalf("expected second capture window cleaned up on quit, got %d", tracked)
	}
	if len(mygo.Windows()) != 1 || mygo.Windows()[0] != mainWin {
		t.Fatalf("expected only main window remaining after quit closed capture window, got %d", len(mygo.Windows()))
	}
}
