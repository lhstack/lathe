# Lathe

Lathe 是一个桌面 AI Agent 应用，面向在本地工作目录里阅读代码、编辑文件和执行任务的工作流。应用使用 Go、Wails、React 和 SQLite，Agent 内核基于 [Eino](https://github.com/cloudwego/eino)。

[开始使用](#开始使用) · [桌面版与 Web 版](#桌面版与-web-版) · [界面截图](#界面截图) · [从源码构建](#从源码构建)

[![Lathe 对话页：会话分组、工具调用、待办清单和会话状态](docs/screenshots/chat.webp)](docs/screenshots/chat.webp)

*对话：在同一窗口阅读回复、查看工具调用和追踪任务进度。截图均使用离线示例数据。*

## 功能

- **会话与模型**：流式对话、推理内容展示、上下文压缩，以及 OpenAI Chat Completions 和 Anthropic Messages 协议接入。每个会话可独立选择供应商、模型和工作目录。
- **工作区与命令**：浏览和预览文件、搜索、编辑，以及前台和后台命令。工具以当前用户权限运行；请只在信任的目录中使用，并按需要配置工具审批。
- **扩展**：通过全局或项目级 MCP 和技能扩展 Agent 能力。
- **历史与排查**：会话历史存于本机 SQLite；界面提供待办、审批记录、用量和模型请求重试详情。

## 界面截图

上方是对话页；下方是其余六个主页面。点击图片可查看原尺寸。

| 供应商 · 管理协议与模型 | MCP · 管理服务器与工具 |
| --- | --- |
| [![供应商和模型配置](docs/screenshots/providers.webp)](docs/screenshots/providers.webp) | [![MCP 服务器和工具列表](docs/screenshots/mcp.webp)](docs/screenshots/mcp.webp) |
| **技能 · 管理可复用工作流** | **任务与审批 · 查看待办与审计** |
| [![全局技能列表](docs/screenshots/skills.webp)](docs/screenshots/skills.webp) | [![待办清单和审批记录](docs/screenshots/tasks.webp)](docs/screenshots/tasks.webp) |
| **用量 · 按会话查看 token 消耗** | **设置 · 配置工作目录、重试与命令 shell** |
| [![Token 统计与会话用量](docs/screenshots/usage.webp)](docs/screenshots/usage.webp) | [![运行设置与命令 shell 配置](docs/screenshots/settings.webp)](docs/screenshots/settings.webp) |

## 桌面版与 Web 版

桌面发行包包括 macOS arm64 / amd64 `.dmg`（将 `Lathe.app` 拖到镜像中的「Applications」快捷方式完成安装）与 Windows amd64 / arm64 便携 `.zip`。Web 包分为 Windows amd64 / arm64 `.zip`、Linux amd64 / arm64 `.tar.gz` 和 macOS arm64 / amd64 `.tar.gz`。安装桌面包后从应用启动；Web 包解压后，在终端运行其中的 `lathe`（Windows 为 `lathe.exe`），再打开终端打印的本机地址。


桌面版和 Web 版首次启动时自动创建 `~/.lathe`，新文件权限为仅当前用户可访问；默认工作目录为 `~/.lathe/working`，同样仅当前用户可访问，并在首次启动时创建。`AGENT_DATA_DIR` 与 `AGENT_WORK_DIR` 可分别覆盖数据目录和工作目录。新建会话使用设置页指定的默认工作目录；未指定时使用上述默认值。旧版默认数据位于操作系统用户配置目录中的 Lathe；已有数据不会自动迁移。若要继续使用旧会话，启动前设置 `AGENT_DATA_DIR` 指向旧数据目录。迁移时请先退出 Lathe，再完整备份并手动搬移整个数据目录。

Web 版默认监听 `127.0.0.1:3210`，启动日志会输出访问令牌；浏览器打开服务地址后输入令牌，刷新页面需要重新登录。可通过 `LATHE_WEB_PORT` 固定端口、`LATHE_WEB_TOKEN` 配置至少 16 个字符的令牌。Docker 部署时可设置 `LATHE_WEB_ADDR=0.0.0.0` 并发布对应端口；对外访问应放在 HTTPS 反向代理后，并限制容器日志的读取权限，因为日志包含登录令牌。桌面应用不使用 Web 令牌。

桌面与 Web 版均可在「设置 → 外观主题」切换亮色/暗色；偏好保存在该设备/浏览器的本地存储中，默认暗色。

当前 macOS DMG 未使用 Apple Developer ID 签名及公证。安装时双击打开 DMG，将 `Lathe.app` 拖到镜像中的「Applications」快捷方式。若首次启动时 Gatekeeper 仍阻止打开，先确认文件来源可信，再对应用程序目录移除下载隔离标记：

```bash
xattr -dr com.apple.quarantine "/Applications/Lathe.app"
```

如果你把应用安装在其他位置，请将命令中的路径换成实际的 `Lathe.app` 路径。移除 quarantine 会绕过 macOS 的下载来源检查，不会添加开发者签名或公证；**只对已校验且信任的应用执行**。正式公开分发建议通过 Apple Developer ID 签名并完成公证。


## 开始使用

1. 从 [GitHub Releases](https://github.com/lhstack/lathe/releases) 获取对应平台的构建（如已有发布），或按下文从源码构建。
2. 打开「供应商」，添加兼容的供应商并登记模型。无需凭据的本地验证可以使用内置离线 Mock 供应商。
3. 进入「对话」，新建会话并选择工作目录。可在「设置」中配置命令 shell 和全局重试策略。

Unix（macOS、Linux）未指定命令 shell 时按 `zsh`、`bash`、`sh` 的顺序选择首个可用项；已明确选择且仍可用的 shell 优先。Windows 默认使用 Windows PowerShell。发行版数据默认存放在 `~/.lathe`，可通过 `AGENT_DATA_DIR` 覆盖。

## 从源码构建

需要 Go（版本见 [`go.mod`](go.mod)）、Node.js 和 npm。如使用 Wails CLI，请与项目依赖的 Wails v2 版本保持一致。

```bash
git clone https://github.com/lhstack/lathe.git
cd lathe
npm --prefix frontend ci
npm --prefix frontend run build
```

前端产物生成在 `frontend/dist/`，由 Go 编译时嵌入。

### Windows x64

需要 Microsoft Edge WebView2 Runtime。前端构建完成后，在 PowerShell 中执行：

```powershell
$env:CGO_ENABLED = '0'
go build -tags 'desktop,production' -trimpath -ldflags '-s -w -H windowsgui' -o build/bin/lathe.exe .
```

### macOS Apple Silicon

需要安装 Xcode Command Line Tools。Wails 在 macOS 上通过 cgo 链接系统的 Cocoa 和 WebKit，SQLite 仍使用纯 Go 驱动。使用 Wails v2 CLI 打包 `.app`：

```bash
go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1
wails build -platform darwin/arm64 -tags desktop
```

Linux 的桌面打包和运行未在这里验证。

## 验证

```bash
go test ./internal/shell ./internal/provider ./internal/store
npm --prefix frontend run build
```

模型请求可用离线 Mock 供应商验证；如需隔离冒烟测试数据，可在启动前设置 `AGENT_DATA_DIR` 指向单独的目录。未指定时，桌面与 Web 版本均将数据存放在用户主目录的 `.lathe` 中。跨平台发行包使用 `build/package.sh [all|desktop|web]` 生成，产物位于 `build/packages/<版本>/`；脚本不会覆盖已有版本目录。

## 许可证

本项目采用 [Apache License 2.0](LICENSE)。
