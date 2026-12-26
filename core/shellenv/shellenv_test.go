package shellenv

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeMockShell(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "mock-shell.sh")
	script := "#!/bin/sh\n" + body + "\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock shell: %v", err)
	}
	return p
}

func TestProbeNormalAndBannerNoise(t *testing.T) {
	mock := writeMockShell(t, `
echo "Welcome banner line 1"
echo "MOTD noise with = sign and colors"
printf '\n__SPARROW_ENV_BEGIN__\0'
printf 'PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin\0'
printf 'HOMEBREW_PREFIX=/opt/homebrew\0'
printf 'GOPATH=/Users/dev/go\0'
printf 'SPARROW_HOME=/from/shell\0'
printf 'PWD=/tmp/should-skip\0'
printf 'OLDPWD=/tmp/old-skip\0'
printf 'SHLVL=5\0'
printf '_=/bin/env\0'
printf 'TMPDIR=/tmp/skip-tmp\0'
printf 'LANG=en_US.UTF-8\0'
printf '\0__SPARROW_ENV_END__\n'
echo "Trailing noise after end marker"
`)

	baseEnv := []string{
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"SPARROW_HOME=/explicit/override",
	}
	res := Probe(context.Background(), ProbeOptions{
		Shell:   mock,
		BaseEnv: baseEnv,
	})

	if !res.Applied {
		t.Fatalf("expected Applied=true, got false (warning=%q)", res.Warning)
	}
	if res.Warning != "" {
		t.Fatalf("unexpected warning: %q", res.Warning)
	}

	wantPATH := "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	if res.PATHAfter != wantPATH {
		t.Fatalf("PATHAfter = %q, want %q", res.PATHAfter, wantPATH)
	}
	if res.Env["PATH"] != wantPATH {
		t.Fatalf("Env[PATH] = %q, want %q", res.Env["PATH"], wantPATH)
	}
	if res.Env["HOMEBREW_PREFIX"] != "/opt/homebrew" {
		t.Fatalf("HOMEBREW_PREFIX = %q, want /opt/homebrew", res.Env["HOMEBREW_PREFIX"])
	}
	if res.Env["GOPATH"] != "/Users/dev/go" {
		t.Fatalf("GOPATH = %q, want /Users/dev/go", res.Env["GOPATH"])
	}
	if _, exists := res.Env["SPARROW_HOME"]; exists {
		t.Fatalf("SPARROW_HOME should be preserved and omitted from Env updates, got %q", res.Env["SPARROW_HOME"])
	}
	for _, skipped := range []string{"PWD", "OLDPWD", "SHLVL", "_", "TMPDIR"} {
		if _, exists := res.Env[skipped]; exists {
			t.Fatalf("expected %s to be skipped, got %q", skipped, res.Env[skipped])
		}
	}
}

func TestProbePreserveKeysCustom(t *testing.T) {
	mock := writeMockShell(t, `
printf '\n__SPARROW_ENV_BEGIN__\0'
printf 'KEEP_ME=shell\0'
printf 'FILL_ME=shell\0'
printf 'PATH=/opt/homebrew/bin:/usr/bin\0'
printf '\0__SPARROW_ENV_END__\n'
`)

	res := Probe(context.Background(), ProbeOptions{
		Shell:        mock,
		BaseEnv:      []string{"PATH=/usr/bin:/bin", "KEEP_ME=explicit"},
		PreserveKeys: []string{"KEEP_ME", "FILL_ME"},
	})
	if !res.Applied {
		t.Fatalf("expected Applied=true, warning=%q", res.Warning)
	}
	if _, exists := res.Env["KEEP_ME"]; exists {
		t.Fatalf("expected KEEP_ME to be preserved")
	}
	if res.Env["FILL_ME"] != "shell" {
		t.Fatalf("expected FILL_ME to be populated when absent, got %q", res.Env["FILL_ME"])
	}
}

func TestProbeTimeoutDegradesGracefully(t *testing.T) {
	mock := writeMockShell(t, `
sleep 2
printf '\n__SPARROW_ENV_BEGIN__\0'
printf 'PATH=/opt/homebrew/bin\0'
printf '\0__SPARROW_ENV_END__\n'
`)

	res := Probe(context.Background(), ProbeOptions{
		Shell:   mock,
		Timeout: 100 * time.Millisecond,
		BaseEnv: []string{"PATH=/usr/bin:/bin"},
	})
	if res.Applied {
		t.Fatalf("expected Applied=false on timeout")
	}
	if !strings.Contains(res.Warning, "timed out") {
		t.Fatalf("expected timeout warning, got %q", res.Warning)
	}
	if res.PATHAfter != "/usr/bin:/bin" {
		t.Fatalf("expected PATHAfter unchanged on timeout, got %q", res.PATHAfter)
	}
}

func TestProbeMissingMarkersDegradesGracefully(t *testing.T) {
	mock := writeMockShell(t, `echo "no markers here"`)
	res := Probe(context.Background(), ProbeOptions{
		Shell:   mock,
		BaseEnv: []string{"PATH=/usr/bin:/bin"},
	})
	if res.Applied {
		t.Fatalf("expected Applied=false when markers missing")
	}
	if res.Warning == "" {
		t.Fatalf("expected non-empty warning when markers missing")
	}
	if res.PATHAfter != "/usr/bin:/bin" {
		t.Fatalf("expected PATHAfter unchanged, got %q", res.PATHAfter)
	}
}

func TestMergePATHDeduplicatesAndKeepsOrder(t *testing.T) {
	got := mergePATH("/opt/homebrew/bin:/usr/bin:/opt/homebrew/bin::/Users/dev/go/bin", "/usr/bin:/bin:/usr/sbin:/sbin")
	want := "/opt/homebrew/bin:/usr/bin:/Users/dev/go/bin:/bin:/usr/sbin:/sbin"
	if got != want {
		t.Fatalf("mergePATH = %q, want %q", got, want)
	}
}

func TestProbeEmptyMarkersDegradesGracefully(t *testing.T) {
	mock := writeMockShell(t, `
printf '\n__SPARROW_ENV_BEGIN__\0\0__SPARROW_ENV_END__\n'
`)
	res := Probe(context.Background(), ProbeOptions{
		Shell:   mock,
		BaseEnv: []string{"PATH=/usr/bin:/bin"},
	})
	if res.Applied {
		t.Fatalf("expected Applied=false when marker payload is empty")
	}
	if !strings.Contains(res.Warning, "no environment entries") {
		t.Fatalf("expected empty-env warning, got %q", res.Warning)
	}
	if res.PATHAfter != "/usr/bin:/bin" {
		t.Fatalf("expected PATHAfter unchanged, got %q", res.PATHAfter)
	}
}

func TestProbeNonZeroExitWithCompleteMarkersFails(t *testing.T) {
	mock := writeMockShell(t, `
printf '\n__SPARROW_ENV_BEGIN__\0PATH=/opt/homebrew/bin\0__SPARROW_ENV_END__\n'
exit 1
`)
	res := Probe(context.Background(), ProbeOptions{
		Shell:   mock,
		BaseEnv: []string{"PATH=/usr/bin:/bin"},
	})
	if res.Applied {
		t.Fatalf("expected Applied=false when shell exits non-zero even with complete markers")
	}
	if res.Warning == "" {
		t.Fatalf("expected non-empty warning on non-zero exit")
	}
	if res.PATHAfter != "/usr/bin:/bin" {
		t.Fatalf("expected PATHAfter unchanged, got %q", res.PATHAfter)
	}
}

func TestProbeScriptPropagatesErrors(t *testing.T) {
	// Exercise the actual shell control flow with a failing env command.
	script := strings.Replace(probeScript, "/usr/bin/env -0", "false", 1)
	out, err := exec.Command("/bin/sh", "-c", script).Output()
	if err == nil || !strings.Contains(string(out), beginMarker) || strings.Contains(string(out), endMarker) {
		t.Fatalf("failed env should stop before the end marker, output=%q err=%v", out, err)
	}
}

func TestProbeLoadsZshrcExports(t *testing.T) {
	if _, err := os.Stat("/bin/zsh"); err != nil {
		t.Skip("/bin/zsh not available")
	}
	zdotdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(zdotdir, ".zprofile"), []byte("export SPARROW_TEST_PROFILE_KEY=from-zprofile\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(zdotdir, ".zshrc"), []byte("export SPARROW_TEST_RC_KEY=from-zshrc\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res := Probe(context.Background(), ProbeOptions{
		Shell: "/bin/zsh",
		BaseEnv: []string{
			"HOME=" + zdotdir,
			"ZDOTDIR=" + zdotdir,
			"PATH=/usr/bin:/bin",
		},
	})
	if !res.Applied {
		t.Fatalf("expected Applied=true, warning=%q", res.Warning)
	}
	if got := res.Env["SPARROW_TEST_PROFILE_KEY"]; got != "from-zprofile" {
		t.Fatalf("SPARROW_TEST_PROFILE_KEY = %q, want from-zprofile", got)
	}
	if got := res.Env["SPARROW_TEST_RC_KEY"]; got != "from-zshrc" {
		t.Fatalf("SPARROW_TEST_RC_KEY = %q, want from-zshrc", got)
	}
	for _, guard := range []string{"DISABLE_AUTO_UPDATE", "ZSH_DISABLE_COMPFIX"} {
		if got, exists := res.Env[guard]; exists {
			t.Fatalf("expected probe guard %s not to leak into Env, got %q", guard, got)
		}
	}
}

func TestProbeAcceptsWaitDelayWithBackgroundSubshell(t *testing.T) {
	if _, err := os.Stat("/bin/zsh"); err != nil {
		t.Skip("/bin/zsh not available")
	}
	zdotdir := t.TempDir()
	zshrc := "export SPARROW_BG_KEY=from-zshrc-with-bg\n() { sleep 0.5 } &|\n"
	if err := os.WriteFile(filepath.Join(zdotdir, ".zshrc"), []byte(zshrc), 0o600); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	res := Probe(context.Background(), ProbeOptions{
		Shell: "/bin/zsh",
		BaseEnv: []string{
			"HOME=" + zdotdir,
			"ZDOTDIR=" + zdotdir,
			"PATH=/usr/bin:/bin",
		},
	})
	elapsed := time.Since(start)

	if !res.Applied {
		t.Fatalf("expected Applied=true, warning=%q", res.Warning)
	}
	if res.Warning != "" {
		t.Fatalf("expected empty warning, got %q", res.Warning)
	}
	if got := res.Env["SPARROW_BG_KEY"]; got != "from-zshrc-with-bg" {
		t.Fatalf("SPARROW_BG_KEY = %q, want from-zshrc-with-bg", got)
	}
	if elapsed >= 450*time.Millisecond {
		t.Fatalf("expected WaitDelay to cut off lingering background subshell (<450ms), took %s", elapsed)
	}
}

func TestProbeInteractiveFallbackToLogin(t *testing.T) {
	dir := t.TempDir()
	mockZsh := filepath.Join(dir, "zsh")
	script := `#!/bin/sh
if [ "$1" = "-i" ]; then
  exit 1
fi
printf '\n__SPARROW_ENV_BEGIN__\0PATH=/opt/homebrew/bin:/usr/bin\0FALLBACK_KEY=ok\0__SPARROW_ENV_END__\n'
`
	if err := os.WriteFile(mockZsh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	res := Probe(context.Background(), ProbeOptions{
		Shell:   mockZsh,
		BaseEnv: []string{"PATH=/usr/bin:/bin"},
	})
	if !res.Applied {
		t.Fatalf("expected fallback Applied=true, warning=%q", res.Warning)
	}
	if got := res.Env["FALLBACK_KEY"]; got != "ok" {
		t.Fatalf("FALLBACK_KEY = %q, want ok", got)
	}
	if !strings.Contains(res.Warning, "fell back to login shell") {
		t.Fatalf("expected fallback warning, got %q", res.Warning)
	}
}

func TestProbeInteractiveAndFallbackRespectTotalTimeout(t *testing.T) {
	dir := t.TempDir()
	mockZsh := filepath.Join(dir, "zsh")
	script := "#!/bin/sh\nsleep 2\n"
	if err := os.WriteFile(mockZsh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	res := Probe(context.Background(), ProbeOptions{
		Shell:   mockZsh,
		Timeout: 250 * time.Millisecond,
		BaseEnv: []string{"PATH=/usr/bin:/bin"},
	})
	elapsed := time.Since(start)
	if res.Applied {
		t.Fatalf("expected Applied=false on timeout")
	}
	if !strings.Contains(res.Warning, "timed out") {
		t.Fatalf("expected timeout warning, got %q", res.Warning)
	}
	if elapsed >= 450*time.Millisecond {
		t.Fatalf("expected total interactive+fallback duration within single 250ms budget (<450ms), took %s", elapsed)
	}
}
