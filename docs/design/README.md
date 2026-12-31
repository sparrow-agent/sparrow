# Sparrow 桌面端设计

**v1 · Stage 3 修订已确认**　[六张主界面稿](mockups/v1/README.md) · [Codex 参考分析](references/codex/README.md)

| 文档 | 解决的问题 |
| --- | --- |
| [UX-AUDIT](UX-AUDIT.md) | 现状、源码依据、业务能力与 A1–A12 验收场景 |
| [UX-SPEC](UX-SPEC.md) | 用户任务、权限边界、快捷键、异常恢复 |
| [UI-SPEC](UI-SPEC.md) | 各页面布局、状态、窗口尺寸和图稿差异 |
| [DESIGN-SYSTEM](DESIGN-SYSTEM.md) | 颜色、字体、间距、组件、布局、交互、动效、可访问性、外观 |
| [REDESIGN-PLAN](REDESIGN-PLAN.md) | 交付顺序、依赖、待验证项和验收证据 |

现状截图索引在 [current](current/)，外部参考在 [references](references/)，静态设计稿在 [mockups](mockups/)，[prototypes](prototypes/) 预留给评审后的原型。设计目标和现状分开维护。图中“按需审批”按 UX 规格改为权限说明，色彩和状态按设计系统执行。

## Stage 3 实施进度

PR #10（`61448a8`）已合入[六批重构](UI-CHANGESET.md)。本轮已确认 UX §8、UI §4 和设计系统 §10。3A-1 实现独立设置窗、桌面偏好和按焦点分发菜单。3A-2 支持多个工作窗和按会话聚焦。默认关闭最后一个工作窗会隐藏，点击 Dock 图标可恢复。3A-3 接入系统托盘、Dock、通知、登录启动、Finder 和全局快捷键。通用页可关闭常驻。3B 已接入签名更新、启动回滚提示、日志入口与 macOS 发布流水线。

2026-12-31，多轮会话修复（#23）与输入框增强（#24）合入后，用户确认本地真机回归通过。真实 Beta 首装和应用内升级待发布后按[发布验收记录](../release.md#真实验收记录)验证。

配套设计仓库 `design/docs/specs/sparrow/` 中的 `stage3a-desktop-integration.md`、`stage3b-updater-and-release-ci.md` 和 `stage3-e2e-checklist.md` 分别维护桌面契约、发布流程和验收证据。旧截图与重构计划保留原始时间点。

## 现状截图基线

基于 `19c955d`（Stage 2B），使用 MyGo v1.0.0-beta.16 在 macOS 上截取原生窗口内容区。[页面索引](current/README.md) 列出了 24 张 2560 × 1536 的本地截图。

会话由 SDK 写入临时目录，包含示例对话、分支、失效项目和扩展样例。凭证页使用空配置，诊断页使用精简环境。现状截图及 Codex 参考截图含个人信息，原图仅在本地保留。

覆盖当前应用的主视图、设置标签页及常用交互。未触发真实模型请求、运行中审批、系统文件选择器或图片预览。计划中的文件树、Diff、Worktree 和终端尚未接入此版本的主窗口。
