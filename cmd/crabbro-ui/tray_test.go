package main

import (
	"context"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/lidessen/crabbro/pkg/api"
)

func TestMainWindowAndAppQuitKeepTrayUntilExplicitTrayQuit(t *testing.T) {
	a := newApp(nil, context.Background())
	a.tray = &mygo.Tray{}
	previousPolicy := mygo.App.ActivationPolicy()
	t.Cleanup(func() { mygo.App.SetActivationPolicy(previousPolicy) })
	mygo.App.Dock.Show()

	closeEvent := &mygo.CloseEvent{}
	a.onMainWindowClose(closeEvent)
	if !closeEvent.DefaultPrevented() || mygo.App.ActivationPolicy() != mygo.ActivationPolicyRegular {
		t.Fatal("window close should keep the Dock icon and the tray")
	}
	quitEvent := &mygo.QuitEvent{}
	a.onBeforeQuit(quitEvent)
	if !quitEvent.DefaultPrevented() || mygo.App.ActivationPolicy() != mygo.ActivationPolicyAccessory {
		t.Fatal("ordinary quit should leave the app running without a Dock icon")
	}

	a.trayQuitRequested = true
	closeEvent, quitEvent = &mygo.CloseEvent{}, &mygo.QuitEvent{}
	a.onMainWindowClose(closeEvent)
	a.onBeforeQuit(quitEvent)
	if closeEvent.DefaultPrevented() || quitEvent.DefaultPrevented() {
		t.Fatal("an explicit tray quit should close the desktop application")
	}
}

func TestQuitUIOnlyLeavesDaemonRunning(t *testing.T) {
	a := newApp(nil, context.Background())
	a.tray = &mygo.Tray{}
	previousPolicy := mygo.App.ActivationPolicy()
	t.Cleanup(func() { mygo.App.SetActivationPolicy(previousPolicy) })

	before := &mygo.QuitEvent{}
	a.onBeforeQuit(before)
	if !before.DefaultPrevented() {
		t.Fatal("ordinary quit should be prevented")
	}

	a.quitUIOnly()
	after := &mygo.QuitEvent{}
	a.onBeforeQuit(after)
	if after.DefaultPrevented() {
		t.Fatal("UI-only quit should be allowed")
	}
	if a.daemonStopping {
		t.Fatal("UI-only quit must not stop the daemon")
	}
}

func TestTrayShowsStatusAndCopiesProxyAddress(t *testing.T) {
	a := newApp(nil, context.Background())
	a.st = store{
		conn: connConnected,
		status: api.DaemonStatus{
			ProxyAddr: "[::1]:45678", GatewayEnabled: true, GatewayAddr: "127.0.0.1:45679",
		},
		mitmKnown: true,
		mitm:      api.MITMStatusResponse{Enabled: true, EmptyAllowDenies: true},
	}
	view := ui.NewTester(a.trayView, trayWidth, trayHeight)
	view.Frame()
	for _, label := range []string{"Running", "[::1]:45678", "No hosts allowed", "127.0.0.1:45679", "Start recording", "Open Crabbro"} {
		if !view.HasText(label) {
			t.Errorf("tray is missing %q", label)
		}
	}
	if quit, ok := view.Find("Quit Crabbro"); !ok || quit.Y+quit.H > trayHeight {
		t.Fatal("quit must fit in the tray footer")
	}
	if err := view.Click("Copy proxy address"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if got := view.Clipboard(); got != "[::1]:45678" {
		t.Fatalf("clipboard = %q, want proxy address", got)
	}

	a.st.status.GatewayEnabled = false
	view.Frame()
	if !view.HasText("Off") || view.HasText("127.0.0.1:45679") {
		t.Fatal("disabled gateway should hide its address")
	}

	a.st.session = &api.Session{ID: "ses_1", Recording: true}
	view.Frame()
	if !view.HasText("Stop recording") {
		t.Fatal("an open recording should offer Stop recording")
	}

	a.st.conn = connDown
	view.SetDark(true)
	view.Frame()
	if !view.HasText("Disconnected") || !view.HasText("Start daemon") ||
		view.HasText("[::1]:45678") || view.HasText("Stop recording") {
		t.Fatal("the offline tray should offer to start the daemon and hide stale state")
	}
}
