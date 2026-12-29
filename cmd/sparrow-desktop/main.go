package main

import (
	"context"
	"log"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/app/views/shell"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/settings"
	"github.com/sparrow-agent/sparrow/core/shellenv"
)

func main() {
	// 1. Merge user login shell PATH so bash tool can invoke git/go/node when launched from Finder.
	envRes := shellenv.Apply(context.Background(), shellenv.ProbeOptions{})
	if envRes.Warning != "" {
		log.Printf("shellenv warning: %s", envRes.Warning)
	}

	// 2. Initialize shared stores (~/.sparrow/ or $SPARROW_HOME).
	sessionStore, err := session.DefaultStore()
	if err != nil {
		log.Fatal(err)
	}
	cfgPath := config.DefaultPath()
	cfgStore := config.NewStore(cfgPath)
	loaded, err := cfgStore.Load()
	if err != nil {
		log.Printf("config load warning: %v", err)
	}
	credMgr := config.NewCredentialManager(config.DefaultCredentialsPath())
	trustMgr, err := trust.NewManager(trust.DefaultPath())
	if err != nil {
		log.Fatal(err)
	}

	settingsSvc, err := settings.NewService(settings.Options{
		ConfigStore: cfgStore,
		Credentials: credMgr,
		TrustMgr:    trustMgr,
	})
	if err != nil {
		log.Fatal(err)
	}
	catalog := settingsSvc.Catalog()

	// 3. Initialize core/runner and core/projects.
	mgr, err := runner.NewManager(runner.Options{
		SessionStore: sessionStore,
		ConfigStore:  cfgStore,
		Catalog:      catalog,
		Credentials:  credMgr,
		TrustManager: trustMgr,
	})
	if err != nil {
		log.Fatal(err)
	}
	unsubCatalog := settingsSvc.Subscribe(func(ev settings.ChangeEvent) {
		mgr.UpdateCatalogAtRevision(ev.Snapshot.Catalog, ev.Snapshot.Revision)
	})
	defer unsubCatalog()

	registryPath := ""
	if cfgPath != "" {
		registryPath = filepath.Join(filepath.Dir(cfgPath), "desktop-projects.json")
	}
	projSvc, err := projects.NewService(sessionStore, registryPath)
	if err != nil {
		log.Fatal(err)
	}

	// 4. Launch native window (1440×900, min 800×600, unified macOS title bar) and app menu.
	mygo.App.WhenReady(func() {
		var win *mygo.Window
		var cmds shell.Commands
		mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
			{Role: mygo.RoleAppMenu},
			{
				Label: "文件",
				Submenu: []*mygo.MenuItem{
					{
						Label:       "新建会话",
						Accelerator: "CmdOrCtrl+N",
						Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
							if cmds.OnNewSession != nil {
								cmds.OnNewSession()
							}
						},
					},
					{
						Label:       "搜索会话…",
						Accelerator: "CmdOrCtrl+K",
						Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
							if cmds.OnOpenSearch != nil {
								cmds.OnOpenSearch()
							}
						},
					},
					{
						Label: "导出会话…",
						Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
							if cmds.OnOpenExport != nil {
								cmds.OnOpenExport()
							}
						},
					},
					mygo.Separator(),
					{
						Label:       "设置…",
						Accelerator: "CmdOrCtrl+,",
						Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
							if cmds.OnOpenSettings != nil {
								cmds.OnOpenSettings()
							}
						},
					},
					mygo.Separator(),
					{Role: mygo.RoleClose},
				},
			},
			{Role: mygo.RoleEditMenu},
			{
				Label: "显示",
				Submenu: []*mygo.MenuItem{
					{
						Label:       "切换侧栏",
						Accelerator: "CmdOrCtrl+Alt+S",
						Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
							if cmds.OnToggleSidebar != nil {
								cmds.OnToggleSidebar()
							}
						},
					},
					{
						Label: "切换会话详情",
						Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
							if cmds.OnToggleInspector != nil {
								cmds.OnToggleInspector()
							}
						},
					},
					mygo.Separator(),
					{Role: mygo.RoleToggleFullScreen},
				},
			},
			{Role: mygo.RoleWindowMenu},
			{
				Label: "帮助",
				Submenu: []*mygo.MenuItem{
					{
						Label: "环境诊断…",
						Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
							if cmds.OnOpenDiagnostics != nil {
								cmds.OnOpenDiagnostics()
							}
						},
					},
				},
			},
		}))

		win = mygo.NewWindow(mygo.WindowOptions{
			Title:          "Sparrow",
			Width:          1440,
			Height:         900,
			MinWidth:       800,
			MinHeight:      600,
			TitleBarStyle:  mygo.TitleBarHiddenInset,
			TitleBarHeight: 46,
			StateKey:       "sparrow-main",
			Content: ui.View(shell.ViewWithCommands(
				func() *mygo.Window { return win },
				mgr, projSvc, loaded.Config, catalog, settingsSvc, envRes,
				func(c shell.Commands) { cmds = c },
			)),
		})
	})

	runErr := mygo.App.Run()

	// 5. Graceful shutdown: abort active runs and pending approvals.
	closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := mgr.Close(closeCtx); err != nil {
		log.Printf("runner close warning: %v", err)
	}
	if runErr != nil {
		log.Fatal(runErr)
	}
}
