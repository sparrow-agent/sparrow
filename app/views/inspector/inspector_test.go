package inspector

import (
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

func TestInspectorRendersContextBranchModelUsageAndActions(t *testing.T) {
	cs := state.NewChatState(nil, state.ChatStateOptions{})
	cs.ApplySnapshot(&runner.SessionSnapshot{
		SessionID:     "sess-1",
		Title:         "验证会话恢复逻辑",
		Cwd:           "/work/sparrow-demo",
		Model:         "anthropic/claude-sonnet-4",
		Provider:      "anthropic",
		ThinkingLevel: "high",
		LeafID:        "leaf-2",
		Status:        runner.SessionStatus{SessionID: "sess-1", State: runner.StateIdle},
		Tree: timeline.TreeSnapshot{
			LeafCount: 2,
			Nodes: []timeline.TreeNode{
				{EntryID: "root-1", EntryType: "message", Role: "user", Preview: "优化会话搜索", OnActivePath: true},
				{EntryID: "leaf-2", EntryType: "message", Role: "assistant", Preview: "已添加防抖", OnActivePath: true},
			},
		},
		Timeline: timeline.Snapshot{
			Usage: timeline.UsageSnapshot{
				ContextUsedTokens:   84000,
				ContextWindowTokens: 100000,
				ContextUsageRatio:   0.84,
				HasCacheActivity:    false,
				TotalCostUSD:        0,
			},
		},
	})

	closed := false
	treeOpened := false
	compacted := false

	tt := ui.NewTester(func() {
		ui.OnCleanup(cs.Dispose)
		ui.Box().Style(s.Width(296), s.Height(720)).Children(func() {
			View(cs, nil, Options{
				OnClose:    func() { closed = true },
				OnOpenTree: func() { treeOpened = true },
				OnCompact:  func() { compacted = true },
			})
		})
	}, 296, 720)
	defer tt.Close()

	tt.Frame()
	for _, want := range []string{"会话详情", "sparrow-demo", "优化会话搜索", "已添加防抖", "当前", "claude-sonnet-4", "anthropic", "high", "查看说明", "84%", "上下文占用较高，可考虑压缩", "暂无统计", "压缩上下文"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in inspector, texts=%v", want, tt.Texts())
		}
	}

	if err := tt.Click("优化会话搜索"); err != nil {
		t.Fatalf("click non-current branch node to preview: %v", err)
	}
	tt.Frame()
	if !tt.HasText("切换到此节点") || !tt.HasText("取消预览") {
		t.Fatalf("expected inline branch preview controls, texts=%v", tt.Texts())
	}
	if err := tt.Click("取消预览"); err != nil {
		t.Fatalf("click cancel preview: %v", err)
	}
	tt.Frame()

	if err := tt.Click("展开完整分支树"); err != nil {
		t.Fatalf("click expand tree: %v", err)
	}
	if !treeOpened {
		t.Fatal("expected OnOpenTree invoked")
	}

	if err := tt.Click("压缩上下文"); err != nil {
		t.Fatalf("click compact: %v", err)
	}
	if !compacted {
		t.Fatal("expected OnCompact invoked")
	}

	if err := tt.Click("关闭详情"); err != nil {
		t.Fatalf("click close: %v", err)
	}
	if !closed {
		t.Fatal("expected OnClose invoked")
	}

	for _, dark := range []bool{false, true, false} {
		tt.SetDark(dark)
		tt.Frame()
	}

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked: %v", untracked)
	}
}
