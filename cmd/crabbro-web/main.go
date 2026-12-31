package main

import (
	"context"
	"embed"
	"flag"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/egoist/mygo"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
)

//go:embed dist/index.html all:dist
var frontend embed.FS

func main() {
	if err := rejectPlaintextAPITokenFlag(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
	uds := flag.String("uds-path", shared.DefaultUDSPathForHome(), "control API Unix socket")
	tcp := flag.String("tcp-addr", api.DefaultTCPAddr, "control API TCP fallback")
	tokenFile := flag.String("api-token-file", "", "path to a mode-0600 file containing the bearer token for TCP fallback (default: CRABBRO_API_TOKEN or api.token next to the socket)")
	generate := flag.String("generate-ts", "", "write TypeScript bindings and exit")
	openView := flag.String("open-view", "", "open a workbench view, such as gateway/plans, offload, settings, or settings/plugins")
	flag.Parse()
	explicitTokenFile := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "api-token-file" {
			explicitTokenFile = true
		}
	})
	if *uds == "~" || strings.HasPrefix(*uds, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			*uds = filepath.Join(home, strings.TrimPrefix(*uds, "~/"))
		}
	}
	token, err := resolveWebAPITokenChecked(*uds, *tokenFile, explicitTokenFile, os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bridge := &Bridge{ctx: ctx, udsPath: *uds, client: client.New(client.Options{UDS: *uds, TCP: *tcp, Token: token})}
	mygo.Bind(bridge)
	if *generate != "" {
		if err := mygo.WriteTypeScript(*generate); err != nil {
			log.Fatal(err)
		}
		return
	}
	sub, err := fs.Sub(frontend, "dist")
	if err != nil {
		log.Fatal(err)
	}
	if err := validateFrontend(sub); err != nil {
		log.Fatal(err)
	}
	url := "/"
	if view := strings.TrimPrefix(*openView, "#"); view != "" {
		switch view {
		case "gateway", "gateway/overview", "gateway/plans", "gateway/routes", "gateway/usage", "gateway/credentials", "offload", "settings", "settings/plugins":
			url += "#" + view
		default:
			log.Fatal("Unknown workbench view")
		}
	}
	mygo.SetFrontend(sub)
	var secretValues []string
	if token != "" {
		secretValues = []string{token}
	}
	host := &desktopHost{bridge: bridge, secretValues: secretValues}
	bridge.launchCapture = host.openCaptureBrowserWindow
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		select {
		case <-signals:
			mygo.RunOnMain(host.quit)
		case <-ctx.Done():
		}
	}()
	go host.ensureDaemon()
	mygo.App.WhenReady(func() {
		w := mygo.NewWindow(mainWindowOptions(url))
		host.setup(w)
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
