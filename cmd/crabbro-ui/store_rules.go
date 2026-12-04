package main

import (
	"context"
	"github.com/lidessen/crabbro/pkg/api"
	"time"
)

// currentPage is the page the sidebar shows.
func (a *app) currentPage() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mirrorPage
}

func (a *app) actSetMITMEnabled(enabled bool) {
	a.setBusy("changing HTTPS interception")
	go func() {
		err := a.c.SetMITMEnabled(a.ctx, enabled)
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("HTTPS interception: %v", err)
			}
			a.nudge("")
		})
	}()
}

func (a *app) actToggleRule(id string, enable bool) {
	a.setBusy(map[bool]string{true: "enabling", false: "disabling"}[enable] + " " + id)
	go func() {
		var err error
		if enable {
			_, err = a.c.EnableRule(a.ctx, id)
		} else {
			_, err = a.c.DisableRule(a.ctx, id)
		}
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("rule toggle: %v", err)
			}
			a.nudge("")
		})
	}()
}

func (a *app) actDeleteRule(id string) {
	a.setBusy("deleting " + id)
	go func() {
		err := a.c.DeleteRule(a.ctx, id)
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("rule delete: %v", err)
			}
			a.nudge("")
		})
	}()
}

// actSaveRule writes the script draft back to the rule. Only the script is
// sent: the priority and everything else stay as the daemon has them.
func (a *app) actSaveRule(id, script string) {
	a.setBusy("saving " + id)
	go func() {
		_, err := a.c.UpdateRule(a.ctx, id, api.UpdateRuleRequest{Script: &script})
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("rule save: %v", err)
			}
			a.nudge("")
		})
	}()
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
