package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/app/desktop"
	"github.com/sparrow-agent/sparrow/core/prefs"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/schedule"
	"github.com/sparrow-agent/sparrow/core/settings"
	"github.com/sparrow-agent/sparrow/core/shellenv"
)

func main() {
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	logs, drain := desktop.StartLogging()
	closeLogs := sync.OnceFunc(drain)
	log.Print("desktop start")
	updates := desktop.RegisterUpdater()
	var stop func()
	// App.Run marks an unconfirmed update before WhenReady. No service
	// failure may take the normal quit path, which would confirm the update.
	guard := mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) { guardStartup(e, os.Exit) })
	mygo.App.WhenReady(func() {
		go func() {
			opts, shutdown := initialize()
			if shutdown == nil {
				closeLogs()
				os.Exit(1)
			}
			updates.Prepare(versionInfo(), opts.Prefs)
			opts.Logs, opts.Updater = logs, updates
			mygo.App.WhenReady(func() {
				off := desktop.Start(opts)
				stop = func() { off(); shutdown() }
				mygo.App.WhenReady(func() { guard(); updates.Ready() })
			})
		}()
	})
	err := mygo.App.Run()
	if stop != nil {
		stop()
	}
	if err != nil {
		log.Print("desktop run failed")
	}
	closeLogs()
	if err != nil {
		os.Exit(1)
	}
}

func initialize() (desktop.Options, func()) {
	// 1. Merge user login shell PATH so bash tool can invoke git/go/node when launched from Finder.
	envRes := shellenv.Apply(context.Background(), shellenv.ProbeOptions{})
	if envRes.Warning != "" {
		log.Print("shell environment unavailable")
	}

	// 2. Initialize shared stores (~/.sparrow/ or $SPARROW_HOME).
	sessionStore, err := session.DefaultStore()
	if err != nil {
		log.Print("sessions initialization failed")
		return desktop.Options{}, nil
	}
	cfgPath := config.DefaultPath()
	cfgStore := config.NewStore(cfgPath)
	loaded, err := cfgStore.Load()
	if err != nil {
		log.Print("config load failed")
	}
	credMgr := config.NewCredentialManager(config.DefaultCredentialsPath())
	trustMgr, err := trust.NewManager(trust.DefaultPath())
	if err != nil {
		log.Print("trust initialization failed")
		return desktop.Options{}, nil
	}

	settingsSvc, err := settings.NewService(settings.Options{
		ConfigStore: cfgStore,
		Credentials: credMgr,
		TrustMgr:    trustMgr,
	})
	if err != nil {
		log.Print("settings initialization failed")
		return desktop.Options{}, nil
	}
	catalog := settingsSvc.Catalog()

	// 3. Initialize core/runner and core/projects.
	reviewDir := ""
	if cfgPath != "" {
		reviewDir = filepath.Join(filepath.Dir(cfgPath), "desktop-review")
	}
	mgr, err := runner.NewManager(runner.Options{
		ReviewDir:    reviewDir,
		Extensions:   settingsSvc,
		SessionStore: sessionStore,
		ConfigStore:  cfgStore,
		Catalog:      catalog,
		Credentials:  credMgr,
		TrustManager: trustMgr,
	})
	if err != nil {
		log.Print("runner initialization failed")
		return desktop.Options{}, nil
	}
	unsubCatalog := settingsSvc.Subscribe(func(ev settings.ChangeEvent) {
		mgr.UpdateCatalogAtRevision(ev.Snapshot.Catalog, ev.Snapshot.Revision)
	})

	registryPath, prefsPath := "", ""
	if cfgPath != "" {
		registryPath = filepath.Join(filepath.Dir(cfgPath), "desktop-projects.json")
		prefsPath = filepath.Join(filepath.Dir(cfgPath), "desktop-prefs.json")
	}
	projSvc, err := projects.NewService(sessionStore, registryPath)
	if err != nil {
		log.Print("projects initialization failed")
		return desktop.Options{}, nil
	}

	// 4. Restore desktop preferences before opening the first window.
	preferences, warn := prefs.NewService(prefsPath)
	var message string
	if warn != nil {
		message = "无法读取桌面偏好，已使用默认值。更改外观将重新写入偏好文件。"
		log.Print("preferences load failed")
	}
	jobs, err := schedule.Open(schedule.SessionExecutor(mgr))
	if err != nil {
		log.Print("schedule storage unavailable")
	}
	return desktop.Options{
		Schedules: jobs,
		Runner:    mgr, Projects: projSvc, Config: loaded.Config, Catalog: catalog,
		Settings: settingsSvc, Environment: envRes, Prefs: preferences, PrefsWarning: message,
	}, func() {
		defer unsubCatalog()
		if err := jobs.Close(); err != nil {
			log.Print("schedule shutdown failed")
		}
		// 5. Graceful shutdown: abort active runs and pending approvals.
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := mgr.Close(closeCtx); err != nil {
			log.Print("runner shutdown failed")
		}
	}
}

// endSession ignores PreventDefault and would emit OnQuit, proving an
// incomplete first launch. Exit without invoking the normal quit sequence.
func guardStartup(e *mygo.QuitEvent, exit func(int)) {
	if e.SessionEnding {
		exit(1)
		return
	}
	e.PreventDefault()
}
