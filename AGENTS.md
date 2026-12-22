# AGENTS.md

## 项目

Lathe 是 Go + SQLite + Vite/React/Ant Design + Wails v2 桌面 AI Agent；也提供独立 Web 版。Agent 使用 `cloudwego/eino` ADK，供应商适配器来自 `eino-ext`。

- 主要边界：`app.go` 是 Wails API 适配层；`internal/chat` 编排用例；`agent` 装配模型/工具/中间件；`provider` 处理模型协议；`store` 负责 SQLite；`events` 定义前端事件；`frontend/src/api` 维护前端绑定与事件契约。
- 依赖单向向下：`store` 不依赖 eino，`agent` 不操作 SQLite，前端不接触 Go/eino 类型。业务逻辑不要塞进 `app.go` 或装配层。
- SQLite 使用纯 Go `modernc.org/sqlite`（驱动名 `sqlite`）；Windows 桌面与 Web 发行构建用 `CGO_ENABLED=0`，禁止引入 CGO SQLite 驱动。macOS 桌面为原生 Cocoa/WebKit 启用 CGO。
- 不做数据库重建迁移；旧库只增量补列。数据库结构变化须更新初始化逻辑并测试旧库增量补列。

## 修改与验证

- 先读目标实现与测试。公开函数放在其调用的辅助函数之前，单函数只负责一层抽象；优先早退和清晰命名。在边界校验输入，错误用 `%w` 包装，不吞错、不伪造成功或无依据地回退。
- chat 业务错误用可操作的中文；store/agent/provider 保留内部诊断。前端统一经 `frontend/src/lib/errors.ts`：`message.error` 用 `actionError`，拦截提示用 `humanizeError`。流结束的 `io.EOF` 正常，其余流错误上报，用户主动停止不记为失败。
- 先构建前端（Go 会嵌入 `frontend/dist`），再编译或测试 Go。改动后至少验证目标包编译；涉及持久化再跑 store 与相关 chat 测试。常用命令：

```powershell
npm --prefix frontend ci
npm --prefix frontend run build
$env:CGO_ENABLED='0'; go test ./internal/...; go test .; go test -tags 'web,production' .
cd frontend; npm run test:e2e -- --reporter=line
```

- Playwright（`frontend/e2e`）用真实 React 页面、假 Wails/Web 绑定和隔离夹具；不接真实后端、供应商或用户数据。测试须独立可并行，校验真实入口、用户可见结果与绑定参数；布局设定视口并测量 DOM 边界和溢出。可用 `PLAYWRIGHT_CHROMIUM_EXECUTABLE` 指定浏览器；不提交报告与截图。手动 headless 验收只清理自身 profile/PID。
- 真链路冒烟用独立 `AGENT_DATA_DIR` 和离线 `mock`，区分交叉编译、假绑定测试和目标系统实机验证。

## Agent、存储与事件

- Eino 固定使用项目依赖版本。Agent 通过 `adk.NewChatModelAgent` 构建；中间件仅从本项目 `agent.Options.Middlewares` 依序加入 `Handlers`，不得用已废弃的 `adk.AgentConfig.Middlewares`。摘要中间件在模态注入中间件外层，先压缩再注入。
- 事件源是 `internal/events`，须同步 `frontend/src/api/events.ts`；Wails 签名须同步 `frontend/src/api/backend.ts` 的声明和 `backend` 对象，Web 仅通过 `web_rpc.go` 白名单暴露适用方法，禁止把桌面专属接口直接开放给 Web。事件回调依赖保持稳定，避免重复订阅。
- `agent:user` 在落库后原样回传 `localId` 及真实 `messageId`、`seq`、正文和附件元数据；不得按到达顺序认领草稿。`agent:done` 要回传真实消息 ID/seq，不用流式占位。工具按 `callId` 配对，不按 `index`。
- `task` 和 `user` 都是轮首，分页、分支、删除、压缩、重做与 UI 分组须同时识别。`agent:task` 按发起会话和轮首消息 ID 路由，作废的来源不再投递；不认领草稿。任务结果按纯文本显示，任务终态与助手回复终态独立。
- 每次模型回复须先合并流式片段再写一行，流结束立即 flush，不能等到审批后；工具结果也合并并在对应 `tool_calls` 之后成对落库。写入成功前保留待 flush 内容；用 `context.WithoutCancel` 写库，整轮停止时持久化或回填停止标记。
- SQLite 保持 WAL、busy timeout 和 `_txlock=immediate`；不可加入 deferred 事务来处理先读后写。事务边界内保持写入原子性。
- `ClearMessages` 清消息、摘要、摘要边界、上下文计数和内存待办，保留会话设置与审批审计。`DeleteSession` 还清会话、审批、子代理和对应内存状态。两者拒绝运行中的会话，统一用 `clearTodos`；不回收附件文件。
- 摘要只覆盖已结束轮次，文本与边界同事务落库后才生效；修复旧库边界只能回退，不得跳过未压缩原文。无完整轮次不写入；失败/取消不覆盖旧摘要。正文最多 4096 个 Unicode 字符，超长拒绝而非截断；重试只在摘要输入副本收紧目标。压缩进度不传原文。
- 重做先验证回放上下文和模型，再裁剪最后一轮的输出，保留轮首及其同批输入；已压缩的轮次不重做。整轮删除按实际 `seq` 区间处理，不能假设序号连续；删轮也去掉对应的用量。分支复制历史时重新生成消息 ID 和 seq，继承源会话设置。
- 会话工作目录在创建时写入 `sessions.work_dir`，之后不可更改。唯一解析入口为 `chat.workDirWithSource`，顺序为 session → settings 默认目录 → env。路径失效时报错，不静默回落；分支会话继承工作目录。所有工作区工具用 `workspace.resolve` 做沙箱校验。

## 工具、安全与交互

- 工具名小写：`read`、`write`、`edit`、`glob`、`grep`、`bash` 等；新增工具同步 `types/chat.ts` 的 `TOOL_LABELS`。不注册旧 `find` 别名，它会与 DeepSeek 原生搜索冲突。
- `read` 兼列目录，文件输出 `[path#TAG]` 和绝对行号。`edit` 用 `path + tag + ops`，按同一快照检查版本、已完整展示行和唯一位置；tag 是索引，不单独授权写入。`seen_lines` 的 nil（无记录）和空集（无已见行）不可混用。`write` 回读算 tag；`grep` 只记录实际展示的完整行，并基于真实文件算 tag。旧参数仅作兼容适配，共用校验，不做猜测性漂移修复；保留编辑错误码。
- `glob` / `grep` 输出结构化 JSON，按 mtime 倒序，仅实际丢结果才标记 `truncated`。省略 `path` 跳过重型目录并尊重忽略规则；显式 `path`（包括 `.`）仅按该作用域规则，仍跳过 `.git`。系统 rg 与进程内搜索共用收集逻辑；搜索改动须验证两条路径。单文件搜索走进程内，UTF-16 解码后再判二进制。
- `bash` 和 `run_command_background`（包括子代理）使用同一生效 shell，稳定 ID 由设置提供，描述需标明实际方言与回落。所有子进程用 `winproc.Hide`；前后台取消/超时终止整棵进程树并回收句柄，不用 `CombinedOutput` 托管取消。
- 审批统一走 `agent.invokableTool.InvokableRun`：`suggest` 批写入/执行，`auto-edit` 仅批执行，`full-auto` 放行；缺省按 `suggest`。「本会话总是允许」按会话和工具隔离；裁决必须记审批审计。拒绝作为工具结果，不终止整轮。
- 单次工具取消按 `callId`，持久化正常取消结果，状态为 `cancelled`，回合继续；整轮停止返回中断，工具状态为 `interrupted`。工具不得把取消/超时伪装成普通命令失败。挂起审批与提问可重查，停止清空，单次取消只清对应项。
- 用户消息和后台通知共用 `enqueueOrClaim`；所有占用会话槽的操作（含手动压缩）用 `finishRun` 交接，不设全局执行锁。`done.more` 只说明还有排队项，不延长已结束气泡。普通 Enter 忙时排队，Ctrl/⌘+Enter 引导；编辑按 `localId` 原地换正文及整组附件，不改顺序或授权。队列快照仅带元数据，编辑时才取原附件。
- 原生联网工具须经供应商协议、真实模型 ID 与声明能力校验，默认关闭。发送、排队和重做固定本轮选项；摘要、子代理、媒体子请求和任务自动续跑不继承。联网不禁用本地工具/MCP，也不扩大审批授权；网页内容是不可信数据。DeepSeek 协议回放不对 UI 暴露签名；用量按服务端实际报告，不根据引用推算或把缺报当零。
- 附件二进制存数据目录，历史只存元数据，正文禁止内联 base64。普通附件仅可通过本轮 `read_attachment` 读取；媒体工具按模型能力注册，先本轮附件、再工作区，按 `callId` 注入并清空原 `Content`，注入内容不回放。上传、Web RPC、模型读取是不同限额。
- MCP 只自动读取 Lathe 的全局/项目配置，不扫描 `~/.claude` 或 `~/.codex`。管理接口用 `workDir`，全局传空；注册表按工作目录缓存，写后关闭旧缓存。懒连接、空闲回收、失败隔离；超时/取消不缓存为失败，重连要清故障缓存。stdio 的进程 context 须长于握手、stderr 要有界采集。UI 不回传凭据；按协议提交字段，nil 凭据 map 保留，空 map 才清除。
- 技能读取 `<dataDir>/skills` 和 `<workDir>/.lathe/skills`，项目同名优先，不缓存；模型只拿名称和简介，正文按需读取。保存校验目录名；批量导入只复制含 `SKILL.md` 的直接子目录，拒绝符号链接/非普通文件，重名不覆盖，失败清理半成品。
- `todo_write` 清单按会话隔离，只存内存；清空消息或删除会话必须统一清理。后端不擅自移除已完成项。

## 供应商、设置与默认值

- API key 存在数据库但永不回传明文；仅返回 `hasAPIKey` 与遮罩预览。更新时空 key 表示保留原值。供应商删除不删会话及消息，只清除失效的模型引用。
- 新建普通供应商不自动塞入模型；Mock 是唯一例外，创建时注册完整内置模型集，且只能用于测试。会话明确存 provider/model/reasoning；模型归属不符即报错，禁止静默切换。
- 输出预算覆盖思考、正文和工具参数。`max_output_tokens=0` 时 OpenAI 协议省略对应字段，Anthropic/Gemini 使用项目默认预算；摘要的同步/流式选项不改预算。
- 能力库按远端模型 ID 匹配，精确 ID 优先，再取最长预设 ID/别名。CSV 按不区分大小写的 ID 匹配，整批验证后事务写入；预设变更不回写已有模型或会话，原生能力仍须过协议和真实 ID 校验。
- 推理档位取协议和匹配预设的交集，未命中预设用协议档位；空值表示跟随默认。UI 使用 `ProviderModelView.reasoningLevels`，不得拿协议全集代替空数组。显式档位失效提示重选。新会话默认模型只影响普通新建，不影响历史或分支。
- 设置通过 `chat.Service.SaveSettings` 写入并校验；新增偏好同步 store 键和结构体，非法整数不静默转成 0。生效值由 `RuntimeInfo` 计算，前端不猜；不要把生效工作目录写回 `config.WorkDir`。
- `provider.WithRetry` 在单次模型请求外装饰，`WithTools` 返回值也要保留包装。4xx 也重试；取消立即退出，等待服从 context。一旦已移交无法重放的内容（如工具调用），不再重试；重试前撤回当前尝试的预览。
- 会话搜索仅查 `messages.content`，转义 LIKE 通配符，不查思考和工具结果。会话列表与目录分组按创建时间排序，不按会被落库刷新而跳动的更新时间。

## 前端契约与布局

- 新增视图同步 `ViewKey` / `VIEW_LABELS`、`App.tsx` 导航（含移动端）及命令面板。会话列和右栏仅用于对话；全局 MCP/技能与目录分组的项目配置分开。会话文件抽屉不等同于独立的「文件」页。
- 新建会话必须先用共享 `DirectoryPicker` 选工作目录，再调用 `createSession(title, workDir)`；仅已指定目录的分组「+」可直接创建。目录选择器确认前重验路径；校验/新建文件夹失败显示中文错误并保持弹窗打开。
- `.ant-app` 显式 `height: 100%`，滚动链各层设 `min-height: 0`，`.thread-inner` 保持 `width: 100%`；对话、待办、输入区共用 thread 宽度变量。历史按完整轮次分页，用消息容器自身的 `scrollTop` 补偿前插、定位和跟随，不用 `scrollIntoView`。主动阅读时保持位置，贴底时才跟随。
- 一轮仅一个助手气泡；历史与实时流按消息 ID 去重，切换会话只接回与 `SessionRunState.activeUserSeq` 匹配的执行轮。工具组和工具卡默认折叠；展开区独立限高滚动，工具卡不能被 flex 压扁。
- Markdown 本地图片经 `readWorkspaceBinary` 读成 data URL，按会话+路径缓存。Windows 盘符不被 URL 转换过滤，本地链接拦截导航改开预览，空标签用地址回退，网络媒体不传本地读取。
- `FilePreview` 挂在抽屉之外。工作区工具、列目录和 `ReadRaw` 拒绝越界（含符号链接），只读预览可打开工作区外的绝对路径；不得合并。文本预览与 Markdown 共用 `lib/highlight.ts`，按扩展名分流文本与媒体，行号定位用真实 DOM。
- 会话导出与 CSV 模板复用 `DownloadProvider`：桌面选目录且不覆盖同名文件，Web 直接下载；不向工作区写临时导出文件。新增斜杠命令同时更新 `SLASH_COMMANDS` 和 `handlePickSlash`，提示与真实行为一致。

## 打包与桌面宿主

- 用 `git branch --show-current` 核对发布版本；非明确 `major.minor.patch` 或 detached HEAD 停止打包。发行目录、文件名和应用版本元数据统一取分支版本；同分支重打沿用版本，禁止猜测或以环境变量改版号。
- 用 `bash build/package.sh [all|desktop|web]`，替换已有发行目录须显式 `OVERWRITE_RELEASE=1`。Linux amd64/arm64 发布 Web 包（`web,production`）；Windows 桌面用 `desktop,production` 和 `-H windowsgui`，不要交付裸 `go build` 产物。平台范围见 `README.md` 和打包脚本。
- Windows 关闭窗口默认隐藏到托盘；托盘和设置页退出必须走宿主处理器（`beginQuit` 后 `runtime.Quit`），禁止 `os.Exit` 跳过关库。托盘循环在独立 goroutine 中锁定 OS 线程。
- Windows 图标、版本资源和 manifest 用 `go run build/winres/main.go` 统一生成，不手工改产物；组图标 ID 保持 `3`。

## 本文件维护

只保留有代码或测试证据的长期约定，不记录一次性排查或机器私有配置。更新前说明范围、依据与影响；未获明确授权时按需确认。收尾说明实际更新；没有稳定新约定时不改此文件。
