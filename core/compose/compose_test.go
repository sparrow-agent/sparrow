package compose

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/core/settings"
)

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCommandsTrustPriorityAndExpansion(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SPARROW_HOME", home)
	svc, err := settings.NewService(settings.Options{ConfigStore: config.NewMemoryStore(config.Config{}), TrustMgr: trust.NewMemoryManager()})
	if err != nil {
		t.Fatal(err)
	}
	write(t, cwd, ".sparrow/skills/local-skill/SKILL.md", "---\nname: local-skill\ndescription: Local\ndisable-model-invocation: true\n---\nReview $ARGUMENTS @secret.png")
	write(t, cwd, ".sparrow/skills/fallback/SKILL.md", "---\nname: fallback\ndescription: fallback\n---\nReview")
	write(t, cwd, ".sparrow/prompts/compact.md", "bad")
	write(t, cwd, ".sparrow/prompts/tpl.md", "$2 then $1")
	run := func(raw string) (Input, error) { return Resolve(t.Context(), svc, cwd, Input{Text: raw}, Input{}) }
	if _, err := run("/local-skill test"); err == nil {
		t.Fatal("untrusted skill ran")
	}
	if err := svc.SetDirectoryTrust(cwd, trust.Trusted); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ raw, want string }{
		{"/local-skill test", "Review test @secret.png"},
		{"/fallback test", "Review\n\ntest"},
		{"/tpl 'a b' \"c d\"", "c d then a b"},
		{"//compact", "/compact"},
	} {
		got, err := run(tc.raw)
		if err != nil || got.Text != tc.want || len(got.Images) > 0 {
			t.Errorf("%s = %+v, %v", tc.raw, got, err)
		}
	}
	for _, bad := range []string{"/compact", "/unknown-command", "/tpl 'unterminated"} {
		if _, err := run(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
	pinned := write(t, cwd, ".sparrow/prompts/local-skill.md", "project $1")
	if got, err := run("/local-skill test"); err != nil || got.Text != "project test" {
		t.Fatalf("project priority: %+v %v", got, err)
	}
	if err := svc.ForgetDirectoryTrust(cwd); err != nil {
		t.Fatal(err)
	}
	write(t, home, "prompts/local-skill.md", "global")
	if _, err := Resolve(t.Context(), svc, cwd, Input{Text: "/local-skill test", CommandPath: pinned}, Input{}); err == nil {
		t.Fatal("revoked command silently switched sources")
	}
	if _, err := run("/fallback"); err == nil {
		t.Fatal("revoked skill ran")
	}
}

func TestReferencesAndEdit(t *testing.T) {
	cwd := t.TempDir()
	t.Setenv("HOME", cwd)
	p := write(t, cwd, "main.go", "PRIVATE CONTENT")
	write(t, cwd, "资料/中文 文档.md", "PRIVATE CONTENT")
	write(t, cwd, "second", "PRIVATE CONTENT")
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	write(t, cwd, "sample.png", b.String())
	raw := "user@example.org 看 @main.go，然后 @资料/\n@\"资料/中文 文档.md\" @" + p + " @~/second @sample.png @image:sample.png"
	out, err := Resolve(t.Context(), nil, cwd, Input{Text: raw}, Input{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"file: main.go", "dir: 资料/", "file: 资料/中文 文档.md", "file: " + filepath.Join(cwd, "second")} {
		if !strings.Contains(out.Text, want) {
			t.Errorf("missing %s in %q", want, out.Text)
		}
	}
	if strings.Contains(out.Text, "PRIVATE") || strings.Count(out.Text, "- file:") != 3 || len(out.Images) != 1 || out.Images[0].MIMEType != "image/png" {
		t.Fatalf("unexpected references %+v", out)
	}
	previous := out
	previous.Text = "/help @missing.png " + out.Text
	edit, err := Resolve(t.Context(), nil, cwd, Input{Text: "changed " + previous.EditableText()}, previous)
	if err != nil || edit.Text != "changed "+previous.Text || len(edit.Images) != 0 {
		t.Fatalf("reinterpreted history %+v %v", edit, err)
	}
	write(t, cwd, "invalid.jpg", "not an image")
	for _, bad := range []Input{{Text: "@missing"}, {Text: "@image:main.go"}, {Text: "@invalid.jpg"}, {Text: "@\"unfinished"}, {Text: "@sample.png", Images: make([]Image, MaxImages)}} {
		if _, err := Resolve(t.Context(), nil, cwd, bad, Input{}); err == nil {
			t.Errorf("accepted %q", bad.Text)
		}
	}
	if _, err := Resolve(t.Context(), nil, "", Input{Text: "@compose_test.go"}, Input{}); err == nil {
		t.Fatal("used process cwd")
	}
}

func TestIndexAndCursor(t *testing.T) {
	for _, git := range []bool{false, true} {
		cwd := t.TempDir()
		if git {
			if err := exec.Command("git", "init", "-q", cwd).Run(); err != nil {
				t.Fatal(err)
			}
		}
		write(t, cwd, ".gitignore", "*.log\nignored/\n")
		for _, name := range []string{"资料/file 1", "ignored/secret", "node_modules/omit", "debug.log"} {
			write(t, cwd, name, "")
		}
		idx := new(Index)
		for _, tc := range []struct{ q, want string }{{"资料/f", "资料/file 1"}, {"log", ""}, {"secret", ""}, {"omit", ""}, {cwd + "/资", cwd + "/资料/"}} {
			rows, err := idx.Candidates(t.Context(), nil, cwd, Token{Prefix: "@", Query: tc.q})
			if err != nil || tc.want == "" && len(rows) != 0 || tc.want != "" && (len(rows) != 1 || rows[0].Value != tc.want) {
				t.Errorf("git=%v q=%q: %+v %v", git, tc.q, rows, err)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := idx.Candidates(ctx, nil, cwd, Token{Prefix: "@"}); err == nil {
			t.Fatal("ignored cancellation")
		}
	}
	text := "看 @资料/xyz 保留"
	token, ok := AtCursor(text, 6)
	if !ok || token.Start != 2 || token.End != 9 || token.Query != "资料/" || token.Replacement("资料/file 1", false, text) != "@\"资料/file 1\"" {
		t.Fatalf("bad rune range %+v", token)
	}
	for _, s := range []string{"a@b.com", "a /new", "//help", "@done x"} {
		if _, ok := AtCursor(s, len([]rune(s))); ok {
			t.Errorf("unexpected token for %q", s)
		}
	}
}

func TestEditedReferencesRebuildOnlyGeneratedTail(t *testing.T) {
	cwd := t.TempDir()
	write(t, cwd, "a.go", "")
	write(t, cwd, "b.go", "")
	handwritten := "说明\n<referenced-files>\n保留手写内容\n</referenced-files>\n"
	run := func(text string, prev Input) Input {
		t.Helper()
		out, err := Resolve(t.Context(), nil, cwd, Input{Text: text}, prev)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := run(handwritten+"检查 @a.go", Input{})
	if first.EditableText() != handwritten+"检查 @a.go" {
		t.Fatal("user content lost")
	}
	replaced := run(strings.Replace(first.EditableText(), "@a.go", "@b.go", 1), first)
	again := run(replaced.EditableText()+" 继续", replaced)
	for _, text := range []string{replaced.Text, again.Text} {
		if !strings.HasPrefix(text, handwritten) || strings.Contains(text, "a.go") || strings.Count(text, hintStart) != 1 || strings.Count(text, "- file: b.go") != 1 {
			t.Fatalf("stale or duplicated hint %q", text)
		}
	}
	if got := run(handwritten+"不再引用", again).Text; got != handwritten+"不再引用" {
		t.Fatalf("hint retained: %q", got)
	}
}

func TestEditKeepsRemainingPathAlias(t *testing.T) {
	cwd := t.TempDir()
	abs := write(t, cwd, "a.go", "")
	for _, alias := range []string{"./a.go", abs} {
		remaining := "检查 @\"" + alias + "\""
		first, err := Resolve(t.Context(), nil, cwd, Input{Text: "@a.go " + remaining}, Input{})
		if err != nil || first.ReferenceHint != hintStart+"- file: a.go\n"+hintEnd {
			t.Fatalf("original: %+v, %v", first, err)
		}
		edited, err := Resolve(t.Context(), nil, cwd, Input{Text: remaining}, first)
		if err != nil || edited.ReferenceHint != hintStart+"- file: "+alias+"\n"+hintEnd || edited.EditableText() != remaining {
			t.Fatalf("alias lost: %+v, %v", edited, err)
		}
	}
}

func TestTemplateReferenceEditRoundTrip(t *testing.T) {
	cwd := t.TempDir()
	t.Setenv("SPARROW_HOME", t.TempDir())
	svc, err := settings.NewService(settings.Options{ConfigStore: config.NewMemoryStore(config.Config{}), TrustMgr: trust.NewMemoryManager()})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetDirectoryTrust(cwd, trust.Trusted); err != nil {
		t.Fatal(err)
	}
	write(t, cwd, ".sparrow/prompts/tpl.md", "检查 $1")
	write(t, cwd, "中文 文件.md", "private")
	const token = `@"中文 文件.md"`
	run := func(text string, prev Input) Input {
		t.Helper()
		out, err := Resolve(t.Context(), svc, cwd, Input{Text: text}, prev)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, raw := range []string{"/tpl " + token, "/tpl 正文 " + token} {
		first := run(raw, Input{})
		draft := first.EditableText()
		if !strings.Contains(draft, token) || strings.Contains(draft, hintStart) {
			t.Fatalf("%q draft = %q", raw, draft)
		}
		next := run(draft+" 继续", first)
		if !strings.Contains(next.ReferenceHint, "- file: 中文 文件.md\n") || next.EditableText() != draft+" 继续" {
			t.Fatalf("reference lost or duplicated: %+v", next)
		}
		removed := run(strings.Replace(next.EditableText(), token, "", 1), next)
		if removed.ReferenceHint != "" {
			t.Fatalf("reference retained: %+v", removed)
		}
	}
	omitted, err := Resolve(t.Context(), svc, cwd, Input{Text: "/tpl 正文 " + token, Terminal: []TerminalBlock{{"终端 1", token}}}, Input{})
	if err != nil || omitted.EditableText() != "检查 正文\n"+token {
		t.Fatal("terminal hid explicit reference", omitted, err)
	}
	manual := "正文" + hintStart + "- file: 中文 文件.md\n" + hintEnd
	old := run(token, Input{})
	if got := run(manual, old).EditableText(); got != manual {
		t.Fatalf("stripped pasted suffix: %q", got)
	}
	for _, body := range []string{manual, token + "\n" + manual} {
		first := run(body, Input{})
		edited := run("修改"+first.EditableText(), first)
		if first.EditableText() != body || edited.EditableText() != "修改"+body {
			t.Fatalf("lost handwritten suffix: %+v", edited)
		}
	}
}

func TestTerminalLiteralAfterReferences(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "manual.txt", "file")
	literal := "/new\n@image:missing.png\n```\n中文\n"
	for _, text := range []string{"", "看 @manual.txt"} {
		in := Input{Text: text, Terminal: []TerminalBlock{{"终端 1", literal}}}
		got, err := Resolve(t.Context(), nil, dir, in, Input{})
		if err != nil || len(got.Images) != 0 || len(got.Terminal) != 0 || !strings.HasSuffix(strings.TrimSuffix(got.Text, got.ReferenceHint), "[终端 1 · 终端输出]\n"+literal) {
			t.Fatal(got, err)
		}
		if (text != "") != strings.Contains(got.ReferenceHint, "manual.txt") {
			t.Fatal(got)
		}
		edited, err := Resolve(t.Context(), nil, dir, Input{Text: got.EditableText(), Terminal: got.EditableTerminal()}, got)
		if err != nil || edited.Text != got.Text {
			t.Fatal(edited, err)
		}
	}
}
