import { useCallback, useEffect, useState } from 'react'
import { isWeb } from '../api/web'
import DirectoryPicker from '../components/DirectoryPicker'
import {
  App as AntApp,
  Button,
  Checkbox,
  Empty,
  Modal,
  Space,
  Spin,
  Switch,
  Tag,
  Tooltip,
  Typography,
} from 'antd'
import {
  CloudUploadOutlined,
  DeleteOutlined,
  EditOutlined,
  PlusOutlined,
  ReadOutlined,
  ReloadOutlined,
  WarningOutlined,
} from '@ant-design/icons'
import { backend, type SkillImportResult, type SkillStatus, type SkillView } from '../api/backend'
import { actionError } from '../lib/errors'
import { SCOPE_LABELS } from './adminShared'
import { ExtensionSelectionBar, OverrideSelect, runExtensionBatch, useExtensionControls, useExtensionSelection } from './ExtensionControls'
import SkillPackageEditor, { CreateSkillDialog } from './SkillPackageEditor'

const { Text } = Typography

/** 锁定的作用域：全局页只写全局，项目抽屉只写项目。 */
export type SkillScope = 'global' | 'project'

interface Props {
  /** 目标工作目录；全局页传空串。 */
  workDir: string
  /** 写入作用域；项目抽屉的全局分区只能修改本项目偏好。 */
  lockScope: SkillScope
}

/**
 * 技能管理面板：按作用域管理 SKILL.md 技能包，支持批量导入。
 *
 * 抽成面板而不是页面，是因为同一份逻辑要用在两处：
 * 全局页（顶部导航）与侧栏按项目打开的抽屉。
 *
 * 技能不会整篇进系统提示词：只有「名字 + 一句话描述」进指令，
 * 正文由模型按需调用 read_skill 读取。因此描述栏直接影响
 * 模型能不能判断出该用这个技能，值得写清楚。
 */
export default function SkillsPanel({ workDir, lockScope }: Props) {
  const [status, setStatus] = useState<SkillStatus | null>(null)
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [creating, setCreating] = useState(false)
  const [editing, setEditing] = useState<string | null>(null)
  const [choosingSource, setChoosingSource] = useState(false)
  // 批量导入结果：非 null 时弹出结果清单。
  const [imported, setImported] = useState<SkillImportResult[] | null>(null)
  const { message, modal } = AntApp.useApp()

  const refresh = useCallback(async () => {
    setLoading(true)
    try {
      setStatus(await backend.skillStatus(workDir))
    } catch (err) {
      message.error(actionError('加载技能失败', err))
      setStatus(null)
    } finally {
      setLoading(false)
    }
  }, [workDir, message])

  useEffect(() => {
    void refresh()
  }, [refresh])

  const { source, inherited, tabs, save } = useExtensionControls({
    workDir, scope: lockScope, section: 'skills', disabled: busy || loading, setBusy, refresh,
  })
  const skills = (status?.skills ?? []).filter(item => item.scope === source)
  const selectionKey = `${lockScope}:${workDir}:${source}`
  const selection = useExtensionSelection(skills, selectionKey, inherited ? skill => skill.active && skill.defaultEnabled : undefined)
  const selected = selection.selected
  const errors = status?.errors ?? []

  const toggle = async (skill: SkillView, enabled: boolean) => {
    setBusy(true)
    try {
      await backend.setSkillEnabled(workDir, skill.scope, skill.name, enabled)
      await refresh()
      message.success(enabled ? '已启用，下一轮对话生效' : '已停用，技能内容已保留')
    } catch (err) {
      message.error(actionError('切换技能状态失败', err))
    } finally {
      setBusy(false)
    }
  }

  const remove = (skill: SkillView) => {
    const scopeLabel = SCOPE_LABELS[skill.scope] ?? skill.scope
    modal.confirm({
      title: `删除${scopeLabel}技能「${skill.name}」`,
      content: (
        <Text style={{ fontSize: 12 }}>
          将从 {scopeLabel}技能目录删除整个技能目录（含其中的脚本与参考资料），不只是 SKILL.md。
          同名技能若同时存在于全局与项目，删除后会显露出另一份。
        </Text>
      ),
      okText: '删除',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: async () => {
        setBusy(true)
        try {
          await backend.deleteSkill(
            workDir,
            skill.scope === 'global' ? 'global' : 'project',
            skill.name,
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

  const runBatch = async (
    targets: SkillView[],
    label: string,
    action: (skill: SkillView) => Promise<void>,
  ) => {
    if (!targets.length) return
    const failed = await runExtensionBatch(targets, label, action, setBusy, refresh)
    selection.replace(failed.map(item => item.name))
    if (!failed.length) {
      message.success(`${label} ${targets.length} 个`)
      return
    }
    message.error(`${label}完成：成功 ${targets.length - failed.length} 个，失败 ${failed.length} 个`)
    failed.forEach(item => message.error(`${item.name}：${item.reason}`))
  }

  const batchToggle = async (enabled: boolean) => {
    const targets = [...selected]
    if (!targets.length) return
    if (inherited) {
      const ok = await save({ kind: 'skill', names: targets.map(skill => skill.name), mode: enabled ? 'on' : 'off' })
      if (ok) selection.replace([])
      return
    }
    await runBatch(targets, enabled ? '开启技能' : '关闭技能', skill =>
      backend.setSkillEnabled(workDir, skill.scope, skill.name, enabled),
    )
  }

  const batchDelete = () => {
    const targets = [...selected]
    if (!targets.length) return
    const scopeLabel = SCOPE_LABELS[targets[0].scope] ?? targets[0].scope
    modal.confirm({
      title: `删除${scopeLabel}中选中的 ${targets.length} 个技能？`,
      content: (
        <>
          <div className="extension-delete-list">
            {targets.map(skill => <div key={skill.path}><code>{skill.name}</code> · {skill.directory}</div>)}
          </div>
          <Text type="secondary">
            将从 {scopeLabel}技能目录删除整个技能目录（含其中的脚本与参考资料）。
          </Text>
        </>
      ),
      okText: '删除',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: () => runBatch(targets, '删除技能', skill =>
        backend.deleteSkill(workDir, skill.scope, skill.name),
      ),
    })
  }

  const batchPreference = async (mode: 'inherit') => {
    const targets = [...selected]
    if (!targets.length) return
    const ok = await save({ kind: 'skill', names: targets.map(skill => skill.name), mode })
    if (ok) selection.replace([])
  }

  /**
   * 批量导入：先挑来源目录，再把其下的技能整目录复制进来。
   *
   * 重名一律跳过、不覆盖（覆盖已在用的技能是破坏性的），
   * 因此结果里必须把「跳过」和「失败」分开呈现，不能让用户以为全成功了。
   */
  const importBatch = async (sourceDir: string) => {
    setBusy(true)
    try {
      const results = await backend.importSkills(workDir, lockScope, sourceDir)
      setChoosingSource(false)
      setImported(results)
      await refresh()
    } finally {
      setBusy(false)
    }
  }

  const importSummary = (results: SkillImportResult[]) => {
    const imported = results.filter((item) => item.status === 'imported').length
    const skipped = results.filter((item) => item.status === 'skipped').length
    const failed = results.filter((item) => item.status === 'failed').length
    return `导入 ${imported} · 跳过 ${skipped} · 失败 ${failed}`
  }

  return (
    <>
      {choosingSource && <DirectoryPicker
        open
        title="选择技能来源目录"
        hint={`请选择${isWeb ? '服务器' : '本机'}上的技能目录或其上级目录。每个技能目录需包含 SKILL.md，重名技能会跳过。`}
        confirmText={lockScope === 'project' ? '导入到当前项目' : '导入到全局'}
        confirmErrorTitle="批量导入失败"
        initialPath={workDir}
        onCancel={() => setChoosingSource(false)}
        onConfirm={importBatch}
      />}
      {tabs}
      <div className="admin-panel-head">
        <div className="admin-panel-sub">
          {status
            ? `${skills.length} 个技能 · 正文由模型按需通过 read_skill 读取`
            : '正在读取技能目录…'}
        </div>
        <Space size={6}>
          <Button
            size="small"
            icon={<ReloadOutlined />}
            loading={loading}
            disabled={busy || loading}
            onClick={() => void refresh()}
          >
            刷新
          </Button>
          {!inherited && (
            <>
              <Button
                size="small"
                icon={<CloudUploadOutlined />}
                loading={busy}
                disabled={busy || loading}
                onClick={() => setChoosingSource(true)}
              >
                批量导入
              </Button>
              <Button
                size="small"
                type="primary"
                icon={<PlusOutlined />}
                disabled={busy || loading}
                onClick={() => setCreating(true)}
              >
                新建技能
              </Button>
            </>
          )}
        </Space>
      </div>

      <div className="skills-body">
        <div className="skills-dirs">
          <span>
            全局目录：<code>{status?.globalDir || '—'}</code>
          </span>
          {status?.projectDir ? (
            <span>
              项目目录：<code>{status.projectDir}</code>
            </span>
          ) : null}
          {lockScope === 'project' ? (
            <span className="skills-dirs-note">同名技能以项目为准，停用后也不回落到全局</span>
          ) : null}
        </div>
        {selection.total > 0 && (
          <ExtensionSelectionBar
            total={selection.total}
            selected={selected.length}
            disabled={busy || loading}
            onAll={checked => selection.choose(selection.available.map(skill => skill.name), checked)}
            onClear={() => selection.replace([])}
          >
            <Button size="small" disabled={busy || loading || !selected.length} onClick={() => void batchToggle(true)}>批量开启</Button>
            <Button size="small" disabled={busy || loading || !selected.length} onClick={() => void batchToggle(false)}>批量关闭</Button>
            {inherited ? (
              <Button size="small" disabled={busy || loading || !selected.length} onClick={() => void batchPreference('inherit')}>批量跟随全局</Button>
            ) : (
              <Button size="small" danger disabled={busy || loading || !selected.length} onClick={batchDelete}>批量删除</Button>
            )}
          </ExtensionSelectionBar>
        )}

        {errors.map((item) => (
          <div key={item} className="mcp-alert">
            <WarningOutlined /> 技能解析失败：{item}
          </div>
        ))}

        {loading && !status ? (
          <div className="mcp-loading">
            <Spin size="small" />
          </div>
        ) : skills.length === 0 ? (
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description={<span style={{ fontSize: 12 }}>还没有技能</span>}
            style={{ marginTop: 32 }}
          >
            <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
              一个技能就是 &lt;目录&gt;/&lt;名字&gt;/SKILL.md。
              只把名字与描述注入系统指令，模型需要时才调 read_skill 读正文。
            </Text>
          </Empty>
        ) : (
          skills.map((skill) => (
            <div key={skill.path} className="skill-row">
              <div className="skill-row-head">
                <Checkbox
                  className="extension-row-choice"
                  aria-label={`选择技能 ${skill.name}`}
                  checked={selection.checked.has(skill.name)}
                  disabled={busy || loading || (inherited && !selection.isSelectable(skill))}
                  onChange={event => selection.choose([skill.name], event.target.checked)}
                />
                <span className="skill-row-name">
                  <ReadOutlined /> {skill.name}
                </span>
                <Tag bordered={false} style={{ fontSize: 10.5 }}>
                  {SCOPE_LABELS[skill.scope] ?? skill.scope}
                </Tag>
                {!skill.enabled && <Tag bordered={false} style={{ fontSize: 10.5 }}>已停用</Tag>}
                {!skill.active && <Tag bordered={false} style={{ fontSize: 10.5 }}>同名项目技能优先</Tag>}
                <span className="skill-row-desc">
                  {skill.description || <em>（无描述：模型难以判断何时使用）</em>}
                </span>
                {inherited ? (
                  <OverrideSelect label={`本项目使用技能 ${skill.name}`} state={skill}
                    disabled={loading || busy || !skill.active || !skill.defaultEnabled}
                    onChange={mode => void save({ kind: 'skill', names: [skill.name], mode })} />
                ) : (
                  <Space size={2} className="mcp-row-actions">
                    <Switch
                      size="small"
                      aria-label={`启用技能 ${skill.name}`}
                      checked={skill.enabled}
                      disabled={busy || loading}
                      onChange={(enabled) => void toggle(skill, enabled)}
                    />
                    <Tooltip title="编辑">
                      <Button
                        size="small"
                        type="text"
                        icon={<EditOutlined />}
                        aria-label={`编辑技能 ${skill.name}`}
                        disabled={busy}
                        onClick={() => setEditing(skill.directory)}
                      />
                    </Tooltip>
                    <Tooltip title="删除">
                      <Button
                        size="small"
                        type="text"
                        danger
                        icon={<DeleteOutlined />}
                        disabled={busy}
                        onClick={() => remove(skill)}
                      />
                    </Tooltip>
                  </Space>
                )}
              </div>
              <div className="skill-row-meta">
                正文 {skill.body.length.toLocaleString()} 字符 · <code>{skill.path}</code>
              </div>
            </div>
          ))
        )}
      </div>

      {creating && <CreateSkillDialog workDir={workDir} scope={lockScope}
        root={(lockScope === 'global' ? status?.globalDir : status?.projectDir) || 'skills'}
        onClose={() => setCreating(false)}
        onCreated={(directory) => {
          setCreating(false)
          setEditing(directory)
          void refresh()
        }} />}
      {editing && <SkillPackageEditor key={editing} workDir={workDir} scope={lockScope} directory={editing}
        onClose={() => setEditing(null)} onChanged={() => void refresh()} />}

      <Modal
        open={imported !== null}
        title="批量导入结果"
        width={620}
        footer={
          <Button type="primary" onClick={() => setImported(null)}>
            知道了
          </Button>
        }
        onCancel={() => setImported(null)}
      >
        {imported ? (
          <Space direction="vertical" style={{ width: '100%' }} size={8}>
            <div className="mcp-form-hint">{importSummary(imported)}</div>
            {imported.length === 0 ? (
              <Text style={{ fontSize: 12 }}>
                未找到技能，请检查所选目录或其直接子目录中是否有 SKILL.md。
              </Text>
            ) : (
              <div className="import-results">
                {imported.map((item) => (
                  <div key={item.source} className={`import-result ${item.status}`}>
                    <span className="import-result-name">{item.name}</span>
                    <Tag
                      bordered={false}
                      color={
                        item.status === 'imported'
                          ? 'success'
                          : item.status === 'skipped'
                            ? 'warning'
                            : 'error'
                      }
                      style={{ fontSize: 10.5 }}
                    >
                      {item.status === 'imported'
                        ? '已导入'
                        : item.status === 'skipped'
                          ? '已跳过'
                          : '失败'}
                    </Tag>
                    <span className="import-result-reason" title={item.source}>
                      {item.reason || item.source}
                    </span>
                  </div>
                ))}
              </div>
            )}
            <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
              导入是整目录复制（含脚本与参考资料）。重名技能一律跳过、不覆盖：
              要替换请打开对应技能手动保存。
            </Text>
          </Space>
        ) : null}
      </Modal>
    </>
  )
}
