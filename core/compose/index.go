package compose

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const maxEntries = 10000
const maxCandidates = 40

type Candidate struct {
	Value, Detail, CommandPath string
	Directory                  bool
}

// Index caches only workspace names, never command metadata, trust or contents.
// A window owns one index. Slow cancelled lookups may overlap new requests.
type Index struct {
	mu      sync.Mutex
	root    string
	paths   []string
	expires time.Time
}

func (idx *Index) Candidates(ctx context.Context, ext Extensions, cwd string, t Token) ([]Candidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query := strings.ToLower(t.Query)
	var out []Candidate
	if t.Prefix == "/" {
		commands, err := Commands(ext, cwd)
		if err != nil {
			return nil, err
		}
		for _, cmd := range commands {
			if strings.HasPrefix(strings.ToLower(cmd.Name), query) {
				out = append(out, Candidate{Value: cmd.Name, Detail: strings.TrimSpace(cmd.Source + " " + cmd.Description), CommandPath: cmd.Path})
				if len(out) == maxCandidates {
					break
				}
			}
		}
		return out, ctx.Err()
	}
	if !filepath.IsAbs(cwd) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var paths []string
	var err error
	if filepath.IsAbs(t.Query) || strings.HasPrefix(t.Query, "~/") || strings.HasPrefix(t.Query, "../") {
		paths, err = children(ctx, cwd, t.Query)
	} else {
		paths, err = idx.workspace(ctx, cwd)
	}
	if err != nil {
		return nil, err
	}
	// Prefer prefix matches to substring matches. Exact input is first so a
	// Return on an already complete name never replaces it with a sibling.
	var matches []Candidate
	for _, path := range paths {
		if strings.HasPrefix(t.Query, "./") {
			path = "./" + path
		}
		lower := strings.ToLower(path)
		if !strings.Contains(lower, query) || strings.ContainsAny(path, "\"\r\n") {
			continue
		}
		c := Candidate{Value: path, Directory: strings.HasSuffix(path, "/"), Detail: "文件"}
		if c.Directory {
			if path == t.Query {
				continue
			}
			c.Detail = "目录"
		} else if isImage(path) {
			c.Detail = "图片"
		} else if t.Prefix == "@image:" {
			continue
		}
		switch {
		case path == t.Query:
			out = append([]Candidate{c}, out...)
		case strings.HasPrefix(lower, query) && len(out) < maxCandidates:
			out = append(out, c)
		case len(matches) < maxCandidates:
			matches = append(matches, c)
		}
	}
	out = append(out, matches...)
	return out[:min(len(out), maxCandidates)], ctx.Err()
}

func children(ctx context.Context, cwd, query string) ([]string, error) {
	prefix, _ := filepath.Split(query)
	parent, err := resolvePath(cwd, prefix)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(parent, os.O_RDONLY|openFlags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var paths []string
	for count := 0; count < maxEntries; count += 128 {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		entries, err := f.ReadDir(128)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() {
				if heavy(name) {
					continue
				}
				name += "/"
			}
			paths = append(paths, prefix+name)
		}
	}
	slices.Sort(paths)
	return paths, nil
}

func (idx *Index) workspace(ctx context.Context, cwd string) ([]string, error) {
	idx.mu.Lock()
	if idx.root == cwd && time.Now().Before(idx.expires) {
		p := idx.paths
		idx.mu.Unlock()
		return p, nil
	}
	idx.mu.Unlock()
	paths, ok := gitPaths(ctx, cwd)
	if !ok && ctx.Err() == nil {
		var err error
		paths, err = walkPaths(ctx, cwd)
		if err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	slices.Sort(paths)
	idx.mu.Lock()
	idx.root, idx.paths, idx.expires = cwd, paths, time.Now().Add(3*time.Second)
	idx.mu.Unlock()
	return paths, nil
}

func heavy(name string) bool {
	switch name {
	case ".git", ".hg", ".svn", "node_modules", "vendor", "dist", "build", ".cache", ".next", "__pycache__", ".venv", "target":
		return true
	}
	return false
}

func gitPaths(ctx context.Context, cwd string) ([]string, bool) {
	cmd := exec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "ls-files", "--cached", "--others", "--exclude-standard", "-z", "--", ".")
	cmd.Dir = cwd
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, false
	}
	reader := bufio.NewReader(io.LimitReader(pipe, 8<<20))
	var paths []string
	dirs := make(map[string]bool)
	for len(paths) < maxEntries {
		raw, err := reader.ReadString(0)
		if err != nil {
			break
		}
		path := strings.TrimSuffix(raw, "\x00")
		dir := ""
		skip := false
		for _, part := range strings.Split(filepath.Dir(path), "/") {
			if part == "." {
				break
			}
			if heavy(part) {
				skip = true
				break
			}
			dir += part + "/"
			if !dirs[dir] {
				dirs[dir] = true
				paths = append(paths, dir)
			}
		}
		if !skip {
			paths = append(paths, path)
		}
	}
	_ = pipe.Close()
	err = cmd.Wait()
	return paths, err == nil || len(paths) >= maxEntries
}

// Non-repositories use bounded directory batches, without following symlink
// directories. Support common per-directory .gitignore patterns.
func walkPaths(ctx context.Context, cwd string) ([]string, error) {
	var paths []string
	count := 0
	var walk func(string, []string) error
	walk = func(rel string, rules []string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		dir := filepath.Join(cwd, rel)
		f, err := os.OpenFile(dir, os.O_RDONLY|openFlags, 0)
		if err != nil {
			if rel == "" {
				return err
			}
			return nil
		}
		defer f.Close()
		ignore := filepath.Join(dir, ".gitignore")
		if st, err := os.Lstat(ignore); err == nil && st.Mode().IsRegular() && st.Size() <= 64<<10 {
			var data []byte
			if file, _, err := openReference(ignore); err == nil {
				data, _ = io.ReadAll(io.LimitReader(cancellableReader{ctx, file}, 64<<10))
				file.Close()
			}
			for line := range strings.SplitSeq(string(data), "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				if strings.Contains(strings.TrimSuffix(line, "/"), "/") {
					line = filepath.Join(rel, line)
				}
				rules = append(rules, strings.TrimSuffix(line, "/"))
			}
		}
		for count < maxEntries {
			batch, err := f.ReadDir(128)
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			for _, e := range batch {
				if count >= maxEntries {
					break
				}
				count++
				if err := ctx.Err(); err != nil {
					return err
				}
				name := e.Name()
				path := filepath.Join(rel, name)
				if (e.IsDir() && heavy(name)) || ignored(rules, path, name) {
					continue
				}
				if e.IsDir() {
					paths = append(paths, path+"/")
					if err := walk(path, rules); err != nil {
						return err
					}
				} else {
					paths = append(paths, path)
				}
			}
		}
		return nil
	}
	err := walk("", nil)
	return paths, err
}

func ignored(rules []string, path, name string) bool {
	ignored := false
	for _, rule := range rules {
		pattern, negated := strings.CutPrefix(rule, "!")
		target := path
		if !strings.Contains(pattern, "/") {
			target = name
		}
		if ok, _ := filepath.Match(pattern, target); ok {
			ignored = !negated
		}
	}
	return ignored
}
