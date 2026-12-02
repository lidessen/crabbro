package main

import (
	"context"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/lidessen/crabbro/pkg/api"
)

func TestRequestsEmptyProxyAddress(t *testing.T) {
	for _, tc := range []struct {
		name, addr, want string
	}{
		{"default", "", "export HTTP_PROXY=http://127.0.0.1:23880"},
		{"explicit", "localhost:8080", "export HTTP_PROXY=http://localhost:8080"},
		{"ipv6", "[::1]:45678", "export HTTP_PROXY=http://[::1]:45678"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp(nil, context.Background())
			a.st = store{conn: connConnected, status: api.DaemonStatus{ProxyAddr: tc.addr}}
			a.page = pageRequests
			tt := ui.NewTester(a.view, 860, 540)
			tt.Frame()
			if !tt.HasText(tc.want) {
				t.Errorf("missing proxy command %q", tc.want)
			}
		})
	}
}
