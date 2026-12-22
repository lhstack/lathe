import { useCallback, useEffect, useState } from 'react'
import { isWeb } from '../api/web'
import DirectoryPicker from '../components/DirectoryPicker'
import {
  App as AntApp,
  Button,
  Empty,
  Input,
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

const { Text } = Typography

/** 锁定的作用域：全局页只写全局，项目抽屉只写项目。 */
export type SkillScope = 'global' | 'project'

interface Props {
  /** 目标工作目录；空串表示用默认目录（仅在全局页允许）。 */
  workDir: string
  /** 只允许这一个作用域；不传表示两个作用域都允许切换。 */
  lockScope?: SkillScope
}

interface SkillForm {
  name: string
  description: string
  body: string
}

const EMPTY_FORM: SkillForm = { name: '', description: '', body: '' }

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
  const [editing, setEditing] = useState<{ scope: SkillScope; original: string } | null>(null)
  const [form, setForm] = useState<SkillForm>(EMPTY_FORM)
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

  // 锁定作用域时只展示该作用域的技能：项目抽屉里混进全局技能，
  // 用户会以为删掉它影响的是这个项目。
  const skills = (status?.skills ?? []).filter((item) => !lockScope || item.scope === lockScope)
  const errors = status?.errors ?? []

  const openCreate = (scope: SkillScope) => {
    setForm(EMPTY_FORM)
    setEditing({ scope, original: '' })
  }

  const openEdit = (skill: SkillView) => {
    setForm({ name: skill.name, description: skill.description, body: skill.body })
    setEditing({
      scope: skill.scope === 'global' ? 'global' : 'project',
      original: skill.name,
    })
  }

  const submit = async () => {
    if (!editing) return
    const name = form.name.trim()
    if (!name) {
      message.warning('技能名必填')
      return
    }
    if (!form.body.trim()) {
      message.warning('技能正文必填：空技能不会有任何效果')
      return
    }

    setBusy(true)
    try {
      await backend.saveSkill(
        workDir,
        editing.scope,
        name,
        form.description.trim(),
        form.body,
      )
      await refresh()
      setEditing(null)
      message.success('已保存，下一次对话生效')
    } catch (err) {
      message.error(actionError('保存技能失败', err))
    } finally {
      setBusy(false)
    }
  }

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
    modal.confirm({
      title: `删除技能「${skill.name}」`,
      content: (
        <Text style={{ fontSize: 12 }}>
          会删除整个技能目录（含其中的脚本与参考资料），不只是 SKILL.md。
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

  /**
   * 批量导入：先挑来源目录，再把其下的技能整目录复制进来。
   *
   * 重名一律跳过、不覆盖（覆盖已在用的技能是破坏性的），
   * 因此结果里必须把「跳过」和「失败」分开呈现，不能让用户以为全成功了。
   */
  const [choosingSource, setChoosingSource] = useState(false)
  const importBatch = async (picked?: string) => {
    if (!lockScope) {
      message.warning('批量导入需要先确定作用域：从侧栏的项目分组进入，或使用全局技能页')
      return
    }
    if (isWeb && !picked) {
      setChoosingSource(true)
      return
    }
    let source = ''
    try {
      source = picked ?? await backend.pickSkillSourceDir()
    } catch (err) {
      message.error(actionError('打开目录选择框失败', err))
      return
    }
    // 取消选择不是失败，直接返回。
    if (!source) return

    setBusy(true)
    try {
      const results = await backend.importSkills(workDir, lockScope, source)
      setImported(results)
      await refresh()
    } catch (err) {
      message.error(actionError('批量导入失败', err))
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
        initialPath={workDir}
        onCancel={() => setChoosingSource(false)}
        onConfirm={(path) => {
          setChoosingSource(false)
          return importBatch(path)
        }}
      />}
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
            onClick={() => void refresh()}
          >
            刷新
          </Button>
          {lockScope ? (
            <>
              <Button
                size="small"
                icon={<CloudUploadOutlined />}
                loading={busy}
                onClick={() => void importBatch()}
              >
                批量导入
              </Button>
              <Button
                size="small"
                type="primary"
                icon={<PlusOutlined />}
                onClick={() => openCreate(lockScope)}
              >
                新建技能
              </Button>
            </>
          ) : (
            <>
              <Button size="small" icon={<PlusOutlined />} onClick={() => openCreate('project')}>
                新建（项目）
              </Button>
              <Button
                size="small"
                type="primary"
                icon={<PlusOutlined />}
                onClick={() => openCreate('global')}
              >
                新建（全局）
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
            <span className="skills-dirs-note">已启用的同名技能以项目为准</span>
          ) : null}
        </div>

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
                      disabled={busy}
                      onClick={() => openEdit(skill)}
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
              </div>
              <div className="skill-row-meta">
                正文 {skill.body.length.toLocaleString()} 字符 · <code>{skill.path}</code>
              </div>
            </div>
          ))
        )}
      </div>

      <Modal
        open={editing !== null}
        title={editing?.original ? `编辑技能「${editing.original}」` : '新建技能'}
        okText="保存"
        cancelText="取消"
        confirmLoading={busy}
        width={720}
        onCancel={() => setEditing(null)}
        onOk={() => void submit()}
      >
        {editing ? (
          <Space direction="vertical" style={{ width: '100%' }} size={10}>
            <div className="mcp-form-hint">
              保存到{' '}
              <code>
                {editing.scope === 'global'
                  ? `${status?.globalDir || '<数据目录>/skills'}/${form.name || '<名字>'}/SKILL.md`
                  : `${status?.projectDir || '<工作目录>/.lathe/skills'}/${form.name || '<名字>'}/SKILL.md`}
              </code>
            </div>
            <Input
              addonBefore="名字"
              value={form.name}
              placeholder="小写字母、数字、连字符"
              disabled={Boolean(editing.original)}
              onChange={(e) => setForm((prev) => ({ ...prev, name: e.target.value }))}
            />
            <Input
              addonBefore="描述"
              value={form.description}
              placeholder="一句话说明什么时候该用它，会进系统指令"
              onChange={(e) => setForm((prev) => ({ ...prev, description: e.target.value }))}
            />
            <Input.TextArea
              rows={16}
              value={form.body}
              placeholder="技能正文：模型调用 read_skill 时读到的全部内容"
              onChange={(e) => setForm((prev) => ({ ...prev, body: e.target.value }))}
            />
            <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
              正文超过 24K 字符会被截断；名字不可用路径分隔符，否则会写到技能目录之外。
            </Text>
          </Space>
        ) : null}
      </Modal>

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
                来源目录下没有找到技能：每个技能应当是一个含 SKILL.md 的子目录。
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
