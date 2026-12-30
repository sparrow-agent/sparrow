package desktop

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/sparrow-agent/sparrow/core/prefs"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (fn roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestNativeOfferSerializesSettings(t *testing.T) {
	old := mygo.Updater.Prereleases()
	defer mygo.Updater.SetPrereleases(old)
	p, _ := prefs.NewService(filepath.Join(t.TempDir(), "prefs.json"))
	u := &nativeUpdater{prefs: p, ready: make(chan struct{})}
	mygo.Updater.SetPrereleases(true)
	u.Ready()
	var manifest string
	feed := updateFeed{github: "test/app", ready: u.ready, gate: &u.gate, client: &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		data := `{"version":"1.0.0"}`
		if req.URL.Host == "api.github.com" {
			data = `[{"tag_name":"v2.0.0","draft":true},{"tag_name":"v1.0.0-beta.2","prerelease":true},{"tag_name":"v0.9.0"}]`
		} else {
			manifest = req.URL.Path
			if strings.Contains(manifest, "beta.2") {
				data = `{"version":"1.0.0-beta.2"}`
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})}}
	check := func(ctx context.Context, want string) {
		body, err := feed.Manifest(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		body.Close()
		if !strings.Contains(manifest, want) {
			t.Fatal(manifest)
		}
	}
	ctx, closeWindow := context.WithCancel(t.Context())
	check(ctx, "/download/v1.0.0-beta.2/")
	if !errors.Is(u.SetIncludePrereleases(false), errUpdateBusy) || !u.IncludePrereleases() || p.Get().IncludePrereleases != nil {
		t.Fatal("channel changed under live offer")
	}
	if !errors.Is(u.SetAutomaticDownloads(false), errUpdateBusy) {
		t.Fatal("stale native checkbox can overwrite a setting")
	}
	check(ctx, "/download/v1.0.0-beta.2/")
	closeWindow()
	if err := u.SetIncludePrereleases(false); err != nil {
		t.Fatal(err)
	}
	check(t.Context(), "/latest/download/")
	if _, err := feed.Open(t.Context(), "http://example.org/app"); err == nil {
		t.Fatal("accepted cleartext")
	}
}

func TestRecoveryRemainsPendingUntilAcknowledged(t *testing.T) {
	dir := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, dir)
	defer mygo.App.SetPath(mygo.PathUserData, "")
	const version = "1.0.0-beta.2"
	if err := os.WriteFile(filepath.Join(dir, "mygo-rolled-back"), []byte(version+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if pendingRecovery(dir) != version {
			t.Fatal("hiding or exiting before acknowledgement lost notice")
		}
	}
	if mygo.Updater.RolledBack() != version || pendingRecovery(dir) != "" {
		t.Fatal("acknowledged recovery still pending")
	}
}
