package timeline

import (
	"encoding/json"
	"io/fs"
	"path/filepath"
	"strings"
)

// ReviewPath only resolves structured arguments from a matched successful
// execution. The workspace independently enforces the filesystem boundary.
func (tc *ToolCallItem) ReviewPath(cwd string) (string, string) {
	if tc.Status != ToolCompleted || tc.IsError || (tc.ToolName != "edit" && tc.ToolName != "write") {
		return "", ""
	}
	if !tc.ResultMatched || tc.ToolCallID == "" {
		return "", "缺少成功的工具结果"
	}
	if !filepath.IsAbs(cwd) || tc.History && (tc.SourceDir == "" || filepath.Clean(tc.SourceDir) != filepath.Clean(cwd)) {
		return "", "无法核实原工作目录"
	}
	p := tc.ArgumentPath()
	if p == "" {
		return "", "缺少文件路径"
	}
	if filepath.IsAbs(p) {
		p = strings.TrimPrefix(p, strings.TrimSuffix(filepath.Clean(cwd), "/")+"/")
	}
	if !fs.ValidPath(p) || p == "." || strings.ContainsRune(p, 0) {
		return "", "文件不在可浏览范围"
	}
	for _, part := range strings.Split(p, "/") {
		if strings.EqualFold(part, ".git") {
			return "", "无法查看 Git 元数据"
		}
	}
	return p, ""
}

func (tc *ToolCallItem) ArgumentPath() string {
	var args struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(tc.Arguments, &args) != nil {
		return ""
	}
	return args.Path
}
