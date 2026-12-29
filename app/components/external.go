package components

import (
	"net/mail"
	"net/url"
	"os"
	"strings"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// BlockLink returns true when Markdown must consume a click locally.
func BlockLink(raw string) bool {
	if strings.ContainsAny(raw, "\\") || strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return true
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil || strings.IndexFunc(decoded, unicode.IsControl) >= 0 {
		return true
	}
	switch u.Scheme {
	case "http", "https":
		return u.Hostname() == "" || u.User != nil
	case "mailto":
		a, err := mail.ParseAddress(u.Opaque)
		return err != nil || a.Address != u.Opaque || u.Host != ""
	}
	return true
}

// RevealDirectory keeps filesystem and Finder requests off the UI thread.
func RevealDirectory(c *ui.Context, path string) {
	go func() {
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			c.Post(func() { c.Toast("项目目录不存在或无法访问。") })
			return
		}
		if mygo.Shell.RevealItem(path) != nil {
			c.Post(func() { c.Toast("无法在 Finder 中显示该目录。") })
		}
	}()
}
