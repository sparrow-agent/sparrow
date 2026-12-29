package main

import (
	"context"
	"log"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/app/desktop"
	settingsview "github.com/sparrow-agent/sparrow/app/views/settings"
	"github.com/sparrow-agent/sparrow/core/prefs"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/settings"
	"github.com/sparrow-agent/sparrow/core/shellenv"
)

func main() {
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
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

	registryPath, prefsPath := "", ""
	if cfgPath != "" {
		registryPath = filepath.Join(filepath.Dir(cfgPath), "desktop-projects.json")
		prefsPath = filepath.Join(filepath.Dir(cfgPath), "desktop-prefs.json")
	}
	projSvc, err := projects.NewService(sessionStore, registryPath)
	if err != nil {
		log.Fatal(err)
	}

	// 4. Restore desktop preferences before opening the first window.
	preferences, warn := prefs.NewService(prefsPath)
	var message string
	if warn != nil {
		message = "无法读取桌面偏好，已使用默认值。更改外观将重新写入偏好文件。"
		log.Print(message)
	}
	stop := desktop.Start(desktop.Options{
		Runner: mgr, Projects: projSvc, Config: loaded.Config, Catalog: catalog,
		Settings: settingsSvc, Environment: envRes, Prefs: preferences, PrefsWarning: message,
		Updater: desktop.UnavailableUpdater{Info: settingsview.VersionInfo{Version: mygo.App.Version()}},
	})
	defer stop()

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
