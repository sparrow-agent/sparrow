package desktop

import (
	"time"

	"github.com/egoist/mygo"
	"github.com/sparrow-agent/sparrow/app/views/settings"
)

// UpdaterBridge is owned by the application. Views receive only display data.
// Stage 3B supplies the native plugin and its preferences.
type UpdaterBridge interface {
	Enabled() bool
	Version() settings.VersionInfo
	MenuItem() *mygo.MenuItem
	CheckForUpdates()
	AutomaticChecks() bool
	SetAutomaticChecks(bool)
	AutomaticDownloads() bool
	SetAutomaticDownloads(bool)
	IncludePrereleases() bool
	SetIncludePrereleases(bool)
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
func (UnavailableUpdater) CheckForUpdates()           {}
func (UnavailableUpdater) AutomaticChecks() bool      { return false }
func (UnavailableUpdater) SetAutomaticChecks(bool)    {}
func (UnavailableUpdater) AutomaticDownloads() bool   { return false }
func (UnavailableUpdater) SetAutomaticDownloads(bool) {}
func (UnavailableUpdater) IncludePrereleases() bool   { return false }
func (UnavailableUpdater) SetIncludePrereleases(bool) {}
func (UnavailableUpdater) LastCheck() time.Time       { return time.Time{} }
func (UnavailableUpdater) AvailableVersion() string   { return "" }
func (UnavailableUpdater) OnChange(func()) func()     { return func() {} }
