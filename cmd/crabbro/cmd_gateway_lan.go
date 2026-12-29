package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	gwconfig "github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/shared"
)

const gatewayLANUsage = `usage: crabbro gateway lan <on|off|status> [options]

Subcommands:
  on  [--addr 0.0.0.0:23881 | --port 23881] [--trusted-proxies ...]
      Bind the gateway to LAN immediately and save to ~/.crabbro/gateway/server.yaml.
      Requires at least one enabled gateway token or ~/.crabbro/gateway.token.
  off
      Revert the gateway to loopback-only (127.0.0.1:23881) and save to server.yaml.
  status
      Show the live gateway listener address and persisted server.yaml setting.`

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

	var tp []string
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "trusted-proxies" {
			tp = splitTrustedProxies(*trustedProxies)
			if tp == nil {
				tp = []string{}
			}
		}
	})

	payload, err := json.Marshal(struct {
		ListenAddr     string   `json:"listenAddr"`
		TrustedProxies []string `json:"trustedProxies,omitempty"`
		Restart        bool     `json:"restart"`
		Persist        bool     `json:"persist"`
	}{
		ListenAddr:     listenAddr,
		TrustedProxies: tp,
		Restart:        true,
		Persist:        true,
	})
	if err != nil {
		return err
	}
	raw, err := gatewayFetch(cfg, http.MethodPost, "/v1/gateway/start", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	if *asJSON {
		fmt.Println(string(raw))
		return nil
	}
	var st shared.GatewayStatusResponse
	if json.Unmarshal(raw, &st) != nil {
		fmt.Println(string(raw))
		return nil
	}
	if enable {
		fmt.Printf("LAN exposure enabled and saved to ~/.crabbro/gateway/%s (listening on %s)\n", gwconfig.ServerConfigFile, st.ListenAddr)
	} else {
		fmt.Printf("LAN exposure disabled and saved to ~/.crabbro/gateway/%s (listening on %s)\n", gwconfig.ServerConfigFile, st.ListenAddr)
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

	gwRoot := filepath.Join(filepath.Dir(expandPath(cfg.UDS)), "gateway")
	saved, exists, loadErr := gwconfig.LoadServerConfig(gwRoot)
	liveLAN := st.Enabled && !isLoopbackAddrString(st.ListenAddr)
	savedAddr := ""
	if exists {
		savedAddr = saved.ListenAddr
	}
	if *asJSON {
		out := map[string]any{
			"enabled":        st.Enabled,
			"listenAddr":     st.ListenAddr,
			"lanActive":      liveLAN,
			"persisted":      exists,
			"savedAddr":      savedAddr,
			"trustedProxies": saved.TrustedProxies,
		}
		if loadErr != nil {
			out["configError"] = loadErr.Error()
		}
		return json.NewEncoder(os.Stdout).Encode(out)
	}
	fmt.Printf("live_addr=%s lan_active=%t\n", st.ListenAddr, liveLAN)
	if loadErr != nil {
		fmt.Printf("saved_config=error (%v)\n", loadErr)
	} else if exists {
		fmt.Printf("saved_addr=%s (%s)\n", saved.ListenAddr, filepath.Join(gwRoot, gwconfig.ServerConfigFile))
	} else {
		fmt.Printf("saved_addr=<default %s> (no %s)\n", shared.DefaultGatewayAddr, gwconfig.ServerConfigFile)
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
