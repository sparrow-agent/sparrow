package workspace

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
	"time"
)

type rule struct {
	base, pattern string
	negate, dir   bool
}

// Use local per-directory rules even outside repositories. Never follow a
// .gitignore link and never use an ignore decision to authorize a read.
func (r *Root) rules(ctx context.Context, dir string) ([]rule, error) {
	var rules []rule
	base := "."
	parts := strings.Split(dir, "/")
	if dir == "." {
		parts = nil
	}
	for i := 0; i <= len(parts); i++ {
		if i > 0 {
			base = path.Join(base, parts[i-1])
		}
		f, e := r.open(ctx, path.Join(base, ".gitignore"), false)
		if errors.Is(e, fs.ErrNotExist) || errors.Is(e, ErrType) {
			continue
		}
		if e != nil {
			return nil, e
		}
		data, e := io.ReadAll(io.LimitReader(reader{ctx, f}, maxBytes+1))
		f.Close()
		if e != nil {
			return nil, e
		}
		if len(data) > maxBytes {
			return nil, errors.New(".gitignore 超过 1 MiB")
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			line = strings.TrimRight(line, " \r")
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			rules = append(rules, rule{base, strings.TrimSuffix(strings.TrimPrefix(line, "!"), "/"), strings.HasPrefix(line, "!"), strings.HasSuffix(line, "/")})
		}
	}
	return rules, nil
}
func ignored(rules []rule, p string, dir bool) bool {
	for i := len(rules) - 1; i >= 0; i-- {
		x := rules[i]
		if (x.base != "." && !strings.HasPrefix(p, x.base+"/")) || x.dir && !dir {
			continue
		}
		name := path.Base(p)
		if strings.Contains(x.pattern, "/") {
			name = strings.TrimPrefix(p, x.base+"/")
		}
		pattern := strings.TrimPrefix(x.pattern, "/")
		if match(pattern, name) {
			return !x.negate
		}
	}
	return false
}

// A double star component spans zero or more complete directories.
func match(pattern, name string) bool {
	if !strings.Contains(pattern, "**") {
		ok, _ := path.Match(pattern, name)
		return ok
	}
	parts := strings.Split(pattern, "/")
	names := strings.Split(name, "/")
	i, j, star, retry := 0, 0, -1, 0
	for j < len(names) {
		if i < len(parts) {
			if parts[i] == "**" {
				star, retry = i, j
				i++
				continue
			}
			if ok, _ := path.Match(parts[i], names[j]); ok {
				i++
				j++
				continue
			}
		}
		if star < 0 {
			return false
		}
		retry++
		j = retry
		i = star + 1
	}
	return i == len(parts)
}

// Only consult the index, never enumerate untracked files or invoke a shell.
func (r *Root) tracked(ctx context.Context, dir string) (map[string]bool, bool) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "--literal-pathspecs", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "ls-files", "--cached", "-z", "--", dir)
	cmd.Dir = r.dir.Name()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1"}
	pipe, e := cmd.StdoutPipe()
	if e != nil || cmd.Start() != nil {
		return nil, false
	}
	const limit = 8 << 20
	data, e := io.ReadAll(io.LimitReader(pipe, limit+1))
	if e != nil || len(data) > limit {
		cancel()
	}
	if cmd.Wait() != nil || e != nil || len(data) > limit {
		return nil, false
	}
	out := map[string]bool{}
	for p := range strings.SplitSeq(string(data), "\x00") {
		if p == "" {
			continue
		}
		if dir != "." {
			p = strings.TrimPrefix(p, dir+"/")
		}
		n, _, _ := strings.Cut(p, "/")
		out[path.Join(dir, n)] = true
	}
	return out, true
}

// ReadDir returns direct children only. Use "." for the project root.
func (r *Root) ReadDir(ctx context.Context, dir string) (Listing, error) {
	f, e := r.open(ctx, dir, true)
	if e != nil {
		return Listing{}, e
	}
	defer f.Close()
	return r.list(ctx, dir, f)
}
func (r *Root) list(ctx context.Context, dir string, f *os.File) (Listing, error) {
	rules, e := r.rules(ctx, dir)
	if e != nil {
		return Listing{}, e
	}
	excluded := false
	for parent := dir; parent != "."; parent = path.Dir(parent) {
		if ignored(rules, parent, true) {
			excluded = true
			break
		}
	}
	var result Listing
	var tracked map[string]bool
	for {
		if e = ctx.Err(); e != nil {
			return Listing{}, e
		}
		items, err := f.ReadDir(128)
		for _, item := range items {
			if e = ctx.Err(); e != nil {
				return Listing{}, e
			}
			if strings.EqualFold(item.Name(), ".git") {
				continue
			}
			p := path.Join(dir, item.Name())
			mode, size, err := childInfo(f, item.Name())
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return Listing{}, err
			}
			if excluded || ignored(rules, p, mode.IsDir()) {
				if tracked == nil && !result.LocalRulesOnly {
					var ok bool
					tracked, ok = r.tracked(ctx, dir)
					result.LocalRulesOnly = !ok
				}
				if !tracked[p] {
					continue
				}
			}
			result.Entries = append(result.Entries, Entry{p, mode, size})
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return Listing{}, err
		}
	}
	entries := result.Entries
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.Mode.IsDir() != b.Mode.IsDir() {
			return a.Mode.IsDir()
		}
		return a.Path < b.Path
	})
	if e = r.check(); e != nil {
		return Listing{}, e
	}
	if e = ctx.Err(); e != nil {
		return Listing{}, e
	}
	current, err := r.open(ctx, dir, true)
	if err != nil {
		return Listing{}, err
	}
	defer current.Close()
	a, err := f.Stat()
	if err != nil {
		return Listing{}, err
	}
	b, err := current.Stat()
	if err != nil || !os.SameFile(a, b) {
		return Listing{}, ErrRootChanged
	}
	return result, nil
}
