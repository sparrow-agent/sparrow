// Package workspace lists and previews files under a confirmed project root.
package workspace

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

var (
	ErrRootChanged = errors.New("工作目录已失效，请重新选择")
	ErrPath        = errors.New("仅支持项目内的相对路径")
	ErrType        = errors.New("不支持链接或特殊文件")
	ErrBinary      = errors.New("二进制文件无法预览")
	ErrEncoding    = errors.New("仅支持 UTF-8 文本")
)

type Root struct {
	source string
	dir    *os.Root
	id     fs.FileInfo
}
type Entry struct {
	Path string
	Mode fs.FileMode
	Size int64
}
type Listing struct {
	Entries        []Entry
	LocalRulesOnly bool
}
type Preview struct {
	Mode       fs.FileMode
	Path, Text string
	Size       int64
	Lines      int
	Truncated  bool
	Reason     string
}

// Open requires an explicitly confirmed absolute directory. The caller owns Close.
func Open(dir string) (*Root, error) {
	if !filepath.IsAbs(dir) {
		return nil, ErrPath
	}
	expected, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(filepath.ToSlash(resolved), "/") {
		if strings.EqualFold(part, ".git") {
			return nil, ErrPath
		}
	}
	return openResolved(dir, resolved, expected)
}

func openResolved(dir, resolved string, expected fs.FileInfo) (*Root, error) {
	root, e := os.OpenRoot(resolved)
	if e != nil {
		return nil, e
	}
	id, e := root.Stat(".")
	if e != nil {
		root.Close()
		return nil, e
	}
	if !os.SameFile(expected, id) {
		root.Close()
		return nil, ErrRootChanged
	}
	r := &Root{dir, root, id}
	if e = r.check(); e != nil {
		r.Close()
		return nil, e
	}
	return r, nil
}
func (r *Root) Close() error { return r.dir.Close() }
func (r *Root) check() error {
	resolved, err := filepath.EvalSymlinks(r.source)
	if err != nil || resolved != r.dir.Name() {
		return ErrRootChanged
	}
	st, e := os.Stat(r.source)
	if e != nil || !os.SameFile(st, r.id) {
		return ErrRootChanged
	}
	return nil
}
func (r *Root) open(ctx context.Context, path string, dir bool) (*os.File, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if !fs.ValidPath(path) || strings.ContainsRune(path, 0) || (!dir && path == ".") {
		return nil, ErrPath
	}
	if e := r.check(); e != nil {
		return nil, e
	}
	f, e := r.dir.Open(".")
	if e != nil {
		return nil, e
	}
	if path == "." {
		return f, nil
	}
	parts := strings.Split(path, "/")
	for i, name := range parts {
		if strings.EqualFold(name, ".git") {
			f.Close()
			return nil, ErrPath
		}
		next, err := openChild(f, name, dir || i < len(parts)-1)
		f.Close()
		if err != nil {
			return nil, err
		}
		f = next
	}
	return f, nil
}

const (
	maxBytes = 1 << 20
	maxLines = 20000
	maxLine  = 64 << 10
)

type reader struct {
	ctx context.Context
	f   *os.File
}

func (r reader) Read(p []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	return r.f.Read(p[:min(len(p), 32768)])
}
func (r *Root) ReadPreview(ctx context.Context, path string) (Preview, error) {
	f, e := r.open(ctx, path, false)
	if e != nil {
		return Preview{}, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return Preview{}, e
	}
	v := Preview{Path: path, Size: st.Size(), Mode: st.Mode()}
	var buf bytes.Buffer
	chunk := make([]byte, 16384)
	start := 0
	read := reader{ctx, f}
outer:
	for {
		n, err := read.Read(chunk)
		for _, b := range chunk[:n] {
			switch {
			case buf.Len() >= maxBytes:
				v.Reason = "1 MiB"
			case v.Lines >= maxLines:
				v.Reason = "20,000 行"
			case buf.Len()-start >= maxLine && b != '\n':
				v.Reason = "单行 64 KiB"
			case b == 0:
				return Preview{}, ErrBinary
			}
			if v.Reason != "" {
				v.Truncated = true
				break outer
			}
			buf.WriteByte(b)
			if b == '\n' {
				v.Lines++
				start = buf.Len()
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return Preview{}, err
		}
	}
	data := buf.Bytes()
	if v.Truncated && len(data) > 0 {
		i := len(data) - 1
		for i > 0 && len(data)-i < utf8.UTFMax && !utf8.RuneStart(data[i]) {
			i--
		}
		if !utf8.FullRune(data[i:]) {
			data = data[:i]
		}
	}
	if !utf8.Valid(data) {
		return Preview{}, ErrEncoding
	}
	if start < len(data) {
		v.Lines++
	}
	v.Text = string(data)
	if e = r.check(); e != nil {
		return Preview{}, e
	}
	if e = ctx.Err(); e != nil {
		return Preview{}, e
	}
	return v, nil
}

// Identity captures the canonical path and pinned directory identity without
// retaining a descriptor. It remains usable after Close.
type Identity struct {
	Path string
	info fs.FileInfo
}

func (r *Root) Identity() Identity { return Identity{r.dir.Name(), r.id} }
func (id Identity) Same(other Identity) bool {
	return id.Path == other.Path && os.SameFile(id.info, other.info)
}

// Validate checks that the confirmed path still names the opened directory.
func (r *Root) Validate() error { return r.check() }

// Info returns the metadata of the pinned directory, not a fresh path lookup.
func (id Identity) Info() fs.FileInfo { return id.info }
