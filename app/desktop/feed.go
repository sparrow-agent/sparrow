package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/netproxy"
	"golang.org/x/mod/semver"
)

var errUpdateBusy = errors.New("update session active")

// MyGo beta.16 gives UpdateSource the same session context from the
// first check through rechecks, the native checkbox response and install.
// Keep the channel and download preference fixed throughout that session.
type updateGate struct {
	mu          sync.Mutex
	done        <-chan struct{}
	beforeCheck func() error
}

func (g *updateGate) begin(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if ctx.Done() == nil {
		return errors.New("missing updater session lifetime")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if g.done != nil && g.done != ctx.Done() {
		select {
		case <-g.done:
		default:
			return errUpdateBusy
		}
	}
	g.done = ctx.Done()
	if g.beforeCheck != nil {
		return g.beforeCheck()
	}
	return nil
}

func (g *updateGate) edit(write func() error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done != nil {
		select {
		case <-g.done:
			g.done = nil
		default:
			return errUpdateBusy
		}
	}
	return write()
}

// The plugin does not expose an active-session flag. Its public UpdateSource
// hook covers background checks too, before it snapshots either preference.
type updateFeed struct {
	gate         *updateGate
	ready        <-chan struct{}
	github, base string
	client       *http.Client
}

func feedClient() *http.Client {
	transport := netproxy.Transport().Clone()
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: transport, Timeout: 10 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || req.URL.User != nil || len(via) >= 10 {
				return errors.New("invalid update redirect")
			}
			return nil
		}}
}

func (f *updateFeed) Open(ctx context.Context, raw string) (io.ReadCloser, error) {
	prefix := strings.TrimRight(f.base, "/") + "/"
	if f.github != "" {
		prefix = "https://github.com/" + f.github + "/releases/download/"
	}
	if !strings.HasPrefix(raw, prefix) {
		return nil, errors.New("unexpected update asset location")
	}
	return f.get(ctx, raw)
}

func (f *updateFeed) get(ctx context.Context, raw string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil || req.URL.Scheme != "https" || req.URL.User != nil {
		return nil, errors.New("invalid update URL")
	}
	req.Header.Set("User-Agent", "mygo-updater")
	res, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("update HTTP %d %s", res.StatusCode, http.StatusText(res.StatusCode))
	}
	return res.Body, nil
}

func (f *updateFeed) Manifest(ctx context.Context, _ bool) (io.ReadCloser, error) {
	select {
	case <-f.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := f.gate.begin(ctx); err != nil {
		return nil, err
	}
	// A preference write may have completed between Check and Manifest.
	beta := mygo.Updater.Prereleases()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	base := strings.TrimRight(f.base, "/")
	if f.github != "" {
		base = "https://github.com/" + f.github + "/releases/latest/download"
		if beta {
			tag, err := f.highestTag(ctx)
			if err != nil {
				return nil, err
			}
			base = "https://github.com/" + f.github + "/releases/download/" + tag
		}
	}
	body, err := f.get(ctx, base+"/update-"+runtime.GOOS+"-"+runtime.GOARCH+".json")
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, (1<<20)+1))
	if err != nil {
		return nil, err
	}
	var m struct{ Version string }
	if len(data) > 1<<20 || json.Unmarshal(data, &m) != nil || !semver.IsValid("v"+strings.TrimPrefix(m.Version, "v")) {
		return nil, errors.New("invalid update manifest")
	}
	if !beta && includeBeta(m.Version, nil) {
		return nil, errors.New("no release is published")
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// Include both stable and prerelease tags. Stop after the first page
// containing a stable release, matching MyGo's default v-prefixed feed.
func (f *updateFeed) highestTag(ctx context.Context) (string, error) {
	best := ""
	for page := 1; page <= 10; page++ {
		body, err := f.get(ctx, fmt.Sprintf("https://api.github.com/repos/%s/releases?per_page=100&page=%d", f.github, page))
		if err != nil {
			return "", err
		}
		var releases []struct {
			Tag               string `json:"tag_name"`
			Draft, Prerelease bool
		}
		err = json.NewDecoder(io.LimitReader(body, 64<<20)).Decode(&releases)
		body.Close()
		if err != nil {
			return "", err
		}
		stable := false
		for _, r := range releases {
			if r.Draft || !semver.IsValid(r.Tag) {
				continue
			}
			if !r.Prerelease {
				stable = true
			}
			if best == "" || mygo.CompareUpdateVersions(r.Tag, best) > 0 {
				best = r.Tag
			}
		}
		if stable || len(releases) < 100 {
			break
		}
	}
	if best == "" {
		return "", errors.New("no release is published")
	}
	return best, nil
}
