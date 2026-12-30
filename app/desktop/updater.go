package desktop

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	"github.com/egoist/mygo/ui"
	"golang.org/x/mod/semver"

	"github.com/sparrow-agent/sparrow"
	"github.com/sparrow-agent/sparrow/app/views/settings"
	"github.com/sparrow-agent/sparrow/core/prefs"
)

// UpdaterBridge is owned by the application. Views receive only display data.
// Preference IO runs on workers. Only the probe result is read by menus.
type UpdaterBridge interface {
	Enabled() bool
	Installed() bool
	Version() settings.VersionInfo
	MenuItem() *mygo.MenuItem
	CheckForUpdates()
	AutomaticChecks() bool
	SetAutomaticChecks(bool)
	AutomaticDownloads() bool
	SetAutomaticDownloads(bool) error
	IncludePrereleases() bool
	SetIncludePrereleases(bool) error
	LastCheck() time.Time
	AvailableVersion() string
	OnChange(func()) func()
}

type UnavailableUpdater struct{ Info settings.VersionInfo }

func (UnavailableUpdater) Enabled() bool                   { return false }
func (u UnavailableUpdater) Version() settings.VersionInfo { return u.Info }
func (UnavailableUpdater) MenuItem() *mygo.MenuItem {
	return &mygo.MenuItem{Label: "检查更新…", Disabled: true, ToolTip: "此构建未启用更新服务"}
}
func (UnavailableUpdater) CheckForUpdates()                 {}
func (UnavailableUpdater) AutomaticChecks() bool            { return false }
func (UnavailableUpdater) SetAutomaticChecks(bool)          {}
func (UnavailableUpdater) AutomaticDownloads() bool         { return false }
func (UnavailableUpdater) SetAutomaticDownloads(bool) error { return nil }
func (UnavailableUpdater) IncludePrereleases() bool         { return false }
func (UnavailableUpdater) SetIncludePrereleases(bool) error { return nil }
func (UnavailableUpdater) LastCheck() time.Time             { return time.Time{} }
func (UnavailableUpdater) AvailableVersion() string         { return "" }
func (UnavailableUpdater) OnChange(func()) func()           { return func() {} }

func (UnavailableUpdater) Installed() bool { return false }

type nativeUpdater struct {
	info      settings.VersionInfo
	prefs     *prefs.Service
	enabled   bool
	installed atomic.Bool
	gate      updateGate
	ready     chan struct{}
	downloads downloadSettings
}

func includeBeta(version string, override *bool) bool {
	if override != nil {
		return *override
	}
	return semver.Prerelease("v"+strings.TrimPrefix(version, "v")) != ""
}

// RegisterUpdater installs the plugin before Run. The feed waits for
// successful initialization and restoration of the user's channel.
func RegisterUpdater() *nativeUpdater {
	u := &nativeUpdater{ready: make(chan struct{})}
	u.downloads = downloadSettings{read: updater.AutomaticDownloads, write: updater.SetAutomaticDownloads, stored: downloadsStored}
	u.gate.beforeCheck = u.commitDownloads
	repo, base := sparrow.UpdateLocation()
	mygo.Updater.SetSource(&updateFeed{gate: &u.gate, ready: u.ready, github: repo, base: base, client: feedClient()})
	mygo.Use(updater.New(updater.Options{Language: "zh-Hans", Interval: 24 * time.Hour, ErrorDetail: updateError}))
	updater.OnInstalled(func() { u.installed.Store(true); log.Print("update installed") })
	return u
}

// Prepare performs the writable-location probe on the initialization worker.
func (u *nativeUpdater) Prepare(info settings.VersionInfo, p *prefs.Service) {
	u.info, u.prefs, u.enabled = info, p, mygo.Updater.Enabled()
	mygo.Updater.SetPrereleases(includeBeta(info.Version, p.Get().IncludePrereleases))
}

func (u *nativeUpdater) Ready() { close(u.ready) }

func updateError(err error) string {
	if errors.Is(err, errDownloadPreference) {
		return "无法保存自动安装偏好，请检查设置目录权限后重试。"
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "not signed") || strings.Contains(msg, "signature") {
		log.Print("update verification failed")
		return "更新签名验证失败，已保留当前版本。请稍后重试。"
	}
	log.Print("update check failed")
	if strings.Contains(msg, "checking for updates") && (strings.Contains(msg, "404 not found") || strings.Contains(msg, "no release is published")) {
		if !mygo.Updater.Prereleases() {
			return "暂无可用的稳定版更新清单。可在设置中接收 Beta 版本，或稍后重试。"
		}
		return "暂无可用的更新清单，请稍后重试。"
	}
	return "无法完成更新，请检查网络连接和安装目录权限后重试。"
}
func (u *nativeUpdater) Enabled() bool                 { return u.enabled }
func (u *nativeUpdater) Version() settings.VersionInfo { return u.info }
func (u *nativeUpdater) MenuItem() *mygo.MenuItem {
	item := updater.MenuItem()
	item.Disabled = !u.enabled
	if !u.enabled {
		item.ToolTip = "更新不可用，请将打包应用复制到可写的应用目录"
	}
	return item
}
func (u *nativeUpdater) CheckForUpdates() {
	if u.enabled {
		updater.CheckForUpdates()
	}
}
func (u *nativeUpdater) AutomaticChecks() bool      { return updater.AutomaticChecks() }
func (u *nativeUpdater) SetAutomaticChecks(on bool) { updater.SetAutomaticChecks(on) }

// Closing a native window cancels its context before the worker necessarily
// commits the last checkbox response. Journal a later settings edit until the
// next Manifest: the plugin serializes sessions, so that worker has then
// returned, and the next one hasn't sampled the checkbox yet.
type downloadSettings struct {
	read   func() bool
	write  func(bool)
	stored func(bool) bool
}

func (u *nativeUpdater) AutomaticDownloads() bool {
	if pending := u.prefs.Get().PendingDownloads; pending != nil {
		return *pending
	}
	return u.downloads.read()
}

func (u *nativeUpdater) SetAutomaticDownloads(on bool) error {
	return u.gate.edit(func() error {
		if err := u.prefs.Update(func(p *prefs.Preferences) { p.PendingDownloads = &on }); err != nil {
			return err
		}
		u.downloads.write(on)
		return nil
	})
}

// The MyGo setter has no error result. Keep the journal on a failed write
// rather than letting a stale opt-in survive the next process restart.
func downloadsStored(on bool) bool {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return false
	}
	data, err := os.ReadFile(filepath.Join(dir, "updater.json"))
	var st struct {
		AutomaticDownloads bool `json:"automaticDownloads"`
	}
	return err == nil && json.Unmarshal(data, &st) == nil && st.AutomaticDownloads == on
}

var errDownloadPreference = errors.New("update preference not persisted")

func (u *nativeUpdater) commitDownloads() error {
	pending := u.prefs.Get().PendingDownloads
	if pending == nil {
		return nil
	}
	u.downloads.write(*pending)
	if !u.downloads.stored(*pending) {
		return errDownloadPreference
	}
	if err := u.prefs.Update(func(p *prefs.Preferences) { p.PendingDownloads = nil }); err != nil {
		return errDownloadPreference
	}
	return nil
}

func (u *nativeUpdater) IncludePrereleases() bool { return mygo.Updater.Prereleases() }
func (u *nativeUpdater) SetIncludePrereleases(on bool) error {
	return u.gate.edit(func() error {
		if err := u.prefs.Update(func(p *prefs.Preferences) { p.IncludePrereleases = &on }); err != nil {
			return err
		}
		mygo.Updater.SetPrereleases(on)
		return nil
	})
}
func (u *nativeUpdater) LastCheck() time.Time     { return updater.LastCheck() }
func (u *nativeUpdater) AvailableVersion() string { return updater.AvailableVersion() }
func (u *nativeUpdater) Installed() bool          { return u.installed.Load() }
func (u *nativeUpdater) OnChange(fn func()) func() {
	off := updater.OnChange(fn)
	installed := updater.OnInstalled(fn)
	return func() { off(); installed() }
}

func (d *desktop) updateControls(e *editor) *settings.UpdateControls {
	u := d.opts.Updater
	c := &settings.UpdateControls{
		Enabled: u.Enabled(), Check: u.CheckForUpdates, Ready: ui.NewSignal(false),
		Checks: ui.NewSignal(false), Downloads: ui.NewSignal(false),
		Beta: ui.NewSignal(false), Status: ui.NewSignal(""),
	}
	if !c.Enabled {
		return c
	}

	// A preference write or a newer notification invalidates older reads.
	var generation int
	refresh := func() {
		generation++
		id := generation
		go func() {
			checks, downloads, beta := u.AutomaticChecks(), u.AutomaticDownloads(), u.IncludePrereleases()
			label := "尚未成功检查更新"
			if t := u.LastCheck(); !t.IsZero() {
				label = "上次成功检查 " + t.Local().Format("2006-01-02 15:04")
			}
			if v := u.AvailableVersion(); v != "" && (u.Installed() || beta || !includeBeta(v, nil)) {
				if u.Installed() {
					label += "　已安装 " + v + "，下次启动生效。选择“检查更新…”可重新启动。"
				} else {
					label += "　发现新版本 " + v
				}
			}
			e.post(func() {
				if id != generation {
					return
				}
				c.Checks.Set(checks)
				c.Downloads.Set(downloads)
				c.Beta.Set(beta)
				c.Status.Set(label)
				c.Ready.Set(true)
			})
		}()
	}
	ui.OnCleanup(u.OnChange(func() { e.post(refresh) }))
	e.ctx.Post(refresh)
	save := func(write func() error) {
		generation++
		e.st.Saving.Set(true)
		go func() {
			err := write()
			e.post(func() {
				e.st.Saving.Set(false)
				if errors.Is(err, errUpdateBusy) {
					e.ctx.Toast("请先关闭更新窗口或等待后台更新完成，再修改此选项。")
				} else if err != nil {
					e.ctx.Toast("无法保存更新偏好，已保留原设置。")
				}
				c.Ready.Set(false)
				refresh()
			})
		}()
	}
	c.SetChecks = func(on bool) { save(func() error { u.SetAutomaticChecks(on); return nil }) }
	c.SetDownloads = func(on bool) { save(func() error { return u.SetAutomaticDownloads(on) }) }
	c.SetBeta = func(on bool) { save(func() error { return u.SetIncludePrereleases(on) }) }
	return c
}

// RolledBack consumes a persistent marker. Wait for a visible window so even
// quitting directly from the tray cannot discard an unseen notice.
func watchRecovery(current string) func() {
	var read bool
	var failed string
	var parent *mygo.Window
	show := func() {
		if failed == "" || parent == nil || parent.IsDestroyed() || !parent.IsVisible() {
			return
		}
		version := failed
		failed = ""
		_, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: parent, Message: "已恢复 Sparrow " + current,
			Detail:  "版本 " + version + " 首次启动失败，已恢复到之前可用的版本。",
			Buttons: []string{"知道了"},
		})
		if err != nil {
			failed = version
		} else {
			go mygo.Updater.RolledBack()
		}
	}
	return mygo.App.OnWindowCreated(func(w *mygo.Window) {
		w.OnClosed(func() {
			if parent == w {
				parent = nil
			}
		})
		w.OnShow(func() {
			parent = w
			if read {
				mygo.App.WhenReady(show)
				return
			}
			read = true
			go func() {
				dir, err := mygo.App.Path(mygo.PathUserData)
				if err != nil {
					return
				}
				v := pendingRecovery(dir)
				if v != "" {
					log.Print("update rolled back")
					mygo.App.WhenReady(func() { failed = v; show() })
				}
			}()
		})
	})
}

// beta.16 updater_rollback.go has only a consuming API. Peek at its marker
// read-only and let RolledBack acknowledge it after the user saw the dialog.
func pendingRecovery(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "mygo-rolled-back"))
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(data))
	if len(fields) != 1 {
		return ""
	}
	return fields[0]
}
