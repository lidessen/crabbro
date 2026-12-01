package main

import (
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestResolveMITMStartup(t *testing.T) {
	dir := t.TempDir()
	const config = "version: 1\nenabled: true\nallow: [api.anthropic.com]\ndeny: [private.example]\n"
	if err := os.WriteFile(filepath.Join(dir, "mitm.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		args    []string
		enabled bool
		allow   []string
		deny    []string
	}{
		{"desktop startup", nil, true, []string{"api.anthropic.com"}, []string{"private.example"}},
		{"explicit disable", []string{"--mitm=false"}, false, []string{"api.anthropic.com"}, []string{"private.example"}},
		{"replace lists", []string{"--mitm-allow=local.example, other.example", "--mitm-deny="}, true, []string{"local.example", "other.example"}, nil},
		{"empty allow", []string{"--mitm-allow="}, true, nil, []string{"private.example"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := flag.NewFlagSet(tc.name, flag.ContinueOnError)
			enabled := flags.Bool("mitm", false, "")
			allow := flags.String("mitm-allow", "", "")
			deny := flags.String("mitm-deny", "", "")
			if err := flags.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			got, err := resolveMITMStartup(flags, dir, *enabled, *allow, *deny)
			if err != nil || got.Enabled != tc.enabled || !reflect.DeepEqual(got.Allow, tc.allow) || !reflect.DeepEqual(got.Deny, tc.deny) {
				t.Fatalf("unexpected startup policy: %+v, %v", got, err)
			}
		})
	}
}
