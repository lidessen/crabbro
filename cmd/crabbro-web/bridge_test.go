package main

import (
	"context"
	"github.com/egoist/mygo"
	"github.com/lidessen/crabbro/pkg/client"
	"io/fs"
	"strings"
	"testing"
)

func TestOfflineSnapshot(t *testing.T) {
	b := &Bridge{ctx: context.Background(), client: client.New(client.Options{UDS: t.TempDir() + "/missing.sock"})}
	p, err := b.Snapshot()
	if err != nil || p.Connected || p.Error == "" {
		t.Fatalf("unexpected offline snapshot: %+v, %v", p, err)
	}
}
func TestEmbeddedFrontend(t *testing.T) {
	sub, err := fs.Sub(frontend, "dist")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.ReadFile(sub, "index.html"); err != nil {
		t.Fatal(err)
	}
	mygo.SetFrontend(sub)
}

func TestGeneratedBindingProtocol(t *testing.T) {
	mygo.Bind(&Bridge{ctx: context.Background(), client: client.New(client.Options{UDS: t.TempDir() + "/missing.sock"})})
	src, err := mygo.GenerateTypeScript()
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []string{`call("Bridge.Snapshot")`, `call("Bridge.GetRequest", id)`, `call("Bridge.SetRuleEnabled", id, enabled)`, `call("Bridge.ReplayRequest", id)`} {
		if !strings.Contains(string(src), call) {
			t.Errorf("missing generated call %s", call)
		}
	}
}
