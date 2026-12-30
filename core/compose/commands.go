// Package compose resolves desktop prompt syntax without granting tool access.
package compose

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/kballard/go-shellquote"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow/core/settings"
)

type Extensions interface {
	ListExtensions(string) (settings.ExtensionsSnapshot, error)
}

type Command struct {
	Name, Source, Description, Path string
	skill, projectTemplate          bool
}

var builtins = []Command{
	{Name: "help", Description: "输入帮助"},
	{Name: "new", Description: "新建会话"},
	{Name: "model", Description: "选择模型"},
	{Name: "think", Description: "选择思考等级"},
	{Name: "compact", Description: "压缩当前会话（可能调用模型）"},
}

func IsLocal(name string) bool {
	return slices.ContainsFunc(builtins, func(c Command) bool { return c.Name == name })
}

// Slash only recognizes commands at the beginning of a draft. A doubled
// slash escapes a literal command. Existing branch text is already expanded.
func Slash(text, previous string) (name, args string) {
	if !strings.HasPrefix(text, "/") || strings.HasPrefix(text, "//") {
		return "", ""
	}
	head := text
	if i := strings.IndexFunc(text, unicode.IsSpace); i >= 0 {
		head, args = text[:i], strings.TrimSpace(text[i:])
	}
	if previous == head || (strings.HasPrefix(previous, head) && strings.IndexFunc(previous, unicode.IsSpace) == len(head)) {
		return "", ""
	}
	return head[1:], args
}

// Commands takes a fresh trust-aware snapshot. The CLI registers skills
// after global templates but below project templates and built-in actions.
func Commands(ext Extensions, cwd string) ([]Command, error) {
	var snapshot settings.ExtensionsSnapshot
	if ext != nil {
		if !filepath.IsAbs(cwd) {
			cwd = ""
		}
		var err error
		snapshot, err = ext.ListExtensions(cwd)
		if err != nil {
			return nil, err
		}
	}
	all := make(map[string]Command)
	for _, t := range snapshot.Templates {
		all[t.Name] = Command{Name: t.Name, Source: "模板 · " + string(t.Scope), Description: t.Description, Path: t.Path, projectTemplate: t.Scope == config.ScopeProject}
	}
	for _, sk := range snapshot.Skills {
		if prev, ok := all[sk.Name]; ok && prev.projectTemplate {
			continue
		}
		all[sk.Name] = Command{Name: sk.Name, Source: "Skill · " + string(sk.Scope), Description: sk.Description, Path: sk.Path, skill: true}
	}
	result := slices.Clone(builtins)
	for i, b := range result {
		result[i].Source = "内置"
		delete(all, b.Name)
	}
	for _, c := range all {
		result = append(result, c)
	}
	slices.SortFunc(result[len(builtins):], func(a, b Command) int { return cmp.Compare(a.Name, b.Name) })
	return result, nil
}

func expand(ext Extensions, cwd, name, args, selectedPath string) (string, error) {
	if IsLocal(name) {
		return "", fmt.Errorf("/%s 是本地操作，不能作为消息发送", name)
	}
	commands, err := Commands(ext, cwd)
	if err != nil {
		return "", err
	}
	for _, c := range commands {
		if c.Name != name {
			continue
		}
		if selectedPath != "" && c.Path != selectedPath {
			return "", fmt.Errorf("/%s 来源已变化，请重新选择", name)
		}
		if c.skill {
			detail, err := config.LoadSkillBody(c.Path)
			if err != nil {
				return "", err
			}
			if strings.Contains(detail.Body, "$ARGUMENTS") {
				return strings.ReplaceAll(detail.Body, "$ARGUMENTS", args), nil
			}
			if args == "" {
				return detail.Body, nil
			}
			return detail.Body + "\n\n" + args, nil
		}
		parts, err := shellquote.Split(args)
		if err != nil {
			return "", fmt.Errorf("模板参数引号或转义不完整：%w", err)
		}
		body, err := config.LoadTemplateBody(c.Path)
		if err != nil {
			return "", err
		}
		return config.ExpandTemplate(body, parts), nil
	}
	return "", fmt.Errorf("未知或不可用的命令 /%s，请检查目录信任或输入 /help", name)
}
