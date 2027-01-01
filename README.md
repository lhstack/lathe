# Lathe

Lathe 是一款可在桌面运行或自托管为 Web 服务的 AI 工作助手。用**主控中心**跟踪多个会话的进度、处理审批和提问；进入**对话**，让助手在选定目录里读代码、改文件、运行测试。项目使用 Go、Wails、React、SQLite 和 [Eino](https://github.com/cloudwego/eino)。

[快速上手](#快速上手) · [主控与对话](#主控与对话) · [模型与扩展](#模型与扩展) · [Codex CLI](#codex-cli) · [界面截图](#界面截图) · [部署与数据](#部署与数据) · [从源码构建](#从源码构建)

[![Lathe 主控中心：左侧是活跃会话和后台任务，中间输入指令，右侧处理审批与提问](docs/screenshots/desktop-control-dark.webp)](docs/screenshots/desktop-control-dark.webp)

*0.1.0 · 主控中心。图中有一条命令待审批、一个测试范围问题待回答。[亮色版](docs/screenshots/desktop-control-light.webp) · [手机版](docs/screenshots/mobile-control-dark.webp) · [横竖屏对照](#自适应布局)*

## 快速上手

从 [GitHub Releases](https://github.com/lhstack/lathe/releases) 选择与你的系统和处理器匹配的包。如果没有对应版本，可以[从源码构建](#从源码构建)。下表各项均提供 arm64 和 amd64 两种架构。

| 系统 | 桌面版 | Web 版 |
| --- | --- | --- |
| macOS | 打开 `.dmg`，将 `Lathe.app` 拖入「Applications」 | 解压 `.tar.gz`，在终端运行 `./lathe` |
| Windows | 完整解压便携 `.zip`，双击 `lathe.exe` | 解压 `.zip`，在 PowerShell 中运行 `.\lathe.exe` |
| Linux | 不提供桌面发行包 | 解压 `.tar.gz`，在终端运行 `./lathe` |

Web 版默认监听 `127.0.0.1:3210`。在运行服务的设备上用浏览器打开 `http://127.0.0.1:3210`，输入启动日志里的访问令牌。**Web 中的文件、命令和 CLI 属于服务器运行账号，不是浏览器所在的设备。** 远程访问、旧数据和 macOS 首次打开问题见[部署与数据](#部署与数据)。

1. **选模型。** 在「供应商」添加服务，获取远端模型或手动填写模型 ID。没有凭据也可以用「离线 Mock」体验界面和工具流程，它不进行真实推理。使用本机 Codex 的用户见 [Codex CLI](#codex-cli)。
2. **选目录。** 在「对话」新建会话并确认工作目录。调整新建会话的默认模型或目录不会改变已有会话的选择。会话创建后工作目录固定，换目录请新建会话。
3. **从只读请求开始。** 例如：「请阅读 README 和项目入口，说明如何运行测试，先不要修改文件。」需要执行命令时，先核对工作目录、命令和审批范围。
4. **回到主控。** 点击「主控中心」查看任务进度和待办。手机底部的「更多」可进入供应商、模型能力库、提示词管理、MCP、技能、用量和终端。

## 主控与对话

### 主控中心：跨会话处理待办

| 想做什么 | 操作 |
| --- | --- |
| 看看谁在等我 | 查看活跃会话、排队数和后台任务。窄屏点「运行详情」；点会话可回到原对话。 |
| 审批或回答 | 在「待审批」核对命令和所属会话，在「待回答」选择建议项、输入答案或跳过。跳过不代表授权。 |
| 调度会话 | 例如「给『后台回归测试』追加要求：只跑受影响的模块」。写明会话名和约束，发送后核对执行记录；排队不代表已完成。 |
| 回看工作过程 | 主控有独立的对话历史，支持回看附件、工具调用和结果。切换模型不清空主控记录；新建主控对话不会清除长期记忆。 |
| 记住偏好 | 点「记忆」搜索、添加、编辑、固定或忘记。相关记忆会随提问发送给所选模型，忘记记忆不会删除原始对话。不要把密钥存进记忆。 |
| 改写指令 | 配置润色模型后，使用「润色」比较五个版本。采用候选只更新草稿，确认后再发送。 |

**附件与命令**

- 可选择、粘贴或拖入附件。每次最多 12 个、合计 32 MiB。先向模型提供文件名和绝对路径，再按需读取内容。主控对话共用附件目录和默认工作目录，新建主控对话不会删除旧附件。
- 要在**指定项目**里申请执行命令，关闭主控的联网搜索，在空白输入框单独键入 `执行命令` 并发送。选择空闲会话，核对工作目录和命令，再点「送交会话审批」。命令会写入审批记录，不要填入密钥。
- **桌面主控可以直接执行命令**，并不总是打开上述表单。主控命令从默认工作目录启动，使用宿主账号的权限。不要把普通会话的审批模式或工作目录当作主控的权限限制。

**语音输入**：在主控中打开「语音设置」。可用能力取决于系统、浏览器、语言包和所选模型。单次录音、常驻麦克风与完成播报可以按需使用。

- **系统听写 / 本地 Whisper**：在本机转成文字，校对后发送。Whisper 需先下载模型。
- **音频直发**：选择支持音频输入的主控模型，录制最长 60 秒，试听并确认接收方后点「发送录音」。回放只保留在当前窗口，录音不随主控历史重发。
- **远程 HTTP 识别**：结束录音时会上传到配置的识别接口。请只使用可信服务。

### 对话：在选定目录工作

[![后台回归测试：命令输出、助手汇总与仍在运行的子代理](docs/screenshots/desktop-chat-light.webp)](docs/screenshots/desktop-chat-light.webp)

- **执行中补充要求**：`Enter` 让消息排队；`Ctrl + Enter` 或 `⌘ + Enter` 将补充要求作为本轮引导；`Shift + Enter` 换行。Codex 的追加内容和前后工具按顺序回放。
- **后台任务**：命令或子代理完成后，结果自动送回发起会话。展开任务卡查看输出；切回正在执行的会话可继续看最新进度。
- **上下文与历史**：在「会话状态」检查模型、审批、工具、提示词和上下文用量。长对话可压缩上下文，也可从历史消息创建分支。搜索会话时匹配消息正文，不搜索思考和工具结果。
- **审批与用量**：在「任务与审批」查看审批记录，在「用量」查看服务端实际回报的消耗。取消单个工具后，本轮对话可以继续；停止整轮会中断执行。
- **文件与终端**：会话内浏览项目工作区；独立「文件」页管理运行设备上的文件。宽屏双击预览，右键可编辑、移动或下载；平板竖屏和手机可点按预览。Web 版支持流式下载，文件夹或多选项目可压缩下载。「终端」以运行账号权限执行命令。

## 模型与扩展

| 入口 | 使用要点 |
| --- | --- |
| 供应商 | 支持 OpenAI Chat Completions / Responses、DeepSeek Responses、Anthropic Messages、Gemini 和 Codex CLI。每个会话独立选择供应商、模型和推理档位。 |
| 模型能力库 | 按远端模型 ID 或别名匹配输入能力、上下文、输出预算、推理档位与原生工具。支持 CSV 导入和模板导出。预设用于预填新模型，不覆盖已保存的模型；可选推理档位还受协议限制。 |
| 提示词管理 | 集中维护和批量导入、导出提示词。在会话状态栏选中的提示词优先于工作区 `AGENTS.md`，编辑从下一轮生效。 |
| 联网搜索 | 按供应商协议配置，在会话或主控输入区单独启用。可展开搜索卡片查看查询、打开网页和页内查找步骤，再从引用回到来源。切换协议后，下一轮只使用新协议、端点和模型支持且已授权的工具。 |
| MCP 与技能 | 全局页维护共享资源，项目目录分组中管理项目配置。可搜索工具并逐项或批量开关；技能正文按需读取。 |

<details>
<summary>系统指令、Responses 传输与缓存</summary>

新建 OpenAI Chat Completions、OpenAI Responses 和 DeepSeek Responses 供应商默认使用「Developer」（首条 `developer` 消息），已有供应商保留原设置。「原生」在 Chat Completions 中使用 `system` 消息，在 Responses 中使用 `instructions` 字段；「兼容」使用独立的首条 `user` 消息。

OpenAI Responses 可选 SSE 或 WebSocket，两者均填写 HTTPS 服务地址，切换传输不改变指令模式。提示词前缀缓存可跟随服务端，或在供应商支持时选 30 分钟、12 小时。它复用输入前缀而非缓存回答，写入可能收费。启用请求缓存诊断后在「用量」查看。

</details>

<details>
<summary>全局与项目级 MCP、技能及旧配置迁移</summary>

项目面板可对全局资源选择跟随全局、仅本项目开启或关闭。全局服务器总开关优先；同名项目资源即使停用也会遮蔽全局资源。工具偏好与项目覆盖在本机保存，下一轮生效。

| 内容 | 路径或行为 |
| --- | --- |
| 项目 MCP | 工作目录下的 `.lathe/mcp.json` 可写，`.lathe/mcp.toml` 只读。 |
| 旧 MCP 配置 | 根目录 `.mcp.json` 不再自动加载。若已有 `.lathe/mcp.json`，先核对再通过项目 MCP 面板导入所需条目，避免直接覆盖。配置可能含凭据，请勿提交到版本库。 |
| 技能 | 全局目录为数据目录下的 `skills/`，项目目录为 `.lathe/skills/`。每个技能目录应包含 `SKILL.md`。 |

</details>

### 图片、音频与视频生成

生成模型和对话模型分开配置。比如想在当前会话里生成插图，同时关闭语音合成：

1. 在「供应商 → 生成供应商」添加服务，导入或手动添加模型。在「模型能力库 → 生成模型」查看参考图数量、输出格式、音色或时长等能力。
2. 在「设置 → 配置生成模型」分别选择图片、音频和视频的全局模型。
3. 在「会话状态 → 会话生成模型」让图片继承全局，音频选「关闭」。各类型可单独覆盖，保存后从下一轮生效。

提示词和选定素材会提交给对应供应商，可能收费；完全自动模式下无需再次确认。上传的视频和异步任务可能留存在远端。生成文件保存在工作区的 `.lathe/generated/` 下。

## Codex CLI

1. 在「设置 → CLI 客户端」检查包管理器及 Codex CLI。先确认安装缺少的包管理器，再单独安装 Codex CLI；检查版本本身不触发安装。
2. 在「供应商」选择 Codex CLI 协议，选择下表中的授权来源，保存后展开供应商。
3. 点击「获取远端模型」，勾选并导入，或手动添加模型。导入不覆盖已有模型，联网搜索需要单独配置。「检查客户端」不拉取模型列表，也不发起推理。

| 授权来源 | 使用的配置 | 获取模型 |
| --- | --- | --- |
| 官方登录 | 选择系统登录或 Lathe 中独立保存的账号。桌面通过系统浏览器授权；Web 使用一次性设备码。 | 所选账号的 `model/list` |
| 本地配置 | Codex 从 `CODEX_HOME`（默认 `~/.codex`）读取 `config.toml`，按默认提供商使用 `auth.json` 等认证信息。 | 本地提供商的 `model/list` |
| 手填 API Key | 使用填写的 Base URL 和密钥组装隔离配置，不使用官方账号权益。切换协议、地址或授权来源需重新填入密钥。 | 所填地址下的 `/models` |

三种方式共用模型能力库。每轮按远端 ID 或别名匹配，通过临时模型目录向 Codex 声明文本、图片、音频输入能力，不改写用户配置；修改预设后下一轮生效。未命中时沿用 Codex 判断，实际支持取决于网关和模型。

### 安装与复检

可选 **npm、pnpm、bun** 安装或更新 Codex CLI。Lathe 先用设置中生效的命令 Shell 探测环境，再通过同一 Shell 隔离执行包管理器的版本检测、安装、更新和复检，不重复加载登录配置，也不转发整个登录环境。Unix 未指定时按 `zsh`、`bash`、`sh` 选择可用项；Windows 默认使用 Windows PowerShell。Codex 登录和会话进程仍独立启动。

| 看到的状态 | 下一步 |
| --- | --- |
| 未安装 | 确认运行账号与安装命令。如果没有可用安装器或权限不足，手动安装 Node.js（含 npm）并配置 PATH。Lathe 不会自动提权。 |
| 检测异常 | 程序存在但没能正确返回版本。按页面提示，在同一运行账号及 Shell 下检查对应的 `--version` 命令。 |
| pnpm 有版本，另有目录提示 | pnpm 已安装。用 `pnpm bin -g` 检查全局目录和 PATH。若尚未配置目录，安装客户端时可选「使用 Lathe 专用目录」，位置是数据目录下的 `pnpm-cli`，不改变系统 PATH 或 Shell 配置。 |

每天 06:00（按宿主时间）起检查 npm 软件源版本，启动或唤醒时补检。安装期间不可重复提交。「关闭」只隐藏弹窗，回到设置可「查看进度」；取消会停止进程树，等待回收后再复检，不回滚已写入的文件。

<details>
<summary>账号切换、重新授权与凭据存放</summary>

官方登录需要 Codex App Server 支持对应方式。只确认自己发起的授权，Lathe 不收集账号密码。可「新增授权」保存多个账号，每个供应商选择一项，下一轮生效。原有供应商默认跟随系统登录，不改变终端账号。切换后不会接管旧线程；在原会话继续会把历史上下文提交给新账号，需要隔离时请新建会话。

重新授权时核对原账号和工作区。成功后更新所有引用该授权的供应商，取消或失败不替换原授权。对系统登录重新授权会在 Lathe 新建独立授权。数据库仅保存账号关联、身份摘要与展示信息，登录凭据由 Codex 保存在数据目录下的 `codex-accounts/`。请妥善保护数据目录与备份，不要将其用作共享工作区。

使用本地配置的 `env_key` 时，需确保 Codex 自身可以读取对应变量（例如通过配置目录下的 `.env`）；Lathe 不提取登录 Shell 中的密钥。旧版 Claude Code CLI 供应商不再可用，原配置及历史保留，相关会话需重新选择模型。Anthropic Messages API 不受影响。

</details>

### 沙箱、上下文与附件

**Codex 上下文**：模型设置中大于零的上下文总量会作为 `model_context_window` 传给新启动的 Codex 进程，不改写本地配置文件。会话状态显示「已用 / 模型配置总量」。例如设为 272000，分母显示 272k；模型上限、预留空间与自动压缩仍由 Codex 管理。

**Codex 沙箱**：桌面和 Web 版仅在使用 Codex CLI 的「会话状态」中显示此开关，默认开启。选择按会话和供应商保存，重启、切换同一供应商的模型或调整审批模式不改变选择。分支不会继承关闭沙箱的授权。修改从下一轮主对话生效，不改变工具审批模式。**关闭后，Codex 原生命令可按运行账号的权限访问工作区外的文件和网络；Web 版影响的是服务器。** 这不会授予模型或网关访问权限。

Codex 主会话使用原生 `view_image` 查看图片，使用 Lathe 提供的 `read_audio` 按需读取音频（WAV、MP3、M4A、音频 WebM、Ogg，单文件不超过 16 MiB）。发送附件时只提供元数据和工作区路径，后续轮次可复用该路径。Codex CLI 不支持视频输入或读取，独立配置的视频生成不受影响。切回正在执行的会话时，工具卡与最新输出从运行快照和历史合并恢复。

Codex 请求被拒时，可在数据目录的 `logs/requests-YYYY-MM-DD.log` 中查看已脱敏的上游原因、错误码、请求 ID 和明确返回的 HTTP 状态。上游未提供的字段不会推测，聊天记录不保存这些诊断详情。

**推理档位**以模型的可选列表为准。以截图中的 `gpt-6.3-astra` 演示预设为例，`max` 与 `persistent`（持续推理）是两个独立选项，只能选一个。Codex 原生处理推理档位，不使用 Responses 的本地计时器。

## 界面截图

按场景查看：[四种布局的主页面](#四种布局的主页面) · [功能细节](#功能细节) · [自适应布局](#自适应布局)。每个场景都有亮、暗两种主题，点击缩略图可查看原尺寸。

截图由 `0.1.0` 分支的真实 React 页面渲染。桌面版使用模拟 Wails 绑定，Web、平板和手机使用模拟 HTTP 接口。会话、模型、账号、用量和文件都是演示数据，不连接真实供应商或个人数据库。

### 四种布局的主页面

每种布局都包含同样的 12 个页面，顺序与主导航一致。展开任意一组即可对照两种主题。

<details>
<summary>桌面版 · 1600 × 1000</summary>

| 页面 | 暗色 | 亮色 |
| --- | :---: | :---: |
| 主控中心 | [<img src="docs/screenshots/desktop-control-dark.webp" alt="桌面版：主控中心（暗色）" width="330">](docs/screenshots/desktop-control-dark.webp) | [<img src="docs/screenshots/desktop-control-light.webp" alt="桌面版：主控中心（亮色）" width="330">](docs/screenshots/desktop-control-light.webp) |
| 对话 | [<img src="docs/screenshots/desktop-chat-dark.webp" alt="桌面版：对话（暗色）" width="330">](docs/screenshots/desktop-chat-dark.webp) | [<img src="docs/screenshots/desktop-chat-light.webp" alt="桌面版：对话（亮色）" width="330">](docs/screenshots/desktop-chat-light.webp) |
| 供应商 | [<img src="docs/screenshots/desktop-providers-dark.webp" alt="桌面版：供应商（暗色）" width="330">](docs/screenshots/desktop-providers-dark.webp) | [<img src="docs/screenshots/desktop-providers-light.webp" alt="桌面版：供应商（亮色）" width="330">](docs/screenshots/desktop-providers-light.webp) |
| 模型能力库 | [<img src="docs/screenshots/desktop-catalog-dark.webp" alt="桌面版：模型能力库（暗色）" width="330">](docs/screenshots/desktop-catalog-dark.webp) | [<img src="docs/screenshots/desktop-catalog-light.webp" alt="桌面版：模型能力库（亮色）" width="330">](docs/screenshots/desktop-catalog-light.webp) |
| 提示词管理 | [<img src="docs/screenshots/desktop-prompts-dark.webp" alt="桌面版：提示词管理（暗色）" width="330">](docs/screenshots/desktop-prompts-dark.webp) | [<img src="docs/screenshots/desktop-prompts-light.webp" alt="桌面版：提示词管理（亮色）" width="330">](docs/screenshots/desktop-prompts-light.webp) |
| 全局 MCP | [<img src="docs/screenshots/desktop-mcp-dark.webp" alt="桌面版：全局 MCP（暗色）" width="330">](docs/screenshots/desktop-mcp-dark.webp) | [<img src="docs/screenshots/desktop-mcp-light.webp" alt="桌面版：全局 MCP（亮色）" width="330">](docs/screenshots/desktop-mcp-light.webp) |
| 全局技能 | [<img src="docs/screenshots/desktop-skills-dark.webp" alt="桌面版：全局技能（暗色）" width="330">](docs/screenshots/desktop-skills-dark.webp) | [<img src="docs/screenshots/desktop-skills-light.webp" alt="桌面版：全局技能（亮色）" width="330">](docs/screenshots/desktop-skills-light.webp) |
| 任务与审批 | [<img src="docs/screenshots/desktop-tasks-dark.webp" alt="桌面版：任务与审批（暗色）" width="330">](docs/screenshots/desktop-tasks-dark.webp) | [<img src="docs/screenshots/desktop-tasks-light.webp" alt="桌面版：任务与审批（亮色）" width="330">](docs/screenshots/desktop-tasks-light.webp) |
| 用量 | [<img src="docs/screenshots/desktop-usage-dark.webp" alt="桌面版：用量（暗色）" width="330">](docs/screenshots/desktop-usage-dark.webp) | [<img src="docs/screenshots/desktop-usage-light.webp" alt="桌面版：用量（亮色）" width="330">](docs/screenshots/desktop-usage-light.webp) |
| 终端 | [<img src="docs/screenshots/desktop-terminal-dark.webp" alt="桌面版：终端（暗色）" width="330">](docs/screenshots/desktop-terminal-dark.webp) | [<img src="docs/screenshots/desktop-terminal-light.webp" alt="桌面版：终端（亮色）" width="330">](docs/screenshots/desktop-terminal-light.webp) |
| 文件 | [<img src="docs/screenshots/desktop-files-dark.webp" alt="桌面版：文件（暗色）" width="330">](docs/screenshots/desktop-files-dark.webp) | [<img src="docs/screenshots/desktop-files-light.webp" alt="桌面版：文件（亮色）" width="330">](docs/screenshots/desktop-files-light.webp) |
| 设置 | [<img src="docs/screenshots/desktop-settings-dark.webp" alt="桌面版：设置（暗色）" width="330">](docs/screenshots/desktop-settings-dark.webp) | [<img src="docs/screenshots/desktop-settings-light.webp" alt="桌面版：设置（亮色）" width="330">](docs/screenshots/desktop-settings-light.webp) |

</details>

<details>
<summary>Web 版 · 1440 × 960</summary>

| 页面 | 暗色 | 亮色 |
| --- | :---: | :---: |
| 主控中心 | [<img src="docs/screenshots/web-control-dark.webp" alt="Web 版：主控中心（暗色）" width="330">](docs/screenshots/web-control-dark.webp) | [<img src="docs/screenshots/web-control-light.webp" alt="Web 版：主控中心（亮色）" width="330">](docs/screenshots/web-control-light.webp) |
| 对话 | [<img src="docs/screenshots/web-chat-dark.webp" alt="Web 版：对话（暗色）" width="330">](docs/screenshots/web-chat-dark.webp) | [<img src="docs/screenshots/web-chat-light.webp" alt="Web 版：对话（亮色）" width="330">](docs/screenshots/web-chat-light.webp) |
| 供应商 | [<img src="docs/screenshots/web-providers-dark.webp" alt="Web 版：供应商（暗色）" width="330">](docs/screenshots/web-providers-dark.webp) | [<img src="docs/screenshots/web-providers-light.webp" alt="Web 版：供应商（亮色）" width="330">](docs/screenshots/web-providers-light.webp) |
| 模型能力库 | [<img src="docs/screenshots/web-catalog-dark.webp" alt="Web 版：模型能力库（暗色）" width="330">](docs/screenshots/web-catalog-dark.webp) | [<img src="docs/screenshots/web-catalog-light.webp" alt="Web 版：模型能力库（亮色）" width="330">](docs/screenshots/web-catalog-light.webp) |
| 提示词管理 | [<img src="docs/screenshots/web-prompts-dark.webp" alt="Web 版：提示词管理（暗色）" width="330">](docs/screenshots/web-prompts-dark.webp) | [<img src="docs/screenshots/web-prompts-light.webp" alt="Web 版：提示词管理（亮色）" width="330">](docs/screenshots/web-prompts-light.webp) |
| 全局 MCP | [<img src="docs/screenshots/web-mcp-dark.webp" alt="Web 版：全局 MCP（暗色）" width="330">](docs/screenshots/web-mcp-dark.webp) | [<img src="docs/screenshots/web-mcp-light.webp" alt="Web 版：全局 MCP（亮色）" width="330">](docs/screenshots/web-mcp-light.webp) |
| 全局技能 | [<img src="docs/screenshots/web-skills-dark.webp" alt="Web 版：全局技能（暗色）" width="330">](docs/screenshots/web-skills-dark.webp) | [<img src="docs/screenshots/web-skills-light.webp" alt="Web 版：全局技能（亮色）" width="330">](docs/screenshots/web-skills-light.webp) |
| 任务与审批 | [<img src="docs/screenshots/web-tasks-dark.webp" alt="Web 版：任务与审批（暗色）" width="330">](docs/screenshots/web-tasks-dark.webp) | [<img src="docs/screenshots/web-tasks-light.webp" alt="Web 版：任务与审批（亮色）" width="330">](docs/screenshots/web-tasks-light.webp) |
| 用量 | [<img src="docs/screenshots/web-usage-dark.webp" alt="Web 版：用量（暗色）" width="330">](docs/screenshots/web-usage-dark.webp) | [<img src="docs/screenshots/web-usage-light.webp" alt="Web 版：用量（亮色）" width="330">](docs/screenshots/web-usage-light.webp) |
| 终端 | [<img src="docs/screenshots/web-terminal-dark.webp" alt="Web 版：终端（暗色）" width="330">](docs/screenshots/web-terminal-dark.webp) | [<img src="docs/screenshots/web-terminal-light.webp" alt="Web 版：终端（亮色）" width="330">](docs/screenshots/web-terminal-light.webp) |
| 文件 | [<img src="docs/screenshots/web-files-dark.webp" alt="Web 版：文件（暗色）" width="330">](docs/screenshots/web-files-dark.webp) | [<img src="docs/screenshots/web-files-light.webp" alt="Web 版：文件（亮色）" width="330">](docs/screenshots/web-files-light.webp) |
| 设置 | [<img src="docs/screenshots/web-settings-dark.webp" alt="Web 版：设置（暗色）" width="330">](docs/screenshots/web-settings-dark.webp) | [<img src="docs/screenshots/web-settings-light.webp" alt="Web 版：设置（亮色）" width="330">](docs/screenshots/web-settings-light.webp) |

</details>

<details>
<summary>平板竖屏 · 900 × 1180</summary>

| 页面 | 暗色 | 亮色 |
| --- | :---: | :---: |
| 主控中心 | [<img src="docs/screenshots/tablet-control-dark.webp" alt="平板竖屏：主控中心（暗色）" width="235">](docs/screenshots/tablet-control-dark.webp) | [<img src="docs/screenshots/tablet-control-light.webp" alt="平板竖屏：主控中心（亮色）" width="235">](docs/screenshots/tablet-control-light.webp) |
| 对话 | [<img src="docs/screenshots/tablet-chat-dark.webp" alt="平板竖屏：对话（暗色）" width="235">](docs/screenshots/tablet-chat-dark.webp) | [<img src="docs/screenshots/tablet-chat-light.webp" alt="平板竖屏：对话（亮色）" width="235">](docs/screenshots/tablet-chat-light.webp) |
| 供应商 | [<img src="docs/screenshots/tablet-providers-dark.webp" alt="平板竖屏：供应商（暗色）" width="235">](docs/screenshots/tablet-providers-dark.webp) | [<img src="docs/screenshots/tablet-providers-light.webp" alt="平板竖屏：供应商（亮色）" width="235">](docs/screenshots/tablet-providers-light.webp) |
| 模型能力库 | [<img src="docs/screenshots/tablet-catalog-dark.webp" alt="平板竖屏：模型能力库（暗色）" width="235">](docs/screenshots/tablet-catalog-dark.webp) | [<img src="docs/screenshots/tablet-catalog-light.webp" alt="平板竖屏：模型能力库（亮色）" width="235">](docs/screenshots/tablet-catalog-light.webp) |
| 提示词管理 | [<img src="docs/screenshots/tablet-prompts-dark.webp" alt="平板竖屏：提示词管理（暗色）" width="235">](docs/screenshots/tablet-prompts-dark.webp) | [<img src="docs/screenshots/tablet-prompts-light.webp" alt="平板竖屏：提示词管理（亮色）" width="235">](docs/screenshots/tablet-prompts-light.webp) |
| 全局 MCP | [<img src="docs/screenshots/tablet-mcp-dark.webp" alt="平板竖屏：全局 MCP（暗色）" width="235">](docs/screenshots/tablet-mcp-dark.webp) | [<img src="docs/screenshots/tablet-mcp-light.webp" alt="平板竖屏：全局 MCP（亮色）" width="235">](docs/screenshots/tablet-mcp-light.webp) |
| 全局技能 | [<img src="docs/screenshots/tablet-skills-dark.webp" alt="平板竖屏：全局技能（暗色）" width="235">](docs/screenshots/tablet-skills-dark.webp) | [<img src="docs/screenshots/tablet-skills-light.webp" alt="平板竖屏：全局技能（亮色）" width="235">](docs/screenshots/tablet-skills-light.webp) |
| 任务与审批 | [<img src="docs/screenshots/tablet-tasks-dark.webp" alt="平板竖屏：任务与审批（暗色）" width="235">](docs/screenshots/tablet-tasks-dark.webp) | [<img src="docs/screenshots/tablet-tasks-light.webp" alt="平板竖屏：任务与审批（亮色）" width="235">](docs/screenshots/tablet-tasks-light.webp) |
| 用量 | [<img src="docs/screenshots/tablet-usage-dark.webp" alt="平板竖屏：用量（暗色）" width="235">](docs/screenshots/tablet-usage-dark.webp) | [<img src="docs/screenshots/tablet-usage-light.webp" alt="平板竖屏：用量（亮色）" width="235">](docs/screenshots/tablet-usage-light.webp) |
| 终端 | [<img src="docs/screenshots/tablet-terminal-dark.webp" alt="平板竖屏：终端（暗色）" width="235">](docs/screenshots/tablet-terminal-dark.webp) | [<img src="docs/screenshots/tablet-terminal-light.webp" alt="平板竖屏：终端（亮色）" width="235">](docs/screenshots/tablet-terminal-light.webp) |
| 文件 | [<img src="docs/screenshots/tablet-files-dark.webp" alt="平板竖屏：文件（暗色）" width="235">](docs/screenshots/tablet-files-dark.webp) | [<img src="docs/screenshots/tablet-files-light.webp" alt="平板竖屏：文件（亮色）" width="235">](docs/screenshots/tablet-files-light.webp) |
| 设置 | [<img src="docs/screenshots/tablet-settings-dark.webp" alt="平板竖屏：设置（暗色）" width="235">](docs/screenshots/tablet-settings-dark.webp) | [<img src="docs/screenshots/tablet-settings-light.webp" alt="平板竖屏：设置（亮色）" width="235">](docs/screenshots/tablet-settings-light.webp) |

</details>

<details>
<summary>手机竖屏 · 390 × 844</summary>

| 页面 | 暗色 | 亮色 |
| --- | :---: | :---: |
| 主控中心 | [<img src="docs/screenshots/mobile-control-dark.webp" alt="手机竖屏：主控中心（暗色）" width="160">](docs/screenshots/mobile-control-dark.webp) | [<img src="docs/screenshots/mobile-control-light.webp" alt="手机竖屏：主控中心（亮色）" width="160">](docs/screenshots/mobile-control-light.webp) |
| 对话 | [<img src="docs/screenshots/mobile-chat-dark.webp" alt="手机竖屏：对话（暗色）" width="160">](docs/screenshots/mobile-chat-dark.webp) | [<img src="docs/screenshots/mobile-chat-light.webp" alt="手机竖屏：对话（亮色）" width="160">](docs/screenshots/mobile-chat-light.webp) |
| 供应商 | [<img src="docs/screenshots/mobile-providers-dark.webp" alt="手机竖屏：供应商（暗色）" width="160">](docs/screenshots/mobile-providers-dark.webp) | [<img src="docs/screenshots/mobile-providers-light.webp" alt="手机竖屏：供应商（亮色）" width="160">](docs/screenshots/mobile-providers-light.webp) |
| 模型能力库 | [<img src="docs/screenshots/mobile-catalog-dark.webp" alt="手机竖屏：模型能力库（暗色）" width="160">](docs/screenshots/mobile-catalog-dark.webp) | [<img src="docs/screenshots/mobile-catalog-light.webp" alt="手机竖屏：模型能力库（亮色）" width="160">](docs/screenshots/mobile-catalog-light.webp) |
| 提示词管理 | [<img src="docs/screenshots/mobile-prompts-dark.webp" alt="手机竖屏：提示词管理（暗色）" width="160">](docs/screenshots/mobile-prompts-dark.webp) | [<img src="docs/screenshots/mobile-prompts-light.webp" alt="手机竖屏：提示词管理（亮色）" width="160">](docs/screenshots/mobile-prompts-light.webp) |
| 全局 MCP | [<img src="docs/screenshots/mobile-mcp-dark.webp" alt="手机竖屏：全局 MCP（暗色）" width="160">](docs/screenshots/mobile-mcp-dark.webp) | [<img src="docs/screenshots/mobile-mcp-light.webp" alt="手机竖屏：全局 MCP（亮色）" width="160">](docs/screenshots/mobile-mcp-light.webp) |
| 全局技能 | [<img src="docs/screenshots/mobile-skills-dark.webp" alt="手机竖屏：全局技能（暗色）" width="160">](docs/screenshots/mobile-skills-dark.webp) | [<img src="docs/screenshots/mobile-skills-light.webp" alt="手机竖屏：全局技能（亮色）" width="160">](docs/screenshots/mobile-skills-light.webp) |
| 任务与审批 | [<img src="docs/screenshots/mobile-tasks-dark.webp" alt="手机竖屏：任务与审批（暗色）" width="160">](docs/screenshots/mobile-tasks-dark.webp) | [<img src="docs/screenshots/mobile-tasks-light.webp" alt="手机竖屏：任务与审批（亮色）" width="160">](docs/screenshots/mobile-tasks-light.webp) |
| 用量 | [<img src="docs/screenshots/mobile-usage-dark.webp" alt="手机竖屏：用量（暗色）" width="160">](docs/screenshots/mobile-usage-dark.webp) | [<img src="docs/screenshots/mobile-usage-light.webp" alt="手机竖屏：用量（亮色）" width="160">](docs/screenshots/mobile-usage-light.webp) |
| 终端 | [<img src="docs/screenshots/mobile-terminal-dark.webp" alt="手机竖屏：终端（暗色）" width="160">](docs/screenshots/mobile-terminal-dark.webp) | [<img src="docs/screenshots/mobile-terminal-light.webp" alt="手机竖屏：终端（亮色）" width="160">](docs/screenshots/mobile-terminal-light.webp) |
| 文件 | [<img src="docs/screenshots/mobile-files-dark.webp" alt="手机竖屏：文件（暗色）" width="160">](docs/screenshots/mobile-files-dark.webp) | [<img src="docs/screenshots/mobile-files-light.webp" alt="手机竖屏：文件（亮色）" width="160">](docs/screenshots/mobile-files-light.webp) |
| 设置 | [<img src="docs/screenshots/mobile-settings-dark.webp" alt="手机竖屏：设置（暗色）" width="160">](docs/screenshots/mobile-settings-dark.webp) | [<img src="docs/screenshots/mobile-settings-light.webp" alt="手机竖屏：设置（亮色）" width="160">](docs/screenshots/mobile-settings-light.webp) |

</details>

### 功能细节

<details>
<summary>主控操作 · 附件、润色、语音、审批与提问</summary>

| 场景 | 暗色 | 亮色 |
| --- | :---: | :---: |
| 桌面 · 发送前核对多个附件 | [<img src="docs/screenshots/desktop-attachments-dark.webp" alt="桌面：发送前核对多个附件（暗色）" width="330">](docs/screenshots/desktop-attachments-dark.webp) | [<img src="docs/screenshots/desktop-attachments-light.webp" alt="桌面：发送前核对多个附件（亮色）" width="330">](docs/screenshots/desktop-attachments-light.webp) |
| Web · 比较五版润色结果 | [<img src="docs/screenshots/web-polish-dark.webp" alt="Web：比较五版润色结果（暗色）" width="330">](docs/screenshots/web-polish-dark.webp) | [<img src="docs/screenshots/web-polish-light.webp" alt="Web：比较五版润色结果（亮色）" width="330">](docs/screenshots/web-polish-light.webp) |
| 桌面 · 音频直发设置 | [<img src="docs/screenshots/desktop-voice-dark.webp" alt="桌面：音频直发设置（暗色）" width="330">](docs/screenshots/desktop-voice-dark.webp) | [<img src="docs/screenshots/desktop-voice-light.webp" alt="桌面：音频直发设置（亮色）" width="330">](docs/screenshots/desktop-voice-light.webp) |
| Web · 本地 Whisper 设置 | [<img src="docs/screenshots/web-voice-dark.webp" alt="Web：本地 Whisper 设置（暗色）" width="330">](docs/screenshots/web-voice-dark.webp) | [<img src="docs/screenshots/web-voice-light.webp" alt="Web：本地 Whisper 设置（亮色）" width="330">](docs/screenshots/web-voice-light.webp) |
| Web · 选择目标会话并准备送审命令 | [<img src="docs/screenshots/web-command-dark.webp" alt="Web：选择目标会话并准备送审命令（暗色）" width="330">](docs/screenshots/web-command-dark.webp) | [<img src="docs/screenshots/web-command-light.webp" alt="Web：选择目标会话并准备送审命令（亮色）" width="330">](docs/screenshots/web-command-light.webp) |
| 桌面 · 核对命令审批 | [<img src="docs/screenshots/desktop-approval-dark.webp" alt="桌面：核对命令审批（暗色）" width="330">](docs/screenshots/desktop-approval-dark.webp) | [<img src="docs/screenshots/desktop-approval-light.webp" alt="桌面：核对命令审批（亮色）" width="330">](docs/screenshots/desktop-approval-light.webp) |
| 手机 · 回答多选问题 | [<img src="docs/screenshots/mobile-question-dark.webp" alt="手机：回答多选问题（暗色）" width="160">](docs/screenshots/mobile-question-dark.webp) | [<img src="docs/screenshots/mobile-question-light.webp" alt="手机：回答多选问题（亮色）" width="160">](docs/screenshots/mobile-question-light.webp) |

</details>

<details>
<summary>主控历史 · 附件回放、工具结果与长期记忆</summary>

| 场景 | 暗色 | 亮色 |
| --- | :---: | :---: |
| 桌面 · 展开历史工具调用与输出 | [<img src="docs/screenshots/desktop-history-dark.webp" alt="桌面：展开历史工具调用与输出（暗色）" width="330">](docs/screenshots/desktop-history-dark.webp) | [<img src="docs/screenshots/desktop-history-light.webp" alt="桌面：展开历史工具调用与输出（亮色）" width="330">](docs/screenshots/desktop-history-light.webp) |
| Web · 回放带附件的主控对话 | [<img src="docs/screenshots/web-history-dark.webp" alt="Web：回放带附件的主控对话（暗色）" width="330">](docs/screenshots/web-history-dark.webp) | [<img src="docs/screenshots/web-history-light.webp" alt="Web：回放带附件的主控对话（亮色）" width="330">](docs/screenshots/web-history-light.webp) |
| 平板 · 主控对话历史 | [<img src="docs/screenshots/tablet-history-dark.webp" alt="平板：主控对话历史（暗色）" width="235">](docs/screenshots/tablet-history-dark.webp) | [<img src="docs/screenshots/tablet-history-light.webp" alt="平板：主控对话历史（亮色）" width="235">](docs/screenshots/tablet-history-light.webp) |
| 手机 · 主控对话历史 | [<img src="docs/screenshots/mobile-history-dark.webp" alt="手机：主控对话历史（暗色）" width="160">](docs/screenshots/mobile-history-dark.webp) | [<img src="docs/screenshots/mobile-history-light.webp" alt="手机：主控对话历史（亮色）" width="160">](docs/screenshots/mobile-history-light.webp) |
| 桌面 · 管理长期记忆 | [<img src="docs/screenshots/desktop-memory-dark.webp" alt="桌面：管理长期记忆（暗色）" width="330">](docs/screenshots/desktop-memory-dark.webp) | [<img src="docs/screenshots/desktop-memory-light.webp" alt="桌面：管理长期记忆（亮色）" width="330">](docs/screenshots/desktop-memory-light.webp) |
| 手机 · 搜索与固定记忆 | [<img src="docs/screenshots/mobile-memory-dark.webp" alt="手机：搜索与固定记忆（暗色）" width="160">](docs/screenshots/mobile-memory-dark.webp) | [<img src="docs/screenshots/mobile-memory-light.webp" alt="手机：搜索与固定记忆（亮色）" width="160">](docs/screenshots/mobile-memory-light.webp) |

</details>

<details>
<summary>Codex CLI · 账号、原生会话、沙箱与安装管理</summary>

| 场景 | 暗色 | 亮色 |
| --- | :---: | :---: |
| 桌面 · Codex 官方登录与账号选择 | [<img src="docs/screenshots/desktop-accounts-dark.webp" alt="桌面：Codex 官方登录与账号选择（暗色）" width="330">](docs/screenshots/desktop-accounts-dark.webp) | [<img src="docs/screenshots/desktop-accounts-light.webp" alt="桌面：Codex 官方登录与账号选择（亮色）" width="330">](docs/screenshots/desktop-accounts-light.webp) |
| 桌面 · 追加要求前后的原生工具 | [<img src="docs/screenshots/desktop-codex-dark.webp" alt="桌面：追加要求前后的原生工具（暗色）" width="330">](docs/screenshots/desktop-codex-dark.webp) | [<img src="docs/screenshots/desktop-codex-light.webp" alt="桌面：追加要求前后的原生工具（亮色）" width="330">](docs/screenshots/desktop-codex-light.webp) |
| Web · Codex 会话与沙箱开关 | [<img src="docs/screenshots/web-codex-dark.webp" alt="Web：Codex 会话与沙箱开关（暗色）" width="330">](docs/screenshots/web-codex-dark.webp) | [<img src="docs/screenshots/web-codex-light.webp" alt="Web：Codex 会话与沙箱开关（亮色）" width="330">](docs/screenshots/web-codex-light.webp) |
| 桌面 · pnpm 版本与全局目录提示 | [<img src="docs/screenshots/desktop-cli-dark.webp" alt="桌面：pnpm 版本与全局目录提示（暗色）" width="330">](docs/screenshots/desktop-cli-dark.webp) | [<img src="docs/screenshots/desktop-cli-light.webp" alt="桌面：pnpm 版本与全局目录提示（亮色）" width="330">](docs/screenshots/desktop-cli-light.webp) |
| Web · 确认包管理器安装命令 | [<img src="docs/screenshots/web-install-dark.webp" alt="Web：确认包管理器安装命令（暗色）" width="330">](docs/screenshots/web-install-dark.webp) | [<img src="docs/screenshots/web-install-light.webp" alt="Web：确认包管理器安装命令（亮色）" width="330">](docs/screenshots/web-install-light.webp) |

</details>

<details>
<summary>媒体生成 · 供应商、能力库与模型选择</summary>

| 场景 | 暗色 | 亮色 |
| --- | :---: | :---: |
| 桌面 · 生成供应商 | [<img src="docs/screenshots/desktop-generation-providers-dark.webp" alt="桌面：生成供应商（暗色）" width="330">](docs/screenshots/desktop-generation-providers-dark.webp) | [<img src="docs/screenshots/desktop-generation-providers-light.webp" alt="桌面：生成供应商（亮色）" width="330">](docs/screenshots/desktop-generation-providers-light.webp) |
| Web · 生成模型能力库 | [<img src="docs/screenshots/web-generation-catalog-dark.webp" alt="Web：生成模型能力库（暗色）" width="330">](docs/screenshots/web-generation-catalog-dark.webp) | [<img src="docs/screenshots/web-generation-catalog-light.webp" alt="Web：生成模型能力库（亮色）" width="330">](docs/screenshots/web-generation-catalog-light.webp) |
| 手机 · 生成模型能力库 | [<img src="docs/screenshots/mobile-generation-catalog-dark.webp" alt="手机：生成模型能力库（暗色）" width="160">](docs/screenshots/mobile-generation-catalog-dark.webp) | [<img src="docs/screenshots/mobile-generation-catalog-light.webp" alt="手机：生成模型能力库（亮色）" width="160">](docs/screenshots/mobile-generation-catalog-light.webp) |
| 平板 · 全局生成模型 | [<img src="docs/screenshots/tablet-generation-global-dark.webp" alt="平板：全局生成模型（暗色）" width="235">](docs/screenshots/tablet-generation-global-dark.webp) | [<img src="docs/screenshots/tablet-generation-global-light.webp" alt="平板：全局生成模型（亮色）" width="235">](docs/screenshots/tablet-generation-global-light.webp) |
| 桌面 · 按会话继承、关闭或指定模型 | [<img src="docs/screenshots/desktop-generation-session-dark.webp" alt="桌面：会话生成模型（暗色）" width="330">](docs/screenshots/desktop-generation-session-dark.webp) | [<img src="docs/screenshots/desktop-generation-session-light.webp" alt="桌面：会话生成模型（亮色）" width="330">](docs/screenshots/desktop-generation-session-light.webp) |

</details>

<details>
<summary>Web 与文件 · Responses、联网搜索、文件操作与预览</summary>

| 场景 | 暗色 | 亮色 |
| --- | :---: | :---: |
| Web · WebSocket 传输和提示词前缀缓存 | [<img src="docs/screenshots/web-responses-dark.webp" alt="Web：WebSocket 传输和提示词前缀缓存（暗色）" width="330">](docs/screenshots/web-responses-dark.webp) | [<img src="docs/screenshots/web-responses-light.webp" alt="Web：WebSocket 传输和提示词前缀缓存（亮色）" width="330">](docs/screenshots/web-responses-light.webp) |
| Web · 展开搜索步骤与引用来源 | [<img src="docs/screenshots/web-search-dark.webp" alt="Web：展开搜索步骤与引用来源（暗色）" width="330">](docs/screenshots/web-search-dark.webp) | [<img src="docs/screenshots/web-search-light.webp" alt="Web：展开搜索步骤与引用来源（亮色）" width="330">](docs/screenshots/web-search-light.webp) |
| Web · 文件右键菜单 | [<img src="docs/screenshots/web-file-menu-dark.webp" alt="Web：文件右键菜单（暗色）" width="330">](docs/screenshots/web-file-menu-dark.webp) | [<img src="docs/screenshots/web-file-menu-light.webp" alt="Web：文件右键菜单（亮色）" width="330">](docs/screenshots/web-file-menu-light.webp) |
| Web · 快速预览发布清单 | [<img src="docs/screenshots/web-preview-dark.webp" alt="Web：快速预览发布清单（暗色）" width="330">](docs/screenshots/web-preview-dark.webp) | [<img src="docs/screenshots/web-preview-light.webp" alt="Web：快速预览发布清单（亮色）" width="330">](docs/screenshots/web-preview-light.webp) |
| 手机 · 点按文件预览 | [<img src="docs/screenshots/mobile-preview-dark.webp" alt="手机：点按文件预览（暗色）" width="160">](docs/screenshots/mobile-preview-dark.webp) | [<img src="docs/screenshots/mobile-preview-light.webp" alt="手机：点按文件预览（亮色）" width="160">](docs/screenshots/mobile-preview-light.webp) |

</details>

### 自适应布局

窗口宽度达到 1024 px 时使用桌面布局，768–1023 px 使用平板布局，小于 768 px 使用手机布局。主控再根据可用宽高调整侧栏、运行详情和输入区。横屏手机也可能显示平板导航。

<details>
<summary>平板与手机 · 运行详情、会话抽屉与更多导航</summary>

| 场景 | 暗色 | 亮色 |
| --- | :---: | :---: |
| 平板 · 展开运行详情 | [<img src="docs/screenshots/tablet-details-dark.webp" alt="平板：展开运行详情（暗色）" width="235">](docs/screenshots/tablet-details-dark.webp) | [<img src="docs/screenshots/tablet-details-light.webp" alt="平板：展开运行详情（亮色）" width="235">](docs/screenshots/tablet-details-light.webp) |
| 手机 · 展开运行详情 | [<img src="docs/screenshots/mobile-details-dark.webp" alt="手机：展开运行详情（暗色）" width="160">](docs/screenshots/mobile-details-dark.webp) | [<img src="docs/screenshots/mobile-details-light.webp" alt="手机：展开运行详情（亮色）" width="160">](docs/screenshots/mobile-details-light.webp) |
| 平板 · 会话列表 | [<img src="docs/screenshots/tablet-sessions-dark.webp" alt="平板：会话列表（暗色）" width="235">](docs/screenshots/tablet-sessions-dark.webp) | [<img src="docs/screenshots/tablet-sessions-light.webp" alt="平板：会话列表（亮色）" width="235">](docs/screenshots/tablet-sessions-light.webp) |
| 手机 · 会话列表 | [<img src="docs/screenshots/mobile-sessions-dark.webp" alt="手机：会话列表（暗色）" width="160">](docs/screenshots/mobile-sessions-dark.webp) | [<img src="docs/screenshots/mobile-sessions-light.webp" alt="手机：会话列表（亮色）" width="160">](docs/screenshots/mobile-sessions-light.webp) |
| 平板 · 会话状态 | [<img src="docs/screenshots/tablet-context-dark.webp" alt="平板：会话状态（暗色）" width="235">](docs/screenshots/tablet-context-dark.webp) | [<img src="docs/screenshots/tablet-context-light.webp" alt="平板：会话状态（亮色）" width="235">](docs/screenshots/tablet-context-light.webp) |
| 手机 · 会话状态 | [<img src="docs/screenshots/mobile-context-dark.webp" alt="手机：会话状态（暗色）" width="160">](docs/screenshots/mobile-context-dark.webp) | [<img src="docs/screenshots/mobile-context-light.webp" alt="手机：会话状态（亮色）" width="160">](docs/screenshots/mobile-context-light.webp) |
| 手机 · 底栏的更多功能 | [<img src="docs/screenshots/mobile-more-dark.webp" alt="手机：底栏的更多功能（暗色）" width="160">](docs/screenshots/mobile-more-dark.webp) | [<img src="docs/screenshots/mobile-more-light.webp" alt="手机：底栏的更多功能（亮色）" width="160">](docs/screenshots/mobile-more-light.webp) |

</details>

<details>
<summary>窄屏、横屏与紧凑窗口 · 另外五种视口</summary>

| 场景 | 暗色 | 亮色 |
| --- | :---: | :---: |
| 窄屏手机 · 360 × 740 · 主控 | [<img src="docs/screenshots/narrow-control-dark.webp" alt="窄屏手机：360 × 740：主控（暗色）" width="160">](docs/screenshots/narrow-control-dark.webp) | [<img src="docs/screenshots/narrow-control-light.webp" alt="窄屏手机：360 × 740：主控（亮色）" width="160">](docs/screenshots/narrow-control-light.webp) |
| 小屏手机横屏 · 667 × 375 · 主控 | [<img src="docs/screenshots/short-control-dark.webp" alt="小屏手机横屏：667 × 375：主控（暗色）" width="330">](docs/screenshots/short-control-dark.webp) | [<img src="docs/screenshots/short-control-light.webp" alt="小屏手机横屏：667 × 375：主控（亮色）" width="330">](docs/screenshots/short-control-light.webp) |
| 手机横屏 · 844 × 390 · 主控 | [<img src="docs/screenshots/landscape-control-dark.webp" alt="手机横屏：844 × 390：主控（暗色）" width="330">](docs/screenshots/landscape-control-dark.webp) | [<img src="docs/screenshots/landscape-control-light.webp" alt="手机横屏：844 × 390：主控（亮色）" width="330">](docs/screenshots/landscape-control-light.webp) |
| 紧凑窗口 · 1024 × 620 · 主控 | [<img src="docs/screenshots/split-control-dark.webp" alt="紧凑窗口：1024 × 620：主控（暗色）" width="330">](docs/screenshots/split-control-dark.webp) | [<img src="docs/screenshots/split-control-light.webp" alt="紧凑窗口：1024 × 620：主控（亮色）" width="330">](docs/screenshots/split-control-light.webp) |
| 紧凑窗口 · 1024 × 620 · 对话 | [<img src="docs/screenshots/split-chat-dark.webp" alt="紧凑窗口：1024 × 620：对话（暗色）" width="330">](docs/screenshots/split-chat-dark.webp) | [<img src="docs/screenshots/split-chat-light.webp" alt="紧凑窗口：1024 × 620：对话（亮色）" width="330">](docs/screenshots/split-chat-light.webp) |
| 平板横屏 · 1180 × 900 · 主控 | [<img src="docs/screenshots/wide-tablet-control-dark.webp" alt="平板横屏：1180 × 900：主控（暗色）" width="330">](docs/screenshots/wide-tablet-control-dark.webp) | [<img src="docs/screenshots/wide-tablet-control-light.webp" alt="平板横屏：1180 × 900：主控（亮色）" width="330">](docs/screenshots/wide-tablet-control-light.webp) |
| 平板横屏 · 1180 × 900 · 对话 | [<img src="docs/screenshots/wide-tablet-chat-dark.webp" alt="平板横屏：1180 × 900：对话（暗色）" width="330">](docs/screenshots/wide-tablet-chat-dark.webp) | [<img src="docs/screenshots/wide-tablet-chat-light.webp" alt="平板横屏：1180 × 900：对话（亮色）" width="330">](docs/screenshots/wide-tablet-chat-light.webp) |

</details>

## 部署与数据

**Web 使用权限**：持有访问令牌的用户可以操作服务器上的文件和命令、确认安装或更新软件、使用实例保存的 Codex 授权。仅向可信用户发放令牌，尽量用非特权账号运行。

### Web 访问与运行目录

| 配置 | 默认值与用法 |
| --- | --- |
| `LATHE_WEB_ADDR` / `LATHE_WEB_PORT` | 默认 `127.0.0.1:3210`。Docker 发布端口时可设 `LATHE_WEB_ADDR=0.0.0.0`。对外访问请放在 HTTPS 反向代理后。 |
| `LATHE_WEB_TOKEN` | 不设置时启动生成。自定义令牌至少 16 个字符，不能有首尾空白或换行。刷新页面需重新登录。启动日志含令牌，请限制日志访问。 |
| `AGENT_DATA_DIR` | 默认 `~/.lathe`，保存 SQLite 数据库、会话、设置、附件、授权和日志等。更改数据目录不会同时更改默认工作目录。 |
| `AGENT_WORK_DIR` | 默认 `~/.lathe/working`。设置页指定的默认工作目录优先，新建会话时仍可另选目录。 |

桌面版和 Web 版首次运行时创建默认目录，权限限当前用户。旧版本位于系统用户配置目录中的 Lathe 数据不会自动迁移。要继续使用旧会话，可在启动前将 `AGENT_DATA_DIR` 指向旧目录；若需搬移，请先退出 Lathe，完整备份后再移动整个数据目录。

「设置 → 外观主题」支持亮色与暗色，默认暗色。偏好保存在当前设备或浏览器的本地存储中。

<details>
<summary>日志保留与 macOS 麦克风排查</summary>

数据目录下的 `logs/` 按本地日期保存提示词（`prompts`）、请求（`requests`）和上下文（`context`）日志。仅保留今天及前两天，启动时和每天零点清理过期日志，不清理会话历史、审批记录或附件。提示词日志含请求正文，请保护隐私。

macOS 桌面版将单次录音和常驻麦克风诊断写入 `logs/diagnostics-YYYY-MM-DD.log`，同样保留三天。按 `"kind":"microphone"` 筛选，用 `operationId` 串联一次启动，核对 `phase`、`attempt`、`inputFormat`（采样率与声道）、`errorCode` 和 `systemCode`。权限预检拦截时可能只有 `preflight` 记录。麦克风诊断不记录音频、听写文本、设备名或设备 ID；排查时只分享相关记录，不要发送整个日志目录。

</details>

### macOS 首次打开

当前 macOS DMG 未使用 Apple Developer ID 签名及公证。安装时双击打开 DMG，将 `Lathe.app` 拖到镜像中的「Applications」快捷方式。若首次启动时 Gatekeeper 仍阻止打开，先确认文件来源可信，再对应用程序目录移除下载隔离标记：

```bash
xattr -dr com.apple.quarantine "/Applications/Lathe.app"
```

如果你把应用安装在其他位置，请将命令中的路径换成实际的 `Lathe.app` 路径。移除 quarantine 会绕过 macOS 的下载来源检查，不会添加开发者签名或公证；**只对已校验且信任的应用执行**。正式公开分发建议通过 Apple Developer ID 签名并完成公证。

## 从源码构建

需要 Go（分支声明的版本见 [`go.mod`](go.mod)）、Node.js 和 npm。下面的命令以 `0.1.0` 分支为例。

```bash
git clone --branch 0.1.0 https://github.com/lhstack/lathe.git
cd lathe
npm --prefix frontend ci
npm --prefix frontend run build
```

请先构建前端，再编译或测试 Go。Go 会嵌入 `frontend/dist/`，不需要单独部署前端服务器。

### Web 版

在 macOS 或 Linux 上构建当前平台的 Web 可执行文件：

```bash
CGO_ENABLED=0 go build -tags 'web,production' -trimpath -ldflags '-s -w' -o build/bin/lathe-web .
```

### Windows 桌面版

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

### 测试、截图与发行

```bash
go test ./internal/cli ./internal/shell ./internal/provider ./internal/store
go test -tags 'web,production' .
npm --prefix frontend run test:e2e -- --reporter=line
```

Playwright 需有可用的 Chromium，也可以通过 `PLAYWRIGHT_CHROMIUM_EXECUTABLE` 指定本机 Chrome。测试使用隔离夹具；如需启动应用做冒烟验证，设置独立的 `AGENT_DATA_DIR`，使用离线 Mock 供应商。

重拍截图需要前端依赖、Chromium 和 `cwebp`。[截图脚本](frontend/scripts/capture-readme-screenshots.mjs)临时监听 `127.0.0.1:4187`，使用[独立演示数据](frontend/e2e/readme-demo.ts)，不需要启动 Go 服务。从仓库根目录运行：

```bash
# 暗色预演：检查各视口的导航、弹窗和布局，不写图片
node frontend/scripts/capture-readme-screenshots.mjs --check
# 生成完整亮色、暗色图库，写入 docs/screenshots/
node frontend/scripts/capture-readme-screenshots.mjs
```

发行打包使用 `bash build/package.sh all`，也可将 `all` 换成 `desktop` 或 `web`。版本取当前 `主版本.次版本.修订号` 数字分支名。脚本默认从本地缓存取依赖，需预先准备好 Go 和 npm 依赖、`rsync` 和 `zip`；桌面打包还需要 macOS 工具链。输出在 `build/packages/<版本>/`，包含 `SHA256SUMS.txt`。默认拒绝覆盖；仅在确认替换整个同版本目录时设置 `OVERWRITE_RELEASE=1`。

## 许可证

本项目采用 [Apache License 2.0](LICENSE)。
