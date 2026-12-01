package main

import (
	"flag"
	"strings"

	"github.com/lidessen/crabbro/internal/mitm"
)

func resolveMITMStartup(flags *flag.FlagSet, stateDir string, enabled bool, allow, deny string) (mitm.StartupPolicy, error) {
	policy, err := mitm.LoadStartupPolicy(stateDir)
	if err != nil {
		return mitm.StartupPolicy{}, err
	}
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "mitm":
			policy.Enabled = enabled
		case "mitm-allow":
			policy.Allow = splitMITMFlags(allow)
		case "mitm-deny":
			policy.Deny = splitMITMFlags(deny)
		}
	})
	return policy, nil
}

func splitMITMFlags(value string) []string {
	var patterns []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			patterns = append(patterns, item)
		}
	}
	return patterns
}
