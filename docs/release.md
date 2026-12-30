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
