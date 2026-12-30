# Sparrow

Sparrow 是 [Sparrow Agent](https://github.com/sparrow-agent/sparrow-agent) 的原生 macOS 桌面客户端。你可以在不同窗口处理多个项目，从历史消息分出新会话，审批工具调用，导出对话，并在设置中管理模型、凭证和扩展。

## 安装 Beta

支持 **macOS 13 及以上的 Apple Silicon Mac**。Beta 使用 ad-hoc 签名，尚未获得 Apple 公证。首次安装请从[发布列表](https://github.com/sparrow-agent/sparrow/releases)确认目标版本已发布。

以 `v0.1.0-beta.1` 为例，下载该版本的 [DMG](https://github.com/sparrow-agent/sparrow/releases/download/v0.1.0-beta.1/sparrow-0.1.0-beta.1-arm64.dmg) 和 [SHA256SUMS](https://github.com/sparrow-agent/sparrow/releases/download/v0.1.0-beta.1/SHA256SUMS)，放在同一目录。在该目录运行以下命令。

```sh
shasum -a 256 sparrow-0.1.0-beta.1-arm64.dmg
grep '  sparrow-0.1.0-beta.1-arm64.dmg$' SHA256SUMS
```

1. 核对两行文件名和摘要。来源不明、缺少记录或摘要不同都请停止安装。
2. 打开 DMG，将 Sparrow.app 拖入可写的「应用程序」目录，推出镜像，再从 Finder 启动。
3. 如果 macOS 因未公证而阻止打开，确认来源和摘要后，可在「系统设置 → 隐私与安全性」中仅对 Sparrow 选择「仍要打开」。若系统报告损坏或恶意软件，请停止安装。

## 更新与恢复

在「设置 → 关于与更新」检查更新，安装完成后先保存工作，再按提示重启。Beta 默认接收预发布版，关闭后仅检查稳定版。应用内更新会验证归档签名，首装 DMG 需单独校验。

更新失败时可在同一页面打开日志目录。反馈前请去除个人信息。若应用无法启动，请退出 Sparrow，从原版本的发布页重新下载并校验 DMG，再替换应用，保留用户数据目录。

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
