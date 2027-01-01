# Stage 5 macOS 回归记录

2027-01-01，macOS 27.3 arm64，Go 1.27.3，MyGo v1.0.0-beta.16。测试使用临时项目和本地测试服务。下表按 [UX 审查 §8.2](design/UX-AUDIT.md) 记录 T14、T15 自动化覆盖，列举可复跑的测试。每行仅对应部分场景，完整的人工验收仍待执行。

```sh
export GOWORK=off
make check mygo-vet
SPARROW_TEST_TERMINAL=1 go test -race -count=1 ./app/terminal ./app/views/shell
```

| 路径 | 自动化覆盖 | 人工复测重点 |
| --- | --- | --- |
| A1 | TestAppStoreDraftFirstAutoCreatesAndSends | 目录消失、首次发送前确认 |
| A2 | TestApprovalAcrossTick、TestSystemApprovalClick | 隐藏窗口和关闭通知权限时定位审批 |
| A3 | TestComposerIMEKeyRoutingAndAbortShortcut、TestTerminalPanel | 系统输入法候选、原生菜单、⌘W |
| A4 | TestComposerStateImagesValidationAndLimits | 混合拖入、超限及切换会话 |
| A5 | TestChatViewConflictBannerAndReload | CLI 并发写入、重载失败与重试 |
| A6 | TestMarkdownOnLinkAndImagePreviewAndThemeSwitch | 长回复滚动与完整复制 |
| A7 | TestAppStoreBranchEditCancelRestoresDraftAndSubmitRoutes | 深层分支与图片原文 |
| A8 | TestExportDialogCapturesSessionBeforeAsyncSave | 三种格式和敏感信息选项 |
| A9 | TestCreateSessionDefaultDuplicateModelIDRespectsConfigProvider | 跨服务商切换和迟到的拉取结果 |
| A10 | TestDefaultFieldConflictRequiresChoice、TestSettingsStateCredentialWipeAndExtensions | 凭证保存失败与重试 |
| A11 | TestOlderTrustReadCannotRevertApproval | 撤销信任和插件超时 |
| A12 | TestNativeTerminalPanel、TestSchedulePage、TestTerminalPanel | 系统外观切换、多屏、VoiceOver、放大后键盘遍历 |

MyGo 测试模拟浅深色切换、800×600 到 1440×900 和 100%、125%、150% 缩放，检查关键操作与焦点。真实 PTY 测试覆盖两项目各两标签、按键路由和清理。无窗口测试不能验证系统菜单、辅助功能朗读、真实通知权限、登录启动或物理屏幕上的遮挡。安装与更新另见[发布手册](release.md)。
