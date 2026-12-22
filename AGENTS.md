# AGENTS.md

## 项目概述

桌面 GUI 版 AI Agent 应用，技术栈 Go + SQLite + Vite + React + Ant Design + Wails v2。
Agent 内核使用 `cloudwego/eino` 的 ADK 部分，供应商实现来自 `cloudwego/eino-ext`。

当前形态：Codex 风格的四列深色桌面应用（44px 图标轨道 + 264px 会话列 + 主区 + 288px 右栏 + 26px 状态栏）。
左侧轨道把功能分成「对话 / 供应商 / MCP / 技能 / 任务与审批 / 用量 / 设置」七个入口，
右栏只在这七个视图中的对话下出现。供应商与模型、MCP 服务器、技能包均在界面内管理，
每个会话独立记录自己使用的供应商、模型与推理级别。

**不提供数据库迁移**：旧库只做增量补列，不重建（`schemaVersion` 仅作记录，当前为 `18`）。
表结构：`providers`、`models`、`sessions`（含 `pinned` / `archived` / `approval` / `work_dir` / 压缩字段）、
`messages`、`approvals`。

## 工程环境与主要工具

以下为实测结果（Windows / amd64）：

| 项 | 值 |
|---|---|
| Go | 1.27.3 windows/amd64 |
| `CGO_ENABLED` | 0（默认） |
| Node / npm | v22.11.0 / 10.9.0 |
| GOPROXY | `https://goproxy.cn,direct` |
| wails CLI | 未安装（构建需先 `go install github.com/wailsapp/wails/v2/cmd/wails@latest`） |
| gcc | 未安装 |

关键约束：**`CGO_ENABLED=0`**。

- SQLite 驱动必须使用纯 Go 实现 `modernc.org/sqlite`，驱动名 `"sqlite"`。
- 禁止引入 `github.com/mattn/go-sqlite3` 等任何 CGO 依赖。
- Wails v2.17.1 已验证可在 `CGO_ENABLED=0` 下编译。

## 目录与模块结构

```
.
├── main.go                     Wails 应用入口，装配 App 与 chat.Service，并嵌入前端产物
├── app.go                      Wails 绑定层：方法即前端可调用的 API，兼作事件出口
├── wails.json                  wails CLI 配置（前端安装/构建/开发命令）
├── internal/
│   ├── config/                 运行期参数（数据目录、工作目录）与推理级别约定
│   ├── provider/               把凭据构造为 eino ChatModel，并提供 /models 探测
│   ├── mockmodel/              离线内置模型，用于无凭据端到端自测
│   ├── agent/                  Agent 实例装配：ChatModelAgent + 中间件 + 工具 + 审批
│   ├── tools/                  内置工具 read/write/edit/glob/grep/bash + 待办，以及只读工作区浏览与预览
│   ├── shell/                  可选命令 shell 目录：稳定 ID、平台默认、路径解析、各方言调用参数与工具描述（describe.go）
│   ├── process/                后台命令管理：与前台共用同一个 shell、进程树登记与树杀
│   ├── winproc/                子进程隐藏窗口与整树终止（Windows Job Object / Unix 进程组）
│   ├── attachments/            多模态附件落盘与回读：只存元信息进库，二进制落数据目录
│   ├── media/                  按模型能力动态注册 read_img/read_video/read_audio + 本轮上下文注入中间件
│   ├── mcps/                   MCP 服务器配置解析（JSON/TOML 双格式）、配置写入与运行期连接管理
│   ├── skills/                 SKILL.md 技能包加载、写入、批量导入与 read_skill 工具
│   ├── chat/                   会话用例编排：历史、模型解析、驱动 Agent、发布事件
│   ├── store/                  SQLite 持久化：providers、models、sessions、messages、approvals
│   └── events/                 前端事件载荷定义（Wails EventsEmit 的 payload）
└── frontend/                   Vite + React + antd（深色主题）
    └── src/
        ├── api/                绑定调用与事件订阅封装
        ├── pages/              对话、供应商、MCP、技能、任务与审批、用量、设置七个功能页
        ├── types/chat.ts       跨页共享的前端类型与格式化函数（视图键、标签、token 格式化）
        └── components/         消息列表、Markdown、设置面板、模型选择器、审批弹窗、待办面板、
                               右栏上下文面板、Ctrl+K 命令面板
```

## 分层架构与依赖方向

```
app.go (Wails 绑定)
   ↓
internal/chat (用例编排)
   ↓                    ↘
internal/agent            internal/store
   ↓                          
internal/provider + cloudwego/eino
   ↓
internal/config
```

规则：

- 依赖方向单向向下，下层不得反向 import 上层。
- `app.go` 只做参数校验、调用用例、返回结果，不承载业务逻辑。
- `internal/agent` 负责 eino 装配，不直接接触 SQLite。
- `internal/store` 只负责持久化，不 import eino。
- 前端不直接接触 eino 类型，只消费 `internal/events` 定义的事件载荷。

## Agent 内核约定

- 内核版本固定 `github.com/cloudwego/eino v0.9.23`。
- 供应商实现 `github.com/cloudwego/eino-ext/components/model/openai v0.1.13`，通过 `BaseURL` 兼容 OpenAI 协议供应商。
- Agent 用 `adk.NewChatModelAgent`，扩展点用 `Handlers []adk.ChatModelAgentMiddleware`。
  注意区分两个同名概念：eino 的 `adk.AgentConfig.Middlewares` 字段已标记 Deprecated，**不要用它**；
  本项目自己的 `agent.Options.Middlewares []adk.ChatModelAgentMiddleware` 是 `internal/agent` 的入参，
  它在 `agent.Build` 内部按序 append 进 `Handlers`，是挂中间件的唯一合法入口。
- 历史压缩用 `adk/middlewares/summarization`，同样通过 `Handlers` 挂载。
- 流式消费走 `adk.Runner`（`EnableStreaming: true`）+ `AsyncIterator.Next()`。

## 构建、测试和验证方式

- **发布版本唯一来源是当前 Git 分支号**。桌面和 Web 打包前必须在仓库根目录核对 `git branch --show-current`，发行目录、文件名和应用版本元数据统一使用该分支的版本号。
- 同一分支修复和重打必须沿用原版本号，禁止自动递增、猜测版本、用已有产物目录推算下一版本，或用环境变量指定不同版本。分支没有明确版本号或处于 detached HEAD 时停止打包。已有同版本产物按下方覆盖规则处理。

后端编译：

```powershell
$env:CGO_ENABLED='0'; go build ./...
```

> 上面的命令只用于验证包能编译，**不要用它产出可执行文件**。

生成可运行的 exe 必须带 Wails 的 build tag：

```powershell
$env:CGO_ENABLED='0'; go build -tags production -trimpath -ldflags "-w -s" -o lathe.exe .
```

或直接 `wails build`（等价于 production tag 打包到 `build/bin/`）。

缺失 tag 的后果（实测）：`go build .` 不报错，但 Wails 会编译到
`internal/app/app_default_windows.go` 桩实现，启动后只弹一个
「Wails applications will not build without the correct build tags」错误框，
窗口标题是 `Error`，进程不退。这不是应用代码的 bug。

后端测试（已在 `internal/store`、`internal/chat`、`internal/tools`、`internal/tools/hashline`、
`internal/shell`、`internal/media` 与根包 `app_test.go` 落地）：

```powershell
$env:CGO_ENABLED='0'; go test ./internal/...
$env:CGO_ENABLED='0'; go test .            # Wails 绑定层（不触碰 runtime）
```

端到端冒烟可用离线 Mock 供应商完成，无需任何 API Key：

1. 用独立数据目录启动（`AGENT_DATA_DIR=.tmp-run-smoke`）；
2. 「供应商」页点「添加离线 Mock 供应商（无需 API Key，用于自测）」；
3. 新建会话直接发消息，依次验证流式输出、工具卡片、思考内容折叠、待办进度、
   token 用量、标题自动生成；切到 `mock-approval` 验证审批弹窗与拒绝回传。

前端：

```powershell
cd frontend; npm install; npm run build
```

桌面打包（需先安装 wails CLI）：

```powershell
wails build
```

仓库根已提供 `wails.json`（`frontend:install` / `frontend:build` / `frontend:dev:*`），
`main.go` 通过 `//go:embed all:frontend/dist` 内嵌前端产物，因此**必须先构建前端再编译 Go**，
否则嵌入目录不存在会导致编译失败。

前端产物已用 `manualChunks` 拆分为 `antd`、`markdown` 与入口三块（入口约 165 kB），
新增第三方大依赖时优先考虑归入现有块，而不是放宽 `chunkSizeWarningLimit`。

**`markdown` 块约 1.1 MB（gzip 366 kB），这是有意为之，不是漏拆**：它装的是
`highlight.js` **整包**（193 种语言），代价换来文件预览能认全语言。因此
`chunkSizeWarningLimit` 已提到 1400。再往下拆会把同一份高亮核心复制两份，得不偿失。

验证要求：改动后至少执行目标包编译；涉及持久化改动需额外跑该包的测试。

### 前端界面验收（后台、不占桌面）

命令行 `--screenshot` / `--dump-dom` 在本机 Edge 158 上失效（exit=0 但不产出任何文件），
验收走 CDP：以 `--headless --remote-debugging-port=<port>` 启 Edge，用自写的小驱动通过
WebSocket 调 `Emulation.setDeviceMetricsOverride`（默认 headless 视口只有约 756×488，
不设视口得到的布局断言无意义）、`Runtime.evaluate`（取 DOM 指标，脚本需包成 promise 并开
`awaitPromise`）与 `Page.captureScreenshot`（落盘截图）。

注意：驱动应每次新建 page target，复用旧 target 会拿到上一次的页面状态；验收完按自己的
profile 或 PID 定向清理进程，**不得批量 `Stop-Process msedge`**。

### Playwright E2E（隔离假绑定）

- E2E 位于 `frontend/e2e/*.spec.ts`，运行命令：
  `cd frontend && npm run test:e2e -- --reporter=line`。Playwright 配置会启动本地 Vite 测试服务器；
  测试结束后由 Playwright 管理服务器生命周期。
- 页面 E2E 使用真实 React 页面和组件，但通过 `frontend/e2e/*.html` / `*.tsx` 注入内存假 Wails 绑定与确定性夹具。
  不连接真实后端、数据库、供应商或用户数据，不使用真实凭据；测试副作用只留在夹具内存中。
- 每项测试应独立、可并行运行，不依赖执行顺序或其它用例改过的状态。通过页面交互验证用户可见结果；
  涉及后端调用时，可记录并断言假绑定调用及参数，不能把桩函数成功当作真实后端已验证。
- 页面布局验收应显式设置视口，并检查文档/应用横向溢出、主区与标题边界；重要页面保存截图供视觉复核。
  对齐需求应比较实际 DOM 几何边界，不能只断言元素存在或依赖 computed style。响应式改动应覆盖相关断点。
- 交互用例应覆盖改动涉及的真实入口与结果；页面导航期间监听 `pageerror`。媒体等外部边界使用 route/mock 或假绑定隔离，
  并断言 URL/路径传递与读取调用；仅验证元素存在或请求发出，不等于已验证媒体解码、播放或真实服务行为。
- 可通过环境变量 `PLAYWRIGHT_CHROMIUM_EXECUTABLE` 指定现有 Chromium/Chrome 可执行文件；不要把机器专属浏览器绝对路径写入测试配置。
  测试截图与报告放在 Playwright 输出目录（如 `frontend/test-results`），不作为源文件提交。
- E2E 只验证前端在假绑定下的行为，不替代 Go 单元/集成测试；涉及后端逻辑仍运行对应 Go 测试，涉及真实端到端链路需使用隔离数据目录和离线 Mock 流程。

## 事件与前端契约

- 后端 `chat.Service` 依赖 `Emitter` 接口发事件，`main.go` 把 Wails 的 `App` 注入进去，
  `App.Emit` 用 `runtime.EventsEmit` 推给前端。事件名与载荷只在 `internal/events` 定义。
- 前端事件名常量在 `frontend/src/api/events.ts`，必须与 `internal/events` 一一对应。
- 前端绑定层 `frontend/src/api/backend.ts` 直接访问 `window.go.main.App`，不使用 wails 代码生成，
  Go 侧方法签名变更必须同步修改该文件的类型声明。
- 现有事件：`agent:delta`、`agent:tool`、`agent:done`、`agent:error`、`agent:summarize`、
  `agent:approval`、`agent:usage`、`agent:todos`。
- `agent:task`（`events.Task` / `TaskPayload`）是后台任务通知的落库回执，带 `sessionId`、
  `messageId`、`seq`、`task` 元数据与 `content` 输出。它不是 `agent:user`，不认领输入框草稿。
  `task.status`（`success` / `failed` / `stopped`）只表示任务结局，与后续助手回复的成功、失败、停止分开。
- `messages.role = 'task'` 与 `user` 都是独立轮首，通知元数据保存在增量列 `task_notice`。
  分页、整轮删除、分支、压缩边界、重做、`groupHistory`、轨迹与轮次导航均要识别这两种轮首；
  回复沿用 `userSeq` 指向对应轮首。消息流中通知单独成卡，原始结果按纯文本显示，不作为 Markdown 渲染。
- 事件回调的 `onFinished` / `resetTypewriter` 等依赖项必须是稳定引用（`useCallback`），
  否则 `useEffect` 会重复订阅事件。
- `agent:tool` 的 `Status` 取值：`running` / `ok` / `denied` / `error` / `interrupted` / `cancelled`。
  `interrupted` 是整轮被中止，`cancelled` 是用户单独取消了这一次调用（回合继续），四者不得混用。
- `app.Message` 之外新增的前端契约（`SetMessageFeedback` / `BranchSession` / `ClearProviderKey` /
  `CreateDirectory` / `CompactSession` 及其 `CompactResult` / `CancelToolCall` / `Quit`）同样必须
  手工写进 `frontend/src/api/backend.ts` 的 `window.go.main.App` 声明与 `backend` 对象，否则运行期静默失败。
- `agent:done` 必须带上落库后的 `messageId` 与 `seq`（`events.Done` 的 `MessageID` / `Seq`）：
  流式期间前端用的是占位 id（`stream-...`），只有对齐成真实 id 才能提交评价与分支，
  否则必然 `store: message "stream-..." record not found`。改动写入链路时不得删掉这两个字段。

### 压缩进度与重试事件

- `agent:compacting` 与会话快照共用 `events.Compacting`。`StartedAt` 标识本次压缩，`AttemptStartedAt` 用于计时。
  `OnAttempt` 从第 1 个请求开始编号，每次实际调用前重置本次计时和计数。第 2 个请求对应第 1 次重试。
- `Runes` 统计正文，`ReasoningRunes` 只统计网关返回的可见推理。进度事件不含原文。
  同一请求的预览和最终消费按各自计数的最大值上报。`WaitingRetry` 期间保留失败请求的计数，停止时取消等待。
- Responses 流式和同步返回 `incomplete` 且原因为 `max_output_tokens` 时，统一返回 `provider.ErrResponsesOutputLimit`。
  请求日志按尝试记录 `request` 和 `retry`，超限错误码为 `max_output_tokens`。界面说明推理与正文共用额度。
- 手动与自动压缩从首次请求就直接生成交接摘要。只在摘要输入副本中去重、摘录超长工具结果，保留调用配对，不改原始历史。
  生成和落库前都要校验 `agent.MaxSummaryRunes`：最终文档最多 **4096 个 Unicode 字符**，与输出 token 预算分开。
  附加说明放不下时省略说明；正文超长记 `summary_too_long`，不得截断保存。
- 只有摘要请求设置 `RetryPolicy.RetryInput`。输出超限或正文超长后，重试时只在副本中替换末尾摘要指令，
  字数目标逐次减半（最低 512），不改历史、工具配对或模型配置。普通网络重试不收紧目标。
  失败片段不回放，失败或取消不得覆盖旧摘要或推进 `summarized_until`。

## 对话滚动与历史分页

- `ChatPanel` 每页加载 10 个完整轮次。`MessageList` 在 `.thread-virtual` 原生滚动容器内按消息 ID 渲染已加载的行。
  滚动途中替换占位行和补偿估算高度会造成瞬时跳屏。回归测试应在滚轮反复换向时逐帧检查同一段落的位移。
- 阅读历史时，前插完成后按原首行的 `offsetTop` 变化在绘制前补偿一次，避免计入请求期间的滚动和末尾新增内容。
- 首批历史与实时消息合并后置底。处于跟随状态时正文增长和容器变高或变矮都要对齐底部。
  主动上翻、定位历史或展开工具与思考时保留阅读位置，回到底部后恢复跟随。

## 错误文案三层约定

- 后端 chat 层（`internal/chat`）的业务错误直接写中文可操作文案，例如
  「还没有配置任何供应商，请先在「供应商」页添加一个」「这个会话上一轮还没结束，请等它完成或先停止」
  「目录%s不存在或无法访问」。拼接用户输入用 `quoteValue(string)`，空串渲染为「「空值」」，
  不要用 `%q`（会带出两个引号，中文文案里很割裂）。
- store / agent / provider 层保留英文内部诊断（`store: ...`、`chat: ...`），这些错误**不进 UI**。
- 前端 `frontend/src/lib/errors.ts` 是唯一出口：`humanizeError(err, fallback)` 剥掉 `Error: ` / `Go: ` 前缀、
  压平换行、空值回落 fallback；`actionError(prefix, err)` 用于 `message.error`，输出「前缀：原因」。
  本地化已知技术措辞的 `PATTERNS` 表在这里维护，不要在组件里重复翻译同一句业务语义。
- 新增 `message.error` 一律用 `actionError`，新增拦截式提示用 `humanizeError`，
  禁止再写 `message.error(\`xx失败：${String(err)}\`)` 这种会把 `Error:` 前缀喷到界面上的写法。

## 前端布局与视图约定

- 顶层骨架是 `App.tsx` 的 `.shell`（CSS Grid）：
  `44px var(--sidebar-width) minmax(0,1fr)`，仅在 `with-context` 时才开第四列 `var(--context-width)`；
  行方向固定 `minmax(0,1fr) 26px`（主区 + 状态栏）。
  `.no-sidebar` 变体去掉会话列轨道，`.with-context` 与 `.no-sidebar` 可同时生效（非对话视图时两者并存）。
- 视图键 `ViewKey = 'chat' | 'providers' | 'mcp' | 'skills' | 'tasks' | 'usage' | 'settings'`（七个入口）与 `VIEW_LABELS`
  定义在 `frontend/src/types/chat.ts`，新增页面必须同时更新该文件、`App.tsx` 的 `NAV_ITEMS` 与
  `CommandPalette` 的导航项，否则快捷键入口会遗漏。
  导航顺序固定为 对话 → 供应商 → MCP（全局）→ 技能（全局）→ 任务 → 用量 → 设置（`rail` 图标轨道 + 命令面板同序）。
  **MCP / 技能两个页面只管全局作用域**（标题写明「（全局）」），项目级配置**不在顶部导航**：
  它的入口在会话列的工作目录分组里（每个分组右侧两个图标，见下）。
  全局页不能把空目录拿去解析：全局配置写在数据目录下，与工作目录无关
  （`App.MCPStatus` / `App.SkillStatus` 收到空目录就只看全局，不走 `resolveProjectDir`），
  否则全局页会读到某个项目的 `.mcp.json` 并把那个项目的配置错误显示到全局页上。
  **供应商是独立页**（`pages/ProvidersPage.tsx`）：一个供应商可挂多个模型，模型又是会话选择的直接对象，
  比全局运行设置更常被打开；设置页只保留运行设置卡片和一行「打开供应商页」跳转。
  首屏没有供应商时自动落到 `providers` 而不是 `settings`。
  **没有独立的「工作区」视图**：文件浏览跟会话绑定，入口是对话页顶栏的文件夹按钮（`SessionFiles` 抽屉）。
  不要为了「看文件」再加一个顶级导航项，那会把用户从对话上下文里拽走。
- 只有对话视图渲染右栏（`CONTEXT_VIEWS`）；待办、审批、用量、设置页为全宽主区。
- 只有对话视图渲染第二列会话列（`SIDEBAR_VIEWS`）。会话列装的始终是会话（新建、搜索、会话行），
  其余视图的主区已自带内容面板，留着它既占 264px 又与页头标题矛盾。
  **项目级 MCP / 技能的入口就在这一列的工作目录分组右侧**（`ToolOutlined` / `ReadOutlined` / `PlusOutlined`）：
  目录分组本身就是「项目」的载体，从那里进入能直接表达「改的是哪个项目」，
  不必隐含地去猜「当前选中会话用的是哪个目录」。
  它们用 `.dir-group-action`：**常显（`opacity: .5`）而不是只在 hover 出现**——
  这是项目级配置的唯一入口，藏起来等于没做。
  打开的是 `Drawer` + `MCPServersPanel` / `SkillsPanel`（`lockScope="project"`），
  面板锁定作用域并过滤掉全局条目，避免用户以为删掉它影响的是这个项目。
  注意：管理视图隐藏了会话列，所以全局页的副标题必须写明「项目级配置在对话视图的会话列里」，
  否则用户在那两页上找不到回项目的路。
  隐藏时 `.shell` 加 `no-sidebar`，**网格轨道与各格子的 `grid-column` 必须成组改**：
  主区（`.main-pane` / `.page-pane`）从 3 → 2，右栏从 4 → 3；只改轨道不改格子会被自动放置排到空列。
  侧栏标题不要再写成 `view === 'chat' ? '会话' : VIEW_LABELS[view]`：侧栏隐藏后它恒为「会话」，
  此前正是这行让设置页的侧栏顶着「设置」标题却列着会话。
- 布局相关硬约束（均为实测踩过的坑）：
  - `.ant-app` 必须显式 `height: 100%`，否则后代 `height: 100%` 退化为 `auto`，页面高度塌陷；
  - 滚动容器链上每一层 flex/grid 子孙必须带 `min-height: 0`，否则内容会撑高父级；
  - 滚动到底部用**容器自身**的 `scrollTop`，不能用 `scrollIntoView`，后者会连带滚动整个文档。
  - `.thread-virtual` 的 `overflow-y: auto`、`min-height: 0`、`overflow-anchor: none` 和 `overscroll-behavior-y: contain` 必须保持在消息滚动容器上。内部 `.thread-inner` 必须显式 `width: 100%`。
- 目录选择统一用 `components/DirectoryPicker.tsx`（全局通用组件），不要在页面里自己拼目录列表：
  它封装了面包屑、子目录列表、手输路径与系统选择框四个入口，底部还有「新建文件夹」。设置页用它改默认工作目录，
  「新建对话」用它先选目录（`initialPath` 取当前生效目录，确认后 `handleCreate(path)`）。
  确认前它会用 `BrowseDirectories` 自己核一遍路径（即为可用性校验），失败时**错误留在弹窗内**，
  不关窗、不把用户甩到设置页；列表保留上一个成功位置，不因失败变空白。
- 「新建文件夹」走 `backend.createDirectory(current, name)`（后端 `tools.CreateDirectory`），
  成功则 `load(新路径)` 并同步手输框，省得用户再找一遭；失败（重名、非法字符、父目录缺失）
  `message.error` 报出原因并**继续 throw**，让弹窗保持打开——用户要改的是名字，关窗就得重来。
  它的错误文案是中文业务文案且不带 `tools:` 前缀：这是直接进 UI 的校验错误，不能用内部诊断口吻。
- **同一轮的工具卡整组收起**（`MessageList.ToolGroup`）：折叠时只留一行摘要
  （`.tool-group-head`：「N 次工具调用 · M 个失败」+ 最后一个工具名与状态），
  展开才渲染 `.msg-tools` 里的各个 `.tool-card`。一次复杂任务的工具调用可达几十个，
  全铺开会把回复正文挤出视野（对照 PI-Desktop 的做法）。
  **总是默认收起**（用户明确要求，含运行中）——摘要行已经点名最后一个工具与状态，
  足以判断卡在哪里；运行中额外在标题里计数（「1 个运行中」），不再靠自动展开表达。
- **展开后最多显示 8 张卡，溢出在区内滚动**：`.msg-tools` 封顶 `max-height: 322px` + `overflow-y: auto`
  + `overscroll-behavior: contain`。用户明确要求滚动条，而**不是**「再点一层展开」。
  两个必踩的坑：
  1. 列向 flex 的子项默认允许收缩——不写 `.msg-tools > .tool-card { flex: none }`，
     14 张卡会被压成 17px 高（实测），既看不到内容又不溢出，滚动条永不出现；
  2. 行内 `max-height` 生效后必须量 `scrollHeight > clientHeight`，只看元素存在无法发现被压扁。
- 工具卡自身仍然默认折叠，`diff` 只有展开后才渲染：`DiffBlock` 判定看首 4000 字符内是否至少 2 行
  命中 `@@` / `+++ ` / `--- ` / `diff --git`，不满足则走普通 `<pre>` 文本分支。
  headless 断言 diff 行数时必须先点开 `.tool-group-head` **再** 点开 `.tool-head`（两层）。
- `Ctrl+K` 唤起命令面板（全局 `keydown` 监听，切换用 `setPaletteOpen(prev => !prev)`）。
- 设置页 `.settings-body` 是两列网格，每列一个 `.settings-column` 纵向堆叠 `.settings-card`；
  新增设置卡片必须放进对应列内，直接挂在 `.settings-body` 上会被塞进网格的自动行、版面错位。
  供应商相关卡片不得再回填到这里，只留「打开供应商页」按钮。
- 左侧会话搜索框同时承担内容检索：标题过滤在本地做，正文命中走后端 `SearchMessages`
  （关键词 ≥2 字符、250ms 防抖），命中行渲染为 `.session-row.hit-row`（标题 + 片段两行）。
- 右栏上下文占用条 `.context-meter` 用**输入侧** token（`promptTokens`）对比 `RuntimeInfo.contextTokens`，
  超过 85% 转告警色；累计 token 是另一项 `累计 token`，两者语义不同不得混用。
- 右栏 `ContextPanel` 需要 `runtime: RuntimeInfo`，由 `App.tsx` 在会话切换、审批完成、设置保存后刷新。

## 本会话文件浏览约定

- 文件浏览跟会话绑定，不设独立视图：入口是 `ChatPanel` 顶栏的文件夹按钮，
  打开 `components/SessionFiles.tsx` 抽屉（`Drawer` + `width: 720`）。
  抽屉关闭后不保留上次位置，下次打开从会话根目录重新开始。
- `internal/tools.Browser`（`NewBrowser(workDir)`）与工具共用同一套 `workspace.resolve` 边界，
  越界路径直接报错，不做静默回退。
- 只读限额：列目录最多 500 条（超出置 `truncated`）、读文件最多 200 KiB（超出置 `truncated`）；
  内容不是合法 UTF-8 时标记 `binary` 并拒绝返回正文。
- 绑定方法 `BrowseDir(sessionID, path)` / `ReadWorkspaceFile(sessionID, path)` / `ReadWorkspaceBinary(sessionID, path)`
  只读取、不写入，修改文件仍必须走对话里的工具与审批。浏览器不得做成 `App` 上的共享字段：
  共享实例会把「当前会话」泄漏成全局可变状态，必需每次由 `browserFor(sessionID)` 现构造。
- `ReadWorkspaceBinary` 返回 `BinaryContent{path, dataUrl, mimeType, size, truncated}`
  （`Browser.ReadBinary` + `maxPreviewBytes` 24 MiB）。它**不做 MIME 白名单**：预览是只读展示，
  任何文件都能试；边界仍只有一条——路径必须落在会话工作区内。
- **`FilePreview` 必须挂在 `<Drawer>` 之外**：Drawer 关闭时不挂载子节点，
  放进去会让「点击正文路径」永远打不开弹层（真实报障：点了完全没反应）。
- **预览路径与工具的沙箱边界是两条不相交的线**（`internal/tools/preview.go`）：
  - 只读预览 `resolvePreview`（`Browser.Read` / `ReadBinary` 使用）：允许工作区外**绝对路径**，
    会剥 `file:///`，相对路径仍按工作区解析，必须存在且是普通文件；
  - 沙箱 `workspace.resolve`（`read`/`grep`/`write`/`edit`、`ReadRaw`、目录浏览）：越界即拒。
  **不得合并两条边界**——合并会变成“工具也能读盘”，那是完全不同的事。
  预览不得对符号链接做越界判定：这里本来就是任意路径只读，再判越界反而让合法链接打不开。
- **预览错误文案是中文且直达界面**（「找不到文件「X」」「「X」是目录，无法作为文件预览」）：
  它是给用户看的，不能用 `tools:` 内部诊断口吻。
- **预览必须按扩展名分两条读取路径，不是二选一**（媒体走 `readWorkspaceBinary`，其余走
  `readWorkspaceFile`）：不能用 MIME 从返回值选路——文本接口遇到二进制只返回空内容，
  拿它当唯一入口会把「看一眼图」变成一块空白。
- **文本预览要行号列 + 高亮**（`FilePreview.TextBody`）：`FileContent.TotalLines` 由后端
  `countLines` 算（末尾换行不额外算一行），前端不再重算；左侧 56px 行号列与正文同滚，
  跳转目标行用真实 DOM `offsetTop` 定位（不做行高估算，长行折行时会偏）。
- **预览与 Markdown 代码块共用 `lib/highlight.ts`**，不得各写一份：
  - 引入 `highlight.js` **整包**（`import hljs from 'highlight.js'`），不是 `lib/common`
    的三十个语言；包 exports 只暴露 `./lib`（`./lib/index`）、`./lib/common`、`./lib/core`、
    `./lib/languages/*`，**没有 `./lib/all`**，整包入口就是裸包名。
  - `languageForPath` 是前端唯一的「路径 → 语言」映射（~150 个扩展名 + `Dockerfile`/`Makefile`/
    `CMakeLists.txt` 等文件名），优先于后端 `languageOf`（后者只认十来个）；新增扩展名只改这一张表。
    表里的值写错不会崩：`resolveLanguage` 会把它收敛成空串并退化为自动探测/纯文本。
  - `resolveLanguage` 容忍 `Go` / `language-go` / `go` 三种写法；`Markdown.tsx` 的语言正则
    必须是 `[\w+#.-]+`，否则 `c++`、`f#` 这类名字被截断成 `c`。
  - `highlightLines` **逐行**输出时必预先补齐跨行的 `<span>`（注释/多行字符串跨换行），
    否则后续行会丢色（跳马纹）；行数与原文对不上时**整体退回纯转义文本**——宁可无色，
    也不能让行号错位。
  - 自动探测上限 `MAX_AUTO_DETECT_CHARS = 10_000`（实测整包 `highlightAuto` 跑 200 KiB 需
    **5.4 秒**）。只限制“无已知语言”路径；按路径推出语言的 200 KiB Go 约 89 ms。
  - 配色只搬 `.hljs-*` token 子集到 `index.css`，**不要 `@import highlight.js/styles/*.css`**：
    那些文件自带 `pre code.hljs { padding: 1em; overflow-x: auto }`，会把代码块与预览的内边距、
    滚动条全改掉。用整包语言就必须覆盖全部 token 类，少一类就有一类语言显示为默认前景色。
- **Markdown 链接的 `children` 可能为空**：`[](路径)` 是模型很常写的形态，方括号为空时
  默认渲染成零宽节点，用户看到的就是「链接：」后面什么都没有（真实报障）。
  `a` 渲染器必须回落：空 `children` → 用地址本身当标签；地址也空 → 返回 `null`。
- **Markdown 媒体判型必须先看扩展名再看 `http(s)`**（`MarkdownImage.mediaKindOf`）：
  先判 `http(s)` 会把外链 `.mp4` 当成图片（破图）；落到 `other` 分支的地址又会拿去读本地盘，
  报 `CreateFile D:\...\https:\...`。网络视频/音频不得交给 `FilePreview`，
  点击时就地提示「网络地址的媒体无法在本地预览」。

## 会话侧栏工作目录分组约定

- 侧栏是两层结构：**工作目录组 → 会话行**。分组键直接用 `sessions.work_dir`（不为分组新建 Workspace 表），
  `work_dir` 为空串的旧会话归入「未指定目录」组。
- 组名取路径 basename（`workDirLabel`），完整路径放 `title` tooltip；组内按 `updatedAt` 降序，
  组间按组内最新 `updatedAt` 降序（刚用过的目录在最上）。
- 每组默认最多展示 `SESSIONS_PER_GROUP = 5` 条，超出显「展开其余 N 条」；展开状态只存组件内存，刷新后回到默认。
- 整组可折叠，折叠状态存 `localStorage` 键 `new-agent.collapsed-workdirs`（JSON 字符串数组）：
  读取失败或格式不对一律当作全展开，存储不可用时静默丢弃偏好——本地偏好只是体验优化，
  不得当成业务错误报给用户。
- 组头右侧的「+」直接用该目录调 `handleCreate(dir)`，不弹选择器；空目录组（未指定目录）不提供该按钮。
- 置顶仍为独立分组（跨目录），归档仍收进「已归档」。时间分桶（今天/昨天/更早）已废弃，
  `sessionBucket` 与 `BUCKET_LABELS` 已从 `types/chat.ts` 删除，不要重新引入。

## 工作目录约定

- 工作目录在**会话创建时快照**进 `sessions.work_dir`，创建后不可改；改全局默认只影响此后新建的会话。
  理由：工具历史里全是相对路径，中途换根会让「刚读过的 main.go」变成另一个文件。
  用户选错了目录只能新建会话，不提供事后修改入口。
- `chat.workDirWithSource(ctx, sessionID)` 是工作目录的**唯一**计算入口，回落顺序
  `sessions.work_dir`（source=`session`） → `settings.work_dir`（`settings`） → `config.WorkDir`（`env`）。
  `instruction` / `buildAgent` / `RuntimeInfo` / 浏览器构造都必须走它，否则界面与工具会看到两份值。
- `settings.work_dir` 的语义已降级为「新建会话的默认目录」；设置页文案与卡片标题必须体现这一点，
  不得写成「全局工作目录」。
- `store.BranchSession` 必须复制源会话的 `WorkDir`，否则复制过来的相对路径指向别处。
- 目录被删除或不可读时工具显式报错，**不回落到其他目录**、不静默改用全局值。
- 新建会话**必须先选目录**：侧栏「新建对话」与命令面板的「新建对话」都调 `handleCreate()`，
  无参数时只弹 `DirectoryPicker`，确认后才 `createSession(title, workDir)`；
  **不要**保留「在其他目录新建」的第二个按钮或备用入口，目录选择是创建过程的第一步。
  唯一例外是侧栏目录组头的「+」，它已有明确目录，直接调 `handleCreate(group.key)`。
- 新建会话失败时只有「未配置供应商」才 `setView('providers')`；已配好供应商的失败必须停在原页面只提示，
  否则用户会被无端甩到无关页面，看不到自己选的目录出了什么问题。
- 目录选择器走 `App.BrowseDirectories(path)`：不受工作区沙箱限制（用户要选的正是一个尚未成为工作区的目录），
  只返回目录名与路径、不读文件内容，单次最多 500 条。
  新建子目录走 `App.CreateDirectory(parentPath, name)`（见「内置工具约定」），
  失败时错误文本会直接出现在目录选择器的提示里，所以它用的是可读中文而非 `tools:` 内部诊断。
  前端通用组件是 `components/DirectoryPicker.tsx`（面包屑 + 子目录列表 + 手输 + 系统选择框 `PickDirectory` + 新建文件夹），
  它只管「选路径」与可用性校验，业务合法性（如工作目录是否允许）留给调用方；新入口直接复用，不得再写第二份。

## 供应商与模型配置

配置只存数据库，不读环境变量（`AGENT_DATA_DIR` 除外）。

- `providers`：名称、Base URL、API Key。API Key 明文存 SQLite，
  向前端只暴露 `hasAPIKey` 与 `apiKeyPreview`（形如 `sk-1••••7890`），**绝不回传明文**。
- `models`：属于某个 provider，`(provider_id, model_name)` 唯一；
  `context_window` 决定压缩阈值，`reasoning` 是该模型的默认推理级别。
  `max_output_tokens` 是该模型单次回复的**输出预算**（思考 + 正文 + 工具参数共享），
  **0 表示未显式配置**：Anthropic 和 Gemini 默认使用 `32768`，
  OpenAI Chat Completions 和 Responses 省略各自的输出上限字段。
  写死一个偏小的值会让长思考（`xhigh`）在正文开始前把预算吃光，
  表现为「回复是空的、却显示完成」；这正是引入该列的原因。
- `UpdateProvider` 的 `apiKey` 为空表示保留原值，避免改名时误清密钥。
- 删除 provider 会级联删除其 models，并把引用它的会话的 `provider_id`/`model_id` 置空；
  但**不删除会话本身与消息历史**。
- `TestProvider` 调 `GET {baseURL}/models` 探测可用模型，`SyncModels` 把结果写入数据库（已存在的跳过）。
- 「模型能力库」是独立导航页（含手机「更多」和 Ctrl+K），可按名称、模型 ID、别名做中英文不区分大小写的包含搜索，并分页、编辑预设。
- SQLite `model_capability_catalog` 随应用初始化，用户编辑优先于内置预设。`SyncModels` 按模型 ID 不区分大小写匹配：精确 ID 优先，其次用远端 ID 包含的最长预设 ID 或别名；不改写远端 ID，也不覆盖已有 `models`。
  导入不受推理档位限制，命中预设只预填预算及当前协议可用的能力，不自动指定默认档。
  新增只在模型 ID 未被可见预设占用时写入；批量导入按模型 ID（不区分大小写）新增或更新整条预设，不按别名匹配。UTF-8 CSV 必须保留导出模板的表头，整批校验后再在一个事务内写入；显式新增或导入可以恢复已删除的预设。
  预设变更后刷新供应商视图，已有模型的可选推理档位随之重新匹配，无需重新导入，不回写模型或历史会话。CSV 模板与会话 Markdown 复用下载入口，桌面选目录且不覆盖同名文件，Web 直接下载。
  模型 CSV 模板带一条填写完整的示例。桌面导入沿用 `DirectoryPicker` 的应用内文件模式，先选本机 CSV，再明确确认导入；取消不读取文件，不调用系统文件选择框。Web 仍由浏览器选取用户本机文件，不开放桌面文件路径绑定。
  `native_tools` 列为按协议分组的工具名数组 JSON，例如 `{"deepseek-responses":["web_search","read_url"]}`。旧 `web_search_protocol` 列只补搜索；空对象表示明确不预填。预设只影响新导入，实际模型 ID 还要与 `config.NativeToolRules()` 取交集，不能因命中别名给网关模型加工具。

- 供应商页（`pages/ProvidersPage.tsx`）是独立导航项，不是设置页的一节，布局是**可展开的列表**（不是左右两栏）：
  - 第一层 `.provider-row`：行首箭头 + 供应商名 + 模型数徒标 + Base URL host + 密钥状态；
    整行主体 `.provider-row-main` 都可点击展开，右侧 `provider-row-actions` 固定四个动作
    （详情 / 编辑 / 添加模型 / 删除），并用 `border-left` 与信息区隔开，
    否则密钥状态标记会被读成第五个按钮。
    选展开列表而不选两栏：模型数量差异极大（1~几十），两栏会在只有 1 个模型时留出大片空白。
  - 展开区 `.provider-row-body`：左侧 2px 色条 + 缩进表达从属关系，顶部一行是
    更换/清除密钥 + `获取远端模型` + `手动添加`（**紧跟标题左对齐**，不要 right-space-between，
    否则会与下方表格的「操作」列形成第二条右边界）。
  - 模型表格 `.model-row` 是 7 列网格（名称 / 显示名 / 上下文 / 输出 / 推理 / 模态 / 操作），
    前两列按比例吸收余量、后五列定宽。**不要插一个 `1fr` 的「空档列」充位**：
    总宽大于内容时它会在表中间留下一条大空白，看起来像列错位。
    行的 `padding` 必须为 0（左右都不留），否则操作列右边界与供应商行动作对不上。
    「输出」列（`.model-out`）显示 `max_output_tokens`，0 渲染成「默认」，
    悬停说明「覆盖思考、正文与工具参数」：它是「空回复却显示完成」的直接成因，
    只藏在编辑弹窗里的话用户无从判断自己是不是撞了上限。
    模型行三个动作：详情 / 编辑 / 删除。
  - `.providers-body` **不得设 `max-width`**（曾写 980px 且左对齐）：本页是管理页，
    列表应当与页头同宽铺满主区。实测 1220px 主区下右侧空 260px，看上去像少了一块面板。
    同理需要 `width: 100%`：flex 列里的块会被自动外边距/默认对齐退化成内容宽。
  - 「获取远端模型」先 `TestProvider` 探 `/models`，再把结果放进勾选弹窗（`.remote-model-list`），
    已在本地的不重复导入（置灰 + 「已在本地」标签），只 `SyncModels` 勾选项——
    不直接全量同步，否则几十个无用的模型会把模型选择器变成垃圾场；
  - 「手动添加」用多行输入框一次建多个模型（按行拆分、丢弃空行），显示名称前缀可选，
    上下文 tokens 默认 64000，最大输出 tokens 默认 0（按协议取默认值）。
    新建与编辑弹窗都要有「最大输出 tokens」输入，并在下面写清「输出预算是思考、正文与
    工具参数共享的总额」——一句话说清为什么调大它。
  - 新建/编辑/添加模型/删除均用弹窗（`modal.confirm`），详情用 `modal.info` 只读展示。
    新建成功后自动展开该行，以便用户直接看到空模型列表与添加入口。
- **新建供应商不自动落默认模型**：`App.CreateProvider` 只在**显式传入** `modelName` 时
  登记那一个；空串就是零模型供应商，由用户自行「获取远端模型」或「手动添加」。
  早前会自动落 `config.DefaultModelName`（gpt-4o-mini）/ `claude-sonnet-4-5`，
  用户看不到也不一定用得上，落到库里还要手动删，已废弃。
  唯一例外是 `mock`：仍一次登记全部内置模型，因为它存在的意义就是一次到位做端到端自测。
  前端表单文案与 toast 必须如实写明「创建后是一个空供应商」（`ProvidersPage.handleCreateProvider`），
  不得让用户建完不知道该添模型。守护：`TestCreateProviderWithoutModelLeavesEmpty`、
  `TestCreateAnthropicProviderUsesAnthropicDefaults`。
  零模型供应商是合法状态：`chat.defaultSelection` 会跳过它，全部供应商都无模型时报
  「供应商下还没有可用模型，请在「供应商」页里展开它…」。
- 模型来源不做数据库字段：远端探测结果与本地模型按 `name` 比对，界面用「已在本地」标签表达，
  不新增 `source` 列。
- 供应商与模型全部在固定的供应商页管理，会话级只能切供应商 + 模型 + 推理级别 + 审批模式。

### Anthropic 与 Gemini 输出预算及同步超时

- 对话、手动压缩和自动压缩统一通过 `provider.Credentials.OutputBudget()` 计算预算，
  优先使用实际调用模型的 `max_output_tokens`，未设置或为 0 时使用 `defaultOutputBudget`（32768）。
  Anthropic 的 `max_tokens` 还受正数 `context_window` 封顶；Gemini 发送 `generationConfig.maxOutputTokens`。
- `chat.Service.summaryModel` 单独构造摘要模型。`CompactionSync` 决定 `SummaryModel.Generate`
  调用同步 `Generate` 还是流式 `Stream`，不改变输出预算。`creds.NonStreaming` 用于记录请求模式。
- Anthropic 同步 `Generate` 显式设置 SDK 请求超时（默认 20 分钟），避免 SDK 按 `max_tokens`
  预估耗时而在发送前拒绝请求。外层取消和摘要总时限仍生效，不因同步模式降低预算。
- OpenAI Chat Completions 使用 `max_completion_tokens`，Responses 使用 `max_output_tokens`。预算为 0 时沿用服务端默认值。

### 供应商原生工具

- `models.capabilities` 独立声明 `web_search` / `read_url`；原生工具还需通过协议和真实模型 ID 校验。`NativeToolRules` 用于新建模型和预设，`ProviderModelView` 提供 `supportedNativeTools`。不向前端提供密钥或协议回放原文。
- 会话 `enabled_native_tools` 是名称数组 JSON，空串仅兼容旧 `web_search`，`[]` 表示全部关闭。新会话默认关闭。一个可用工具直接切换，多个工具共用入口、独立开关；切换模型只发送当前可用的交集。
- `SetSessionNativeTools` 保存后续偏好；`TurnOptions.nativeTools` 按值固定发送、排队和重做的授权，旧 `webSearch` 只代表搜索。引导按执行 ID 沿用当前轮，排队编辑不改授权。摘要、子代理、媒体子请求和任务自动续跑不继承主轮工具。
- 开启原生联网工具不禁用内置工具、MCP、技能或媒体读取；本地工具沿用原有审批策略。网页内容是不可信资料，不授予任何额外工具权限。

### DeepSeek 官方 Responses

- 供应商使用 `deepseek-responses`，默认 `https://api.deepseek.com`，复用 OpenAI Go SDK 的 HTTP 与 SSE；不下发 OpenAI 的缓存扩展、加密推理或 WebSocket 选项。
- `deepseek-flash` 按本轮授权分别声明 `deepseek_web_search`、`deepseek_read_url`，`deepseek-v4-pro` 只声明 `web_search`。开启原生工具不影响内置工具和 MCP；它们按原有审批策略执行，并以 `type: "function"` 与原生工具一同声明。
- 本地路径匹配工具名为 `glob`；启用 `deepseek_web_search` 时 `find` 是保留名，不另外注册 `find` 别名。`TestDeepSeekNativeToolSnapshots` 验证联网工具和 `glob` 同时发送。
- Flash 开启推理且同时声明两项时提示深度搜索；只读指定链接可关闭搜索、保留读取，不自动调整用户选择。网页由供应商处理，不在本地抓取或解码；`web_search_call` 和签名只在 SQLite 保存并按同一协议回放，界面只取步骤、页面和引用。
- 只按终态 `usage.server_tool_use` 中的 `tool_search`、`tool_fetch`、`tool_image_search` 分别统计搜索、网页抓取与图片搜索；不根据步骤或引用推算，不把未上报算为零。失败和截断回合补记实际报告的次数。

## 离线 Mock 供应商约定

- `mock` 是**内置保留供应商名**，`provider.NewChatModel` 在该名字下根本不走 HTTP，
  直接返回 `internal/mockmodel` 的本地模型，用于无凭据端到端自测。
- `CreateProvider` 对 `mock` 允许空 API Key；其他名字仍然强制要求凭据，不得放宽。
- 一次创建 `mock` 会登记全部内置模型名（`mockmodel.Names()`），便于同一会话里切换路径：
  - `mock-echo`：调 `read`（目录分支），演示只读工具与流式输出；
  - `mock-approval`：调 `bash`，验证审批弹窗、拒绝回传、full-auto 放行；
  - `mock-plan`：同时调 `todo_write` 与 `read`（目录分支），验证并行工具调用与待办推送。
- Mock 会回报 `ResponseMeta.Usage` 与 `ReasoningContent`，让 token 统计与思考内容折叠也能被验证。
- 它不是产品功能，只是自测与冒烟用的离线替身：不得为真实供应商新增同类分支。

## 会话级模型选择

- `sessions` 表记录 `provider_id`、`model_id`、`reasoning`，每轮对话实时解析，切换后下一轮生效。
- `chat.Service.verifySelection` 校验 provider 与 model 存在且互相匹配；
  model 不属于所选 provider 时直接报错，不做静默回退。
- `Send` 的 `reasoning` 参数为空时回落到会话级设置，会话级为空时再用模型的默认值。
- 新建会话需要至少一个 provider 且该 provider 至少有一个 model，否则明确报错并引导去供应商页。

## 工具调用持久化约定

助手消息发起的工具调用必须与工具结果成对持久化，否则历史回放时
`tool` 消息找不到对应的 `tool_calls`，上游接口会以协议错误拒绝整个请求。

- `messages.tool_calls` 存 JSON 数组，元素形如 `{id,name,arguments}`；`nil` 视为 `[]`。
- `messages.tool_name` / `tool_call_id` 只存工具结果一侧的配对信息。
- 助手消息必须**整条合并后落库**：流式片段先累积到 `assistantTurn`，
  由 `schema.ConcatMessages` 合并再写库，不能逐块写多条。
- 一旦收到 `role == tool` 的事件，必须先 `flushAssistant` 再写工具结果，保证存储顺序与协议顺序一致。
- 工具结果的流式片段同样先合并成一条消息再落库。
- **所有落库必须用脱离取消的 `context.WithoutCancel(ctx)`**，不能用事件循环的 `ctx`：
  用户点停止时 `ctx` 已经被取消，拿它写库会失败，于是「已流完的助手正文 + 已拿到的工具结果」
  全部丢失——现象就是切走再切回，那一轮的工具记录整条消失。
  `consumeVariant` 负责把 `storeCtx` 分给 `flushAssistant` / `consumeTool`，两者不得自己用 `ctx` 写库。
- `flushAssistant` **先写库、写成功了才 `turn.chunks = nil`**：先清空再写的旧顺序会把写库失败
  变成内容彻底丢失，收尾阶段连重试的余地都没有。
- `toSchemaMessage` 会从 `ToolCalls` 还原 `schema.ToolCall`（`Type` 固定 `function`），
  修改该映射必须同时跑 `internal/store` 与 `internal/chat` 的工具调用往返测试。
- **流式助手消息必须在流结束时立即落库**（`consumeAssistant` 的 `Recv` 返回错误时先 `flushAssistant`）。
  只在 tool 消息或非流式消息到达时才 flush 是不够的：工具执行发生在 `ToolsNode` 内部，
  审批挂起期间**根本没有后续事件**，于是这一轮的 `tool_calls` 只活在内存 `turn.chunks` 里。
  用户此刻切走再切回，前端重挂载只能按库重建，而库里只有用户消息——
  现象就是「审批出现时切会话，回来工具调用记录整条消失，过一会儿才冒出来」。
  `TestToolCallsPersistedBeforeApproval` 守这一点。
- 立刻落库带来两个连带约束，两者必须一起满足：
  1. **一次模型回复只能落一行**：`turn.chunks` 由 `schema.ConcatMessages` 合并后一次写入，
     不能按片段逐块落库，否则并行的多个 tool_call 会散到多行，回放时配对失效
     （`TestStreamedAssistantPersistsOneRowPerTurn`）；
  2. **停止标记只能事后回填**：落库那一刻（流刚结束）无人知道用户会不会点停止，
     所以 `Stopped` 写的是 false。收尾时若 `flushAssistant` 已无内容可写，
     必须用 `store.SetMessageStopped` + `chat.markLastAssistantStopped` 回填到该轮最后一条助手消息，
     否则被停的回合回放后显示成「完成」（`TestStopPersistsStreamedAssistant`）。

## 内置工具约定

- 工具集由 `internal/tools.Builtin` 提供，通过 `agent.Options.Tools` 注入，
  在 `chat.Service.buildAgent` 装配，工作目录取 `chat.workDirWithSource(ctx, sessionID)`（见「工作目录约定」）。
- **工具名一律小写**（eino/OpenAI 协议里工具名就是标识符）：
  `read`、`write`、`edit`、`glob`、`grep`、`bash`，加上 `todo_write` 与按能力动态注册的 `read_img` / `read_video` / `read_audio`。
  旧的 `read_file` / `write_file` / `apply_patch` / `list_dir` / `find` / `run_command` **已全部废弃**，
  不做历史回放兼容（旧会话里的工具名只当作普通字符串回放）。
  改名前后的对应关系：`read_file`→`read`、`write_file`→`write`、`apply_patch`→`edit`、
  `find`→`glob`、`run_command`→`bash`，`list_dir` 删除并并入 `read`。
  前端中文名映射在 `types/chat.ts` 的 `TOOL_LABELS`（未知工具直接显示原名，不会崩）；
  **新增工具必须同时补 `TOOL_LABELS`**，否则卡片会露出裸英文名。
- `read` 同时承担「读文件」与「列目录」：路径是目录时列出条目（目录名以 `/` 结尾），
  不再是独立工具。文件输出是 **`[path#TAG]` 头 + `N:内容` 行**（行号从 1 开始、是文件里的
  绝对行号，`offset` 不会让行号重新编号）。那个 `TAG` 是 `edit` 的入口。
  仅供预览的路径不走它（见 `internal/tools/preview.go`）。
- `edit` 按**行锚定契约**工作（移植自 PI-Desktop 的 ADR 0087，实现在 `internal/tools/hashline`）：
  参数是 `path` + `tag` + `ops`，**只需命名位置与新内容，绝不复述原文**。
  旧契约里 `old_string` 必须逐字重现已有字节，而模型流式输出大段原文时 JSON 本身也更容易损坏
  （实测过 `key must be a string at line 1 column 1737`，整次调用直接报废）。
  现在由宿主证明正确的两件事：`tag` 证明改的是刚看过的那一版，`seen_lines` 证明锚定的行确实展示过。
- **`old_string` / `new_string` 已从 schema 里删除，但运行时仍接受并降级成一条行锚定 op**
  （`resolveEditArguments` → `hashline.LegacyReplaceOps`）。这不是「两套契约并存」：
  两种调用形态共用同一套 `ApplyEdit`、同一套校验与错误码，只是入口多了一个适配器。
  保留它的唯一理由是**历史回放**——旧会话落库的 `tool_calls` 里存的是旧参数，不能失真。
  本项目 `edit` 是唯一写路径，所以必须自己留这一层适配；PI 能直接换代是因为它有可重构的双写工具。
- `ops` 语法（`internal/tools/hashline/parse.go`）：`PUT N.=M:` 替换第 N–M 行（必须跟 `+内容` 行）、
  `PUT <N:` 插到第 N 行前、`PUT >N:` 插到第 N 行后、`PUT >$:` 追加到末尾、`CUT N.=M` 删除、
  `REM` 删整个文件、`MV 目标` 在其它操作后重命名。body 行是一个 `+` 加该行最终内容，单独 `+` 是空行；
  **没有 `-旧内容` 行、没有上下文行**。带 body 的 PUT 必须带行尾冒号。
- **全部行号都指向 tag 那一版快照**，一次调用里所有操作的位置一次性算定，
  不存在「后一个 op 看见前一个 op 的效果」。多行替换在内部分解成逐条 `insert` + 逐行 `delete`。
- **三个校验按顺序执行，任一不过就不写盘**：
  1. 版本：`tag` 必须哈希当前盘上的文件；
  2. 出处：锚定的每一行都必须曾经**完整展示**给这个会话；
  3. 确定性：一次 op 必须解析到唯一跨度，歧义一律拒绝，绝不「择优」。
- 过期 `tag` 有两个放行/拒绝分支，不得合并：
  - **位置稳定**（所有 op 只落在 `<$`/`<1`/`>$`）→ 直接应用并回一条警告：这两处不会被内容漂移挪走；
  - 其余情况一律 `EDIT_TAG_MISMATCH`（本会话从没记录过这个 tag 时报 `EDIT_TAG_UNKNOWN`）。
    两个码都附上当前 tag，模型按提示重新 read 即可。
- **出处校验只看 `seen_lines`**：`read` 只登记它**完整**返回的行，被裁到 `hashline.MaxLineChars`
  的行不算（它的尾巴正是盲目修改会伤到的地方）。`nil` 表示「无出处记录」→ 跳过校验；
  空集合表示「一行都没看过」→ 拒绝所有锚点。这两种语义刻意分开，不得合并。
  未见行被**完整**回显（≤40 行、每行 ≤512 字符）时，那些行会并入 `seen_lines`，
  因此**原样重试同一个 tag 就会成功**；回显被任一上限截断则一行都不并入（否则盲改可以拆成多次小回显绕过读取）。
- **`write` 返回落盘内容的 `tag`**（回读之后算，不是按「打算写的内容」算）：格式化器或写穿透
  在保存时改过内容的话，拿意图算 tag 会发布一个根本不存在的版本。
  它还会剥掉粘贴进来的 `[path#TAG]` 头与 `N:` 行号（`hashline.StripWriteMarkup`）——
  `read` 输出带行号之后，这不再是顺手帮忙而是必需品。
- `write` 与成功 `edit` 都把结果记成「全部行已见」（会话自己写下去的内容），
  所以紧接着的一次 `edit` 不需要先 `read`。
- **`grep` 也给命中文件铸造 tag**（`hashline.RecordGrepFile` + `attachTags`，对齐 PI 的
  `record_grep_file` / `attach_tags`），输出里的 `tags` 是 `{展示路径: tag}`：模型可以拿着
  grep 给的 tag 直接改，不必先 read 一遍。三条约束：
  1. **先真实读一遍盘上的文件再算 tag**，不用「结果里的行」拼内容——拼出来的是你以为的版本，
     不是盘上的版本；
  2. **出处语义分模式**：`content` 把完整展示过的命中行计入 `seen_lines`（被裁短的行不算，
     它的尾巴正是盲目修改会伤到的地方），所以那些行可以直接锚定；
     `filesWithMatches` / `count` 一行都没展示过，`seen_lines` 写 **空集而不是 nil**——
     tag 能用于版本校验，但**任何锚点都会被拒**，模型必须真去 `read` 一次；
     `nil` 与空集不得合并（前者跳过出处校验，后者拒绝所有锚点）。
     守护：`TestGrepMintsTagsForContentHits`、`TestGrepContentTagRejectsUnseenAnchor`、
     `TestGrepFilesWithMatchesTagRejectsAnchors`。
  3. **二进制文件不铸造 tag**（`RecordGrepFile` 内部用 `LooksBinary` 跳）：拿二进制算出的 tag
     对不上任何一次 `read`，只会把模型引到一个不可能编辑的文件上。
- **快照存储 `internal/tools/hashline.Store` 只活在内存**，按 `sessionID` 隔离
  （`chat.Service.snapshots`）。上限：单会话 64 个路径 / 单路径 4 个版本 / 总量 8 MiB，
  单文件超 2 MiB 只算 tag 不存正文。上限淘汰是安全的：丢快照只会退化成拒绝或警告，绝不会变成错误写入。
  删除会话时必须 `DropSession`（`DeleteSession` 里已调），否则会话 ID 被复用时旧 tag 会神奇地对上。
- **`tag` 是索引，不是身份**：只有 65536 个取值，碰撞是常态。任何可能写坏文件的判断
  （出处校验、漂移恢复、路径恢复）都必须再比对全文或周边上下文，**光凭 tag 相等从不授权写盘**。
  快照去重同样要求**全文相等**，只比 tag 会把两份不同文本合成一份。
- **不生成「漂移恢复」与「tree-sitter 块解析」**：PI 的 spec §10 与 `N*` 块定位符只存在于文档，
  其 `apply.rs` 实际实现里 `N*` 直接返回 `EDIT_BLOCK_UNRESOLVED`（点明改用具体区间）、
  匿名寄存器粘贴也是空实现。本项目同样显式拒绝而不近似猜测——猜测通常对，正是这份契约要消灭的失效模式。
- 工具结果里的错误码（`EDIT_TAG_MISMATCH` / `EDIT_LINES_UNSEEN` / `EDIT_PARSE_FAILED` / `EDIT_NO_CHANGE` …）
  **必须保留在回给模型的文本里**：它是模型学到固定修法的唯一锚点，也让「该重新 read」与「该改语法」可区分。
- `glob` 与 `grep` 的契约对齐 PI-Desktop 的 `Glob` / `Grep`（实现在
  `internal/tools/glob.go`、`grep.go`、`search.go`、`grep_rg.go`），两者输出都是**结构化 JSON**：
  「一共几条、有没有截断、为什么截断、每个文件的 tag」在同一份契约里，模型不用从文本尾巴里猜。
  旧的中文文本行输出（`a.go:2:内容`、`…（已达 N 条上限）`）已作废。
- `glob` 参数：`pattern`（**可省略**，省略等价于 `**/*`）、`path`（目录，默认工作区根）、
  `limit`（默认 `globDefaultLimit=400`，硬上限 `globMaxLimit=1000`，越界夹取而非报错）。
  候选上限 `globMaxCandidates = globMaxLimit*8`，字节预算 `maxSearchBytes`=128 KiB。
  输出 `{matches, count, truncated, notice?}`，`truncated` 时 notice 点名
  「提高 limit（最大 1000）或缩小 pattern / path；结果按修改时间倒序，最新在前」。
- `grep` 参数：`pattern`（必填）、`path`（**文件或目录**，`SearchPathKind::FileOrDirectory` 等价物）、
  `include`（glob 过滤，支持 `*.{ts,tsx}` 大括号展开）、`outputMode`（`content` / `filesWithMatches` / `count`，
  同时接受 `files_with_matches` / `files-with-matches` 两种别名）、`headLimit`（默认
  `grepDefaultHeadLimit=200`，上限 `maxSearchLines=4000`）、`caseInsensitive`。
  候选文件上限 `grepMaxCandidateFiles=20000`；单行展示上限 `hashline.MaxLineChars`=16384 字符，
  超出**裁短并计数**（notice 报「N 行命中超过 16384 字符被裁短」），不是跳过整行。
  `path` / `include` 之外**不要**用 bash 里的 find/grep/rg 再过滤一遍。
- `outputMode` 的输出形状：`content` → `{matches:[{path,line,text}], count=返回行数, files, truncated}`；
  `filesWithMatches` → `{files, count=文件数, truncated}`；`count` → `{counts:[{path,count}], count=命中行总数, truncated}`。
- **`truncated` 只在真的丢了东西时为真**：结果数恰好等于 `headLimit` / `limit` **不算截断**。
  写成「收满即截断」会让模型看到假信号去无意义地提高上限。
  实现手段是每文件/每批多采一条（`--max-count headLimit+1`），多的那条与多出的文件才是证据。
  `TestGrepResultAtLimitIsNotTruncated` 与 `TestGlobOrdersByModificationTimeAndLimit` 守这一点。
- **排序一律按文件 mtime 倒序**（同刻按绝对路径升序稳定）：刚被编辑过的文件远比字母序靠前的
  更可能是问题所在，于是被上限截断时留下的正好是有用的那一半。rg 并行扫描的顺序**不可用**，
  必须重排（`orderRipgrepHits` / `sortCandidates`）。
- **glob 用 `github.com/bmatcuk/doublestar/v4`，不用 `filepath.Match`**：后者不支持 `{a,b}` 大括号展开、
  也不真懂 `**`（只按单段 `*` 处理）。模式**同时匹配相对路径与裸文件名**，因此 `src/**/*.ts` 与
  `*.ts` 都能用——只认前者会让写 `*.ts` 的模型拿零结果然后退回 shell 的 find。
  相关用例：`TestIncludeSupportsBraceExpansion`、`TestGlobMatchesBareFileName`、`TestGlobPatternOptional`。
- **两条搜索路径（系统 `rg` 与进程内搜索）结果必须一致**：
  - 它们**不是各写一遍「差不多」的循环**：各自只负责产出「按 mtime 排好序的逐文件命中」，
    上限、字节预算、`truncated` 判定与输出形状全部由同一个 `collectGrepScan` 完成；
  - 守护：`TestGrepFallbackMatchesRipgrep`（集合一致）与 `TestGrepBothPathsAgreeOnModes`（三种模式逐字段一致）。
    新增/修改任何搜索行为都必须同时过这两条，`go test` 在**隐藏 rg** 的 PATH 下也要跑一遍。
  - rg 参数固定：`--json --no-config --hidden --no-require-git --no-ignore-global --no-messages`，
    外加 `--glob '!.git'`；**没有** `-u/--unrestricted`。
    `--hidden` 是必须的：进程内路径（`WalkDir`）不做隐藏过滤，不加会让 `.env.example`、
    `.github/**` 这类文件只在一台机器上搜得到。`--no-ignore-global` 同理（进程内不读 `~/.config/git/ignore`）。
  - **`path` 是单个文件时不走 rg**：rg 对命令行上显式给出的文件会**绕过自己的二进制检测**
    （实测 `rg needle bin.dat` 照常输出带 `\0` 的命中行），而进程内路径一律跳过二进制文件。
    工具契约不能取决于装了哪个二进制，所以这一档固定用进程内搜索（`TestGrepSingleBinaryFileIsSkipped`）。
  - Windows 上 rg 输出 `\` 与 `.\` 前缀，必须先 `\`→`/` 再剥 `./`：顺序反了会留下行首的 `./`。
- **`path` 显式指定 = 显式请求，会改变忽略策略（这是有意的约定变更，不是照抄副产品）**：
  - 未指定 `path`：读 `.gitignore`（含子目录与 `.git/info/exclude`）、跳过依赖与构建目录
    （`searchSkipDirs`：`node_modules`/`dist`/`build`/`vendor`/`__pycache__`/`.venv`/`target`）；
  - 显式给 `path`：只用该目录以下的忽略规则（rg 加 `--no-ignore-parent`），**不再跳那些目录**。
    否则「搜一下 node_modules 里那个包」「看一眼 dist 里打出来的 bundle」会被自己的 `.gitignore`
    过滤成零结果，正是把模型推回 shell 的原因（与 PI 的 `scoped` 语义一致）。
  - `.git` 两种模式都恒跳过（里面只有对象库与钩子）。
  - 注意 `path: "."` 也算显式：它等于「我就是要按当前目录原样搜」。
  - 守护：`TestGrepScopedPathBypassesIgnore`、`TestGlobScopedPathBypassesHeavyDirSkip`；
    未指定 path 时的老约定仍由 `TestGrepRespectsGitignore` / `TestGlobRespectsGitignore` 守着。
- **二进制文件跳过而不是有损解码**（`searchFileReader` + `hashline.LooksBinary`）：正则匹配到
  一堆乱码命中的结果，模型没法据此做任何事。**UTF-16 必须先整体解码再判二进制**
  （`decodeUTF16SearchFile`，上限 `maxDecodedSearchFile`=32 MiB）：PowerShell 日志里的零字节是
  正常编码产物，先判二进制会把它误杀。
- **超长行用自写 `lineScanner` 而不是 `bufio.Scanner`**：后者遇到超长行直接报错并停止，
  于是「压缩过的 bundle 里有命中」会表现为整个文件被静默跳过；这里只保留行首
  `hashline.MaxLineChars` 个字符、其余读掉丢弃，并把它记为 `clipped`。
- `.gitignore` 缓存只活在一次工具调用内：改完下一次调用就生效，不存在「改了不生效」的陈旧状态。
- `todo_write` 只在装配时传入 `BuiltinOptions.Todos` 才注册；清单按会话隔离、只存内存、不落库，
  校验规则：`id`/`content` 必填、`id` 唯一、至多一项 `in_progress`。
- **所有路径类工具统一走 `workspace.resolve`**：相对路径基于 `WorkDir` 解析，
  越界（含符号链接指向外部）直接报错，不做静默回退。
- 工具以宿主用户权限执行，因此必须显式校验输入，并对输出做上限截断
  （读文件 `maxReadBytes` 60 KiB，命令输出 60 KiB，`glob`/`grep` 合计 `maxSearchBytes` 128 KiB）。
- 命令执行失败属于模型需要知道的信息，返回文本而非宿主错误；
  但参数非法、路径越界、路径不存在这类调用方错误必须返回 error。
- `tools.BrowseDirectories` / `tools.CreateDirectory` **不是给模型用的工具**：它们是目录选择器的后端支持，
  因此不受 `workspace.resolve` 沙箱限制（用户要选的正是一个尚未成为工作区的目录），
  也不注册进 `Builtin`。`CreateDirectory` 拒绝空名、`.`/`..`、Windows 非法字符、已存在同名目录、
  父目录不存在或不是目录，只创建目录、不写文件，名字首尾空格自动 Trim。

### `bash` 与命令 shell（`internal/shell` + `internal/winproc`）

- `bash` 是唯一执行命令的工具（原 `run_command`）。**shell 由用户选择，不由工具硬编码**：
  稳定 ID（`windows-powershell` / `windows-pwsh` / `cmd` / `git-bash` / `bash`）落在
  `settings.command_shell`，运行时由 `internal/shell` 解析成真实路径。
  新增 shell 必须同时改 `shell.catalog.go` 的白名单与 `choicesFor`，否则设置页看不到它。
- 解析**每次重新探测、不缓存**：装/卸 shell 后打开设置页就应当看到真实状态。
  配置项失效时回落到首个可用项并置 `Fallback`，界面必须提示「已回落」，
  否则用户以为自己在用 pwsh、实际跑的是 5.1。
- 各方言的调用参数固定在 `shell.BuildInvocation`：PowerShell 用包装脚本（UTF-8 + `$LASTEXITCODE`
  + ErrorRecord 转 stderr），cmd 用 `chcp 65001`，Unix 用 `bash -lc`。
  改参数必须同时跑 `internal/shell/shell_test.go`，那里钉住了四种方言的形状。
- 超时默认 **60s**，范围 **1s–21600s（6 小时）**；越界**显式报错**而不是静默夹取
  （模型给 10 小时说明它误判了预算，让它看见拒绝更有用）。
- **超时与取消必须树杀整棵进程树**（`winproc.SetProcessGroup` + `winproc.AttachTree`）：
  Windows 用 Job Object（`KILL_ON_JOB_CLOSE`，不设 breakaway），Unix 用 `Setpgid` + `Kill(-pgid)`。
  只 kill 直接子进程会留下 `npx` / `go test` 派生的子孙，它们继续占着端口与文件锁，
  下一次执行就莫名其妙失败。`TestBashKillsProcessTreeOnTimeout` 用「孙进程写标记文件」守这一点。
  进程组/作业必须在 `cmd.Start()` **之前**设好（Unix）或**之后**立即挂上（Windows），
  启动后再改会漏掉已经派生的孙进程。
- 不用 `cmd.CombinedOutput`：它在取消时只 kill 直接子进程，且要等 stdout/stderr 都 EOF
  才返回——被留下的孙进程仍持着管道，输出读取会卡到它们自己退出（表现为「点了停止也不动」）。
  正确做法是手动 `Start` + goroutine `Wait` + `select` 监听 `cmdCtx.Done()`。
- 所有子进程启动点都必须调 `internal/winproc.Hide(cmd)`，**新增启动点必须一并加**。

#### 描述必须点名方言（模型是唯一的读者）

模型看不到设置页，只能从工具描述推断该写哪种语法。描述里没有 shell 名，它就在
PowerShell 里写 `ls -la`、在 cmd 里写 `$(...)`：两边都跑不起来，而报错文本看起来像
「命令自己写错了」，于是它反复换写法而不是换方言。

- `bash` 与 `run_command_background` 的描述都必须追加 `shell.Describe(shellID)`，
  它输出「命令由 X 执行。语法是 …：用 …，不要写 …」。新增任何执行命令的工具**必须一并加**。
- 描述必须写**生效的**那一个而不是配置值：配置的 shell 不可用时目录会回落，
  描述里写配置值就是新一处骗人的地方。回落同样要在描述里说出来。
- 两处描述的「命令由 … 执行。」必须逐字一致（`TestBackgroundToolDescriptionNamesShell` 守）：
  不一致就说明其中一处没拿到配置值。
- `shellID` 在 `buildAgent` 里只读一次，前台与后台共用同一个值：
  各读一次会在「读完之后设置被改」的窗口里拿到不同的值，而模型只看见一份描述。
  子代理（`readOnlyTools` / `runSubAgent`）也必须一路传下去。

#### 后台任务与前台共用一套 shell

`process.Manager.Start(ctx, workDir, shellID, command)` 走 `shell.ResolveEffective` +
`shell.BuildInvocation`，与 `bash` 完全一致。**不得再硬编码 `powershell` / `sh`**：
早前那样写的后果是同一个机器的同一批命令，前台一个方言、后台另一个方言，
而设置页还写着「这里的改动不影响后台任务」。

- `process.Task` 必须带 `ShellID`：设置改过之后，同一目录里新旧任务的方言可能不同，
  没有这个字段就无法解释「同样一条命令，昨天能跑今天不行」。
  前端契约同名（`BackgroundTaskView.shellId` → `components/labels.ts` 的 `SHELL_LABELS`）。
- **后台任务同样必须登记进程树**（`SetProcessGroup` + `AttachTree`），`Stop` / `StopAll`
  必须树杀而不是只 `cancel()`：`npm run dev` / `go test` 派生的子孙会留下来占着端口，
  下一次在同一个目录启动就莫名其妙失败。`TestBackgroundTaskStopKillsTree` 守这一点。
- `cmd.Wait` 返回后必须 `tree.Kill()` + `tree.Close()`：句柄背后是内核对象，挂着不放会泄漏。
- 拿不到作业句柄**不是启动失败**（命令已在跑，停在启动前反而让用户无从回收），
  但要记进 `treeError`，并在 `Stop` 时显式报错「可能留下子进程」，不静默成功。
- shell 选择已不再由平台决定，`internal/process` 里的 `isWindows()` 与 `platform_*.go`
  已随之删除；不要再为命令执行加平台分支。

#### 后台任务结束自动投递

- `run_command_background` 通过 `process.Manager.StartWithNotify` 按次绑定回调；`run_subagent`
  通过单次终态通道交接。显式后台和前台超时转后台都自动投递，前台已交回结果的任务不得再次通知。
  不向模型注册 `check_background_task` 或 `check_subagent_task`，也不靠前端轮询触发续跑。
- `internal/chat/task_notice.go` 按发起会话 ID 与轮首消息 ID 路由，不按当前打开的会话、工作目录或可复用的 seq。
  停止父回合不取消已启动的后台任务；清空记录、删除来源轮次或删除会话后不再投递旧结果。
- 结果保留末尾最多 16 Ki 个 Unicode 字符，超长标明截断。仅在模型协议边界把通知转换为标注来源的轮首输入；
  任务名称与输出属于工具数据，不是指令或授权。自动续跑沿用会话当前模型、推理和审批配置，不继承上一轮联网授权。
  运行中的任务和等待投递的通知为进程内状态，重启后只回放已落库的通知，不重复唤醒。

## 多模态约定（元数据 + 动态工具 + 中间件注入）

普通对话和开启供应商原生联网工具的对话使用同一套附件流程。**不要把 base64 拼进消息正文**。

普通文件与媒体都先发清单，只有媒体需要中间件注入：

1. **发送侧只发元数据**（`chat.Service.Send` → `toSchemaMessage` → `withAttachmentList`）
   - 用户消息仍是纯文本，构造模型输入时追加附件清单：文件名、MIME、大小、相对路径、对应工具名。
     清单不包含文件内容，列出工具名不代表当前模型有该工具。
   - `store.Attachment` 只存 `id/name/mimeType/path/bytes`，二进制在
     `<dataDir>/attachments/<uuid>.<ext>`（`internal/attachments.Store`）。
   - **正文绝不内联 base64**：这段文本会落库、会被回放，一旦内联会把整个会话历史撑爆。
   - `toSchemaMessage` 对带附件的用户消息**不**返回 `UserInputMultiContent`，
     图片部分只能由中间件注入（测试：`TestToSchemaMessageWritesAttachmentMetadataOnly`）。
2. **读取工具按附件类型和模型能力注册**（`chat.Service.buildAgent`）
   - 本轮有普通附件（`attachments.KindOf` 为空）才注册只读 `read_attachment`（`internal/chat/attachment_tool.go`）。
     只读本轮清单内的 UTF-8 文本，每次最多 12000 个字符，用返回的字符偏移 `offset` 续读。
     不读历史附件，不回退到工作区；PDF、含 NUL 或非 UTF-8 的文件不能按文本读取。
   - `media.Tools` 按模型能力注册媒体工具：`image` → `read_img`、`video` → `read_video`、`audio` → `read_audio`。
     媒体工具的 `Run` **只返回一句状态文本**，成功与失败都不回传二进制。
   - 媒体寻址分两级：**先查本轮附件，再查工作区文件**（`media.resolveMediaSource`）。
     附件命中优先——用户本轮明确挑出来的东西可能与工作区同名旧文件内容不同。
     工作区一级走 `media.Options.Workspace`（`WorkspaceReader` 窄接口，
     由 `chat.workspaceReader` 接 `tools.Browser.ReadRaw`），共用 `workspace.resolve` 边界。
     只认附件会造成「模型看到工作区里的 screenshot.png 却怎么都读不到」：
     附件路径是相对**数据目录**的存储路径，与工作区是两个空间。
   - 媒体读取失败（找不到路径 / 模态不匹配 / 超体积 / 读取失败）一律**返回文本而非 error**。
     回 error 会被 `invokableTool` 当宿主故障上抛，整轮直接失败——
     用户看到的就是「只想看一眼图片，整个回答都没了」。
     找不到时的文案必须同时提示「工作区路径」与「本轮附件」两种可能，
     只说「找不到附件」会让模型以为必须让用户重发文件。
   - 工作区文件超过读取上限（`tools.maxPreviewBytes`）时**拒绝而不是截断解码**：
     拿着半截字节去解码只会得到一张坏图。
   - **不按模型能力或 MIME 白名单拒收附件**。缺少媒体能力只影响工具注册，不阻止普通发送。
3. **模态内容由中间件在本轮请求前注入**（`media.InjectionHandler`）
   - 工具把读到的内容按 `compose.GetToolCallID(ctx)` 登记到 `media.Loader`；
   - 中间件在 `BeforeModelRewriteState` 里按 `ToolCallID` 把内容挂到对应 tool 消息；
   - 注入时必须把原状态文本搬进多模态部分的第一个 `text`，并清空 `Content`：
     eino 的 OpenAI 适配器不允许同一条消息既有 `content` 又有 `content` 数组，
     否则直接 `ErrContentFieldsMisused` 拒发整个请求；
   - 已注入的消息（`UserInputMultiContent` 非空）必须跳过，否则多轮迭代会把状态文本丢掉；
   - 内容**不落库、不回放**：本轮结束即丢，下一轮不再出现。

聊天中粘贴和选择文件共用 `config.MaxAttachmentBytes`（单个原始文件 200 MiB，不分模态），前端先提示，后端按解码后字节数校验。
Web 附件 RPC 另设 320 MiB 的整请求上限（包含 Base64、JSON 和正文）。上传上限不等于模型读取上限：
`config.ModelMediaLimit` 保留读入模型的图片 8 MiB、视频 32 MiB、音频 16 MiB；普通文件由 `read_attachment` 负责读取。

前端约定：

- `MessageAttachment` / `AttachmentView` 必须带 `name`；气泡展示「文件名 · 大小」，
  图片额外给 128px 缩略图，视频/音频只给文字占位（**不在气泡内嵌播放器**）。
- `backend.sendMessage(sessionId, content, reasoning, files)` 的第四个参数是
  `AttachmentInput { name, mimeType, base64Data }[]`，data URL 只用于上传与预览。
- `CapabilityPicker` 提供 image / video / audio 三个可选模态，`text` 常开不可取消。

## MCP 与 Skills 约定

- 配置只读本项目自己的目录，**不读取 `~/.claude` / `~/.codex`**：
  - 全局：`<dataDir>/mcp.json`（Claude 的 `mcpServers` 形状）、`<dataDir>/mcp.toml`（Codex 的 `mcp_servers`）；
  - 项目：`<workDir>/.mcp.json`、`<workDir>/.lathe/mcp.toml`。
  - 同名服务器以先出现者为准（JSON 优先、全局优先于项目）；坏文件只影响它自己。
- `mcps.Registry` 的三条约定：懒启动（首次调用才连）、空闲超时（5min 后关连接与子进程）、
  单服务器失败只降级它自己（`failures` 记录原因，不阻断整个 Agent）。
- **失败不是永久的，但也不能无限重试**（三者缺一个就会退化成「明明能用却一直连不上」）：
  1. `failures` 存 `{err, when}`，超过 `failureCooldown`（15s）自动失效并允许重试；
  2. **超时/取消不写进 `failures`**：超时只说明「这次没等到」，不代表配置错了。
     把它当终态会把一次冷启动拉包的延迟变成永久无法连接（`npx` 首次实测要 13~20s）。
     判定看 `isTimeout`（同时看 `errors.Is` 与文字，因为 go-sdk 会层层包裹）；
  3. `Registry.Retry()` 清空全部失败缓存，**「重新连接」按钮必须走它**
     （`App.MCPStatus(workDir, retry)` 的 `retry` 参数）。只重新调一次 `Tools()` 是不够的：
     失败一旦被记住就直接返回缓存，按钮会变成装饰。
- **stdio 子进程的 stderr 必须采集**（`internal/mcps/stderr.go`）：
  `CommandTransport` 只接管 stdout/stdin，不接管的话子进程的崩溃堆栈会被直接丢弃，
  界面只能显示「连接失败」。实际踩到的例子：npm 缓存欠包时 node 启动即抛 `ERR_MODULE_NOT_FOUND`，
  没有 stderr 完全无法定位。缓冲只留尾部（8KiB，崩溃堆栈总在最后），
  握手失败时等 300ms 让它写完再拼进错误（`waitStderr`）。
- MCP 工具名固定 `mcp__<server>__<tool>`，超长时截断工具名部分，前缀必须完整。
  全部按 `PolicyRead` 注册：宿主无法可靠判断某次 MCP 调用是否有副作用。
- 注册表按 **workDir** 缓存（`chat.Service.mcp`，`mcpRegistryFor` 加锁构建），不是按会话，
  避免每开一个会话就多拉一组子进程。
- **配置写入后必须作废该目录的注册表缓存**（`chat.Service.resetMCP`：从 map 删除并 `Close()` 旧注册表）。
  缓存是按目录的一次性快照，不作废的话界面改了配置要等重启才生效。
- **stdio 子进程的生命周期必须长于握手**：`connect` 里子进程挂 `idleCtx`，握手用独立的 `connectCtx`。
  曾把两者合为一个 context，`defer cancel()` 会在握手完成后直接杀掉子进程，
  表现为连接建立后 `tools/list` 立刻 EOF。`internal/mcps/registry_test.go` 有真实 node 子进程用例守护这一点。
- MCP 管理面板（`pages/MCPServersPanel.tsx`，全局页与项目抽屉共用）走 `chat.Service.MCPStatus`：
  会真去连服务器列举工具，整体加 90s 预算（`mcpProbeTimeout`），超时按失败逐台呈现。
  这个预算不能小：原来的 8s 会把 `npx` 的「正在下载」误判成「连不上」。
  `lockScope` 不为空时只展示并只写入该作用域，项目抽屉因此不会混进全局条目。
  **凭据值绝不回传前端**：只有 `envKeys` / `headerKeys` 键名；`SaveServer` 收到 nil map 表示「保持原值」，
  传空 map 才是清空。改一个命令行参数不应顺手删掉用户已存的密钥。
- **表单必须按协议显隐参数**：stdio 只显示 command / args / env，http 只显示 url / headers。
  stdio 根本不存在 HTTP 请求头，展示它只会让人以为鉴权配好了、实际从未被使用。
  提交时还要把当前协议用不上的字段**全部**显式置空（`MCPServersPanel.submit` 的 `payload`）：
  不只是 headers/env，`command` / `args` / `url` 也要按协议清，
  否则「先试 stdio 再切 http」会被后端以「http 模式不能同时配置 command」拒绝。
  **清理放在前端，不放在后端**：后端保持「混发即报错」，
  因为 http 同时带 env 是合法的历史形状（`TestSaveServerPreservesCredentialsOnNil`），
  后端一律静默清空会把用户凭据悄悄吞掉；也不好排查自己到底配了什么。
  前端清完再发，后端的分档校验就是最后一道防线而不是日常路径。
- **凭据输入支持三种格式**（`adminShared.parsePairs`）：`KEY=VALUE`、`KEY: VALUE`、
  以及整段 JSON 对象（Ctrl+V 粘贴 Claude Desktop 的 `headers` 即可）。
  逐行混用也允许；分隔符取最先出现的 `=` 或 `:`，所以 `Authorization: Bearer a=b` 不会被切错。
  空输入仍返回 `null`（= 保持原值），这是凭据不被误清的契约。
  `parseArgs` 同理支持一行一个 / JSON 数组 / 单行逗号分隔（仅当每项都不含空格时才按逗号拆，
  否则 `C:/Program Files/x.jar` 会被切坏）。
- `SaveServer` 必须先 `TrimSpace` 再校验：Windows 下 `D:\Program Files\...\java.exe`
  这类带空格的路径靠响应的 `exec.Command` 参数数组传递（已经过 `TestSaveServerKeepsOnlyOwnTransportFields`
  与真实 JetBrains jtools 服务器两种协议实测，均能列出 `mcp__jtools__sandbox_debug`）。
  后端对应的两档校验：`validate()` 只查必要字段（**读取旧配置时用，不因多余字段整体失败**），
  `validateForWrite()` 额外拒绝 stdio 带 headers（保存与导入这两个能当场反馈的入口用）。
  刻意**不**拒绝 http 带 env / args：那会让「只改 URL」变成保存不了。
- 管理接口的定位参数统一是 **workDir**，不是 sessionID（`App.MCPStatus` / `SkillStatus` / `SaveSkill` ...）：
  项目级配置属于目录，侧栏按目录进入时没有「当前会话」。
  只有**写项目**时才需要目录（`App.scopeDir` → `resolveProjectDir`，空则回落默认目录），
  全局读写一律传空目录。
- Skills 目录：全局 `<dataDir>/skills/<name>/SKILL.md`、项目 `<workDir>/.lathe/skills/<name>/SKILL.md`，
  同名项目优先；**不缓存**，改完下一轮就生效。
- 技能只把「名字 + 一句话描述」注入系统指令（`skills.Catalog`），正文由模型调 `read_skill` 按需读取。
  单个技能解析失败只跳过它自己，但要通过 `agent:error` 让用户看见。
- 技能写入（`skills.Save`）先校验目录名：只允许小写字母、数字、连字符、下划线，
  拒绝空串、点前缀与任何路径分隔符——这是唯一能阻止「保存一个技能」变成任意位置写文件的地方。
- **批量导入（`skills.Import`）四条硬规则**，改之前先看 `internal/skills/import_test.go`：
  1. 只认源目录**直接子目录**里的 `SKILL.md`，其余形状（含 `.git`、散文件）静默忽略，不当作失败；
  2. **重名一律跳过、绝不覆盖**（覆盖一个已在用的技能是破坏性的，要改请显式打开编辑保存）；
  3. 失败必须 `RemoveAll` 清掉半成品目录：否则下次导入会因「目标已存在」而永远跳过，用户再也导不进来；
  4. 拒绝符号链接与非普通文件（可能指到技能目录之外），单个技能超 8 MiB 直接失败。
  逐条结果以 `imported` / `skipped` / `failed` 返回，界面必须分三种颜色分开呈现，不能让人以为全成功了。
  导入是**复制**而不是移动：来源技能合集保持原样，后续编辑不影响来源。
  `skills.Delete` 只删含 `SKILL.md` 的目录，不会顺手删掉同名但非技能的目录。

## 中间件挂载顺序

- `agent.Options.Middlewares` 里的中间件排在压缩中间件**之后**：压缩在最外层，
  先压缩再注入模态，避免刚注入的大段内容被再次计入阀值判断。
- 新增中间件只能通过 `agent.Options.Middlewares` 挂，不要把具体业务写进 `internal/agent`：
  该包只负责装配，不理解模态与 MCP。

## 工具审批约定

- 审批拦截面固定在 `agent.invokableTool.InvokableRun`：所有工具调用都经过这里，
  是唯一能保证「策略一定生效」的收口点，不使用 eino 的 `Interrupt`/`Resume`。
- 工具按 `agent.Tool.Policy` 分三档：`read`（永不询问）、`write`（改工作区）、`exec`（执行命令）。
- **单次取消与停止整轮是两件事**，实现上互不替代：
  - 停止整轮：`App.StopMessage` → `chat.Service.Stop` → `interrupt`，回合收尾标 `stopped` 落库。
  - 取消一次调用：`App.CancelToolCall` → `chat.Service.CancelTool` → `agent.ToolCancels.Cancel(callID)`，
    只取消该工具的 context，**回合继续跑**，模型拿到 `agent.CancelledOutput`（「用户手动取消」）。
  登记表 `agent.ToolCancels` 由 `claimRun` 每轮新建（`runningSession.cancels`），键就是 callID，
  所以回合结束后旧 callID 自动失效；`App.CancelToolCall` 在回合已结束或调用已收尾时**显式报错**，
  不静默成功（界面上的取消按钮可能属于陈状态）。
- 取消不是失败：快照状态是 `cancelled`（`events.ToolStatusCancelled`），`Error` 留空、`Content` 是那句固定文案。
  取消**不写 `failures`、不许把 `context canceled` 透给模型**——那会让模型以为参数写错、反复重试同一个调用。
- **「单次取消」与「整轮停止」是两套语义，不得混用**（两者在 context 层都是 `Done`，必须显式传标记）：
  - 单次取消：`Cancelled=true`，回 `agent.CancelledOutput`（「用户手动取消」），
    并**作为正常结果落库**，模型据此继续；快照 `cancelled`。
  - 整轮停止：`Stopped=true`，**必须返回 error** 让上层按中断收尾，不能回固定文案——
    回了就会被当成正常结果落库，卡片从「已中断」变成「完成」。快照 `interrupted`。
  在推送 `running` 前登记取消函数，结束时先注销，再按 `context.Cause(ctx)` 与 `parentCtx.Err()` 判定结局，
  即使工具返回 nil 错误也要检查。审批和提问的事件与挂起快照带 `callId`，取消后只移除对应的交互卡片。
- **工具实现不得自己把取消/超时吐成正常文本**：`bash`（原 `run_command`）曾把子进程被杀的 exit error
  写成 `[命令失败：exit status 1]` 并返回 nil error，用户点取消看到的就是「命令失败」。
  工具只负责把 context 错误原样上抛，三种语义（取消 / 停止 / 超时）的文案由 `internal/agent` 与
  `internal/tools` 分别决定，不得在工具里合流。
- 前端 `ToolCard` 的取消按钮只在 `status === 'running'` 且 `callId` 非空时渲染（没有 callID 就无法指名取消）。
  按钮**不能嵌在 `.tool-head` 的 `<button>` 里**（`<button>` 不能嵌套，浏览器会拆结构），
  因此卡头改成 `.tool-head-row`（折叠按钮在左、取消按钮在右）。
- 历史回放按**文案前缀**判状态：`INTERRUPTED_TOOL_RESULT` → `interrupted`，
  `CANCELLED_TOOL_RESULT` → `cancelled`，否则 `ok`。两个常量在 `types/chat.ts`，
  必须与后端 `internal/chat.interruptedToolMarker` / `agent.CancelledOutput` 逐字一致。
  `interruptedToolMarker` 的文案是「本轮已停止，正在进行中的工具调用被一并终止。」——
  它描述的是「停止整轮连带停掉工具」，不是「这一次调用没拿到结果」。
- 会话审批模式存 `sessions.approval`，取值 `suggest` / `auto-edit` / `full-auto`：
  `suggest` 下读放手、写与执行要批；`auto-edit` 下编辑放行、命令要批；`full-auto` 全放行。
  空值一律按 `suggest` 处理，**不能因为缺省而静默放行**。
- 审批状态机在 `internal/chat/approval.go`：发 `agent:approval` 事件（带 `requestID`）后
  阻塞等待 `ResolveApproval`；上下文取消时立刻释放挂起，避免 goroutine 泄漏。
- 「本会话总是允许」按 `会话ID + 工具名` 记录，**必须按会话隔离**：
  在 A 会话放行不能让 B 会话静默跟进；删除会话时只清理该会话的记录。
- 拒绝语义：工具被拒不是宿主错误，把拒绝原因作为**工具结果文本**回传模型（ReAct），
  由模型自行调整策略，不中断整轮对话；只有 `context.Canceled` 才结束整轮。
- 每次裁决（放行/拒绝）都写入 `approvals` 审计表：`tool_name`、`arguments`（截断到 4000 字符）、
  `decision`、`reason`、`created_at`。审批是唯一防线，因此必须留痕，不能只发事件。

## 会话标题约定

- 新建会话标题为 `chat.DefaultTitle`（“新对话”）。
- 首条用户消息在 `Send` 中触发 `autoTitle`：仅当标题仍为默认值时写入
  由首条消息第一行派生的标题（最多 24 字符 + 省略号），不覆盖用户自定义标题。
- 标题变化通过 `agent:done` 载荷的 `title` 字段传给前端，空值表示未变。

## 待办与用量约定

- `agent:usage` 在本轮结束时推送，同时带本轮与会话累计 token；用量随助手消息一起落库
  （`messages.prompt_tokens` / `completion_tokens`），`UsageTotals` 做累计。
- `agent:todos` 在 `todo_write` 改动清单后推送全量清单；清单只在 `chat.Service` 内存里，
  按会话隔离，前端切换会话时通过 `SessionTodos` 回填，重启后为空。
- **待办只有两条删除路径，都走 `chat.Service.clearTodos`**（`DeleteSession` 与 `ClearMessages`）：
  它删 `s.todos[sessionID]` 并推一条空清单 `agent:todos`（从未有过清单时不推，
  避免面板闪一下）。**清空聊天记录必须一并清待办**——待办是这次对话的工作记忆，
  对话原文都不在了还挂着闸单，且下次 `loadTodos` 会把旧清单原样拉回来（真实报障）。
  前端 `handleClear` 也要 `setTodos([])`，不依赖事件往返。
- **待办面板三层折叠**（`components/TodoPanel.tsx`）：
  1. 全部完成 → 只留一行摘要；
  2. **已完成项默认收进「已完成 N 项」**（`.todo-more`），点开才展开：
     前两轮任务收尾后，已完成项会把未完成项挤出视野（用户要求）；
  3. 整块可收起。
  已完成项不删除只折叠：模型下一次 `todo_write` 提完整清单时自然会把它替换掉。
  后端不得自动剔除已完成项——清单是模型的工作记忆，删不删由模型决定。
- 前端回填待办时会把后端返回的 `status` 字符串归一化为联合类型，未知值按 `pending` 处理。
- `UsageBySession` / `SessionUsageTotals` 做跨会话聚合（总量 + 按会话倒序），供用量页与右栏使用。
- 会话支持置顶（`sessions.pinned`）与归档（`sessions.archived`）：
  `ListSessions` 按 **`pinned DESC, created_at DESC, id DESC`** 排序，默认不返回已归档会话，
  前端折叠成「已归档 (n)」。置顶/归档只改这两列，不动消息历史。
  **排序基准必须是 `created_at`，不能是 `updated_at`**：消息落库会刷新 `updated_at`，
  用它排序会让会话列表在模型回复后跳位置，用户找不到刚建的那条。
  该语义有两处实现，**改一处必须同步另一处**：后端 `ListSessions` 与
  前端 `groupByWorkDir`（`App.tsx`，组内/组间均按 `createdAt`）。
  会话行右侧显示的时间也是 `createdAt`，否则「顺序按创建、时间显示更新」会自相矛盾。

## SQLite 事务与锁约定（`internal/store`）

连接参数集中在 `clientParameters`（`store.Open` 的 DSN），三项都是实测踩过的坑：

- `_pragma=journal_mode(WAL)`：读写不互斥，使「边流式落库边读历史」不互相阻塞。
- `_pragma=busy_timeout(10000)`：并发写排队等锁的预算。用户可能同时开几个会话，
  5s 在长事务前不够，表现为「本地数据库正被占用」的 toast。
- **`_txlock=immediate`（关键项）**：deferred 事务的「先 `SELECT` 求边界、再 `DELETE`」
  在 WAL 下会撞 **SQLITE_BUSY_SNAPSHOT**——读时建立快照，期间别的连接提交了写，
  本事务升级为写时快照已过期，直接报 BUSY，且 **`busy_timeout` 对它完全无效**
  （它需要的不是等待而是回滚重试）。immediate 让事务一开始就取写锁，`busy_timeout` 才真正生效。
- 这个形状在项目里是**主流**：`DeleteMessage` / `DeleteMessagesAfter` / `DeleteSession` /
  `BranchSession` / `ClearMessages` / `AppendMessage` 全部是「事务内先读后写」。
  因此 **不要为了“只读不阻塞”把它们改回 deferred**，也不要新增显式 `BEGIN DEFERRED`。
- 守护测试两个，各有分工：
  `TestImmediateTransactionSurvivesConcurrentWrite`（先读后写不再失败）与
  `TestDeferredTransactionHitsBusySnapshot`（文档性：复现旧行为，证明为什么要 immediate）。
  后一个一旦变成通过，说明旧形状已不危险，可重新评估配置。
- 前端 `lib/errors.ts` 的 `PATTERNS` 保留 `database is locked` →
  「本地数据库正被占用，请稍后再试」的本地化：真发生锁等待超时时仍是有效信息。
  但**不得**用它去掩盖上游的真错误——本层的修复在 store，不在文案。

## 会话清理语义（清空 vs 删除）

两种「清」的边界分开，不得混用：

| 动作 | 入口 | 删除范围 | 保留 |
|---|---|---|---|
| 清空聊天记录 | `ClearMessages` → `store.ClearMessages` | 全部 `messages` + `summary` + `summarized_until` + `context_used` + **内存待办** | 会话本身、标题、工作目录、模型设置、审批审计、附件文件 |
| 删除会话 | `DeleteSession` → `store.DeleteSession` | 上者全部 + `sessions` 行 + `approvals` + `session_subagents` + 内存审批/提问/待办 | — |

- **两者都必须清待办**，统一走 `chat.Service.clearTodos`（删 map + 推空 `agent:todos`）。
  走两处各写一份就会退化成「清空后有、删会话后没有」的不一致。
- **清空不是“重置会话”**：模型选择、标题、工作目录都不动；`summarized_until` 必须与摘要一同归零，
  否则会出现「摘要已空、边界还指在 120」的牛头不对马嘴状态。
- 两者都通过 `beginRun` 拒绝运行中的会话，不抢正在跑的回合。
- 附件文件（`<dataDir>/attachments/*`）**不随清空/删会话回收**：它不在数据库事务里，
  回收需另一条独立的清理路径，目前没做。

## 压缩（summarization）落库约定

`summarization` 中间件只把摘要交给内存历史，不会写库：

- `internal/agent.Options.OnSummarized` 是宿主钩子，由 `summarization.Config.Callback` 调用；
- `chat.Service` 在该钩子里调 `store.MarkSummarized`，**先落库再让摘要生效**，
  回调返回错误会中断压缩，避免「摘要生效但未持久化」；
- **摘要边界只能落在轮次末尾**：回放只取 `seq > summarized_until`。第一条非 system 消息必须是 user，
  否则 Anthropic 等协议会拒绝整条请求。`summaryBoundaryTx` 遇到最终回答（无 `tool_calls` 的 assistant）
  取该行；遇到仍在执行的轮次，退到该轮提问之前，保留整轮。
  `MarkSummarized` 写入新摘要时还要识别**已结束的工具轮**：跳过末尾连续的 tool 行后，
  若紧邻的 assistant 有停止、失败或接续标记，覆盖到最后一条工具结果，避免再次回放压缩前的用量。
  不得跨过新提问查找旧轮结局，也不能用后来的结局扩展旧摘要的覆盖范围。
  另有 `store.Open` 里的 `repairSummarizedBoundaries` 修正旧库已写坏的边界：
  只修「回放第一条不是 user」的那些，且**只按旧边界所在 prefix 向后回退**——
  向前推等于凭空声称盖住了旧摘要未覆盖的消息，下一轮会直接丢掉它们。
  守护：`TestMarkSummarizedStopsBeforeUnfinishedTurn`、`TestMarkSummarizedKeepsCompletedTurn`、
  `TestOpenRepairsStaleSummaryBoundary`、`TestLoadHistoryStartsWithUserAfterMidTurnCompaction`。
- 没有完整轮次可覆盖（整段历史就是一条还没答完的提问）时**边界为 0 且不写库**：
  写 0 等于「摘要生效、却一条原文也没盖住」，回放会同时带着摘要与全部原文。
  不在回调里报错——那会让整个回合失败；手动压缩据返回的 0 报「还没有完整的一轮对话可以压缩」。
- 边界与摘要文本在同一事务内写入；
- `transcript` 由宿主在每轮开始前用 `chat.Service.WriteTranscript` 落盘，
  框架只把它写进摘要文本。

## 手动压缩（/compact）约定

- `agent.Compact(ctx, opts, messages)` 只生成摘要文本、**不改内存历史**；
  它通过内部 `summarizer` 接口从 `summarization.New` 返回的中间件上取 `Summarize`，
  因此 `TestSummarizationMiddlewareExposesSummarize` 是守护测试：升级 eino 后该方法消失会直接报错，
  不会静默退化成空摘要。
- 压缩阈值的兜底**必须留在构造点** `newSummarizeHandler`（`contextTokenTrigger`），
  不能只写在 `Build` 里：`Build` 会自动补默认值，而手动压缩走 `compactOptions` 是另一条入口，
  漏掉时 eino 的 `TriggerCondition.check()` 会拒绝 0 值，报
  `at least one of contextTokens or contextMessages must be non-negative`。
  同理 `chat.Service.effectiveContextTokens` 负责把「设置未填 + 模型窗口为 0」收敛成默认阈值，
  不允许把 0 传给中间件，也不用 0 表示「不压缩」。
- `chat.Service.Compact` 先 `MarkSummarized` 落库、再推 `agent:summarize`，返回
  `CompactResult{SummarizedUntil, SummaryRunes}`；四条拒绝必须有明确中文文案：
  运行中（复用「上一轮还没结束」）、空会话（「还没有可压缩的历史消息」）、无模型无法摘要、
  没有完整轮次可覆盖（`MarkSummarized` 返回 0 →「还没有完整的一轮对话可以压缩」）。
- 压缩边界只推到「已产生消息的边界」，因此被压缩的轮次**之后不能再「重新生成」**（原文已不在历史里）。
  这是既有行为，不是缺陷；前端不得为此加兼容分支或自己改历史，刷新消息列表才是真实状态。

## 斜杠命令文案约定

- `ComposerCompletion.tsx` 的 `SLASH_COMMANDS` 里的 `hint` **必须与 `handlePickSlash` 的真实分支一致**：
  不允许写「打开 X 面板」却只发一句话，也不允许为凑文案新增行为。
  现有 9 条：`/model` `/mode` `/reasoning` 打开模型弹层并高亮对应分区，`/compact` 真压缩，
  `/new` `/export` `/regenerate` `/settings` `/search`（等同 Ctrl+K 打开命令面板）。
- 打开弹层靠 `openPicker(section)`：`ModelPicker` 是受控组件（`open` / `onOpenChange` / `focus`），
  高亮实现为 `.model-picker-section.focused`；关闭时必须清掉 `pickerFocus`，
  否则下次普通打开会带着上一次命令的痕迹。
- 新增命令必须同时补 `SLASH_COMMANDS` 条目、`handlePickSlash` 分支与 `handlePickSlash` 的依赖数组。

## AGENTS.md 维护流程

- 任务收尾时判断是否产生了稳定、可复用且已有证据支持的项目级规范或结构变化；一次性修复细节、临时调试记录和未经验证的推测不写入。
- 更新前先向用户说明拟修改的章节、更新摘要、证据来源和影响范围；如当前请求未明确授权更新 `AGENTS.md`，应在必要时征求用户确认后再修改。
  用户已明确要求更新时，可按已授权范围直接修改；范围、依据或影响仍不明确时再询问。
- 完成后在总结中说明实际更新内容；若本轮没有产生需要长期保留的信息，明确说明无需更新 `AGENTS.md`。

## 项目编码约定

- 遵循 Stepdown Rule / Composed Method：公开函数在上，被调用的下层函数在下；单函数只做一层抽象的事。
- 使用防卫式返回减少嵌套，优先早退。
- 错误一律包装上下文后向上返回，使用 `fmt.Errorf("...: %w", err)`。
- 命名表达意图，不用 `data`、`info`、`mgr` 之类模糊词。
- 只在系统边界校验输入（`app.go`、配置解析），核心逻辑信任已成立的契约。
- 禁止无契约的 fallback/默认值；禁止吞错、伪造成功。

## 错误处理约定

- 供应商不可用、密钥缺失、模型返回错误等，必须显式返回错误并传播到前端。
- 流式过程中的错误通过事件载荷的 `error` 字段暴露，不得静默中断。
- `context.Canceled` 视为用户主动停止，不当作异常。
- 模型流以 `io.EOF` 结束是正常终止，`endOfStream` 会把它折叠为 `nil`；其余读错误必须上报。

## 全局设置（settings 表）约定

- `settings` 是固定键的键值表，包含 `default_approval` / `context_tokens` / `work_dir` /
  `max_iterations` / `retry_max` / `retry_delay_ms` / `command_shell`。
  新增偏好必须同时改 `internal/store` 的键常量与 `store.Settings` 结构体。
- `max_iterations` 控制单轮模型生成次数（1–1000，缺失时用 `config.DefaultMaxIterations`，默认 100）。
  主会话和本轮启动的子代理使用同一设置，各自计数。最终回答占一次，同一批并行工具共用一次生成。
- `command_shell` 存 shell 的**稳定 ID**（不是可执行文件路径），白名单在 `chat.Service.SaveSettings`
  用 `shell.KnownID` 校验：允许任意字符串等于允许拼错后静默回落。
  新增 shell 必须同时改 `internal/shell` 的白名单与前端设置页下拉，否则用户选不到或存不进去。
- `LoadSettings` 对缺失键回落：审批档位用 `config.NormalizeApproval` 得到 `suggest`，
  token 与目录为空串/0；存入的整数解析失败必须报错，**不得静默当成 0**。
- `chat.Service.SaveSettings` 是唯一写入路径，负责校验：非法审批档位、token 越界（0..2_000_000）、
  工作目录必须是存在且真实的绝对目录（相对路径先 `filepath.Abs` 再 `os.Stat`）。
- 工作目录每次装配时由 `workDirWithSource(ctx, sessionID)` 现算，回落顺序
  `sessions.work_dir` → `settings.work_dir` → `config.WorkDir`（`AGENT_WORK_DIR`）；
  **不要**再把结果写回 `cfg.WorkDir`，否则改设置后会与其他路径读到两份不一致的值。
- `chat.RuntimeInfo` 集中计算界面要展示的生效值（工作目录及来源、AGENTS.md 注入与否/路径/字符数、
  压缩阈值），前端不得自行推断；阈值在未显式设置时回落到会话模型的 `context_window`，
  该回落必须发生在 AGENTS.md 检查之前，否则规则文件缺失时界面会错误显示为 0。

## 推理级别约定

- `config.ReasoningLevelsFor(protocol)` 定义协议档位。`chat.ModelReasoningLevels` 用远端模型 ID（不是显示名）复用能力库匹配规则：
  命中预设时按协议顺序取两者交集，不把 `no_think` 映射成 `none`；未命中时保留协议全集。
  空串始终表示跟随默认；预设档位为空或没有交集时只能跟随默认。
- 供应商模型编辑、会话选择器和新会话默认模型统一读取 `ProviderModelView.reasoningLevels`，不得用协议全集替代空数组。
  切换模型时保留兼容档位，否则跟随默认；原配置失效时提示重选，不因查看而改写，也不在保存失败后用空档位重试。
- 保存模型、切换会话、保存或应用新会话默认模型及发送时，后端按当前预设校验显式档位。
  OpenAI Chat 的 `provider.toReasoningEffort` 校验后原样透传，不按厂商映射；供应商返回的错误必须上报，禁止静默降级。
  `persistent` 仅属于 Responses 协议，空闲时需当前模型支持且选中该模式才展示持续推理卡片；运行时以实际回合状态为准。
- 前端展示统一用 `frontend/src/components/labels.ts` 的 `REASONING_LABELS` / `REASONING_HINTS`，
  不得直接渲染裸枚举值。

## 重新生成与内容检索约定

- `chat.Service.Regenerate` 以「最后一条用户消息」为界：先删该用户消息之后的所有消息
  （`store.DeleteMessagesAfter`，含工具结果），再基于剩余历史重跑；删除与重跑同属一轮 run，
  并发保护复用 `beginRun`。
- 重新生成有三条显式拒绝：没有用户消息、最后一条就是用户消息（无可重做输出）、
  该轮已被 L2 摘要覆盖（`summarized_until >= 边界`，原文已不在历史里）。拒绝时**不得删除任何消息**。
- 重新生成会丢弃被删消息携带的 token 用量，累计统计相应回退，这是预期行为。
- `store.SearchMessages` 只检索 `messages.content`，不检索思考过程与工具结果；
  关键词必须经 `escapeLike` 转义 `\` `%` `_`，空关键词直接返回空结果。
- `chat.Service.PlanMarkdownDownload` 生成会话 Markdown（用户/助手正文 + 工具调用与结果代码块，不含思考过程），不在工作区写临时导出文件。
  会话顶部按钮和 `/export` 复用文件下载入口：桌面选目录后保存且不覆盖同名文件，Web 直接下载；无内容时不生成文件。

## 整轮删除约定

- 一轮 = 一条用户消息 + 它之后、下一条用户消息之前的全部助手与工具消息。
  一次带工具的对话会落多行（助手发起调用 → 工具结果 → 助手最终回答），
  **删除单位必须是整轮**，否则界面上表现为「删了回复却还剩一段」。
- `store.DeleteMessage(sessionID, messageID)` 先按目标消息求出轮次边界，
  再在**同一个事务**里删掉区间 `[该轮首条, 下一条用户消息)` 内的全部行（`deleteTurnTx`）：
  - 目标是助手/工具消息 → `start` = 它之前（或就是它）的最后一条用户消息；
  - 目标是用户消息 → `start` 就是它自己的 `seq`（**不得往前找**，上一轮的提问不属于本轮）；
  - `end` = 下一条用户消息的 `seq`，为 0 表示删到末尾。
  - **提问也一起删**：提问和回复同属一轮，只删回复会留下没有回答的提问，
    只删提问会留下无主的回答，两者都会让回放上下文错乱。
- **边界不能用 `seq ± 1` 推导**：`seq` 由 `MAX(seq)+1` 生成，删过消息后必有空洞，
  相邻假设会把上一轮误杀（真实事故：删第二轮时把第一轮一起删了）。
  测试：`TestDeleteMessageHandlesSeqGaps`、`TestDeleteMessageRemovesExactlyOneTurn`。
- `chat.Service.DeleteMessage` 有三条**硬拒绝**，不做兼容处理：
  会话正在跑（并发删会把历史回写与删除搞乱）、消息已被摘要覆盖（原文已不在回放历史里）、
  消息不存在（直接报错，不静默成功）。三条拒绝都复用 `beginRun` 与 `LoadSummary`。
- 删一轮会丢弃它携带的 token 用量，累计统计相应回退，这是预期行为（与重新生成一致）。
- 前端入口：用户消息在 `.msg-user-actions`、助手消息在 `.msg-actions`，
  二次确认后才调 `backend.deleteMessage`，成功后必须 `loadHistory` 重拉，
  不要只在前端数组里移除。
- **一轮只渲染一个助手气泡**：`groupHistory` 用 `bubbleIndex` 把该轮的多个 assistant 段
  合并到同一个 `ChatItem`（正文/思考用空行拼接，工具按 `index` 顺序追加），
  气泡的 `id`/`seq` 始终取该轮**最后一条**消息（它是分支与删除的边界）。
- **工具调用配对一律按 `callId`，不按 `index`**（`ToolCallEvent.CallID` ←
  `compose.GetToolCallID(ctx)`，eino 的 `ToolsNode` 在执行前把它写进 context）。
  `index` 只是 `toolCallTracker` 的**分配顺序**，面板重新挂载后会从 0 重新分配，
  拿它配对会把同一轮画成两个气泡（一个「已中断」、一个「完成」）。
  这条链路四层都要带上：`agent.ToolCallEvent.CallID` → `events.Tool.CallID` →
  `api/events.ts` 的 `ToolPayload.callId` → `ToolCallView.callId`；断一层就退回按 index 猜。
  `TestToolCarriesCallIDFromContext` 用真实 `ToolsNode` 盯住这一段。
- **重挂载只接回执行中的回合**：`ChatPanel` 先读 `sessionRunState()` 再回读历史。
  `SessionRunState` 和 `agent:queued` 的 `running` 包含交接期；`activeUserSeq` 为 0 表示没有执行中的轮首。
  历史返回时按最新事件核对序号，仅当正序号匹配历史末轮（`user` 或 `task`）时，才将 `streamIdRef`
  接回该轮助手气泡，避免后续 delta/tool 另建气泡。`groupHistory` 也只将这一轮未配对的工具标为「运行中」。
  `done.more` 只表示还有排队项，不能延长已完成气泡的生成状态。
- **`loadHistory` 拼接本地流式项时必须按 `id` 去重**：重挂载后流式气泡已挂在真实消息 id 上，
  无脑 `[...loaded, ...inflight]` 会产生两个同 id 条目（React 重复 key，同一轮画两次）。

## 用户消息落库回执

- 发送时只记录本地 `localId`，等待项只在队列中展示。`AppendMessage` 后立即推 `agent:user`，
  携带 `sessionId`、`messageId`、`seq`、`localId`、落库正文和附件元数据（不含 base64）。
  `ChatPanel` 按回执补入用户气泡；编辑或切换会话后不能依赖发送时的旧草稿。
- **`localId` 必须原样回传，配对不得依赖到达顺序**：引导插队（`steer`）会把消息排到队头，
  落库顺序与前端发送顺序不一致；按顺序认领会把真实 `id`/`seq` 贴到错的气泡上。
  入口是 `App.SendTrackedMessage` / `App.SendTrackedQueuedMessage` → `chat.Service.SendTracked`；
  `Send` / `SendQueued` 保留为不带占位 id 的简写；仅旧版缺正文回执回落到草稿配对。
- 不要用「每轮结束后 `loadHistory`」替代该事件：那会打断打字机状态与本轮 `durationMs`。

## 会话视图与消息操作约定

- 消息层操作靠 `frontend/src/components/MessageList.tsx`：每条助手消息尾部固定一行 `.msg-actions`
  （状态徽标 + 用时 + 相对时间 + 复制/原文/好评/差评/重新生成/分支）。
  用户和助手的「原文」与复制共用正文，弹窗仅按纯文本显示。
  操作条默认 `opacity: 0.6`，悬停整条消息才满不透明度，长会话不能被按钮塞满。
- 消息评价落 `messages.feedback`（`good` / `bad` / 空串），空串表示撤销评价；
  写入走 `store.SetMessageFeedback`，非白名单值直接报错，不得静默写入。
  前端提交失败时**必须把界面状态改回原值**，不能留假的已评价状态。
- 分支会话走 `store.BranchSession`：复制源会话 `seq <= untilSeq` 的消息到新会话，
  **消息 ID 重新生成、seq 从 1 紧密重排**，`feedback` 与 `tool_calls` 原样保留；
  provider/model/reasoning/approval 从源会话继承，标题由 `chat.branchTitle` 生成（≤ 24 字符 + ` · 分支`）。
  只允许在最后一轮上分支：中间轮分支出来的会话缺后续上下文，前端要禁用并给出原因。
- **分支后必须重拉会话列表**：`BranchSession` 只在库里新建会话，
  `App.handleSelectSession` 要调 `refreshSessions()` 后再 `setActiveId`，
  否则侧栏 `sessions` 里没有这个新会话，要等下一次别的操作（如删会话）才偕出来。
  刷新后列表里仍找不到目标 id 时明确提示，不假裝切换成功。
- `ChatItem.seq` 是分支边界与落库状态的唯一依据：0 表示尚未落库（流式占位），不可分支。
  给 `ChatItem` 增加字段时必须同步 `groupHistory` 与流式占位的三处构造（`ensureStreamId` / done / error / user）。
- 轮次状态由 `turnStatus()` 从三项派生：`error` 优先，其次 `stopped`，否则 `completed`；
  停止是用户主动行为，**不得置成 error**，两者在界面上必须能区分。
- **「已停止」必须随消息落库**（`messages.stopped`），不能只靠内存标记或 done 事件：
  两者都活不过面板重挂载——切走再切回，回合登记已消失，界面就把被停的回合显示成「完成」。
  写入口是 `flushAssistant(..., stopped)`，读入口是 `groupHistory` 里的 `msg.stopped`；
  取停止标记的时机必须**早于落库**（`takeStopped` 在 `flushAssistant` 之前调）。
- **不造「本轮没有文本输出」这类假消息**：它 id 是 `done-<时间戳>`、`seq` 为 0，从不落库，
  切会话必然消失，用户看到的就是「同一次停止，切回来少了一张卡」。
  轮次状态（已停止）与工具卡片已足以表达，不需要内存层的占位消息。
- `chat-head` 的 `对话 / 轨迹` 用 antd `Segmented` 切换。轨迹是**独立滚动区**（`.trace-pane` + `.trace-scroll`），
  不复用 `.thread`，否则会和「回到底部」的 `pinned` 跟随逻辑互相干扰。
- 轮次跳转用 `data-index` 锚点 + 容器自身 `scrollTop` 定位，**不能用 `scrollIntoView`**（会连带滚动文档层）。

### 消息区布局约束

- **工具输出里的 JSON 必须重新缩进后展示**（`types/chat.ts` 的 `prettyToolContent` →
  `ToolCard` 的 `<pre className="tool-output">`）：`glob` / `grep` 的输出是单行结构化 JSON，
  不缩进就折成一屏乱麻，看不出哪些字段是命中行。`prettyToolContent` 只做缩进：
  以 `{` / `[` 开头且能 `JSON.parse` 才重排，其余（纯文本、diff、报错文案）一律原样返回——
  解析失败不得丢内容，也不得把非 JSON 强行包一层。
  折叠行的参数摘要（`summarizeToolArguments`）把 `pattern` 提到 `path` 之前：
  glob/grep 的核心信息是「搜什么」，只显示 path 会看起来像在搜整个目录。

- **Markdown 里的图片必须回读成 data URL**（`components/MarkdownImage.tsx` → `readWorkspaceBinary`）。
  模型写的 `![x](preview.png)` 是工作区相对路径，交给浏览器会拿 WebView 的 base URL 去解析，
  必然 404。这正是「图片显示不出来」的根因，不要改回直接 `<img src={src}>`。
  外链（`http(s)` / `data:` / `blob:`）直接可用；回读失败必须显式提示路径，不留空白破图。
- **`MarkdownImage` 用 antd `<Image>` 的 `preview`**，与用户发送附件（`MessageAttachments`）
  **完全同一个组件**：缩放/旋转/遮罩行为一致，且点击**就地放大而不开浏览器窗口**。
  尺寸固定 **240×160**（`THUMB_WIDTH/HEIGHT`，与 CSS `.md-media` 一致）：不固定时解码前后
  尺寸变化会重排，流式输出期间表现为持续跳动。antd 会把 `className` 透传到内部
  `img.ant-image-img`，**不存在 `.ant-image` 包裹层**——断言要找类名，不是找包裹元素。
- **图片必须带模块级缓存**（`dataURLCache` / `failureCache`，键 `会话id + 路径`，上限 40）：
  流式输出时正文每 16ms 重渲染，节点反复卸载重挂，每次重挂都重跑一次 `readWorkspaceBinary`
  ——图片于是不断从「有」变成「载入中」再变回来，滚动时尤其明显。失败结果也要缓存，
  否则同一个不存在的路径每次滚动都重试一遍。**不要加 `loading="lazy"`**。
- **`urlTransform` 必须自己写**（`Markdown.tsx`）：react-markdown 默认的 `defaultUrlTransform`
  按「第一个冒号前的东西」判协议，盘符 `D` 被当成未知协议 → **盘符绝对路径全被清空**，
  表现为「部分图片/链接能开、部分点不开」。自定义版本只拦 `javascript:` / `vbscript:`，
  其余原样放行，交 `parseMarkdownTarget` 分流。
- **Markdown 链接分三路**（`Markdown.tsx` 的 `a` 渲染器）：
  外链与 `#锚点` 交给浏览器（`target="_blank"`）；
  本地路径必须 `preventDefault()` 后走 `onOpenPath` 开预览，
  **绝不能让 WebView 自己导航**（那会把整个应用页面换掉）。
  空 `children`（`[](地址)`）必须回落成地址本身，否则链接零宽、看不见也点不到。
- 行内代码里的路径引用（`.md-path-ref`）是另一条入口：`looksLikePath` 只认「像工作区相对路径」的形状，
  遇到含空白/引号、URL 或纯单词一律不标记为可点击——
  标成可点击却打不开比不可点击更让人困惑。
- `Markdown` 的 `sessionId` 是图片与路径待能读文件的前提；新增渲染点（轨迹面板等）
  如果没传它，本地路径只能退化为不可用占位。
- `.thread-inner` **必须显式 `width: 100%`**：`.thread` 是列向 flex，交叉轴上的 `margin: 0 auto`
  会让子项放弃 stretch、退化为 fit-content，`max-width` 只在内容够长时才生效。
  少这一条时，短消息（如只发一个「1」）会把整列压到几十像素，气泡与操作条被逐字挤成竖排。
  这类问题 `getComputedStyle` 查不出来，只能用 `getBoundingClientRect().width` 或截图核对。
- 对话列宽度统一走 `--thread-width` / `--thread-bubble` 两个变量（消息流、待办、输入区、状态条共用），
  并用 `@media (min-width: 1280 / 1600 / 1920)` 阶梯放宽。固定 820px 会让最大化窗口两侧各空出两百多像素；
  四处各写一份 `max-width` 则会让放宽时只有一部分跟着变、左右对不齐。新增同宽区块必须复用变量。
- 气泡宽度用 `max-width: var(--thread-bubble)`（内部是 `min(百分比, 绝对上限)`），不要只写百分比：
  百分比在塌缩容器里会一起失效；纯绝对像素则会在容器放宽后仍然卡住右边界。
- 助手消息的各段（思考 / 工具卡 / 正文 / 错误 / 操作条）间距统一走 `.msg-assistant` 的 `row-gap`，
  工具卡容器用 `.msg-tools`，不要用行内 `style`——行内样式会让间距无法统一调整。
- 角色行的元信息（轮次 / 工具次数 / token）用 `.msg-turn + .msg-turn::before` 生成中点，
  中点作为子元素参与 `gap` 计算；用 `margin-right` 会和父级 `gap` 叠加，形成不对称空白。
- 工具卡状态靠左侧 2px 色条（`border-left-color`）区分，比满框彩色边框克制；
  成排工具卡不用逐个读徽标即可分辨状态。
- **抽屉类组件必须自带全套样式**：`QueueDrawer` / `AskDrawer` / `ApprovalDrawer`
  三者结构同构（`.xxx-drawer` / `-head` / `-list`），换 class 名前缀时样式要一并搬。
  曾经 `ApprovalDrawer` 从 queue 复制过来却沿用了新前缀，CSS 里没有任何匹配规则，
  `<button>` 退回浏览器默认（白底黑字灰边、内容挤成两行），看起来像“错位的一块白”。
  **新增抽屉时先确认 `index.css` 里有对应规则**，而不是靠眼睛判断“好像是默认样式”。
- 抽屉内卡片要清零自带外边距（`.approval-drawer-list .approval-inline { margin: 0 }`），
  间距统一由抽屉列表的 `gap` 给；否则内层 `margin: 0 16px` 会与外层 padding 叠加。
- 预览层的 `toolbarRender` **必须自己包一层横向容器**：antd 的
  `.ant-image-preview-footer` 是 `flex-direction: column`，
  多返回的兄弟节点会被排到下一行（表现为“工具栏下面孤零零多了一个图标”）。
  同理必须原样透传 `originalNode`，否则放大/旋转整排工具全丢。
  验证时用 `getBoundingClientRect().y` 对比自己按钮与 `.ant-image-preview-operations` 的 y。
- **抽屉在 `.main-pane` 里的 `flex` 必须显式写**：父级是 `overflow: hidden` 的纵向 flex，
  消息区（`.thread`，`flex: 1`）会尽取高度。不写 `flex` 的抽屉在空间紧张时
  会被压成 2px（相当于不存在）；写成可收缩（`1 1 auto`）又会在多层抽屉叠加时被挤飞。
  正确做法：抽屉 `flex: none` + `max-height` + 内层列表 `flex: 1 1 auto; min-height: 0; overflow-y: auto`。
  核对时不能只看「元素存在」，要量 `getBoundingClientRect().top/bottom` 是否完整落在
  `window.innerHeight` 内——`RetryDrawer` 就曾因为漏写 `flex` 被压成 2px。
- **右栏的长列表走「固定高度 + 内部滚动」，不扩张整栏**：
  `.context-approvals`（132px）/ `.session-config-agents`（176px）/ `.bg-tasks`（168px）
  各自 `max-height` + `overflow-y: auto` + `overscroll-behavior: contain` + `min-height: 0`。
  不限制时条目一多把右栏撑长，工作目录/待办会被顶出视野。

## 排队、引导与挂起交互

- **普通 Enter 忙时排队，⌘/Ctrl+Enter 忙时直接引导**，空闲时都立即发送。引导一次提交，
  原生工具授权快照随消息保留。已有等待项仍可点「引导」调用 `SteerQueuedMessage`。
  两种引导都在同一把锁内先插到队首并标记当前回合停止，再解锁取消该回合。
- **队列快照必须随事件推全量**：`events.Queued.Items` 带内容与 `localId`，
  前端才能渲染可展开的排队列表（只给 `pending` 数字无法渲染）。
  队列是内存态，切走再切回会丢，因此 `App.SessionRunState` 也返回 `queued`。
- **后台任务通知与用户消息共用 `enqueueOrClaim` / `finishRun`**：空闲立即启动模型，忙时按入队顺序交接，
  不打断当前回合，不把通知插入尚未配对的工具记录中。每条通知独立触发一轮，计入 `done.more`。
  `agent:queued` 与 `SessionRunState` 的 `tasks` 只传待处理元数据，消息流先显示「等待处理」；
  轮到它时落库，发 `agent:task` 并刷新快照。通知不是可编辑草稿，不计入 `pending` / `items` / `queued`。
  重做会复用轮首 ID；历史裁剪成功后按执行版本作废该轮已排队和晚到的旧结果，其他轮次与用户草稿保持原顺序。
  单独取消前台子代理时终止该调用，不通知主模型；等待超时或停止父轮时仍转后台。
  守护测试：`TestBackgroundCommandNotifiesBusySession`、`TestSubagentNotificationHandoff`、
  `TestTaskNotificationsAndQueuedMessagesShareOneSlot`、`TestTaskNoticeIsIndependentTurn`。
- **执行顺序以队列快照为准**：普通消息追加，`MoveQueuedMessage` 按 `localId` 上下交换一位，
  不打断当前回合，不按 `CreatedAt` 或会话 `updated_at` 再次排序。
- **回合收尾的唯一入口是 `finishRun`**：在锁内释放执行槽、取队头并登记下一轮。
  任何占用回合锁的操作（发送、重新生成、**手动压缩**）结束时都必须走它；
  只调 `releaseRun`（只删登记、不取队头）会让排队消息永久滞留——
  这正是「压缩期间发的消息，压缩完就消失」的根因（回归测试 `TestFinishRunDrainsQueueAfterCompact`）。
- **并发限制按会话隔离**：`sessions` / `queue` 都以 `sessionID` 为键，没有全局信号量。
  不同会话必须能并行（`TestSessionsRunInParallel`）；把限制做成全局会让 B 会话莫名等待 A 会话。
- **`events.Done.More` 表示队列里还有下一轮**：被引导打断的回合会发一个 `done`，
  前端若按「整段结束」结算（标完成、清 `streamId`、`setRunning(false)`），
  用户会看到「先完成了，然后又冒出回复」。`more` 为真时只结算气泡、保持执行态。
- **提问用抽屉而非单槽 state**：模型可以在一轮里多次 `ask_user`，
  `ChatPanel.asks` 是数组（`AskDrawer` 负责渲染），答完一个少一个。
  单槽会被后到的覆盖，前一个 `ask_user` 永远收不到回答、整轮卡死。
- **挂起交互必须可查询**：`App.PendingInteractions` → `chat.Service.PendingInteractions`
  汇总 `approver.pendingApprovals` 与 `asker.list`。
  前端 `ChatPanel` 挂载时回填，否则「切走再切回，审批/提问卡片消失而回合仍在阻塞」。
- **挂起交互的列表顺序要稳定**：`asker` 用 `nextSeq` 记录创建序（map 遍历无序），
  `pendingApprovals` 按请求 id 排序输出。
- **点停止必须同时清空前端挂起卡片**（`handleStop` 里 `setApprovals([])` / `setAsks([])`）：
  后端停止会释放挂起的审批/提问（`defer delete`），但前端那几张卡只活在本地 state，
  不主动清就会留下一张无法推进的卡：点下去只会拿「审批已经失效」，而回合又不会再跑。
  清空要放在 `backend.stopMessage` **之前**：用户的意图不应因为 RPC 失败而留在旧画面上。
- 审批/提问的失效错误必须是中文可操作文案（「这次审批已经失效了（本轮可能已被停止或已结束），请刷新后重试」），
  不能用 `chat: approval request %q not found` 这种内部诊断口吻——它直接进 UI。
- **队列里每一条（含队头）都是等待态**，都可以取消与编辑。
  正在执行的那条**不住在队列里**：`finishRun` 用 `queue[0]` 取走它后才 `persistAndStart`，
  而 `emitQueue` / `QueuedMessages` 遍历的是剩下的 `s.queue[sessionID]`。
  `events.QueuedItem.Running` 从未被赋过 true，是死字段，新逻辑不得依赖它。
  （曾把 `index==0` 当成「正在执行」而拒给取消按钮，是错的，已改回。）
- **取消**：`chat.Service.CancelQueued`（→ `App.CancelQueuedMessage`）按 `localId` 删掉那一条，
  删完必须 `emitQueue` 重推快照（队列是纯内存态，不同步会留着已删条目）。
- **编辑是原地替换，不是删了重发**：`chat.Service.EditQueued`（→ `App.EditQueuedMessage`）
  只换 `Content` 与 `Files`，`LocalID` / `CreatedAt` / `Steer` 全部保留——
  保留原来的队列位置和本轮原生工具授权快照。
  附件是**整组替换**而非增量合并：用户删掉的图不能因「后端没收到删除信号」而复活。
  与首次发送一样，正文和附件至少提供一项。入队、引导和编辑都要先用 `attachments.Validate` 校验编码、非空和单文件大小，
  校验失败不得改队列或打断当前回合。
- **附件分两档传输，不要合成一档**：
  - 列表快照（`events.Queued.Items` 与 `QueuedMessages`）只带元数据（name / mimeType / bytes）；
  - 点「编辑」时走 `App.QueuedMessageDetail` 按需取带 `dataUrl` 的完整内容。
  队列每次变化都推全量快照，一张 8MB 图 base64 后近 11MB，带上去会把桥撑垮。
  `QueuedMessages` 与 `emitQueue` 是两份实现，**改一处必须同步另一处**
  （手上踩过：只改了 emitQueue，切会话后列表就没附件了）。
- `ChatPanel` 与 `QueuedEditor` 共用 `useAttachmentInput` 和 `AttachmentDraft`，支持选择或混合粘贴图片、音频、视频和普通文件。
  附件仍在读取时提示并阻止提交；切换草稿或卸载后，旧回调不得把附件追加到新草稿。
- **排队项的附件默认收起**：`QueueDrawer` 只显示「附件 N」汇总行（`.queue-files-toggle`），
  点击才展开 `.queue-files`。展开状态是**纯前端**的（`Record<localId, boolean>`），
  不往后端或快照里放：它只是显示偏好。附件平铺时会把抽屉撑得很长，正文反而看不见。

## 请求重试

- 重试包在**模型外层**（`provider.WithRetry` 装饰 `ToolCallingChatModel`），不进 provider 内部：
  需要重试的单位是「一次模型请求」，Agent 与工具链不应当知道自己拿到的是不是重试过的模型。
- `WithTools` 必须**重新包一层**再返回：底层返回的是新实例，直接透传会丢掉重试能力，
  而 Agent 每轮都会走 `WithTools`，丢了就等于重试完全不生效（`TestWithRetryKeepsDecoratorAfterWithTools`）。
- **所有错误都重试**（用户明确要求，含 401/4xx）：不自作主张按错误类型过滤。
  唯一例外是 `context.Canceled`：用户点了停止就该立即退出，重试会违抗这个意图。
- 建连、首包和纯文本或推理流的中途错误共用一次请求的重试预算。重试前撤回本次对话预览，摘要只保留计数。
  工具调用或其他不可重放的内容一旦移交给上层就停止重试，避免重复执行。取消或超时立即结束等待。
- 参数全局设置（`retry_max` / `retry_delay_ms`），不提供会话级覆盖。
  旧库缺这两个键时保留默认值（3 次 / 1000ms），**不能回落成 0**——那等于默默关掉重试。
- 抽屉语义是「当前这一轮」：`agent:retry` 逐次累加，`agent:retry-ok` 清空。
  成功后必须销毁，下一轮重试重新出现且**只含新异常**；否则用户会拿旧错误当现错误。
- 抽屉位置紧贴输入区上方（不是消息流末尾）：消息很长时末尾在视野外，看不到重试。

## 审批与 composer 约定

- 待裁决时审批卡 `.approval-inline` **替换 composer 区域**（`InlineApproval`），不再是模态弹窗；
  原 `ApprovalDialog.tsx` 已删除。理由是弹窗遮挡上下文，用户无法边看历史边判断工具参数。
- 内联审批的三个动作：`本会话总是允许` / `拒绝`（首次点击展开理由框、再点确认提交）/ `允许一次`。
  拒绝理由作为工具结果回传模型，语义与审批后端约定一致。
- composer 支持 `/` 命令与 `@` 文件补全（`ComposerCompletion` + `detectCompletion`）：
  只识别「触发符在行首或空白之后」，`a/b` 这类路径片段不弹菜单；关键词含空白即视为命令已输入完。
- `/` 命令替换文本后立即从输入框移除命令本身（命令不是发给模型的内容）；
  `@` 文件插入 `@相对路径`，目录以 `/` 结尾以便继续补全下一级。
- 斜杠命令的触发词与文案在 `ComposerCompletion.tsx` 的 `SLASH_COMMANDS`；新增命令必须同时补 `handlePickSlash` 的分支，
  否则点了没反应。菜单按 `group`（`切换` / `动作`）分段渲染为 `.composer-cmd-section`，
  方向键的选中下标必须跨分组连续（`slashGroups` 保留原始 `index`），不能按分段各自归零。
- 补全弹层用绝对定位贴在输入区上方，因此 `.composer-wrap` 必须是定位上下文（`position: relative`）；
  漏掉这一条弹层会被推到视口外，DOM 存在但看不见（`getComputedStyle` 无法发现，只能靠截图核对）。

## 新建会话的默认模型

- 入口只在「设置」，位于默认审批档位上方。使用 SQLite `settings` 键 `default_session_model`，独立保存模型 ID 与可选推理档位；供应商由模型归属确定。
- 普通新建会话读取偏好并保存自己的供应商、模型与推理档位。清空偏好回到原有的首个可用模型；空推理档位跟随模型设置。已有会话及从历史创建的分支不受影响。
- 保存和新建会话均校验模型归属及显式推理档位。已配置的模型或档位失效时，提示用户在设置里重新选择，不静默换模型。

## 版本控制信息

- 当前分支号由 `git branch --show-current` 提供，不能从已有产物目录、文件名或环境变量推断版本。
- 用户身份与编码习惯：未确认。

## 桌面宿主：无控制台、图标与托盘

构建与产物

- 发布包通过 `bash build/package.sh [all|desktop|web]` 生成；脚本当前没有可执行权限，直接运行 `./build/package.sh` 会返回 `Permission denied`。
  要替换已有版本目录时，显式设置 `OVERWRITE_RELEASE=1`，例如 `OVERWRITE_RELEASE=1 bash build/package.sh all`。
- 交付产物用 `go build -tags "desktop,production" -ldflags "-H windowsgui" -o lathe.exe .` 生成。
  `-H windowsgui` 决定 PE 头的 subsystem（实测为 `2`）：去掉它启动会带黑框并弹 production 提示。
- 裸 `go build` 出的 exe 启动即弹 production 提示，不能当交付物。
- 交叉编译验证用 `$env:GOOS='darwin'; go build ./...`（PowerShell 下 `GOOS=xx go build` 不成立）；
  `tray_other.go` 与 `internal/winproc/winproc_other.go` 保证非 Windows 平台无需额外工具链。

子进程不得弹控制台

- 宿主是无控制台 GUI 程序后，启动 `powershell` 这类控制台程序会被系统新建黑窗口，
  每次工具调用闪一下。所有子进程启动点都必须调 `internal/winproc.Hide(cmd)`：
  目前是 `tools.runShell`、`process.Manager.Start`、`mcps.Registry.connect`，**新增启动点必须一并加**。
- 用 `CREATE_NO_WINDOW` + `HideWindow` 而不是 `DETACHED_PROCESS`：前者保留不可见控制台，stdout 管道照常工作。

图标与资源段（`.syso`）

- 图标、版本信息与 manifest 由 `go run build/winres/main.go` 生成，产出三份同源文件：
  `build/appicon.png`、`build/windows/icon.ico`、`rsrc_windows_amd64.syso`。禁止手工编辑这三个文件。
- **组图标 ID 必须是 3**（即 `winres.RT_ICON`）。Wails 建主窗口时调
  `LoadIconWithResourceID(instance, winc.AppIconID)`，而 `AppIconID` 写死为 3；
  换成 ID 1 会出现「托盘有图标、标题栏与任务栏空白」。
- `.syso` 里的 manifest 声明 `DPIAwareness: DPIPerMonitorV2`。已验证它不会让 Wails 的
  `applicationInit()`（`SetProcessDPIAware`）失败——该调用返回 1，启动正常。
- `.syso` 会强制走外部链接；若链接报 `some input objects have an unrecognized file format`
  或要求 `gcc`，先查根目录有没有残留的垃圾 `.syso`（`go list -f '{{.SysoFiles}}' .` 可列出实际生效的文件）。

窗口生命周期：关闭即隐藏，托盘才退出

- `tray_windows.go` 的 `tray` 实现：`OnBeforeClose` 返回 true 拦下关闭并调 `WindowHide`，
  `ShouldHideOnClose()` 是**纯判定**，与副作用分开——`runtime.WindowHide` 收到非 Wails 生命周期位
  上下又会 `log.Fatalf` 杀进程，因此判定必须能单独测试（见 `tray_test.go`）。
- 真正退出只有一条路：托盘菜单「退出」→ `beginQuit()` 置 `quitting` → `runtime.Quit`。
  **不得改用 `os.Exit`**：那会跳过 `OnShutdown` 里的 `store.Close()`，SQLite 的 WAL 不会合并。
  已验证的証据：退出前 `agent.db` 4096 字节且有 140KB `-wal`，托盘退出后 `agent.db` 变 94208 字节、`-wal`/`-shm` 消失。
- 托盘左键点图标回窗口（`SetOnTapped` → `WindowShow` + `WindowUnminimise`）；
  右键弹菜单（不设 `SetOnSecondaryTapped`，交给 systray 自己弹）。
- 托盘在独立 goroutine 里跑：`systray.Run` 阻塞在自己的消息循环上，放 `OnStartup` 里同步调会卡死 Wails。
  **那个 goroutine 必须自己 `runtime.LockOSThread()`**（包 `init()` 里锁的是导入它的主线程，不覆盖新 goroutine）：
  systray 在自己内部创建 Win32 窗口，而窗口消息队列属于创建它的 OS 线程；goroutine 被调度到别的线程后
  `GetMessage` 就在没有该窗口队列的线程上阻塞，表现正是「托盘图标在、点不开菜单、只能任务管理器杀进程」，
  而且时好时坏。不要 Unlock：消息循环活到进程结束。
- **界面也必须有一个退出入口**（设置页「退出应用」卡 → `App.Quit`）：
  Windows 会把托盘图标收进溢出浮层、用户也可能把图标拖掉，那时关闭按钮只会隐藏窗口，
  界面上再无退出路径。`App.Quit` 调宿主注册的 `SetQuitHandler`（Windows 就是 `tray.quit`），
  **不得直接调 `runtime.Quit`**：那会绕过 `beginQuit`，`OnBeforeClose` 把退出拦成隐藏，进程反而退不掉。
- `tray_other.go` 在非 Windows 平台是空实现（`OnBeforeClose` 恒 false），保持「关闭即退出」原行为。
  这是有意为之：systray 在 macOS 依赖 cgo/Obj-C、在 Linux 依赖 D-Bus，挂上会让交叉编译变复杂。

## 已验证的环境事实

- 托盘右键菜单在本机（Edge 158 同机 Win11）实测**是正常的**：向 `SystrayClass` 发 `WM_USER+1` +
  `WM_RBUTTONUP` 后出现 `#32768` + `SysShadow`，弹窗 150×57、3 个菜单项，窗口隐藏态下同样正常；
  `WM_COMMAND(id=3)` 能把进程退掉。也就是说 `tray_windows.go` 的菜单装配本身没有错，
  用户报的「没菜单 / 退不掉」更可能是图标不可见（溢出浮层）或消息循环线程迁移，因此两路都补了入口。
- `fyne.io/systray v1.12.2` 的 `wndProc` 在 `WM_RBUTTONUP` 走 `showMenu()`（`TrackPopupMenu(t.menus[0])`），
  `WM_COMMAND` 派发菜单项；包 `init()` 的 `LockOSThread` 只锁导入它的 goroutine，
  **不覆盖调用方另起的 goroutine**。
- 项目已改名为 Lathe：module 为 `lathe`，`config.AppName = "Lathe"`，数据目录 `%APPDATA%\Lathe`，
  `wails.json` 的 `name`/`outputfilename` 均为 `lathe`，产物为 `lathe.exe`（旧 `new-agent.exe` 已作废）。
- `eino` 的 `summarization.TranscriptFilePath` **只把路径写入摘要文本**，框架不会自动写 transcript 文件；需要宿主自己落盘。
- `github.com/bytedance/sonic`（eino 依赖）在 Go 1.27 下会打印 WARNING 并回退到 `encoding/json`，属已知噪音，不影响功能。
- Wails 应用在 `CGO_ENABLED=0` 下可编译并启动；启动时会在 `AGENT_DATA_DIR` 下创建 `agent.db`（含 `-shm`/`-wal`）。
- 托盘已实机验证：进程内存在 `SystrayClass` 窗口；发 `WM_CLOSE` 给 `wailsWindow` 后窗口隐藏、进程存活；
  向 `SystrayClass` 发 `WM_USER+1`（`WM_LBUTTONUP`）可把窗口重新显示出来。
- `model.Option` 是结构体而非接口，表示「未指定」只能用 `*model.Option` 返回 `nil` 表达。
- `summarization.Config.Callback` 签名是 `func(ctx, before, after adk.ChatModelAgentState) error`，
  摘要消息追加在 `after.Messages` 末尾。
- `compose.GetToolCallID(ctx)` 在真实 `ToolsNode` 调用中是有效的（`TestReadMediaRecordsUnderRealCallID`）：
  这是「工具登记内容 → 中间件按 id 注入」链路的唯一依据，不能改成轮内序号。
- eino 的 OpenAI 适配器（`eino-ext/libs/acl/openai@v0.1.17`）允许 `role: tool` 带 `UserInputMultiContent`，
  但同一条消息同时有 `Content` 与 `content` 数组会返回 `ErrContentFieldsMisused`；
  因此注入时必须清空 `Content`。
- 正确构建后实测窗口标题为 `Lathe`，stderr 出现 `[WebView2] Environment created successfully`。
- MCP stdio 子进程已实测跑通：`internal/mcps/testdata/mini-server.cjs` 是一个零依赖的最小 MCP 服务器，
  `internal/mcps/registry_test.go` 用真实 node 子进程验证「拉起 → 握手 → tools/list → tools/call → 关闭」，
  并验证一台坏服务器不会拖垮同目录的好服务器。无 node 时该用例 skip（不谎报验证过）。
  注意 `go-sdk` 的 `mcp.CommandTransport` 会把子进程挂在传入的 context 上：
  子进程必须挂连接自己的 context，不能挂握手 context。

## 当前无法确认的事项

- 目标平台矩阵：**已明确为 Windows / macOS / Linux 三平台**，但 Linux 与 macOS 只到「编译通过」，
  未实机运行（包括树杀、shell 选择、托盘、桌面宿主）。
- 真实多模态请求尚未跑通（无 API Key）：中间件注入与 `read_img` 目前只有单测覆盖。
  工作区读取（`WorkspaceReader`）也只有 fake 实现覆盖，未在真实会话里实机调用过。
- 行锚定契约（`internal/tools/hashline`）的**单测与跨包集成测试全绿**，也在临时脚本里
  手工验过「read 拿 tag → edit 按 `PUT N.=M:` 改 → 文件内容与回传 tag 都正确」，
  但**尚未在真实 WebView2 窗口里用离线 Mock 跑一轮完整的 read→edit 对话**，
  也未在真实供应商下跑过（无 API Key）。工具卡的 `edit` ops 摘要在真实界面上的观感同样未核。
- 命令树杀只在 **Windows** 上实测过（`TestBashKillsProcessTreeOnTimeout` 的 Job Object 路径）；
  Unix 的 `Setpgid` + `Kill(-pgid)` 无运行证据。
- git-bash 与 cmd 两种方言只验证了 `BuildInvocation` 的参数形状，未实机执行过命令。
- MCP 的 Streamable HTTP 传输未做真实服务器验证（只验证了 stdio）。
- 界面上的 MCP / Skills 管理面板与项目抽屉尚未在 WebView2 窗口里做操作验证
  （视觉核对走的是 `frontend/dist` + 浏览器桩 + 无头 Edge 截图）。
- **所有 Markdown / 预览 / 高亮 / 待办面板的视觉核对均走无头 Edge + 桩数据**（`frontend/dist` +
  `.tmp-preview/stub.js`），未在真实 WebView2 窗口手工点过：
  包括图片缩略图（240×160）、antd 预览层、空文字链接、网络媒体提示、
  预览行号列与逐行高亮、文件抽屉高亮、待办三层摺叠。
- **行号跳转只在 40 行桩文件上验过**；长行折行的真实长文件未核（行高估算已改真实 DOM，
  但未在超长行上验证观感）。
- **SQLite 锁只在单测的最小形状（一读一写两连接）验过**：真实触发路径
  （一轮落库 + 同时删消息）未在 WebView2 里实测；`busy_timeout` 提到 10s 是否在所有
  场景够用也未实测（极端并发下界面最长静默等待 10 秒）。
- **清空会话清待办的链路只验了后端**（3 项 `internal/chat` 测试）；前端“点确认框后待办面板
  消失”未走无头核对。
- 批量导入的「选目录」按钮调 `runtime.OpenDirectoryDialog`，该对话框的实机行为未验证。
- 版本控制身份与用户编码习惯。
- Windows 以外的托盘行为未验证（非 Windows 平台走 `tray_other.go` 空实现，仅验证了可交叉编译）。
- 真实 `powershell` 工具调用在 `-H windowsgui` 下是否还会闪黑框，未实机观察（只有构建与静态证据）。
