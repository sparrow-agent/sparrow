package main

import (
	"github.com/egoist/mygo"
	"github.com/sparrow-agent/sparrow/app/views/settings"
)

// MYGO_LDFLAGS adds these fields without overriding the bundle version.
var (
	buildCommit = "dev"
	buildDate   = ""
)

func versionInfo() settings.VersionInfo {
	v := mygo.App.Version()
	if v == "" {
		v = "dev"
	}
	return settings.VersionInfo{Version: v, Commit: buildCommit, Date: buildDate}
}
