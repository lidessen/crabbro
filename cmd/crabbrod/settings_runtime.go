package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/mitm"
	"github.com/lidessen/crabbro/internal/settings"
	"github.com/lidessen/crabbro/internal/shared"
)

type daemonFlagValues struct {
	proxyAddr             string
	tcpAddr               string
	ringSize              int
	historyPath           string
	historyRetention      time.Duration
	historyMaxRows        int
	mitmEnabled           bool
	mitmAllow             string
	mitmDeny              string
	gatewayAddr           string
	gatewayToken          string
	gatewayTokenFile      string
	gatewayTrustedProxies string
	gatewayNoAuthCIDRs    string
	gatewayCapture        string
	gatewayMaxBody        int64
	gatewayUsageRetention time.Duration
}

type daemonStartup struct {
	Loaded            settings.Loaded
	FlagOverrides     map[string]any
	Resolved          settings.Resolved
	HistoryPath       string
	GatewayToken      string
	GatewayTokenSaved bool
}

func resolveDaemonStartup(flags *flag.FlagSet, homeDir string, fv daemonFlagValues) (daemonStartup, error) {
	plaintextToken := false
	if flags != nil {
		flags.Visit(func(f *flag.Flag) {
			if f.Name == "gateway-token" {
				plaintextToken = true
			}
		})
	}
	if plaintextToken || strings.TrimSpace(fv.gatewayToken) != "" {
		return daemonStartup{}, plaintextGatewayTokenError()
	}

	loaded, err := settings.Load(homeDir)
	if err != nil {
		return daemonStartup{}, err
	}

	overrides := map[string]any{}
	var historyCustomPath string
	tokenFileExplicit := false

	if flags != nil {
		flags.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "proxy-addr":
				overrides[settings.KeyProxyAddr] = strings.TrimSpace(fv.proxyAddr)
			case "tcp-addr":
				overrides[settings.KeyAPITCPAddr] = strings.TrimSpace(fv.tcpAddr)
			case "ring-buffer-size":
				overrides[settings.KeyRingBufferSize] = fv.ringSize
			case "history":
				switch strings.ToLower(strings.TrimSpace(fv.historyPath)) {
				case "off", "none", "disabled":
					overrides[settings.KeyHistoryEnabled] = false
				default:
					overrides[settings.KeyHistoryEnabled] = true
					historyCustomPath = strings.TrimSpace(fv.historyPath)
				}
			case "history-retention":
				overrides[settings.KeyHistoryRetention] = fv.historyRetention
			case "history-max-rows":
				overrides[settings.KeyHistoryMaxRows] = fv.historyMaxRows
			case "mitm":
				overrides[settings.KeyMITMEnabled] = fv.mitmEnabled
			case "mitm-allow":
				overrides[settings.KeyMITMAllow] = splitMITMFlags(fv.mitmAllow)
			case "mitm-deny":
				overrides[settings.KeyMITMDeny] = splitMITMFlags(fv.mitmDeny)
			case "gateway-addr":
				overrides[settings.KeyGatewayListenAddr] = strings.TrimSpace(fv.gatewayAddr)
			case "gateway-token-file":
				tokenFileExplicit = true
			case "gateway-trusted-proxies":
				overrides[settings.KeyGatewayTrustedProxies] = splitGatewayList(fv.gatewayTrustedProxies)
			case "gateway-no-auth-cidrs":
				overrides[settings.KeyGatewayNoAuthCIDRs] = splitGatewayList(fv.gatewayNoAuthCIDRs)
			case "gateway-capture":
				overrides[settings.KeyGatewayCaptureMode] = strings.TrimSpace(fv.gatewayCapture)
			case "gateway-max-request-body":
				overrides[settings.KeyGatewayMaxRequestBody] = fv.gatewayMaxBody
			case "gateway-usage-retention":
				overrides[settings.KeyGatewayUsageRetention] = fv.gatewayUsageRetention
			}
		})
	}

	resolved, err := settings.ResolveEnv(loaded, overrides, nil)
	if err != nil {
		return daemonStartup{}, err
	}

	histPath := ""
	if resolved.Values.HistoryEnabled {
		if historyCustomPath != "" {
			histPath = historyCustomPath
		} else {
			histPath = filepath.Join(homeDir, "history.db")
		}
	}

	gwToken := ""
	gwTokenFromFile := false
	if tokenFileExplicit {
		tok, err := loadGatewayTokenFile(fv.gatewayTokenFile)
		if err != nil {
			return daemonStartup{}, err
		}
		gwToken = tok
		gwTokenFromFile = true
	} else if env := strings.TrimSpace(os.Getenv("CRABBRO_GATEWAY_TOKEN")); env != "" {
		gwToken = env
	} else {
		tok, err := loadOptionalGatewayToken(filepath.Join(homeDir, gatewayTokenFile))
		if err != nil {
			return daemonStartup{}, err
		}
		gwToken = tok
		gwTokenFromFile = tok != ""
	}

	return daemonStartup{
		Loaded:            loaded,
		FlagOverrides:     overrides,
		Resolved:          resolved,
		HistoryPath:       histPath,
		GatewayToken:      gwToken,
		GatewayTokenSaved: gwTokenFromFile,
	}, nil
}

// settingsController owns live + persisted scalar settings for a running crabbrod.
type settingsController struct {
	mu            sync.Mutex
	homeDir       string
	flagOverrides map[string]any
	mitmHandler   *mitm.MITMHandler
	publishMITM   func()
	eventHub      *capture.EventHub
	gwCtrl        *gatewayController
}

func (s *settingsController) toAPIEntries(entries []settings.Entry) []shared.SettingEntry {
	out := make([]shared.SettingEntry, len(entries))
	for i, e := range entries {
		out[i] = shared.SettingEntry{
			Key:         e.Key,
			Type:        e.Type,
			ApplyMode:   e.ApplyMode,
			Description: e.Description,
			Value:       e.Value,
			Saved:       e.Saved,
			Default:     e.Default,
			Source:      e.Source,
		}
	}
	return out
}

func (s *settingsController) Get() (shared.SettingsResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	loaded, err := settings.Load(s.homeDir)
	if err != nil {
		return shared.SettingsResponse{}, err
	}
	res, err := settings.ResolveEnv(loaded, s.flagOverrides, nil)
	if err != nil {
		return shared.SettingsResponse{}, err
	}
	return shared.SettingsResponse{
		Path:     settings.Path(s.homeDir),
		Settings: s.toAPIEntries(res.Entries),
	}, nil
}

func (s *settingsController) Patch(ctx context.Context, patch map[string]any) (shared.SettingsPatchResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	loaded, err := settings.Load(s.homeDir)
	if err != nil {
		return shared.SettingsPatchResponse{}, err
	}
	nextDoc, touched, err := settings.ApplyPatch(loaded.File, patch)
	if err != nil {
		return shared.SettingsPatchResponse{}, err
	}

	// Build candidate flag overrides with live/gateway-reload touched keys cleared
	// so explicit runtime updates override process startup flags cleanly.
	nextOverrides := map[string]any{}
	for k, v := range s.flagOverrides {
		nextOverrides[k] = v
	}
	var mitmTouched, gwTouched, restartKeys []string
	for _, key := range touched {
		spec, _ := settings.LookupSpec(key)
		switch spec.ApplyMode {
		case settings.ApplyLive:
			delete(nextOverrides, key)
			mitmTouched = append(mitmTouched, key)
		case settings.ApplyGatewayReload:
			delete(nextOverrides, key)
			gwTouched = append(gwTouched, key)
		default:
			restartKeys = append(restartKeys, key)
		}
	}

	nextLoaded := loaded
	nextLoaded.File = nextDoc
	nextLoaded.FileExists = true
	nextRes, err := settings.ResolveEnv(nextLoaded, nextOverrides, nil)
	if err != nil {
		return shared.SettingsPatchResponse{}, err
	}
	nextVals := nextRes.Values

	var applied []string

	// Apply gateway-reload changes first so a failure (e.g. non-loopback without
	// auth token or port conflict) rolls back without touching MITM or disk.
	if len(gwTouched) > 0 && s.gwCtrl != nil {
		listenTouched := slices.Contains(gwTouched, settings.KeyGatewayListenAddr)
		if err := s.gwCtrl.ApplySettings(
			ctx,
			nextVals.GatewayListenAddr,
			nextVals.GatewayTrustedProxies,
			nextVals.GatewayNoAuthCIDRs,
			nextVals.GatewayCaptureMode,
			nextVals.GatewayMaxRequestBody,
			listenTouched,
		); err != nil {
			return shared.SettingsPatchResponse{}, err
		}
		applied = append(applied, gwTouched...)
	}

	// Apply live MITM changes.
	if len(mitmTouched) > 0 && s.mitmHandler != nil {
		wasEnabled := s.mitmHandler.Enabled()
		s.mitmHandler.SetEnabled(nextVals.MITMEnabled)
		s.mitmHandler.Matcher.SetAllow(nextVals.MITMAllow)
		s.mitmHandler.Matcher.SetDeny(nextVals.MITMDeny)
		if s.publishMITM != nil {
			s.publishMITM()
		}
		if s.eventHub != nil && wasEnabled != nextVals.MITMEnabled {
			evType := shared.EventMITMDisabled
			if nextVals.MITMEnabled {
				evType = shared.EventMITMEnabled
			}
			s.eventHub.Emit(&shared.Event{Type: evType, Timestamp: time.Now()})
		}
		applied = append(applied, mitmTouched...)
	}

	// Persist atomically to ~/.crabbro/config.yaml only after runtime changes succeeded.
	if _, err := settings.SaveFile(s.homeDir, nextDoc); err != nil {
		return shared.SettingsPatchResponse{}, fmt.Errorf("save %s: %w", settings.FileName, err)
	}
	s.flagOverrides = nextOverrides

	return shared.SettingsPatchResponse{
		Path:            settings.Path(s.homeDir),
		Settings:        s.toAPIEntries(nextRes.Entries),
		Applied:         applied,
		RestartRequired: restartKeys,
	}, nil
}

// PersistGatewayListener saves listenAddr and trustedProxies into config.yaml
// (invoked by POST /v1/gateway/start with persist=true).
func (s *settingsController) PersistGatewayListener(listenAddr string, trustedProxies []string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	loaded, err := settings.Load(s.homeDir)
	if err != nil {
		return err
	}
	patch := map[string]any{
		settings.KeyGatewayListenAddr: listenAddr,
	}
	if trustedProxies != nil {
		patch[settings.KeyGatewayTrustedProxies] = trustedProxies
	}
	nextDoc, _, err := settings.ApplyPatch(loaded.File, patch)
	if err != nil {
		return err
	}
	if _, err := settings.SaveFile(s.homeDir, nextDoc); err != nil {
		return err
	}
	delete(s.flagOverrides, settings.KeyGatewayListenAddr)
	if trustedProxies != nil {
		delete(s.flagOverrides, settings.KeyGatewayTrustedProxies)
	}
	return nil
}

// PersistMITM saves runtime MITM state into config.yaml (invoked by /v1/mitm/*).
func (s *settingsController) PersistMITM(enabled bool, allow, deny []string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	loaded, err := settings.Load(s.homeDir)
	if err != nil {
		return err
	}
	if allow == nil {
		allow = []string{}
	}
	if deny == nil {
		deny = []string{}
	}
	nextDoc, _, err := settings.ApplyPatch(loaded.File, map[string]any{
		settings.KeyMITMEnabled: enabled,
		settings.KeyMITMAllow:   allow,
		settings.KeyMITMDeny:    deny,
	})
	if err != nil {
		return err
	}
	if _, err := settings.SaveFile(s.homeDir, nextDoc); err != nil {
		return err
	}
	delete(s.flagOverrides, settings.KeyMITMEnabled)
	delete(s.flagOverrides, settings.KeyMITMAllow)
	delete(s.flagOverrides, settings.KeyMITMDeny)
	return nil
}

func isGatewayDisabledAddr(addr string) bool {
	s := strings.TrimSpace(addr)
	return strings.EqualFold(s, "off") || strings.EqualFold(s, "disabled")
}

func fileExistsRegular(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular()
}
