package desktop

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/sparrow-agent/sparrow/core/prefs"
)

func TestChannelDefaultAndPersistence(t *testing.T) {
	for _, tc := range []struct {
		version  string
		override *bool
		want     bool
	}{
		{"0.1.0-beta.1", nil, true}, {"v1.0.0-rc.1+abc", nil, true}, {"1.0.0+build-beta", nil, false}, {"dev-test", nil, false}, {"0.1.0-beta.1", new(false), false}, {"1.0.0", new(true), true},
	} {
		if includeBeta(tc.version, tc.override) != tc.want {
			t.Errorf("channel for %s", tc.version)
		}
	}
	old := mygo.Updater.Prereleases()
	defer mygo.Updater.SetPrereleases(old)
	path := filepath.Join(t.TempDir(), "prefs.json")
	p, _ := prefs.NewService(path)
	u := &nativeUpdater{prefs: p}
	for _, on := range []bool{true, false} {
		if err := u.SetIncludePrereleases(on); err != nil {
			t.Fatal(err)
		}
		saved, err := prefs.NewService(path)
		if err != nil || saved.Get().IncludePrereleases == nil || *saved.Get().IncludePrereleases != on || u.IncludePrereleases() != on {
			t.Fatal("channel did not persist")
		}
	}
	u.prefs, _ = prefs.NewService("")
	if u.SetIncludePrereleases(true) == nil || u.IncludePrereleases() {
		t.Fatal("failed save changed channel")
	}
}

func TestUpdateMessages(t *testing.T) {
	old := mygo.Updater.Prereleases()
	defer mygo.Updater.SetPrereleases(old)
	mygo.Updater.SetPrereleases(false)
	for msg, want := range map[string]string{"mygo: checking for updates: GET secret: 404 Not Found": "稳定版", "the update is not signed with the app's key as secret": "签名验证失败", "timeout secret": "网络连接"} {
		got := updateError(errors.New(msg))
		if strings.Contains(got, "secret") || !strings.Contains(got, want) {
			t.Fatal(got)
		}
	}
}

func TestPackagedLog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sparrow.log")
	for _, name := range []string{path, path + ".old"} {
		if err := os.WriteFile(name, nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		stop, err := startLog(dir)
		if err != nil {
			t.Fatal(err)
		}
		log.Print("desktop start")
		log.Print("Authorization: secret\n/Users/private/command --password abc")
		stop()
		if i == 0 {
			if err := os.Truncate(path, rotateBytes+1); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, name := range []string{path, path + ".old"} {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("log permissions %v %v", info, err)
		}
		b, err := os.ReadFile(name)
		if err != nil || !strings.Contains(string(b), "desktop start") || strings.Contains(string(b), "/Users") || strings.Contains(string(b), "secret") || strings.Contains(string(b), "password") {
			t.Fatal("unsafe or missing event")
		}
	}
	if _, err := startLog(path); err == nil {
		t.Fatal("invalid log directory accepted")
	}
}
