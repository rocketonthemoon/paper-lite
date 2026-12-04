package main

import (
	"fmt"
	"path/filepath"
	goRuntime "runtime"

	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/menu/keys"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

func buildDesktopMenu(d *DesktopApp) *menu.Menu {
	appMenu := menu.NewMenu()
	if goRuntime.GOOS == "darwin" {
		appMenu.Append(menu.AppMenu())
	}

	fileMenu := appMenu.AddSubmenu("File")
	fileMenu.AddText("New Project…", keys.CmdOrCtrl("n"), func(_ *menu.CallbackData) {
		d.emitEvent("desktop:new-project")
	})
	fileMenu.AddText("Projects Dashboard", keys.CmdOrCtrl("o"), func(_ *menu.CallbackData) {
		d.emitEvent("desktop:open-dashboard")
	})
	fileMenu.AddSeparator()
	fileMenu.AddText("Choose Workspace Folder…", keys.Combo("o", keys.CmdOrCtrlKey, keys.ShiftKey), func(_ *menu.CallbackData) {
		d.emitEvent("desktop:open-workspace-picker")
	})
	fileMenu.AddText("Open Workspace Folder", nil, func(_ *menu.CallbackData) {
		if err := d.OpenDataFolder(); err != nil {
			d.emitToast(fmt.Sprintf("Could not open workspace folder: %v", err))
		}
	})
	fileMenu.AddSeparator()
	fileMenu.AddText("Export Project ZIP (HTML)…", nil, func(_ *menu.CallbackData) {
		d.triggerZipExport("html")
	})
	fileMenu.AddText("Export Project ZIP (JSX)…", nil, func(_ *menu.CallbackData) {
		d.triggerZipExport("jsx")
	})
	fileMenu.AddSeparator()
	fileMenu.AddText("Settings…", keys.CmdOrCtrl(","), func(_ *menu.CallbackData) {
		d.emitEvent("desktop:open-settings")
	})
	if goRuntime.GOOS != "darwin" {
		fileMenu.AddSeparator()
		fileMenu.AddText("Quit", keys.CmdOrCtrl("q"), func(_ *menu.CallbackData) {
			d.mu.Lock()
			ctx := d.ctx
			d.mu.Unlock()
			if ctx != nil {
				runtime.Quit(ctx)
			}
		})
	}

	appMenu.Append(menu.EditMenu())

	toolsMenu := appMenu.AddSubmenu("MCP & Tools")
	toolsMenu.AddText("Copy MCP Add Command", nil, func(_ *menu.CallbackData) {
		if _, err := d.CopyMCPCommand(); err != nil {
			d.emitToast(fmt.Sprintf("Could not copy MCP command: %v", err))
			return
		}
		d.emitToast("Copied MCP command")
	})
	toolsMenu.AddText("Open Studio in Browser", nil, func(_ *menu.CallbackData) {
		d.mu.Lock()
		ctx := d.ctx
		d.mu.Unlock()
		info := d.GetServerInfo()
		if ctx != nil && info.PublicURL != "" {
			runtime.BrowserOpenURL(ctx, info.PublicURL)
		}
	})
	toolsMenu.AddSeparator()
	toolsMenu.AddText("Check Headless Chrome", nil, func(_ *menu.CallbackData) {
		status := d.DetectChromeStatus()
		if status.Available {
			d.emitToast("Chrome detected: " + filepath.Base(status.Path))
		} else {
			d.emitToast("Chrome/Chromium not found — install Chrome or set CHROME_PATH for screenshots")
		}
	})

	return appMenu
}

func (d *DesktopApp) triggerZipExport(format string) {
	go func() {
		pid := d.CurrentProjectID()
		if pid == "" {
			d.emitToast("Open a project before exporting")
			return
		}
		saved, err := d.SaveZipExport(pid, format)
		if err != nil {
			d.emitToast(fmt.Sprintf("Export failed: %v", err))
			return
		}
		if saved != "" {
			d.emitToast("Saved " + filepath.Base(saved))
		}
	}()
}
