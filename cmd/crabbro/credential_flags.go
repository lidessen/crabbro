package main

import (
	"fmt"
	"strings"
)

// rejectPlaintextFlag fails when args contain a credential flag whose value
// would be visible in the process argument list. replacement describes the
// safe alternative and never includes a secret value.
func rejectPlaintextFlag(args []string, name, replacement string) error {
	long := "--" + name
	short := "-" + name
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == long || arg == short || strings.HasPrefix(arg, long+"=") || strings.HasPrefix(arg, short+"=") {
			return usageError("usage.invalid_arguments",
				fmt.Sprintf("plaintext %s is rejected because credentials in argv are visible to other processes; use %s", long, replacement),
				"Use "+replacement+" instead.")
		}
	}
	return nil
}
