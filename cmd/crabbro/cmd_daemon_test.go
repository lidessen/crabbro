package main

import (
	"reflect"
	"testing"

	"github.com/lidessen/crabbro/internal/shared"
)

func TestDaemonStartArgsGatewayFlags(t *testing.T) {
	cfg := &clientConfig{UDS: "/tmp/crabbro-test.sock", TCP: "127.0.0.1:23882", TCPExplicit: true}
	argv, err := daemonStartArgs(cfg, []string{
		"--proxy-addr", shared.DefaultProxyAddr,
		"--gateway-addr", "0.0.0.0:23881",
		"--gateway-token", "lan-token",
		"--gateway-trusted-proxies", "127.0.0.1/32, 10.0.0.0/8",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"--uds-path", cfg.UDS,
		"--tcp-addr", cfg.TCP,
		"--gateway-addr", "0.0.0.0:23881",
		"--gateway-token", "lan-token",
		"--gateway-trusted-proxies", "127.0.0.1/32, 10.0.0.0/8",
		"--proxy-addr", shared.DefaultProxyAddr,
	}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv = %v, want %v", argv, want)
	}
}

func TestDaemonStartArgsDefaults(t *testing.T) {
	cfg := &clientConfig{UDS: "/tmp/crabbro-test.sock", TCP: shared.DefaultTCPAddr}
	argv, err := daemonStartArgs(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Default invocation must NOT forward --proxy-addr, --tcp-addr, or --gateway-*
	// so crabbrod honors ~/.crabbro/config.yaml cleanly.
	want := []string{"--uds-path", cfg.UDS}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv = %v, want %v", argv, want)
	}
}
