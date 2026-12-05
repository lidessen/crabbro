package main

import (
	"context"
	"embed"
	"flag"
	"github.com/egoist/mygo"
	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
)

//go:embed all:dist
var frontend embed.FS

func main() {
	uds := flag.String("uds-path", api.DefaultUDSPath, "control API Unix socket")
	tcp := flag.String("tcp-addr", api.DefaultTCPAddr, "control API TCP fallback")
	token := flag.String("api-token", "", "bearer token for TCP fallback")
	generate := flag.String("generate-ts", "", "write TypeScript bindings and exit")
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
	bridge := &Bridge{ctx: context.Background(), udsPath: *uds, client: client.New(client.Options{UDS: *uds, TCP: *tcp, Token: *token})}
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
	mygo.SetFrontend(sub)
	mygo.App.WhenReady(func() {
		w := mygo.NewWindow(mygo.WindowOptions{Title: "Crabbro", URL: "/", Width: 1280, Height: 820, MinWidth: 900, MinHeight: 580, TitleBarStyle: mygo.TitleBarHidden, TitleBarHeight: 42, TrafficLightPosition: &mygo.Point{X: 14, Y: 15}})
		w.OnClosed(func() { mygo.App.Quit() })
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
