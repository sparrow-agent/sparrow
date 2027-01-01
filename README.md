# Sparrow

Sparrow 是 [Sparrow Agent](https://github.com/sparrow-agent/sparrow-agent) 的原生 macOS 桌面客户端。你可以在不同窗口处理多个项目，从历史消息分出新会话，审批工具调用，导出对话，并在设置中管理模型、凭证和扩展。

## 安装

支持 **macOS 13 及以上的 Apple Silicon Mac**。首次安装请从[发布列表](https://github.com/sparrow-agent/sparrow/releases)确认目标版本已发布。

以 `v0.1.0` 为例，下载该版本的 [DMG](https://github.com/sparrow-agent/sparrow/releases/download/v0.1.0/sparrow-0.1.0-arm64.dmg) 和 [SHA256SUMS](https://github.com/sparrow-agent/sparrow/releases/download/v0.1.0/SHA256SUMS)，放在同一目录。在该目录运行以下命令。

```sh
shasum -a 256 sparrow-0.1.0-arm64.dmg
grep '  sparrow-0.1.0-arm64.dmg$' SHA256SUMS
```

1. 核对两行文件名和摘要。来源不明、缺少记录或摘要不同都请停止安装。
2. 打开 DMG，将 Sparrow.app 拖入可写的「应用程序」目录，推出镜像，再从 Finder 启动。
3. 若 macOS 提示无法验证开发者、应用损坏或含有恶意软件，请停止安装并核对下载来源。

## 终端与定时任务（main 开发版，未发布）

以下功能未包含在 v0.1.0 中。已安装版本请以对应发布标签的 README 为准。

在已确认工作目录的会话中，使用顶栏「终端」、显示菜单或 Control + 反引号切换面板。收起不会结束 Shell。⌘K 搜索会话，清屏使用终端菜单。选区可添加到对话，核对敏感信息后再发送。关闭终端会结束前后台进程。

从侧栏「定时任务」新建任务，核对项目、模型、时区、提示词与未来触发时间后保存并启用。每次运行会创建会话，可能产生模型费用。工具仍按原权限请求审批，等待期间不会重复执行。通知不可用时从「待处理」进入，或在任务详情中中止。停用只停止后续触发，删除任务保留历史会话。

定时任务依赖 Sparrow 进程运行。需要常驻时启用托盘常驻并检查登录启动。退出、关机期间不会调度，恢复后不会集中补跑。更新重启前保存草稿并处理审批，取消确认可继续当前工作。

## 更新与恢复

在「设置 → 关于与更新」检查更新，安装完成后先保存工作，再按提示重启。如需试用预发布版，可开启 Beta 通道。关闭后仅检查稳定版。应用内更新会验证归档签名，首装 DMG 需单独校验。

更新失败时可在同一页面打开日志目录。反馈前请去除个人信息。若应用无法启动，请退出 Sparrow，从原版本的发布页重新下载并校验 DMG，再替换应用，保留用户数据目录。

开发版（未发布）的终端库加载失败时，先检查是否设置了 MYGO_GHOSTTY_VT 并移除意外覆盖。已安装版本应随包提供 libghostty-vt.dylib。完全退出后重新启动，仍失败则用已校验的同版 DMG 替换应用。不要自行替换包内动态库。

## 开发

在 Apple Silicon Mac 上安装 Go 1.27.3、Xcode 命令行工具、jq 和 Python 3.9+。MyGo 工具版本由 go.mod 锁定。

```sh
export GOWORK=off
make dev
make check
go build ./...
make mygo-vet release-check
make release-snapshot
```

参见[更新记录](CHANGELOG.md)、[发布流程](docs/release.md)和[隔离升级演练](docs/stage3b-1-rehearsal.md)。
