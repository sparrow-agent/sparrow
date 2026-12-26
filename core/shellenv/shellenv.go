package shellenv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	// DefaultTimeout bounds login shell execution when ctx has no deadline.
	DefaultTimeout = 5 * time.Second

	beginMarker = "__SPARROW_ENV_BEGIN__\x00"
	endMarker   = "\x00__SPARROW_ENV_END__"

	probeScript = `printf '\n__SPARROW_ENV_BEGIN__\0' && /usr/bin/env -0 && printf '\0__SPARROW_ENV_END__\n'`
)

// skippedVars lists shell-session variables that should not be copied back into
// the GUI process environment.
var skippedVars = map[string]struct{}{
	"PWD":    {},
	"OLDPWD": {},
	"SHLVL":  {},
	"_":      {},
	"TMPDIR": {},
}

// ProbeOptions controls how login shell environment probing runs.
// All function fields allow deterministic unit tests without mutating process env.
type ProbeOptions struct {
	// Shell overrides the shell executable; defaults to $SHELL, then /bin/zsh, then /bin/sh.
	Shell string
	// Timeout limits login shell execution; defaults to DefaultTimeout (5s).
	Timeout time.Duration
	// BaseEnv supplies the starting environment slice (defaults to os.Environ()).
	BaseEnv []string
	// LookupEnv resolves a single variable from the starting environment (defaults to os.LookupEnv).
	LookupEnv func(key string) (string, bool)
	// PreserveKeys lists keys that must never be overwritten if already set in BaseEnv/LookupEnv.
	// SPARROW_HOME is always preserved even when omitted here.
	PreserveKeys []string
}

// ProbeResult captures before/after diagnostics for logging and P4 verification.
type ProbeResult struct {
	Shell      string
	PATHBefore string
	PATHAfter  string
	Env        map[string]string
	Applied    bool
	Warning    string
}

// Probe launches the user's login shell and returns the merged environment diff
// without mutating the current process environment.
func Probe(ctx context.Context, opts ProbeOptions) ProbeResult {
	baseMap, lookup := buildBaseEnv(opts)
	pathBefore, _ := lookup("PATH")
	shell := resolveShell(opts.Shell, lookup)

	res := ProbeResult{
		Shell:      shell,
		PATHBefore: pathBefore,
		PATHAfter:  pathBefore,
		Env:        map[string]string{},
	}

	if ctx == nil {
		ctx = context.Background()
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}

	probeEnv, injected := buildProbeEnv(opts.BaseEnv, baseMap)
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var (
		probed map[string]string
		warn   string
	)
	if supportsInteractiveLogin(shell) {
		// Share a single outer deadline across interactive and fallback probes so
		// Probe never exceeds opts.Timeout by running two full timeouts sequentially.
		fallbackBudget := min(timeout/3, 1500*time.Millisecond)
		interactiveBudget := timeout - fallbackBudget
		interactiveCtx, iCancel := context.WithTimeout(probeCtx, interactiveBudget)
		probed, warn = execProbe(interactiveCtx, shell, []string{"-i", "-l", "-c", probeScript}, probeEnv, interactiveBudget)
		iCancel()
		if probed == nil && probeCtx.Err() == nil {
			interactiveWarn := warn
			remaining := timeout
			if dl, ok := probeCtx.Deadline(); ok {
				remaining = max(time.Until(dl), 0)
			}
			probed, warn = execProbe(probeCtx, shell, []string{"-l", "-c", probeScript}, probeEnv, remaining)
			if probed != nil && interactiveWarn != "" {
				warn = fmt.Sprintf("interactive shell probe failed (%s); fell back to login shell", interactiveWarn)
			} else if probed == nil && interactiveWarn != "" && warn != "" {
				warn = fmt.Sprintf("interactive probe failed (%s); login fallback failed (%s)", interactiveWarn, warn)
			}
		}
	} else {
		probed, warn = execProbe(probeCtx, shell, []string{"-l", "-c", probeScript}, probeEnv, timeout)
	}
	if probed == nil {
		res.Warning = warn
		return res
	}

	preserve := map[string]struct{}{
		"SPARROW_HOME": {},
	}
	for _, k := range opts.PreserveKeys {
		if k != "" {
			preserve[k] = struct{}{}
		}
	}

	merged := make(map[string]string, len(probed))
	for k, v := range probed {
		if _, skip := skippedVars[k]; skip {
			continue
		}
		if k == "PATH" {
			continue
		}
		if injVal, ok := injected[k]; ok && v == injVal {
			continue
		}
		if _, keep := preserve[k]; keep {
			if _, exists := baseMap[k]; exists {
				continue
			}
			if _, exists := lookup(k); exists {
				continue
			}
		}
		merged[k] = v
	}

	probedPATH := probed["PATH"]
	mergedPATH := mergePATH(probedPATH, pathBefore)
	if mergedPATH != "" {
		merged["PATH"] = mergedPATH
		res.PATHAfter = mergedPATH
	}

	res.Env = merged
	res.Applied = true
	res.Warning = warn
	return res
}

// Apply runs Probe and writes safe updates (including deduplicated PATH) into
// the current process environment via os.Setenv. Failures are non-fatal and
// reported through ProbeResult.Warning with Applied=false.
func Apply(ctx context.Context, opts ProbeOptions) ProbeResult {
	res := Probe(ctx, opts)
	if !res.Applied {
		return res
	}
	for k, v := range res.Env {
		if err := os.Setenv(k, v); err != nil {
			res.Applied = false
			res.Warning = fmt.Sprintf("failed to set env %q: %v", k, err)
			return res
		}
	}
	return res
}

func buildBaseEnv(opts ProbeOptions) (map[string]string, func(string) (string, bool)) {
	envSlice := opts.BaseEnv
	if envSlice == nil {
		envSlice = os.Environ()
	}
	m := make(map[string]string, len(envSlice))
	for _, entry := range envSlice {
		k, v, ok := strings.Cut(entry, "=")
		if ok && k != "" {
			m[k] = v
		}
	}
	if opts.LookupEnv != nil {
		return m, opts.LookupEnv
	}
	if opts.BaseEnv != nil {
		return m, func(key string) (string, bool) {
			v, ok := m[key]
			return v, ok
		}
	}
	return m, os.LookupEnv
}

func buildProbeEnv(baseEnv []string, baseMap map[string]string) ([]string, map[string]string) {
	src := baseEnv
	if src == nil {
		src = os.Environ()
	}
	env := make([]string, len(src), len(src)+2)
	copy(env, src)
	injected := make(map[string]string, 2)
	for _, kv := range [][2]string{
		{"DISABLE_AUTO_UPDATE", "true"},
		{"ZSH_DISABLE_COMPFIX", "true"},
	} {
		if _, exists := baseMap[kv[0]]; !exists {
			env = append(env, kv[0]+"="+kv[1])
			injected[kv[0]] = kv[1]
		}
	}
	return env, injected
}

func supportsInteractiveLogin(shell string) bool {
	switch filepath.Base(shell) {
	case "zsh", "bash":
		return true
	default:
		return false
	}
}

func execProbe(ctx context.Context, shell string, args []string, baseEnv []string, reportedTimeout time.Duration) (map[string]string, string) {
	cmd := exec.CommandContext(ctx, shell, args...)
	cmd.Stdin = nil
	cmd.WaitDelay = 100 * time.Millisecond
	if baseEnv != nil {
		cmd.Env = baseEnv
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Sprintf("login shell %q timed out after %s", shell, reportedTimeout)
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, fmt.Sprintf("login shell %q canceled", shell)
		}
		// Disowned background subshells spawned by shell plugins (e.g. oh-my-zsh
		// kubectl/docker/k9s completion generators) can inherit stdout/stderr pipe
		// FDs and hold them open past WaitDelay even after the shell exited 0.
		if !(errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success()) {
			errText := strings.TrimSpace(stderr.String())
			if errText != "" {
				return nil, fmt.Sprintf("login shell %q failed: %v (%s)", shell, err, errText)
			}
			return nil, fmt.Sprintf("login shell %q failed: %v", shell, err)
		}
	}

	probed, err := parseMarkedEnv(stdout.Bytes())
	if err != nil {
		return nil, fmt.Sprintf("login shell %q output parse failed: %v", shell, err)
	}
	return probed, ""
}

func resolveShell(override string, lookup func(string) (string, bool)) string {
	if s := strings.TrimSpace(override); s != "" {
		return s
	}
	if s, ok := lookup("SHELL"); ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	for _, candidate := range []string{"/bin/zsh", "/bin/sh"} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "/bin/sh"
}

func parseMarkedEnv(raw []byte) (map[string]string, error) {
	begin := []byte(beginMarker)
	end := []byte(endMarker)

	startIdx := bytes.LastIndex(raw, begin)
	if startIdx < 0 {
		return nil, errors.New("begin marker not found")
	}
	payloadStart := startIdx + len(begin)
	endRel := bytes.Index(raw[payloadStart:], end)
	if endRel < 0 {
		return nil, errors.New("end marker not found")
	}

	payload := raw[payloadStart : payloadStart+endRel]
	out := make(map[string]string)
	for _, entry := range bytes.Split(payload, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		k, v, ok := strings.Cut(string(entry), "=")
		if !ok || k == "" {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil, errors.New("no environment entries found between markers")
	}
	return out, nil
}

// mergePATH puts probed login-shell entries first and appends any existing
// entries (such as system fallback paths) without duplicates, preserving order.
func mergePATH(probed, current string) string {
	seen := make(map[string]struct{})
	var parts []string
	appendUnique := func(raw string) {
		for _, item := range strings.Split(raw, string(os.PathListSeparator)) {
			if item == "" {
				continue
			}
			if _, dup := seen[item]; dup {
				continue
			}
			seen[item] = struct{}{}
			parts = append(parts, item)
		}
	}
	appendUnique(probed)
	appendUnique(current)
	return strings.Join(parts, string(os.PathListSeparator))
}
