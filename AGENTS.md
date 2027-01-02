# AGENTS.md — `sparrow` 工程与 MyGo 开发约定

本文件面向所有在本仓库协作的人类开发者与 AI 工具。所有 API 约定均基于本地模块缓存中**已核实的 `github.com/egoist/mygo@v1.0.0-beta.16` 源码与文档**编写，严禁凭训练记忆臆造旧版或不存在的 MyGo API。

---

## 1. 架构红线

1. **`core/` 严禁依赖 MyGo**：`core/` 承载全部 UI 无关业务逻辑，CI 强制校验：
   ```sh
   make check-arch
   # 等价于: go list -deps ./core/... | grep -E '^github\.com/egoist/mygo(/|$)'  (必须为空)
   ```
2. **`app/` 只消费 `core/` 与 SDK 纯数据类型**：严禁在 `app/` 中直接调用 `agent.Session` 的运行态方法或绕过 `sparrow-agent` 公开包解析/修改 `~/.sparrow/sessions/*.jsonl`。
3. **默认不开本地网络端口**：桌面端全部走进程内 Go 调用，不监听本地 HTTP 端口。
4. **纯原生 UI，无前端工具链**：不使用 WebView、HTML/JS、Node.js 或 Vite。

---

## 2. 版本锁定与升级回归流程

* Go 版本：`1.27.3`（`go.mod` 与 CI 统一）。
* MyGo 版本：**精确锁定 `github.com/egoist/mygo v1.0.0-beta.16`**，CLI 通过 `go.mod` 中的 `tool github.com/egoist/mygo/cmd/mygo` 精确绑定。
* 上游 SDK 基线：`github.com/sparrow-agent/sparrow-agent v0.5.2`（本地可通过父目录 `../go.work` 联调，提交前必须通过 `GOWORK=off` 校验）。
* **升级 MyGo 流程**：
  1. 单独开升级 PR，同步更新 `go.mod` 中的 `require` 与 `tool`；
  2. 核对新版 `$(go env GOMODCACHE)/github.com/egoist/mygo@<ver>/` 的 API 变更并更新本文件；
  3. 完整复跑 `cmd/mygo-poc` 全部 5 项门禁（P5 / P2 / P1 / P3 / P4）并更新 PoC 报告。

---

## 3. Retained UI + Signal 写法规范（基于 `v1.0.0-beta.16` 核实）

MyGo 1.0 采用 **Retained + Solid 2 风格响应式图**，**不是** immediate-mode：

* **视图函数只运行一次**：传给 `ui.View(fn)`、`ui.Show`、`ui.For`、`ui.List` row 的函数在挂载时构造一次元素树，后续仅由 `ui.Signal` / `ui.Memo` / `ui.Store` 驱动局部更新。
* **禁用写法**：
  * 不要在组件函数体、`ui.Effect`、`ui.Memo` 或属性绑定中写 `Signal`（开发期会触发 `OwnedWrites` 告警；只在事件回调、`ui.Watch` apply 或 `c.Post` 中写）。
  * 不要在 `ui.Watch` / `ui.Effect` 中先对普通 Go 变量做提前 `return`，导致首轮未读取任何 Signal 而永远不再触发。
  * 不要假定 `Signal` 并发安全——**`internal/reactive/reactive.go:29` 明确声明 reactive graph 运行在单一 UI goroutine 上，非并发安全**。
* **已核实的最小示例**：
  ```go
  count := ui.NewSignal(0)
  ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(8)).Children(func() {
      ui.Textf("Count: %d", count)
      ui.PrimaryButton("+1").OnClick(func() {
          count.Update(func(n int) int { return n + 1 })
      })
  })
  ```
* **主题切换**：使用 `mygo.Theme.SetSource(mygo.ThemeLight | mygo.ThemeDark | mygo.ThemeSystem)`，配色引用 `s.Palette.*`（如 `Background`、`Surface`、`SurfaceHover`、`SurfacePressed`、`Border`、`Text`、`TextMuted`、`Accent`、`AccentText`、`Danger`、`Warning`、`Success`、`Selection`、`Focus`），元素会自动跟随明暗变化。
* **打包配置 `mygo.json`**：位于仓库根目录，核心字段为 `name`、`slug`、`identifier`、`version`、`main`（如 `"./cmd/sparrow-desktop"`）、`out`（默认 `"dist"`）、`macos.formats`（如 `["dmg"]`）。省略 `signingIdentity` 与 `notarize` 时默认走本地 ad-hoc 签名。

---

## 4. 官方文档与核心包路径索引

所有文档位于本地模块缓存 `MYGO="$(go env GOMODCACHE)/github.com/egoist/mygo@v1.0.0-beta.16"`：

| 主题 | 文档路径（相对 `$MYGO`） | 包 / 关键已核实签名 |
| :--- | :--- | :--- |
| 配置与 `mygo.json` | `docs/configuration.md` | `cmd/mygo/config.go`（`Main`、`Out`、`MacOS.Formats`） |
| 响应式 / 异步 / 写信号纪律 | `docs/ui/data.md` | `ui.NewSignal`、`ui.NewMemo`、`ui.NewAsync`、`ui.Watch`、`ui.Effect`、`ui.Flush` |
| 布局与分栏 | `docs/ui/layout.md`、`docs/ui/split.md` | `ui.Column`、`ui.Row`、`ui.Box`、`ui.Split(size, first, second)` |
| Tabs | `docs/ui/tabs.md` | `ui.Tabs(tab, labels...)`、`ui.TabPanels(tab, fns...)` |
| 虚拟化长列表 | `docs/ui/list.md` | `ui.List(items, key, row)`、`RowStyle`、`ScrollTo`、`Visible` |
| 流式 Markdown | `docs/ui/markdown.md` | `github.com/egoist/mygo/ui/markdown`: `markdown.View(src, opts)`、`markdown.Stream(src, done, opts)`、`markdown.CopyData` |
| 多行输入框 / IME / 粘贴 | `docs/ui/text-input.md` | `ui.TextArea(sig).Lines(min, max).OnTextKey(func(ui.TextKey) bool).OnPaste(func(text string) bool)`、`Composing() bool` |
| 拖拽与剪贴板 | `docs/ui/drag-and-drop.md`、`examples/drag-drop/`、`examples/clipboard/` | `el.OnFileDrop(func([]string))`、`el.OnDataDrop(opts, fn)`、`ui.Current().Clipboard().Data(transfer.PNG)`、`mygo.Clipboard.ReadFormat(transfer.PNG)` |
| 帧回调 | `ui/afterframe.go`、`ui/frameclock.go` | `ui.AfterFrame(func())`、`ui.OnFrame(func(ui.Frame) bool)` |
| 内置终端 | `docs/plugins/terminal.md`、`examples/terminal/` | `github.com/egoist/mygo/plugins/terminal`: `terminal.New(terminal.Options{})`、`terminal.View(term)`、`term.Close()`、`terminal.LibraryPath()`（`libghostty-vt` 无 cgo 运行时加载） |
| 样式 | `docs/ui/styling.md` | `s "github.com/egoist/mygo/style"`（`s.Of`、`s.Fill`、`s.Grow`、`s.Palette`、`s.Dynamic`） |
| 代码高亮 | `ui/syntax/` | `github.com/egoist/mygo/ui/syntax` |

---

## 5. 线程纪律

* **UI 主线程严禁执行阻塞 IO**（命令执行、文件/Git 扫描、Agent 运行态调用、网络请求）。
* **跨 goroutine 回写 UI 状态**：在视图挂载时通过 `c := ui.Current()` 保存窗口上下文，后台 goroutine 只能通过 `c.Post(func() { ... })`（或 `win.Update(func() { ... })`）投递闭包到主线程再读写 `ui.Signal` / 调用 `list.ScrollTo` 等方法。
* **无窗口单元测试**：使用 `ui.NewTester(view, w, h)` + `tt.Frame()` 驱动 `c.Post` 队列，确保 `go test -race` 覆盖并发投递逻辑。

---

## 6. 提交前校验命令

```sh
# 完整预提交检查（格式化、go.mod 整洁、分层红线、go vet、race 单测）
make check

# 脱离本地 go.work 的防假绿校验（与 CI 环境一致）
GOWORK=off go build ./...
GOWORK=off go test -race ./core/... ./cmd/mygo-poc/...

# 启动空壳桌面端 / PoC 回归套件 / 打包本地 ad-hoc dmg
make dev
make poc ARGS="--tab=p5"
make poc-race ARGS="--tab=p5"
make build-dmg
```

---

## 7. UI/UX 设计与开发约束

涉及 Sparrow 界面或用户交互的设计、原型与开发任务，开始前必须阅读以下三份规范。变更涉及多个方面时，同步更新对应文档。

| 设计基线 | 何时更新 |
| --- | --- |
| [UX-SPEC.md](docs/design/UX-SPEC.md) | 新增或改变用户操作流程、快捷键、状态转换、权限边界或异常恢复方式 |
| [UI-SPEC.md](docs/design/UI-SPEC.md) | 新增页面或调整信息层级、功能布局、组件组合、窗口适配规则 |
| [DESIGN-SYSTEM.md](docs/design/DESIGN-SYSTEM.md) | 新增或修改通用组件、设计变量、交互状态、动效、外观或可访问性规则 |

* **优先复用**已有组件和语义化设计变量。新增通用组件时，在设计系统中记录用途、尺寸、适用状态、浅深色表现、键盘操作与读屏名称。
* **先处理规范冲突**。设计稿与规范不一致时，先核对文档中已记录的修订。确需改变现行规则时，先评审变更及影响范围，更新相关规范后再实现。
* **验证用户路径**。按变更范围对照 [UX 审查第 8.2 节](docs/design/UX-AUDIT.md) 的 A1–A12 场景，检查关键操作、空状态、错误恢复、键盘导航和焦点返回。
* **验证外观与布局**。UI 实现须同时验证浅色与深色模式，并检查受影响页面在跟随系统切换、窄窗口和文字放大时的表现。交付时说明已验证的场景与尚未验证的项目。
