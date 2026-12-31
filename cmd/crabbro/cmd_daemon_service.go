package main

import (
	"bytes"
	"encoding/xml"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/lidessen/crabbro/internal/shared"
)

const defaultServiceLabel = "io.crabbro.daemon"

type serviceOptions struct {
	label  string
	path   string
	pretty bool
	json   bool
}

func serviceFlags(fs *flag.FlagSet, o *serviceOptions) {
	fs.StringVar(&o.label, "label", defaultServiceLabel, "LaunchAgent label")
	fs.StringVar(&o.path, "plist-path", "", "LaunchAgent plist path")
	fs.BoolVar(&o.pretty, "pretty", false, "Human-readable output instead of JSON")
	fs.BoolVar(&o.json, "json", false, "Output JSON (default; accepted for compatibility)")
}

func (o *serviceOptions) resolve() (string, error) {
	if o.label == "" || o.label == "." || o.label == ".." || strings.ContainsAny(o.label, "/\\\x00") {
		return "", fmt.Errorf("invalid service label %q", o.label)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if o.path == "" {
		o.path = filepath.Join(home, "Library", "LaunchAgents", o.label+".plist")
	} else {
		o.path = expandPath(o.path)
	}
	return home, nil
}

func renderServicePlist(label, bin, stdout, stderr string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\">\n<dict>\n")
	writeString := func(key, value string) error {
		fmt.Fprintf(&b, "  <key>%s</key><string>", key)
		if err := xml.EscapeText(&b, []byte(value)); err != nil {
			return err
		}
		b.WriteString("</string>\n")
		return nil
	}
	if err := writeString("Label", label); err != nil {
		return nil, err
	}
	b.WriteString("  <key>ProgramArguments</key><array><string>")
	if err := xml.EscapeText(&b, []byte(bin)); err != nil {
		return nil, err
	}
	b.WriteString("</string></array>\n  <key>RunAtLoad</key><true/>\n  <key>KeepAlive</key><true/>\n")
	if err := writeString("StandardOutPath", stdout); err != nil {
		return nil, err
	}
	if err := writeString("StandardErrorPath", stderr); err != nil {
		return nil, err
	}
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes(), nil
}

func serviceOutputTo(out io.Writer, result map[string]interface{}) error {
	// CLI output defaults to JSON; --json is accepted for explicit scripting.
	return writeJSONEnvelope(out, result)
}

func serviceOutputToOpts(out io.Writer, o serviceOptions, result map[string]interface{}) error {
	if !o.pretty {
		return serviceOutputTo(out, result)
	}
	keys := make([]string, 0, len(result))
	for key := range result {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := result[key]
		switch v := value.(type) {
		case nil:
			fmt.Fprintf(out, "%s=\n", key)
		case string:
			if strings.Contains(v, "\n") {
				fmt.Fprintf(out, "%s:\n%s", key, v)
				if !strings.HasSuffix(v, "\n") {
					fmt.Fprintln(out)
				}
			} else {
				fmt.Fprintf(out, "%s=%s\n", key, v)
			}
		default:
			fmt.Fprintf(out, "%s=%v\n", key, v)
		}
	}
	return nil
}

func serviceOutput(o serviceOptions, result map[string]interface{}) error {
	return serviceOutputToOpts(cmdStdout(), o, result)
}

func launchctl(args ...string) error {
	out, err := exec.CommandContext(rootCtx, "launchctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// launchctl print reports a missing service with exit status 113 (or 3 on
// older macOS versions). Other failures must remain visible to the caller.
func serviceLoaded(label string) (bool, error) {
	out, err := exec.CommandContext(rootCtx, "launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), label)).CombinedOutput()
	if err == nil {
		return true, nil
	}
	if exit, ok := err.(*exec.ExitError); ok && (exit.ExitCode() == 113 || exit.ExitCode() == 3) {
		return false, nil
	}
	return false, fmt.Errorf("launchctl print: %w: %s", err, strings.TrimSpace(string(out)))
}

func cmdDaemonInstallService(args []string) error {
	return cmdDaemonInstallServiceTo(args, cmdStdout())
}

func cmdDaemonInstallServiceTo(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("daemon install-service", flag.ContinueOnError)
	var o serviceOptions
	serviceFlags(fs, &o)
	bin := fs.String("bin", "", "Path to crabbrod")
	dry := fs.Bool("dry-run", false, "Render without writing or loading")
	fs.BoolVar(dry, "n", false, "Render without writing or loading (shorthand)")
	noLoad := fs.Bool("no-load", false, "Do not load the service")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "unexpected arguments: %v", fs.Args())
	}
	home, err := o.resolve()
	if err != nil {
		return err
	}
	if *bin == "" {
		*bin, err = findDaemonBin()
		if err != nil {
			return err
		}
	}
	*bin, err = filepath.Abs(expandPath(*bin))
	if err != nil {
		return err
	}
	logDir := shared.LaunchAgentLogDir(home)
	plist, err := renderServicePlist(o.label, *bin, filepath.Join(logDir, "crabbrod.log"), filepath.Join(logDir, "crabbrod.err.log"))
	if err != nil {
		return err
	}
	if *dry {
		return serviceOutputToOpts(out, o, map[string]interface{}{"label": o.label, "plistPath": o.path, "dryRun": true, "plist": string(plist)})
	}
	if !*noLoad && runtime.GOOS != "darwin" {
		return fmt.Errorf("loading a LaunchAgent requires macOS; use --no-load to write the plist")
	}
	if err := os.MkdirAll(filepath.Dir(o.path), 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(logDir, 0700); err != nil {
		return err
	}
	if err := shared.WriteFileAtomic(o.path, plist, 0600); err != nil {
		return err
	}
	if !*noLoad {
		loaded, err := serviceLoaded(o.label)
		if err != nil {
			return err
		}
		domain := fmt.Sprintf("gui/%d", os.Getuid())
		if loaded {
			if err := launchctl("bootout", domain+"/"+o.label); err != nil {
				return err
			}
		}
		if err := launchctl("bootstrap", domain, o.path); err != nil {
			return err
		}
	}
	var loaded *bool
	if !*noLoad {
		value := true
		loaded = &value
	}
	return serviceOutputToOpts(out, o, map[string]interface{}{"label": o.label, "plistPath": o.path, "installed": true, "loaded": loaded})
}

func cmdDaemonUninstallService(args []string) error {
	return cmdDaemonUninstallServiceTo(args, cmdStdout())
}

func validateDaemonUninstallPrecondition(o serviceOptions, noUnload bool) (bool, error) {
	if !noUnload {
		if runtime.GOOS != "darwin" {
			return false, fmt.Errorf("unloading a LaunchAgent requires macOS; use --no-unload to remove the plist")
		}
		loaded, err := serviceLoaded(o.label)
		if err != nil {
			return false, err
		}
		return loaded, nil
	}
	return false, nil
}

func cmdDaemonUninstallServiceTo(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("daemon uninstall-service", flag.ContinueOnError)
	var o serviceOptions
	serviceFlags(fs, &o)
	opts := addDestructiveFlags(fs)
	noUnload := fs.Bool("no-unload", false, "Do not unload the service")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "unexpected arguments: %v", fs.Args())
	}
	if _, err := o.resolve(); err != nil {
		return err
	}
	if o.json {
		opts.JSON = true
	}
	asJSON := isJSONOutput(opts.JSON)
	action := fmt.Sprintf("uninstall daemon service %q", o.label)
	if opts.DryRun {
		if _, err := validateDaemonUninstallPrecondition(o, *noUnload); err != nil {
			return err
		}
		if asJSON {
			return writeDryRunResult(out, true, "uninstall_service", o.path, action)
		}
		return serviceOutputToOpts(out, o, map[string]interface{}{"label": o.label, "plistPath": o.path, "dryRun": true})
	}
	if err := opts.requireConfirmation(action); err != nil {
		return err
	}
	loaded, err := validateDaemonUninstallPrecondition(o, *noUnload)
	if err != nil {
		return err
	}
	if !*noUnload && loaded {
		if err := launchctl("bootout", fmt.Sprintf("gui/%d/%s", os.Getuid(), o.label)); err != nil {
			return err
		}
	}
	if err := os.Remove(o.path); err != nil && !os.IsNotExist(err) {
		return err
	}
	if asJSON {
		return writeSuccessJSON(out, "uninstall_service", o.path, map[string]interface{}{"label": o.label, "plistPath": o.path, "uninstalled": true})
	}
	return serviceOutputToOpts(out, o, map[string]interface{}{"label": o.label, "plistPath": o.path, "uninstalled": true})
}

func cmdDaemonServiceStatus(args []string) (err error) {
	fs := flag.NewFlagSet("daemon service-status", flag.ContinueOnError)
	var o serviceOptions
	serviceFlags(fs, &o)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "unexpected arguments: %v", fs.Args())
	}
	if _, err = o.resolve(); err != nil {
		return err
	}
	_, err = os.Stat(o.path)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var loaded *bool
	if runtime.GOOS == "darwin" {
		value, err := serviceLoaded(o.label)
		if err != nil {
			return err
		}
		loaded = &value
	}
	return serviceOutput(o, map[string]interface{}{"label": o.label, "plistPath": o.path, "plistExists": exists, "loaded": loaded})
}
