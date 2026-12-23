package main

import (
	"reflect"
	"testing"

	"github.com/lidessen/crabbro/internal/shared"
)

func TestDaemonStartArgsGatewayFlags(t *testing.T) {
	cfg := &clientConfig{UDS: "/tmp/crabbro-test.sock", TCP: "127.0.0.1:23882"}
	argv, err := daemonStartArgs(cfg, []string{
		"--gateway-addr", "0.0.0.0:23881",
		"--gateway-token", "lan-token",
		"--gateway-trusted-proxies", "127.0.0.1/32, 10.0.0.0/8",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"--proxy-addr", shared.DefaultProxyAddr,
		"--uds-path", cfg.UDS,
		"--tcp-addr", cfg.TCP,
		"--gateway-addr", "0.0.0.0:23881",
		"--gateway-token", "lan-token",
		"--gateway-trusted-proxies", "127.0.0.1/32, 10.0.0.0/8",
	}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv = %v, want %v", argv, want)
	}
}

func TestDaemonStartArgsDefaults(t *testing.T) {
	cfg := &clientConfig{UDS: "/tmp/crabbro-test.sock", TCP: "127.0.0.1:23882"}
	argv, err := daemonStartArgs(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range argv {
		if arg == "--gateway-addr" || arg == "--gateway-token" || arg == "--gateway-trusted-proxies" {
			t.Fatalf("unexpected default gateway flag in %v", argv)
		}
	}
}
