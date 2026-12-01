package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

const claudeUsageFixture = `[
  {"type":"system","subtype":"init"},
  {"type":"assistant","usage_report":{"rate_limits":{"limits":[
    {"kind":"session","percent":23.5,"resets_at":"2026-12-01T21:00:00+08:00"},
    {"kind":"weekly_all","percent":0,"resets_at":null},
    {"kind":"weekly_scoped","model":"Sonnet","percent":75,"resets_at":"2026-12-07T13:00:00Z"},
    {"kind":"weekly_scoped","model":"Unknown","percent":null},
    {"kind":"weekly_scoped","model":"invalid/model","percent":20}
  ]}}},
  {"type":"result","subtype":"success","is_error":false}
]`

func TestRunClaudeSubscription(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "synthetic-key")
	t.Setenv("ANTHROPIC_BASE_URL", "https://unrelated.invalid")
	binary := filepath.Join(t.TempDir(), "claude")
	script := `#!/bin/sh
set -eu
test -z "${ANTHROPIC_API_KEY-}"
test -z "${ANTHROPIC_BASE_URL-}"
test "$PWD" != "$HOME"
test "$1" = --safe-mode
test "$2" = --setting-sources
test -z "$3"
shift 3
if [ "$1" = auth ] && [ "$2" = status ]; then
    printf '%s\n' '{"loggedIn":true,"authMethod":"claude.ai","subscriptionType":"enterprise"}'
    exit 0
fi
test "$1" = --no-session-persistence
while [ "$#" -gt 1 ]; do shift; done
test "$1" = /usage
cat <<'USAGE'
` + claudeUsageFixture + "\nUSAGE\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	snapshot, err := runClaudeSubscription(context.Background(), binary)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.readAt.IsZero() || snapshot.plan != "Enterprise" || len(snapshot.windows) != 3 {
		t.Fatalf("unexpected usage snapshot: %+v", snapshot)
	}
	if w := snapshot.windows[0]; w.name != "5-hour session" || w.used != 23.5 ||
		!w.resetAt.Equal(time.Date(2026, time.December, 1, 13, 0, 0, 0, time.UTC)) {
		t.Fatalf("5-hour quota: %+v", w)
	}
	if w := snapshot.windows[1]; w.name != "Weekly" || w.used != 0 || !w.resetAt.IsZero() {
		t.Fatalf("weekly quota: %+v", w)
	}
	if w := snapshot.windows[2]; w.name != "Weekly · Sonnet" || w.used != 75 {
		t.Fatalf("model quota: %+v", w)
	}
}

func TestClaudeSubscriptionUnavailableRetainsLastReading(t *testing.T) {
	if snapshot, err := parseClaudeSubscription([]byte(`[{"type":"assistant","usage_report":{"rate_limits":{"limits":[]}}}]`)); err != nil ||
		len(snapshot.windows) != 0 {
		t.Fatalf("an explicit empty quota list must be distinguished from a failed read: %+v %v", snapshot, err)
	}
	state := claudeSubscriptionState{refreshing: true}
	snapshot := claudeSubscriptionSnapshot{readAt: time.Now(), windows: []claudeSubscriptionWindow{{name: "Weekly", used: 25}}}
	state.complete(snapshot, nil)
	_, err := parseClaudeSubscription([]byte(`[{"type":"assistant","usage_report":{"rate_limits":{"limits":null}}}]`))
	if err == nil {
		t.Fatal("a missing quota measurement must not replace a successful snapshot")
	}
	state.complete(claudeSubscriptionSnapshot{}, err)
	if state.refreshing || state.err == "" || !state.snapshot.readAt.Equal(snapshot.readAt) || !slices.Equal(state.snapshot.windows, snapshot.windows) {
		t.Fatalf("failed refresh should retain the most recent successful reading: %+v", state)
	}
	state.complete(snapshot, nil)
	if state.err != "" {
		t.Fatal("a successful refresh should clear the error")
	}
}

func TestClaudeSubscriptionReadsCreditsWithoutQuotaWindows(t *testing.T) {
	data := []byte(`[{"type":"assistant","usage_report":{"rate_limits":{"limits":[],"extra_usage":{
	  "is_enabled":true,"monthly_limit":12500,"used_credits":725,"utilization":5.8,"currency":"usd"
	}}}}]`)
	snapshot, err := parseClaudeSubscription(data)
	if err != nil || snapshot.credits == nil || len(snapshot.windows) != 0 {
		t.Fatalf("could not read subscription credits: %+v %v", snapshot, err)
	}
	snapshot.plan = "Enterprise"
	snapshot.readAt = time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	reset := time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)
	want := "Usage credits · $7.25 / $125.00 spent · 6% used · Expected reset " + reset.Local().Format("Jan 2, 2006 15:04")
	if label := claudeSubscriptionCreditsLabel(snapshot, snapshot.readAt); label != want {
		t.Fatalf("credits label = %q, want %q", label, want)
	}
}

func TestClaudeSubscriptionPrefersReportedCreditsReset(t *testing.T) {
	data := []byte(`[{"type":"assistant","usage_report":{"rate_limits":{"extra_usage":{
	  "is_enabled":true,"monthly_limit":10000,"used_credits":0,"currency":"USD","resets_at":"2026-12-20T12:00:00Z"
	}}}}]`)
	snapshot, err := parseClaudeSubscription(data)
	if err != nil || snapshot.credits == nil {
		t.Fatalf("could not read a credits-only report: %+v %v", snapshot, err)
	}
	snapshot.plan = "Enterprise"
	snapshot.readAt = time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	reset := time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)
	want := "Usage credits · $0.00 / $100.00 spent · 0% used · Resets " + reset.Local().Format("Jan 2, 2006 15:04")
	if label := claudeSubscriptionCreditsLabel(snapshot, snapshot.readAt); label != want {
		t.Fatalf("credits label = %q, want %q", label, want)
	}
}

func TestClaudeSubscriptionOutputLimit(t *testing.T) {
	var output claudeUsageOutput
	if _, err := output.Write(make([]byte, claudeUsageOutputLimit)); err != nil {
		t.Fatal(err)
	}
	if _, err := output.Write([]byte("x")); err == nil {
		t.Fatal("usage command output needs a size limit")
	}
}

func TestClaudeSubscriptionRefreshErrorIsSanitized(t *testing.T) {
	_, err := parseClaudeSubscription([]byte(`[{"type":"result","is_error":true,"result":"synthetic-secret"}]`))
	if err == nil || err.Error() != "Claude Code could not read the subscription quota." {
		t.Fatalf("unexpected usage failure: %v", err)
	}
}

func TestClaudeSubscriptionRequiresClaudeLogin(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "claude")
	script := `#!/bin/sh
test "$4" = auth || exit 2
printf '%s\n' '{"loggedIn":false,"authMethod":"none"}'
exit 1
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	_, err := runClaudeSubscription(context.Background(), binary)
	if err == nil || err.Error() != "Sign in to Claude Code with a Claude subscription to see its usage." {
		t.Fatalf("unexpected result for an unauthenticated CLI: %v", err)
	}
}
