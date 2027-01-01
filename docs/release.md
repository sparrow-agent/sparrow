# Sparrow 发布操作

## 日常检查与每日快照

PR 和 main push 仅运行 Ubuntu 检查，包括 Apple Silicon 交叉编译和发布工具测试。北京时间每天 03:17，macOS regression 检查 main 当前提交。最近一次实际运行若已完成全部回归并上传 DMG，则在 Ubuntu 跳过。失败后次日重试，沿用同一提交的 Issue 告警。

需要立即验证时，在 Actions → macOS regression → Run workflow 选择分支。手动运行会强制执行 vet、编译、race 测试、MyGo 检查、无密钥打包和上传。在运行页下载 sparrow-darwin-arm64，保留 7 天。快照过期后可手动重新生成。

## 发版前

- 仅支持 macOS 13+ Apple Silicon。版本采用 `X.Y.Z-beta.N` 或 `X.Y.Z`。在同一 PR 更新 mygo.json、CHANGELOG.md 对应章节和 README 下载示例。发布日确定后在章节标题补上实际日期。发布说明使用二级标题，正文避免在代码块中使用版本标题。
- 在可信的 main 提交上运行 `GOWORK=off make check mygo-vet release-check release-snapshot`。每日 DMG 仅用于冒烟。快照会清理 dist/darwin-arm64 和 dist/SHA256SUMS，不读取签名密钥。
- 首次发布前备份配对私钥并在受保护的 GitHub Environment `release` 中配置必需审批人和标签规则，再设置该环境专用 Secret `MYGO_UPDATER_PRIVATE_KEY`。不要设置同名仓库级密钥。脚本无法防止标签提交篡改工作流，须限制仓库写权限和 v* 标签创建、修改权限，只允许审核过的发布提交使用签名密钥。不得将私钥写入版本库、日志或制品。
- 确认发版授权后，对已通过检查的提交创建并推送与配置相同的 v 前缀标签。合并 PR 不会触发发布。

## 正式版签名

每个发布标签都独立验证和打包，不复用每日快照。Beta 继续使用 ad-hoc 签名。稳定版还需在 release 环境提供 MACOS_CERTIFICATE（Base64 编码的 Developer ID Application 证书及私钥 P12）、MACOS_CERTIFICATE_PASSWORD、APPLE_ID、APPLE_TEAM_ID 和 APPLE_APP_PASSWORD（应用专用密码）。仅在 GitHub 托管的临时 macOS 构建机配置钥匙串。MyGo 对应用和 DMG 签名并公证，上传前检查签名和公证票据。任一步失败都保留草稿，禁止降级为 ad-hoc 发布。首次正式发版前须用真实证书演练并核对升级兼容性。

## 草稿与重试

1. prepare 核对标签、提交属于 main 历史和说明，创建草稿或复用同目标的草稿。仓库查询失败、已公开、目标或说明变化时停止。
2. build-macos 用锁定的 MyGo 生成包并签名。脚本的 `--upload` 在本地校验后按草稿 ID 上传，避免 MyGo 自带上传命令自动创建草稿或混入旧校验值。清单最后上传。签名字段仅做结构检查，安装时由客户端验签。
3. publish 跨版本排队，只有高于现有稳定版本的正式版才设为 latest。核对全部远端资产的文件名、状态与 SHA-256，再次核对标签和草稿，公开后读取指定版本的更新清单。Beta 标记为 Prerelease 并禁止设为 latest。
4. 失败时先核对草稿和失败步骤。只对未公开且目标未变的草稿重跑。若存在预期外资产，先查明来源。发布期间不要手工编辑或公开草稿。公开后的校验失败需先只读排查，修正发新版本。

## 真实验收记录

| 项目 | 状态 |
| --- | --- |
| beta.1 发布链接、提交、DMG 摘要、macOS 版本与 Finder 首次启动提示 | 待实测 |
| beta.2 发布链接、提交、归档摘要、全量下载和重启版本 | 待实测 |
| 会话与分支、设置、托盘、通知授权、登录项和全局快捷键 | 待实测 |
| 增量包及失败后全量恢复 | 有基准时另测 |
| 首次启动异常与恢复 | [隔离演练](stage3b-1-rehearsal.md) |

使用独立测试账户和业务目录，记录脱敏日志。beta.1 从固定标签下载安装，推出镜像后从 Finder 启动。beta.2 通过已安装的 beta.1 检查更新，记录实际下载类型，保留升级前后数据和权限对照。若命中增量，另行验证全量更新。

多个版本的 publish 共用队列。若因队列已满或手动取消而未执行，先核对草稿，再重新运行。

## Stage 5 macOS 回归

快照与上传前均校验 Contents/Resources/libghostty-vt.dylib 为包内普通文件、arm64 且签名有效。make release-snapshot 还执行 `bash scripts/check-terminal-bundle.sh`。脚本在临时副本中替换主程序为 Go 测试，清空环境并隔离 HOME，检查 LibraryPath、加载动态库、启动登录 Shell 并验证目录和退出码。系统提供 sandbox-exec 时仅对探针及其子进程禁网，缺少该命令时单独记录离线检查待验。开发缓存或 MYGO_GHOSTTY_VT 不能作为通过依据。失败时检查锁定的 MyGo 插件和构建日志，重新构建整包，禁止手工补库。

| 范围 | 操作与证据 |
| --- | --- |
| 快照 | 记录提交、机器、日期、DMG 摘要、签名及探针日志。快照不用于正式升级。 |
| 隔离演练 | 仅使用独立标识、临时密钥与可丢弃副本。按[既有演练](stage3b-1-rehearsal.md)复测损坏归档验签失败与启动失败回滚，保留旧版本、恢复结果和触发记录。 |
| T16 干净账户 | 安装指定 DMG 并推出，离线从 Finder 启动，验证登录 Shell 目录、PATH 和随包加载。联网后复测登录启动、托盘隐藏后派发、通知定位与拒绝通知时的待处理入口。 |
| T17 两版升级 | 留下终端前后台进程、审批和草稿。首次取消重启后核对进程与任务不变，再确认重启。核对旧进程已退出、设置和会话保留、历史收尾、下次执行时间与无重复派发。 |
| T18 真实发布 | 记录两版发布链接、签名、摘要与实际升级结果。隔离故障演练和正式升级分别记账。没有真实升级记录时保持待验。 |

本轮 T16–T18 的干净账户与真实版本验证待验。遇到库加载失败先排除环境覆盖，重新安装校验过的 DMG。遇到异常退出先检查任务历史，确认副作用后再决定是否手动执行。

### 2027-01-01 本地回归证据

- macOS 27.3 arm64，Go 1.27.3，MyGo v1.0.0-beta.16。源码基于 740cf46，叠加本次发布检查变更。无密钥快照 0.1.0，15 项发布工具测试通过。DMG SHA-256 为 `8daf3fea667a557acc553e0af006729d66257dfb6ee874b8824832b5d8657c49`，仅标识这次本地构建。
- 只读挂载镜像后，应用和库均通过 codesign 校验，lipo 报告 arm64，动态库与构建输出逐字节一致。镜像中应用的临时副本在空 HOME、禁网环境通过 TestBundleLogin。已推出镜像。
- 单独运行锁定版本 MyGo 的 TestUpdater、TestUpdaterDelta、TestUpdaterCanceledBeforeCommit、TestUpdaterRollback，验签拒绝、增量回退、提交前取消和启动回滚通过。上述用例使用框架测试数据，未安装或发布两个真实 Sparrow 版本。
