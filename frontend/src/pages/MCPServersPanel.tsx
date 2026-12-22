import { useCallback, useEffect, useMemo, useState } from 'react'
import {
  App as AntApp,
  Button,
  Checkbox,
  Empty,
  Input,
  Modal,
  Select,
  Space,
  Spin,
  Switch,
  Tag,
  Tooltip,
  Typography,
} from 'antd'
import {
  ApiOutlined,
  DeleteOutlined,
  EditOutlined,
  PlusOutlined,
  ReloadOutlined,
  WarningOutlined,
} from '@ant-design/icons'
import { backend, type MCPServerView, type MCPStatus, type MCPToolView } from '../api/backend'
import { actionError } from '../lib/errors'
import { SCOPE_LABELS, TRANSPORT_LABELS, parseArgs, parsePairs } from './adminShared'

const { Text } = Typography

/** 锁定的作用域：全局页只写全局，项目抽屉只写项目。 */
export type MCPScope = 'global' | 'project'

interface Props {
  /** 目标工作目录；空串表示用默认目录（仅在全局页允许）。 */
  workDir: string
  /** 只允许这一个作用域；不传表示两个作用域都允许切换。 */
  lockScope?: MCPScope
  /** 顶部摘要里是否展示工作目录（抽屉里已经由标题表达）。 */
  showWorkDir?: boolean
}

/** 表单里的可变状态，与 Modal 内的受控输入一一对应。 */
interface ServerForm {
  name: string
  transport: string
  command: string
  args: string
  url: string
  env: string
  headers: string
  /** 勾选后显式下发空 map，真正清空已存凭据。 */
  clearCredentials: boolean
}

const EMPTY_FORM: ServerForm = {
  name: '',
  transport: 'stdio',
  command: '',
  args: '',
  url: '',
  env: '',
  headers: '',
  clearCredentials: false,
}

/**
 * MCP 管理面板：按作用域管理 MCP 服务器。
 *
 * 抽成面板而不是页面，是因为同一份逻辑要用在两处：
 * 全局页（顶部导航）与侧栏按项目打开的抽屉。两处唯一差别是作用域是否锁定。
 *
 * 工具清单会真的去连服务器：连接失败按服务器逐条展示，不影响其它服务器，
 * 这与 Agent 运行期的降级策略一致。
 */
export default function MCPServersPanel({ workDir, lockScope, showWorkDir = false }: Props) {
  const [status, setStatus] = useState<MCPStatus | null>(null)
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [editing, setEditing] = useState<{ scope: MCPScope; original: string } | null>(null)
  const [form, setForm] = useState<ServerForm>(EMPTY_FORM)
  const { message, modal } = AntApp.useApp()

  /**
   * 拉取状态。
   *
   * retry 为 true 时要求后端清掉失败缓存再重试：「重新连接」必须能真的重连，
   * 否则失败一旦被记住，按钮就只是个装饰。
   */
  const refresh = useCallback(
    async (retry = false) => {
      setLoading(true)
      try {
        setStatus(await backend.mcpStatus(workDir, retry))
      } catch (err) {
        message.error(actionError('加载 MCP 配置失败', err))
        setStatus(null)
      } finally {
        setLoading(false)
      }
    },
    [workDir, message],
  )

  useEffect(() => {
    void refresh()
  }, [refresh])

  // 锁定作用域时只展示该作用域的服务器：项目抽屉里混进全局条目，
  // 用户会以为删掉它影响的是这个项目。
  const servers = useMemo(() => {
    const all = status?.servers ?? []
    return lockScope ? all.filter((item) => item.scope === lockScope) : all
  }, [status, lockScope])

  const visibleNames = useMemo(() => new Set(servers.filter((item) => item.active).map((item) => item.name)), [servers])

  const tools = useMemo(() => {
    const all = status?.tools ?? []
    return all.filter((item) => visibleNames.has(item.server))
  }, [status, visibleNames])

  const failures = useMemo(() => {
    const all = status?.failures ?? {}
    return Object.entries(all).filter(([name]) => visibleNames.has(name))
  }, [status, visibleNames])

  const configErrors = status?.configErrors ?? []

  const toolsByServer = useMemo(() => {
    const map = new Map<string, MCPToolView[]>()
    for (const tool of tools) {
      const list = map.get(tool.server) ?? []
      list.push(tool)
      map.set(tool.server, list)
    }
    return map
  }, [tools])

  const defaultScope = (): MCPScope => lockScope ?? 'project'

  const openCreate = (scope: MCPScope) => {
    setForm(EMPTY_FORM)
    setEditing({ scope, original: '' })
  }

  /** 编辑既有服务器：凭据栏一律留空，只回填非敏感字段。 */
  const openEdit = (server: MCPServerView) => {
    setForm({
      name: server.name,
      transport: server.transport || 'stdio',
      command: server.command,
      args: (server.args ?? []).join('\n'),
      url: server.url,
      env: '',
      headers: '',
      clearCredentials: false,
    })
    setEditing({
      scope: server.scope === 'global' ? 'global' : 'project',
      original: server.name,
    })
  }

  const submit = async () => {
    if (!editing) return
    const name = form.name.trim()
    if (!name) {
      message.warning('服务器名必填')
      return
    }
    if (form.transport === 'stdio' && !form.command.trim()) {
      message.warning('stdio 模式必须填写命令')
      return
    }
    if (form.transport === 'http' && !form.url.trim()) {
      message.warning('http 模式必须填写地址')
      return
    }

    let env: Record<string, string> | null
    let headers: Record<string, string> | null
    let args: string[] | null
    try {
      env = form.clearCredentials ? {} : parsePairs(form.env)
      headers = form.clearCredentials ? {} : parsePairs(form.headers)
      args = parseArgs(form.args)
    } catch (err) {
      message.error(actionError('参数格式有误', err))
      return
    }

    // 当前协议用不上的字段必须显式置空：表单切协议后只是隐藏了输入框，
    // state 里仍留着上一协议的 command / args / url。原样下发会把两边
    // 都写进配置，后端报「不能同时配置」，用户看到的就是「切协议保存失败」。
    const isStdio = form.transport === 'stdio'
    const payload = {
      command: isStdio ? form.command.trim() : '',
      args: isStdio ? args : null,
      url: isStdio ? '' : form.url.trim(),
      // 用空 map 而不是 null：null 在后端表示「保持原值」，
      // 那会把旧协议存的凭据又搬回来。
      env: isStdio ? env : {},
      headers: isStdio ? {} : headers,
    }

    setBusy(true)
    try {
      await backend.saveMCPServer(
        workDir,
        editing.scope,
        name,
        form.transport,
        payload.command,
        payload.args,
        payload.url,
        payload.env,
        payload.headers,
      )
      await refresh()
      setEditing(null)
      message.success('已保存，下一次对话生效')
    } catch (err) {
      message.error(actionError('保存 MCP 服务器失败', err))
    } finally {
      setBusy(false)
    }
  }

  const toggle = async (server: MCPServerView, enabled: boolean) => {
    setBusy(true)
    try {
      await backend.setMCPServerEnabled(workDir, server.scope, server.name, enabled)
      await refresh()
      message.success(enabled ? '已启用，下一轮对话生效' : '已停用，配置已保留')
    } catch (err) {
      message.error(actionError('切换 MCP 服务器状态失败', err))
    } finally {
      setBusy(false)
    }
  }

  const remove = (server: MCPServerView) => {
    modal.confirm({
      title: `删除 MCP 服务器「${server.name}」`,
      content: (
        <Text style={{ fontSize: 12 }}>
          只会从 {SCOPE_LABELS[server.scope] ?? server.scope}配置文件中移除这一条。
          若同名配置来自 TOML 文件，需要你手动编辑该文件。
        </Text>
      ),
      okText: '删除',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: async () => {
        setBusy(true)
        try {
          await backend.deleteMCPServer(
            workDir,
            server.scope === 'global' ? 'global' : 'project',
            server.name,
          )
          await refresh()
          message.success('已删除')
        } catch (err) {
          message.error(actionError('删除失败', err))
          throw err
        } finally {
          setBusy(false)
        }
      },
    })
  }

  return (
    <>
      <div className="admin-panel-head">
        <div className="admin-panel-sub">
          {status
            ? `${servers.length} 台服务器 · ${tools.length} 个工具${
                showWorkDir && status.workDir ? ` · ${status.workDir}` : ''
              }`
            : '正在读取配置…'}
        </div>
        <Space size={6}>
          <Button
            size="small"
            icon={<ReloadOutlined />}
            loading={loading}
            onClick={() => void refresh(true)}
          >
            重新连接
          </Button>
          {lockScope ? (
            <Button
              size="small"
              type="primary"
              icon={<PlusOutlined />}
              onClick={() => openCreate(defaultScope())}
            >
              添加服务器
            </Button>
          ) : (
            <>
              <Button size="small" icon={<PlusOutlined />} onClick={() => openCreate('project')}>
                添加（项目）
              </Button>
              <Button
                size="small"
                type="primary"
                icon={<PlusOutlined />}
                onClick={() => openCreate('global')}
              >
                添加（全局）
              </Button>
            </>
          )}
        </Space>
      </div>

      <div className="mcp-body">
        {configErrors.map((item) => (
          <div key={item} className="mcp-alert">
            <WarningOutlined /> 配置文件有问题：{item}
          </div>
        ))}

        {loading && !status ? (
          <div className="mcp-loading">
            <Spin size="small" />
          </div>
        ) : servers.length === 0 ? (
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description={<span style={{ fontSize: 12 }}>还没有配置 MCP 服务器</span>}
            style={{ marginTop: 40 }}
          >
            <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
              全局配置写入 &lt;数据目录&gt;/mcp.json，项目配置写入 &lt;工作目录&gt;/.mcp.json。
              TOML 配置正文只读，但可在这里启用或停用。已启用的同名服务器以项目为准。
            </Text>
          </Empty>
        ) : (
          servers.map((server) => {
            const serverTools = server.active ? toolsByServer.get(server.name) ?? [] : []
            const failure = server.active ? status?.failures?.[server.name] ?? '' : ''
            const fromTOML = server.source.endsWith('.toml')
            return (
              <div key={`${server.scope}-${server.name}`} className="mcp-row">
                <div className="mcp-row-head">
                  <span className="mcp-row-name">
                    <ApiOutlined /> {server.name}
                  </span>
                  <Tag bordered={false} style={{ fontSize: 10.5 }}>
                    {SCOPE_LABELS[server.scope] ?? server.scope}
                  </Tag>
                  <Tag bordered={false} style={{ fontSize: 10.5 }}>
                    {TRANSPORT_LABELS[server.transport] ?? server.transport}
                  </Tag>
                  {!server.enabled ? (
                    <Tag bordered={false} style={{ fontSize: 10.5 }}>已停用</Tag>
                  ) : !server.active ? (
                    <Tag bordered={false} style={{ fontSize: 10.5 }}>同名项目配置优先</Tag>
                  ) : failure ? (
                    <Tag bordered={false} color="error" style={{ fontSize: 10.5 }}>
                      连接失败
                    </Tag>
                  ) : (
                    <Tag bordered={false} color="success" style={{ fontSize: 10.5 }}>
                      已连接
                    </Tag>
                  )}
                  <span className="mcp-row-target" title={server.source}>
                    {server.transport === 'http'
                      ? server.url
                      : [server.command, ...(server.args ?? [])].join(' ')}
                  </span>
                  <Space size={2} className="mcp-row-actions">
                    <Switch
                      size="small"
                      aria-label={`启用 MCP 服务器 ${server.name}`}
                      checked={server.enabled}
                      disabled={busy || loading}
                      onChange={(enabled) => void toggle(server, enabled)}
                    />
                    <Tooltip title={fromTOML ? 'TOML 配置正文需在文件中编辑' : '编辑'}>
                      <Button
                        size="small"
                        type="text"
                        icon={<EditOutlined />}
                        disabled={busy || fromTOML}
                        onClick={() => openEdit(server)}
                      />
                    </Tooltip>
                    <Tooltip title={fromTOML ? 'TOML 配置需在文件中删除' : '删除'}>
                      <Button
                        size="small"
                        type="text"
                        danger
                        icon={<DeleteOutlined />}
                        disabled={busy || fromTOML}
                        onClick={() => remove(server)}
                      />
                    </Tooltip>
                  </Space>
                </div>

                {failure ? <div className="mcp-row-error">{failure}</div> : null}

                <div className="mcp-row-meta">
                  <span>
                    配置来源：<code>{server.source}</code>
                  </span>
                  {server.envKeys?.length ? (
                    <span>
                      环境变量：<code>{server.envKeys.join(', ')}</code>（值不回显）
                    </span>
                  ) : null}
                  {server.headerKeys?.length ? (
                    <span>
                      请求头：<code>{server.headerKeys.join(', ')}</code>（值不回显）
                    </span>
                  ) : null}
                </div>

                {server.active && (serverTools.length > 0 ? (
                  <div className="mcp-tools">
                    {serverTools.map((tool) => (
                      <div key={tool.exposedName} className="mcp-tool-row">
                        <code className="mcp-tool-name">{tool.exposedName}</code>
                        <span className="mcp-tool-desc">{tool.description || '（无描述）'}</span>
                      </div>
                    ))}
                  </div>
                ) : failure ? null : (
                  <div className="mcp-tools-empty">这台服务器没有提供工具</div>
                ))}
              </div>
            )
          })
        )}

        {failures.length > 0 && servers.length > 0 ? (
          <div className="mcp-note">
            <WarningOutlined /> 有 {failures.length} 台服务器连不上。
            它们的工具不会被注册给模型，其余服务器照常工作。
          </div>
        ) : null}
      </div>

      <Modal
        open={editing !== null}
        title={editing?.original ? `编辑「${editing.original}」` : '添加 MCP 服务器'}
        okText="保存"
        cancelText="取消"
        confirmLoading={busy}
        width={620}
        onCancel={() => setEditing(null)}
        onOk={() => void submit()}
      >
        {editing ? (
          <Space direction="vertical" style={{ width: '100%' }} size={10}>
            <div className="mcp-form-hint">
              保存到{' '}
              <code>
                {editing.scope === 'global'
                  ? '<数据目录>/mcp.json'
                  : `${status?.workDir || '<工作目录>'}/.mcp.json`}
              </code>
              ，下一轮对话生效。
            </div>

            <Input
              addonBefore="名称"
              value={form.name}
              placeholder="例如 filesystem"
              disabled={Boolean(editing.original)}
              onChange={(e) => setForm((prev) => ({ ...prev, name: e.target.value }))}
            />

            <Select
              style={{ width: '100%' }}
              value={form.transport}
              onChange={(value) => setForm((prev) => ({ ...prev, transport: value }))}
              options={[
                { value: 'stdio', label: '子进程 (stdio)：本地命令' },
                { value: 'http', label: '远程 (http)：Streamable HTTP 端点' },
              ]}
            />

            {form.transport === 'stdio' ? (
              <>
                <Input
                  addonBefore="命令"
                  value={form.command}
                  placeholder="例如 npx"
                  onChange={(e) => setForm((prev) => ({ ...prev, command: e.target.value }))}
                />
                <Input.TextArea
                  rows={3}
                  value={form.args}
                  placeholder={'参数，一行一个，或填 JSON 数组，例如：\n-y\n@modelcontextprotocol/server-filesystem\nD:/work'}
                  onChange={(e) => setForm((prev) => ({ ...prev, args: e.target.value }))}
                />
              </>
            ) : (
              <Input
                addonBefore="地址"
                value={form.url}
                placeholder="https://example.com/mcp"
                onChange={(e) => setForm((prev) => ({ ...prev, url: e.target.value }))}
              />
            )}

            {/*
              环境变量只对 stdio 有意义：http 模式下子进程根本不存在，
              这个框填了也不会生效。同理请求头只对 http 有意义。
              按协议显隐，而不是全部铺开让人猜哪些真的生效。
            */}
            {form.transport === 'stdio' ? (
              <Input.TextArea
                rows={2}
                value={form.env}
                placeholder="环境变量：一行一个 KEY=VALUE 或 KEY: VALUE，也可以直接粘贴 JSON 对象；留空表示保持原值"
                onChange={(e) => setForm((prev) => ({ ...prev, env: e.target.value }))}
              />
            ) : (
              <Input.TextArea
                rows={2}
                value={form.headers}
                placeholder="请求头：一行一个 KEY=VALUE 或 KEY: VALUE，也可以直接粘贴 JSON 对象；留空表示保持原值"
                onChange={(e) => setForm((prev) => ({ ...prev, headers: e.target.value }))}
              />
            )}
            <Checkbox
              checked={form.clearCredentials}
              onChange={(e) =>
                setForm((prev) => ({ ...prev, clearCredentials: e.target.checked }))
              }
            >
              清空已保存的环境变量与请求头
            </Checkbox>
            <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
              已保存的凭据值不会回显，也不能局部编辑，只能保持或整体替换。
            </Text>
          </Space>
        ) : null}
      </Modal>
    </>
  )
}
