# Lathe

Lathe 是一个桌面 AI Agent 应用，面向在本地工作目录里阅读代码、编辑文件和执行任务的工作流。应用使用 Go、Wails、React 和 SQLite，Agent 内核基于 [Eino](https://github.com/cloudwego/eino)。

[开始使用](#开始使用) · [桌面版与 Web 版](#桌面版与-web-版) · [界面截图](#界面截图) · [从源码构建](#从源码构建)

[![Lathe 对话页：后台命令结果、自动汇总和运行中的子代理](docs/screenshots/desktop-chat-dark.webp)](docs/screenshots/desktop-chat-dark.webp)

*桌面布局 · 暗色主题。后台测试完成后，结果自动送回发起会话，助手汇总输出；侧栏仍可查看运行中的子代理。*

## 功能

- **会话与模型**：流式对话、推理内容展示、上下文压缩，以及 OpenAI Chat Completions 和 Anthropic Messages 协议接入。每个会话可独立选择供应商、模型和工作目录。
- **工作区与命令**：浏览和预览文件、搜索、编辑，以及前台和后台命令。工具以当前用户权限运行；请只在信任的目录中使用，并按需要配置工具审批。
- **后台任务与子代理**：在对话里查看后台命令和子代理的进度与输出。任务完成后自动把结果交回发起会话，供助手继续处理。
- **提问**：可直接选择建议项，也可以输入自己的答案（Shift+Enter 换行）或跳过当前问题。跳过不代表授权。
- **联网搜索**：模型的联网工具按供应商协议分别配置，按会话开启。切换协议后，下一轮只注册当前协议、端点和模型支持且已授权的工具。搜索卡片和轨迹可查看查询步骤、候选页面与引用来源。
- **扩展**：在全局页或项目目录分组的 MCP 面板展开服务器，可搜索、批量或逐项开关工具。在项目面板的「全局 MCP」或「全局技能」分区，可以跟随全局或仅在本项目开启、关闭。全局服务器总开关优先；同名项目资源即使停用也会遮蔽全局资源。工具偏好和项目覆盖保存在本机数据目录，下一轮生效。
- **项目配置**：项目 MCP JSON 写入工作目录下的 `.lathe/mcp.json`，`.lathe/mcp.toml` 只读；项目技能放在 `.lathe/skills/`。根目录的 `.mcp.json` 不再自动加载。旧项目可手动迁移该文件；若 `.lathe/mcp.json` 已存在，请先核对并从项目 MCP 面板导入所需条目。配置可能含凭据，请勿提交到版本库。
- **历史与排查**：会话历史存于本机 SQLite；界面提供待办、审批记录、用量和模型请求重试详情。

## 界面截图

以下截图覆盖后台任务、联网搜索、供应商、MCP、技能、任务与审批、用量、终端、文件和设置，并展示暗色与亮色主题。点击图片可查看原尺寸。

### 联网搜索 · Web 版 · 1440 × 960

展开搜索卡片可回看查询词、打开页面与页内查找步骤，并打开回答引用的来源。

| 暗色 | 亮色 |
| --- | --- |
| <a href="docs/screenshots/web-search-dark.webp"><img src="docs/screenshots/web-search-dark.webp" alt="联网搜索卡片、步骤与引用来源·暗色" width="440"></a> | <a href="docs/screenshots/web-search-light.webp"><img src="docs/screenshots/web-search-light.webp" alt="联网搜索卡片、步骤与引用来源·亮色" width="440"></a> |

### 桌面布局 · 1600 × 1000

| 页面 | 暗色 | 亮色 |
| --- | --- | --- |
| 对话（后台任务） | <a href="docs/screenshots/desktop-chat-dark.webp"><img src="docs/screenshots/desktop-chat-dark.webp" alt="桌面对话页与后台任务回执·暗色" width="440"></a> | <a href="docs/screenshots/desktop-chat-light.webp"><img src="docs/screenshots/desktop-chat-light.webp" alt="桌面对话页与后台任务回执·亮色" width="440"></a> |
| 供应商 | <a href="docs/screenshots/desktop-providers-dark.webp"><img src="docs/screenshots/desktop-providers-dark.webp" alt="桌面供应商页·暗色" width="440"></a> | <a href="docs/screenshots/desktop-providers-light.webp"><img src="docs/screenshots/desktop-providers-light.webp" alt="桌面供应商页·亮色" width="440"></a> |
| MCP（全局） | <a href="docs/screenshots/desktop-mcp-dark.webp"><img src="docs/screenshots/desktop-mcp-dark.webp" alt="桌面 MCP 页·暗色" width="440"></a> | <a href="docs/screenshots/desktop-mcp-light.webp"><img src="docs/screenshots/desktop-mcp-light.webp" alt="桌面 MCP 页·亮色" width="440"></a> |
| 技能（全局） | <a href="docs/screenshots/desktop-skills-dark.webp"><img src="docs/screenshots/desktop-skills-dark.webp" alt="桌面技能页·暗色" width="440"></a> | <a href="docs/screenshots/desktop-skills-light.webp"><img src="docs/screenshots/desktop-skills-light.webp" alt="桌面技能页·亮色" width="440"></a> |
| 任务与审批 | <a href="docs/screenshots/desktop-tasks-dark.webp"><img src="docs/screenshots/desktop-tasks-dark.webp" alt="桌面任务与审批页·暗色" width="440"></a> | <a href="docs/screenshots/desktop-tasks-light.webp"><img src="docs/screenshots/desktop-tasks-light.webp" alt="桌面任务与审批页·亮色" width="440"></a> |
| 用量 | <a href="docs/screenshots/desktop-usage-dark.webp"><img src="docs/screenshots/desktop-usage-dark.webp" alt="桌面用量页·暗色" width="440"></a> | <a href="docs/screenshots/desktop-usage-light.webp"><img src="docs/screenshots/desktop-usage-light.webp" alt="桌面用量页·亮色" width="440"></a> |
| 终端 | <a href="docs/screenshots/desktop-terminal-dark.webp"><img src="docs/screenshots/desktop-terminal-dark.webp" alt="桌面终端页·暗色" width="440"></a> | <a href="docs/screenshots/desktop-terminal-light.webp"><img src="docs/screenshots/desktop-terminal-light.webp" alt="桌面终端页·亮色" width="440"></a> |
| 文件 | <a href="docs/screenshots/desktop-files-dark.webp"><img src="docs/screenshots/desktop-files-dark.webp" alt="桌面文件页·暗色" width="440"></a> | <a href="docs/screenshots/desktop-files-light.webp"><img src="docs/screenshots/desktop-files-light.webp" alt="桌面文件页·亮色" width="440"></a> |
| 设置 | <a href="docs/screenshots/desktop-settings-dark.webp"><img src="docs/screenshots/desktop-settings-dark.webp" alt="桌面设置页·暗色" width="440"></a> | <a href="docs/screenshots/desktop-settings-light.webp"><img src="docs/screenshots/desktop-settings-light.webp" alt="桌面设置页·亮色" width="440"></a> |

### Web 版 · 1440 × 960

| 页面 | 暗色 | 亮色 |
| --- | --- | --- |
| 对话 | <a href="docs/screenshots/web-chat-dark.webp"><img src="docs/screenshots/web-chat-dark.webp" alt="Web 对话页·暗色" width="440"></a> | <a href="docs/screenshots/web-chat-light.webp"><img src="docs/screenshots/web-chat-light.webp" alt="Web 对话页·亮色" width="440"></a> |
| 供应商 | <a href="docs/screenshots/web-providers-dark.webp"><img src="docs/screenshots/web-providers-dark.webp" alt="Web 供应商页·暗色" width="440"></a> | <a href="docs/screenshots/web-providers-light.webp"><img src="docs/screenshots/web-providers-light.webp" alt="Web 供应商页·亮色" width="440"></a> |
| MCP（全局） | <a href="docs/screenshots/web-mcp-dark.webp"><img src="docs/screenshots/web-mcp-dark.webp" alt="Web MCP 页·暗色" width="440"></a> | <a href="docs/screenshots/web-mcp-light.webp"><img src="docs/screenshots/web-mcp-light.webp" alt="Web MCP 页·亮色" width="440"></a> |
| 技能（全局） | <a href="docs/screenshots/web-skills-dark.webp"><img src="docs/screenshots/web-skills-dark.webp" alt="Web 技能页·暗色" width="440"></a> | <a href="docs/screenshots/web-skills-light.webp"><img src="docs/screenshots/web-skills-light.webp" alt="Web 技能页·亮色" width="440"></a> |
| 任务与审批 | <a href="docs/screenshots/web-tasks-dark.webp"><img src="docs/screenshots/web-tasks-dark.webp" alt="Web 任务与审批页·暗色" width="440"></a> | <a href="docs/screenshots/web-tasks-light.webp"><img src="docs/screenshots/web-tasks-light.webp" alt="Web 任务与审批页·亮色" width="440"></a> |
| 用量 | <a href="docs/screenshots/web-usage-dark.webp"><img src="docs/screenshots/web-usage-dark.webp" alt="Web 用量页·暗色" width="440"></a> | <a href="docs/screenshots/web-usage-light.webp"><img src="docs/screenshots/web-usage-light.webp" alt="Web 用量页·亮色" width="440"></a> |
| 终端 | <a href="docs/screenshots/web-terminal-dark.webp"><img src="docs/screenshots/web-terminal-dark.webp" alt="Web 终端页·暗色" width="440"></a> | <a href="docs/screenshots/web-terminal-light.webp"><img src="docs/screenshots/web-terminal-light.webp" alt="Web 终端页·亮色" width="440"></a> |
| 文件 | <a href="docs/screenshots/web-files-dark.webp"><img src="docs/screenshots/web-files-dark.webp" alt="Web 文件页·暗色" width="440"></a> | <a href="docs/screenshots/web-files-light.webp"><img src="docs/screenshots/web-files-light.webp" alt="Web 文件页·亮色" width="440"></a> |
| 设置 | <a href="docs/screenshots/web-settings-dark.webp"><img src="docs/screenshots/web-settings-dark.webp" alt="Web 设置页·暗色" width="440"></a> | <a href="docs/screenshots/web-settings-light.webp"><img src="docs/screenshots/web-settings-light.webp" alt="Web 设置页·亮色" width="440"></a> |

### 平板布局 · 900 × 1180

| 页面 | 暗色 | 亮色 |
| --- | --- | --- |
| 对话 | <a href="docs/screenshots/tablet-chat-dark.webp"><img src="docs/screenshots/tablet-chat-dark.webp" alt="平板对话页·暗色" width="360"></a> | <a href="docs/screenshots/tablet-chat-light.webp"><img src="docs/screenshots/tablet-chat-light.webp" alt="平板对话页·亮色" width="360"></a> |
| 文件 | <a href="docs/screenshots/tablet-files-dark.webp"><img src="docs/screenshots/tablet-files-dark.webp" alt="平板文件页·暗色" width="360"></a> | <a href="docs/screenshots/tablet-files-light.webp"><img src="docs/screenshots/tablet-files-light.webp" alt="平板文件页·亮色" width="360"></a> |
| 设置 | <a href="docs/screenshots/tablet-settings-dark.webp"><img src="docs/screenshots/tablet-settings-dark.webp" alt="平板设置页·暗色" width="360"></a> | <a href="docs/screenshots/tablet-settings-light.webp"><img src="docs/screenshots/tablet-settings-light.webp" alt="平板设置页·亮色" width="360"></a> |

### 手机布局 · 390 × 844

| 页面 | 暗色 | 亮色 |
| --- | --- | --- |
| 对话 | <a href="docs/screenshots/mobile-chat-dark.webp"><img src="docs/screenshots/mobile-chat-dark.webp" alt="手机对话页·暗色" width="240"></a> | <a href="docs/screenshots/mobile-chat-light.webp"><img src="docs/screenshots/mobile-chat-light.webp" alt="手机对话页·亮色" width="240"></a> |
| 文件 | <a href="docs/screenshots/mobile-files-dark.webp"><img src="docs/screenshots/mobile-files-dark.webp" alt="手机文件页·暗色" width="240"></a> | <a href="docs/screenshots/mobile-files-light.webp"><img src="docs/screenshots/mobile-files-light.webp" alt="手机文件页·亮色" width="240"></a> |
| 设置 | <a href="docs/screenshots/mobile-settings-dark.webp"><img src="docs/screenshots/mobile-settings-dark.webp" alt="手机设置页·暗色" width="240"></a> | <a href="docs/screenshots/mobile-settings-light.webp"><img src="docs/screenshots/mobile-settings-light.webp" alt="手机设置页·亮色" width="240"></a> |

所有截图均来自应用的 React 页面，后台任务和搜索内容使用离线演示数据。Web 版截图通过隔离的模拟 HTTP API 渲染，不连接真实数据库或供应商，也不使用真实凭据。

如需重拍，准备好 `cwebp` 和 Playwright Chromium 后，在仓库根目录运行 `node frontend/scripts/capture-readme-screenshots.mjs`。也可用 `PLAYWRIGHT_CHROMIUM_EXECUTABLE` 指定本机 Chromium 或 Chrome。

## 桌面版与 Web 版

桌面发行包包括 macOS arm64 / amd64 `.dmg`（将 `Lathe.app` 拖到镜像中的「Applications」快捷方式完成安装）与 Windows amd64 / arm64 便携 `.zip`。Web 包分为 Windows amd64 / arm64 `.zip`、Linux amd64 / arm64 `.tar.gz` 和 macOS arm64 / amd64 `.tar.gz`。安装桌面包后从应用启动；Web 包解压后，在终端运行其中的 `lathe`（Windows 为 `lathe.exe`），再打开终端打印的本机地址。


桌面版和 Web 版首次启动时自动创建 `~/.lathe`，新文件权限为仅当前用户可访问；默认工作目录为 `~/.lathe/working`，同样仅当前用户可访问，并在首次启动时创建。`AGENT_DATA_DIR` 与 `AGENT_WORK_DIR` 可分别覆盖数据目录和工作目录。新建会话使用设置页指定的默认工作目录；未指定时使用上述默认值。旧版默认数据位于操作系统用户配置目录中的 Lathe；已有数据不会自动迁移。若要继续使用旧会话，启动前设置 `AGENT_DATA_DIR` 指向旧数据目录。迁移时请先退出 Lathe，再完整备份并手动搬移整个数据目录。

数据目录 `logs/` 下的提示词（`prompts`）、请求（`requests`）和上下文（`context`）日志按本地日期分文件，只保留今天和前两天。应用启动和每天零点自动清理过期日志，不清理会话历史、审批记录或附件。提示词日志包含请求正文，请注意保护隐私。

macOS 桌面版的单次录音和常驻麦克风诊断写入同目录的 `diagnostics-YYYY-MM-DD.log`（默认 `~/.lathe/logs/`，同样保留三天）。按 `"kind":"microphone"` 筛选，用 `operationId` 串起一次启动，查看 `phase`、`attempt`、`inputFormat`（硬件与引擎的采样率、声道）、`errorCode` 和 `systemCode`。若权限预检已拦截启动，可能只有 `preflight` 失败记录。麦克风诊断不记录音频、听写文本、设备名或设备 ID。排查时只分享相关的麦克风记录，不要发送整个日志目录。

Web 版默认监听 `127.0.0.1:3210`，启动日志会输出访问令牌；浏览器打开服务地址后输入令牌，刷新页面需要重新登录。可通过 `LATHE_WEB_PORT` 固定端口、`LATHE_WEB_TOKEN` 配置至少 16 个字符的令牌。Docker 部署时可设置 `LATHE_WEB_ADDR=0.0.0.0` 并发布对应端口；对外访问应放在 HTTPS 反向代理后，并限制容器日志的读取权限，因为日志包含登录令牌。桌面应用不使用 Web 令牌。

### CLI 客户端与运行账号

**Codex 上下文**：模型设置中大于零的上下文总量会作为 `model_context_window` 传给新启动的 Codex 进程，不改写本地配置文件。会话状态显示「已用 / 模型配置总量」。例如设为 272000，分母显示 272k；模型上限、预留空间与自动压缩仍由 Codex 管理。

**Codex 沙箱**：桌面和 Web 版仅在使用 Codex CLI 的「会话状态」中显示此开关，默认开启。选择按会话和供应商保存，重启、切换同一供应商的模型或调整审批模式不改变选择。分支不会继承关闭沙箱的授权。修改从下一轮主对话生效，不改变工具审批模式。**关闭后，Codex 原生命令可按运行账号的权限访问工作区外的文件和网络；Web 版影响的是服务器。** 这不会授予模型或网关访问权限。

Codex 主会话使用原生 `view_image` 查看图片，使用 Lathe 提供的 `read_audio` 按需读取音频（WAV、MP3、M4A、音频 WebM、Ogg，单文件不超过 16 MiB）。发送附件时只提供元数据和工作区路径，后续轮次可复用该路径。Codex CLI 不支持视频输入或读取，独立配置的视频生成不受影响。切回正在执行的会话时，工具卡与最新输出从运行快照和历史合并恢复。

Codex 请求被拒时，可在数据目录的 `logs/requests-YYYY-MM-DD.log` 中查看已脱敏的上游原因、错误码、请求 ID 和明确返回的 HTTP 状态。上游未提供的字段不会推测，聊天记录不保存这些诊断详情。

桌面版和 Web 版均可在「设置 → CLI 客户端」检测 Codex CLI、npm、pnpm 和 bun，在「供应商」选择 Codex CLI 协议和授权来源。Web 使用 **服务器或容器里运行 Lathe 的账号**、配置和工作目录，不调用浏览器所在电脑的程序。持有 Web 访问令牌的用户可以确认安装或更新服务器上的客户端和包管理器，也可以使用同一实例已保存的 Codex 授权；请仅向可信用户发放令牌，并尽量用非特权账号运行。

旧版 Claude Code CLI 供应商不再可用，原配置及历史消息保留。请为相关会话重新选择模型。Anthropic Messages API 不受影响。

**Codex CLI → 官方登录**：在新建或编辑供应商时点击「授权」，桌面版会打开系统浏览器，Web 版在官方页面输入一次性设备码。请只确认自己发起的授权。需要支持相应登录方式的 Codex App Server；Lathe 不收集账号密码。可「新增授权」保存多个账号，每个供应商单选一项，保存后从下一轮生效。原有供应商默认跟随系统 Codex 登录，不更改终端账号。切换授权不会接管旧线程；继续原会话会把历史上下文提交给新账号，如需隔离历史请新建会话。

重新授权需核对原账号及工作区，成功后更新引用同一份授权的所有供应商；取消或失败不替换原授权。对系统登录重新授权时，会在 Lathe 新建独立授权。数据库只存账号关联、身份摘要和展示信息，登录凭据由 Codex 保存在 Lathe 数据目录的 `codex-accounts` 独立配置目录下。请妥善保护数据目录与备份，不要将其作为共享工作区。

**Codex CLI → 获取远端模型**：保存并展开供应商，点击「获取远端模型」后勾选导入。**官方登录**使用所选官方账号；**本地配置**由 Codex CLI 从 `CODEX_HOME`（未设置时为 `~/.codex`）加载 `config.toml`，按默认提供商的配置使用认证信息（如 `auth.json`）。这两种模式都通过 Codex 的 `model/list` 获取模型，对话使用对应的提供商。Lathe 不提取登录 Shell 中的密钥；使用 `env_key` 时，请确保 Codex 自身能读取该变量（例如通过配置目录下的 `.env`）。只有**手填 API Key** 模式由 Lathe 请求所填 Base URL 下的 `/models` 并组装隔离配置，不使用个人 Codex 配置。「检查客户端」不会调用 `model/list` 或发起推理。

**官方授权、本地配置（含本地 API Key）和手填 API Key** 共用模型能力库。Lathe 每轮按远端模型 ID 和别名匹配预设，命中后通过临时模型目录向 Codex 声明文本、图片和音频输入能力，不改动原配置。修改预设后下一轮生效，无需重新导入模型。未命中时沿用 Codex 的判断。实际媒体支持仍取决于网关和模型。

联网搜索单独配置，导入不会覆盖已有模型。`gpt-6.3-astra` 和 `gpt-6-astra` 均可选 `max`，前者还可选 `persistent`（持续推理）。推理档位单选，由 Codex 原生处理，不使用 Responses 的本地计时器。

CLI 检测、安装和运行都使用设置中生效的命令 Shell 解析工具路径（Bash/Zsh 为 `-lc`，sh 为 `-c`，Windows 沿用命令工具的启动方式）。仅向子进程传递必要的路径和工具链变量，不转发整个登录环境。每天按宿主时间 06:00 查询 npm 版本，启动或唤醒时补检；状态检查不会触发安装。未安装的包管理器可选中，确认安装后再单独安装客户端。没有可用安装器或权限不足时，请为运行账号手动安装 Node.js（含 npm）并配置 PATH；不会自动提权。

如果 pnpm 缺少全局命令目录，可在安装确认框勾选「使用 Lathe 专用目录」，客户端会安装到数据目录下的 `pnpm-cli`，不会修改系统 PATH 或 Shell 配置。安装期间不可重复提交。「关闭」只隐藏弹窗，返回设置可「查看进度」；「取消安装」或「取消更新」会停止进程树，等待回收后再复检，不回滚已经写入的文件。

桌面与 Web 版均可在「设置 → 外观主题」切换亮色/暗色；偏好保存在该设备/浏览器的本地存储中，默认暗色。

当前 macOS DMG 未使用 Apple Developer ID 签名及公证。安装时双击打开 DMG，将 `Lathe.app` 拖到镜像中的「Applications」快捷方式。若首次启动时 Gatekeeper 仍阻止打开，先确认文件来源可信，再对应用程序目录移除下载隔离标记：

```bash
xattr -dr com.apple.quarantine "/Applications/Lathe.app"
```

如果你把应用安装在其他位置，请将命令中的路径换成实际的 `Lathe.app` 路径。移除 quarantine 会绕过 macOS 的下载来源检查，不会添加开发者签名或公证；**只对已校验且信任的应用执行**。正式公开分发建议通过 Apple Developer ID 签名并完成公证。


## 开始使用

1. 从 [GitHub Releases](https://github.com/lhstack/lathe/releases) 获取对应平台的构建（如已有发布），或按下文从源码构建。
2. 打开「供应商」，添加兼容的供应商并登记模型。系统指令可选「原生」（Chat Completions 使用 `system` 消息，Responses 使用 `instructions` 字段）或「兼容」（独立的首条 `user` 消息）。新建 OpenAI Chat Completions、OpenAI Responses 和 DeepSeek Responses 供应商默认使用「Developer」（首条 `developer` 消息），已有供应商保留原设置。OpenAI Responses 切换 SSE / WebSocket 不改变指令模式。无需凭据的本地验证可以使用内置离线 Mock 供应商。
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
