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
	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
)

//go:embed dist/index.html all:dist
var frontend embed.FS

func main() {
	uds := flag.String("uds-path", api.DefaultUDSPath, "control API Unix socket")
	tcp := flag.String("tcp-addr", api.DefaultTCPAddr, "control API TCP fallback")
	token := flag.String("api-token", "", "bearer token for TCP fallback")
	generate := flag.String("generate-ts", "", "write TypeScript bindings and exit")
	openView := flag.String("open-view", "", "open a workbench view, such as gateway/plans, offload, or settings")
	flag.Parse()
	if *uds == "~" || strings.HasPrefix(*uds, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			*uds = filepath.Join(home, strings.TrimPrefix(*uds, "~/"))
		}
	}
	if strings.TrimSpace(*token) == "" {
		data, _ := os.ReadFile(filepath.Join(filepath.Dir(*uds), "api.token"))
		*token = strings.TrimSpace(string(data))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bridge := &Bridge{ctx: ctx, udsPath: *uds, client: client.New(client.Options{UDS: *uds, TCP: *tcp, Token: *token})}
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
		case "gateway", "gateway/overview", "gateway/plans", "gateway/routes", "gateway/usage", "gateway/credentials", "offload", "settings":
			url += "#" + view
		default:
			log.Fatal("Unknown workbench view")
		}
	}
	mygo.SetFrontend(sub)
	host := &desktopHost{bridge: bridge}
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
		w := mygo.NewWindow(mygo.WindowOptions{Title: "Crabbro", URL: url, Width: 1280, Height: 820, MinWidth: 900, MinHeight: 580, TitleBarStyle: mygo.TitleBarHidden, TitleBarHeight: 42, TrafficLightPosition: &mygo.Point{X: 14, Y: 15}})
		host.setup(w)
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
