package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
)

func TestDaemonMITMToggle(t *testing.T) {
	for _, tc := range []struct {
		label   string
		enabled bool
		path    string
	}{
		{"Enable HTTPS interception", false, "/v1/mitm/enable"},
		{"Disable HTTPS interception", true, "/v1/mitm/disable"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			requests := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					requests <- r.URL.Path
					w.WriteHeader(http.StatusNoContent)
					return
				}
				http.NotFound(w, r)
			}))
			defer server.Close()

			a := newAppForTest(store{
				conn: connConnected, mitmKnown: true,
				mitm: api.MITMStatusResponse{Enabled: tc.enabled},
			}, 1)
			a.c = client.New(client.Options{BaseURL: server.URL})
			a.setPage(pageDaemon)
			tester := ui.NewTester(a.view, 900, 900)
			tester.Frame()
			if err := tester.Click(tc.label); err != nil {
				t.Fatal(err)
			}
			select {
			case path := <-requests:
				if path != tc.path {
					t.Fatalf("POST path = %q, want %q", path, tc.path)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("toggle did not call the MITM endpoint")
			}
		})
	}
}
