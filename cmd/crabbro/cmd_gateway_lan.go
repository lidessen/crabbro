package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/lidessen/crabbro/internal/settings"
	"github.com/lidessen/crabbro/internal/shared"
)

const gatewayLANUsage = `usage: crabbro gateway lan <on|off|status> [options]

Subcommands:
  on  [--addr 0.0.0.0:23881 | --port 23881] [--trusted-proxies ...]
      Bind the gateway to LAN immediately and save to ~/.crabbro/config.yaml.
      Requires at least one enabled gateway token or ~/.crabbro/gateway.token.
  off
      Revert the gateway to loopback-only (127.0.0.1:23881) and save to config.yaml.
  status
      Show the live gateway listener address and persisted config.yaml setting.`

func gatewayLANCmd(cfg *clientConfig, args []string) error {
	if len(args) == 0 {
		return gatewayLANStatus(cfg, nil)
	}
	switch args[0] {
	case "help", "--help", "-h":
		fmt.Println(gatewayLANUsage)
		return nil
	case "status":
		return gatewayLANStatus(cfg, args[1:])
	case "on", "enable":
		return gatewayLANSwitch(cfg, args[1:], true)
	case "off", "disable":
		return gatewayLANSwitch(cfg, args[1:], false)
	default:
		return fmt.Errorf("unknown gateway lan subcommand %q\n%s", args[0], gatewayLANUsage)
	}
}

func gatewayLANSwitch(cfg *clientConfig, args []string, enable bool) error {
	verb := "off"
	defaultAddr := shared.DefaultGatewayAddr
	if enable {
		verb = "on"
		defaultAddr = "0.0.0.0:23881"
	}
	fs := flag.NewFlagSet("gateway lan "+verb, flag.ContinueOnError)
	addr := fs.String("addr", defaultAddr, "Gateway listen address")
	port := fs.Int("port", 0, "Override listen port (shortcut for 0.0.0.0:<port> or 127.0.0.1:<port>)")
	trustedProxies := fs.String("trusted-proxies", "", "Comma-separated trusted proxy IPs/CIDRs")
	asJSON := fs.Bool("json", false, "Emit raw JSON response")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	listenAddr := strings.TrimSpace(*addr)
	if *port > 0 {
		if *port > 65535 {
			return fmt.Errorf("invalid port %d", *port)
		}
		host := "127.0.0.1"
		if enable {
			host = "0.0.0.0"
		}
		listenAddr = net.JoinHostPort(host, strconv.Itoa(*port))
	}

	patch := map[string]any{
		settings.KeyGatewayListenAddr: listenAddr,
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "trusted-proxies" {
			tp := splitTrustedProxies(*trustedProxies)
			if tp == nil {
				tp = []string{}
			}
			patch[settings.KeyGatewayTrustedProxies] = tp
		}
	})

	resp, online, err := patchSettingsOnlineOrOffline(cfg, patch)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(resp)
	}
	if !online {
		fmt.Printf("Saved %s = %s to %s (daemon is not running)\n", settings.KeyGatewayListenAddr, listenAddr, resp.Path)
		return nil
	}
	if enable {
		fmt.Printf("LAN exposure enabled and saved to %s (listening on %s)\n", resp.Path, listenAddr)
	} else {
		fmt.Printf("LAN exposure disabled and saved to %s (listening on %s)\n", resp.Path, listenAddr)
	}
	return nil
}

func gatewayLANStatus(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("gateway lan status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit raw JSON response")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	raw, err := gatewayFetch(cfg, http.MethodGet, "/v1/gateway/status", nil)
	if err != nil {
		return err
	}
	var st shared.GatewayStatusResponse
	_ = json.Unmarshal(raw, &st)

	settingsResp, _, sErr := fetchSettingsOnlineOrOffline(cfg)
	var savedAddr, source string
	var trustedProxies any
	for _, e := range settingsResp.Settings {
		switch e.Key {
		case settings.KeyGatewayListenAddr:
			if e.Saved != nil {
				savedAddr = formatSettingValue(e.Saved)
			}
			source = e.Source
		case settings.KeyGatewayTrustedProxies:
			trustedProxies = e.Value
		}
	}

	liveLAN := st.Enabled && !isLoopbackAddrString(st.ListenAddr)
	if *asJSON {
		out := map[string]any{
			"enabled":        st.Enabled,
			"listenAddr":     st.ListenAddr,
			"lanActive":      liveLAN,
			"savedAddr":      savedAddr,
			"source":         source,
			"configPath":     settingsResp.Path,
			"trustedProxies": trustedProxies,
		}
		if sErr != nil {
			out["configError"] = sErr.Error()
		}
		return json.NewEncoder(os.Stdout).Encode(out)
	}
	fmt.Printf("live_addr=%s lan_active=%t\n", st.ListenAddr, liveLAN)
	if sErr != nil {
		fmt.Printf("saved_config=error (%v)\n", sErr)
	} else if savedAddr != "" {
		fmt.Printf("saved_addr=%s (source=%s path=%s)\n", savedAddr, source, settingsResp.Path)
	} else {
		fmt.Printf("saved_addr=<default %s> (path=%s)\n", shared.DefaultGatewayAddr, settingsResp.Path)
	}
	return nil
}

func isLoopbackAddrString(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		host = strings.TrimSpace(addr)
	}
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
