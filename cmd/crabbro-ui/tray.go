package main

import (
	"context"
	_ "embed"
	"errors"
	"log"
	"runtime"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/lidessen/crabbro/internal/daemonctl"
)

//go:embed tray.png
var trayPNG []byte

const (
	trayWidth  = 350
	trayHeight = 214
)

func (a *app) setupTray(uds string) {
	a.trayDaemonSocket = uds
	if runtime.GOOS != "darwin" {
		return
	}
	tray, err := mygo.NewTray(mygo.TrayOptions{
		ID: "crabbro.status", Icon: trayPNG, ToolTip: "Crabbro",
	})
	if err != nil {
		log.Printf("menu bar: %v", err)
		return
	}
	a.tray = tray
	tray.OnClick(a.toggleTrayPanel)
	tray.OnRightClick(func() {
		a.closeTrayPanel()
		tray.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
			{Label: "Open Crabbro", Click: func(*mygo.MenuItem, *mygo.Window) { a.openFromTray("") }},
			mygo.Separator(),
			{Label: "Quit & stop daemon", Click: func(*mygo.MenuItem, *mygo.Window) { a.quitFromTray() }},
			{Label: "Quit UI (keep daemon)", Click: func(*mygo.MenuItem, *mygo.Window) { a.quitUIOnly() }},
		}))
		defer tray.SetMenu(nil)
		tray.PopUpMenu()
	})
	mygo.App.OnActivate(func(hasVisibleWindows bool) {
		if !hasVisibleWindows {
			a.showWindow()
		}
	})
	mygo.App.OnBeforeQuit(a.onBeforeQuit)
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) { tray.Destroy() })
}

func (a *app) onMainWindowClose(e *mygo.CloseEvent) {
	if a.tray != nil && !a.quitRequested() {
		e.PreventDefault()
		a.hideMainWindow()
	}
}

func (a *app) onBeforeQuit(e *mygo.QuitEvent) {
	if a.tray != nil && !a.quitRequested() {
		e.PreventDefault()
		a.hideMainWindow()
		mygo.App.Dock.Hide()
	}
}

func (a *app) hideMainWindow() {
	a.closeTrayPanel()
	if a.win != nil {
		a.win.Hide()
	}
}

func (a *app) quitFromTray() {
	if a.trayStopPending {
		return
	}
	a.trayStopPending = true
	a.invalidate()
	go func() {
		err := a.stopDetachedDaemon()
		mygo.RunOnMain(func() {
			a.trayStopPending = false
			if err != nil {
				a.showWindow()
				a.note("Could not stop daemon: %v", err)
				return
			}
			a.allowQuit()
			mygo.App.Quit()
		})
	}()
}

func (a *app) quitRequested() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.trayQuitRequested
}

func (a *app) allowQuit() {
	a.mu.Lock()
	a.trayQuitRequested = true
	a.mu.Unlock()
}

// quitUIOnly leaves the detached daemon running. Quit posts to the UI thread.
func (a *app) quitUIOnly() {
	a.allowQuit()
	mygo.App.Quit()
}

func (a *app) stopDetachedDaemon() error {
	a.daemonMu.Lock()
	defer a.daemonMu.Unlock()
	if a.trayDaemonSocket == "" {
		a.daemonStopping = true
		return nil
	}
	_, err := daemonctl.Stop(a.trayDaemonSocket, func() (int, error) {
		ctx, cancel := context.WithTimeout(a.ctx, 500*time.Millisecond)
		defer cancel()
		status, err := a.c.Status(ctx)
		return status.PID, err
	})
	if err != nil && !errors.Is(err, daemonctl.ErrManaged) {
		return err
	}
	a.daemonStopping = true
	return nil
}

func (a *app) toggleTrayPanel() {
	if a.trayPanel != nil {
		a.closeTrayPanel()
		return
	}
	a.trayPanel = mygo.NewFlyout(mygo.FlyoutOptions{
		Tray: a.tray, Placement: mygo.PlacementBottom,
		Width: trayWidth, Height: trayHeight, Focusable: true, Popover: true,
		Content: ui.View(a.trayView),
	})
	a.trayPanel.OnClosed(func() {
		a.trayPanel = nil
		a.mu.Lock()
		a.traySV = ui.Services{}
		a.mu.Unlock()
	})
}

func (a *app) closeTrayPanel() {
	if a.trayPanel != nil {
		a.trayPanel.Close()
	}
}

func (a *app) showWindow() {
	mygo.App.Dock.Show()
	if a.win.IsMinimized() {
		a.win.Restore()
	}
	a.win.Show()
}

func (a *app) openFromTray(page string) {
	// Defer closing the panel until its current input frame completes.
	a.win.Update(func() {
		a.closeTrayPanel()
		if page != "" {
			a.setPage(page)
		}
		a.showWindow()
	})
}

func (a *app) trayView(c *ui.Context) {
	a.mu.Lock()
	a.traySV = c.Services()
	a.mu.Unlock()
	a.drainQueue()
	st := a.snapshotState()
	p := applyPal(c)
	c.Root().Background(ui.Transparent)
	box := ui.Column(c).Fill()
	if !c.Vibrancy() {
		box.Background(p.surface).Radius(10).Border(1, p.border)
	}
	label, tone := "Connecting", p.muted
	switch st.conn {
	case connDown:
		label, tone = "Disconnected", p.warning()
	case connConnected:
		label, tone = "Running", p.added
	}
	box.Children(func() {
		ui.Row(c).FillWidth().Height(52).Padding(0, 14).Gap(8).AlignItems(ui.Center).Children(func() {
			brandMark(c, p, 24)
			ui.Text(c, "Crabbro").FontSize(15).FontWeight(650).TextColor(p.text)
			ui.Spacer(c)
			ui.Box(c).Size(6, 6).Radius(3).Background(tone)
			ui.Text(c, label).FontSize(11.5).FontWeight(550).TextColor(tone)
		})
		hairline(c, p)
		ui.Column(c).Grow(1).FillWidth().Padding(6, 14).Children(func() {
			a.trayServices(c, p, st)
		})
		hairline(c, p)
		ui.Row(c).FillWidth().Height(48).Padding(0, 10).Gap(4).AlignItems(ui.Center).Children(func() {
			switch st.conn {
			case connDown:
				if trayButton(c, p, "tray:start", "Start daemon", "Start daemon").Disabled(a.trayStopPending || a.busy != "").Clicked() {
					a.actStartDaemon()
				}
			default:
				record := "Start recording"
				if st.session != nil && st.session.Recording && st.session.Name != "scope" {
					record = "Stop recording"
				}
				if trayButton(c, p, "tray:record", record, record).Disabled(st.conn != connConnected || a.busy != "").Clicked() {
					a.menuRecord()
				}
			}
			ui.Spacer(c)
			if trayButton(c, p, "tray:open", "Open Crabbro", "Open Crabbro").Clicked() {
				a.openFromTray("")
			}
			quit := "Quit"
			if a.trayStopPending {
				quit = "Quitting…"
			}
			if trayButton(c, p, "tray:quit", quit, "Quit Crabbro").Disabled(a.trayStopPending).Clicked() {
				a.quitFromTray()
			}
		})
	})
	a.toasts(c)
}

func (a *app) trayServices(c *ui.Context, p *palette, st store) {
	proxy, https, gateway := "Unavailable", "Unavailable", "Unavailable"
	if st.conn == connConnected {
		if st.status.ProxyAddr != "" {
			proxy = st.status.ProxyAddr
		}
		if st.mitmKnown {
			switch {
			case !st.mitm.Enabled:
				https = "Off"
			case st.mitm.EmptyAllowDenies && len(st.mitm.AllowPatterns) == 0:
				https = "No hosts allowed"
			default:
				https = "On"
			}
		}
		if !st.status.GatewayEnabled {
			gateway = "Off"
		} else if st.status.GatewayAddr != "" {
			gateway = st.status.GatewayAddr
		}
	}
	trayStatusRow(c, p, "Proxy", proxy, func() {
		if st.conn == connConnected && st.status.ProxyAddr != "" &&
			trayButton(c, p, "tray:copy", "Copy", "Copy proxy address").Clicked() {
			c.Services().WriteClipboard(st.status.ProxyAddr)
			c.Toast("Proxy address copied")
		}
	})
	trayStatusRow(c, p, "HTTPS interception", https, nil)
	trayStatusRow(c, p, "Gateway", gateway, func() {
		if trayButton(c, p, "tray:gateway", "Open", "Open Gateway").Clicked() {
			a.openFromTray(pageGateway)
		}
	})
}

func trayStatusRow(c *ui.Context, p *palette, label, value string, action func()) {
	ui.Row(c).FillWidth().Height(32).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).Width(112).Shrink(0).FontSize(12).FontWeight(500).TextColor(p.muted).SingleLine()
		ui.Text(c, value).Grow(1).MinWidth(0).FontSize(11.5).Font(mono()).TextColor(p.text).SingleLine()
		if action != nil {
			action()
		}
	})
}

func trayButton(c *ui.Context, p *palette, key, label, accessible string) ui.Element {
	button := ui.ButtonBase(c.Key(key)).Height(28).Padding(0, 7).Radius(6).
		AlignItems(ui.Center).Label(accessible).Tooltip(accessible)
	if button.Hovered() {
		button.Background(p.text.Alpha(0.08))
	}
	button.Children(func() {
		ui.Text(c, label).FontSize(11.5).FontWeight(550).TextColor(p.text).SingleLine()
	})
	return button
}
