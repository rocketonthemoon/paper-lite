package main

import (
	"log"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
)

func main() {
	desktopApp := NewDesktopApp(desktopStaticFS())

	err := wails.Run(&options.App{
		Title:     "Weft",
		Width:     1440,
		Height:    900,
		MinWidth:  960,
		MinHeight: 640,
		Menu:      buildDesktopMenu(desktopApp),
		AssetServer: &assetserver.Options{
			Assets:  desktopApp.AssetsFS(),
			Handler: desktopApp.Handler(),
		},
		BackgroundColour: &options.RGBA{R: 22, G: 22, B: 26, A: 255},
		OnStartup:        desktopApp.Startup,
		OnDomReady:       desktopApp.DomReady,
		OnShutdown:       desktopApp.Shutdown,
		Bind: []interface{}{
			desktopApp,
		},
		Mac: &mac.Options{
			TitleBar:             mac.TitleBarDefault(),
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
			About: &mac.AboutInfo{
				Title:   "Weft",
				Message: "Self-hosted HTML/CSS design canvas with a live MCP server",
			},
		},
	})
	if err != nil {
		log.Fatalf("[weft-desktop] %v", err)
	}
}
