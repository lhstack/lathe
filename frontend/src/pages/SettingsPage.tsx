import GenerationPicker from '../components/GenerationPicker'
import { PolishModelPicker } from '../components/SessionExtras'
import { useCallback, useEffect, useState } from 'react'
import {
  App as AntApp,
  Button,
  Input,
  InputNumber,
  Modal,
  Segmented,
  Select,
  Space,
  Spin,
} from 'antd'
import { FolderOpenOutlined, ReloadOutlined } from '@ant-design/icons'
import { actionError } from '../lib/errors'
import {
  backend,
  type DefaultSessionModel,
  type ProviderView,
  type RuntimeInfo,
  type Settings,
  type ShellCatalog,
  type Settings as SettingsType,
} from '../api/backend'
import { isWeb } from '../api/web'
import CLISettings from '../components/CLISettings'
import { useThemeMode } from '../theme'
import DirectoryPicker from '../components/DirectoryPicker'
import {
  APPROVAL_HINTS,
  APPROVAL_LABELS,
  isCLI,
  PROTOCOL_HINTS,
  PROTOCOL_LABELS,
  REASONING_LABELS,
  reasoningHint,
} from '../components/labels'

interface Props {
  onChanged: () => void
}

const EMPTY_SETTINGS: SettingsType = {
  defaultApproval: 'suggest',
  contextTokens: 0,
  workDir: '',
  maxIterations: 100,
  retryMax: 3,
  retryDelayMs: 1000,
  commandShell: '',
}

const AUTO_SESSION_MODEL: DefaultSessionModel = { modelId: '', reasoning: '' }
const AUTO_MODEL_LABEL = '自动选择（首个可用模型）'

/**
 * 设置页：全局运行设置。
 *
 * 供应商与模型已拆到独立的「供应商」页，这里不再放任何入口卡片：
 * 顶级导航已有「供应商」，再给一个跳转按钮只是重复的第二个入口。
 *
 * 工作目录、默认审批档位、压缩阈值都落 SQLite，保存后立即生效。
 * 工作目录的语义是「新建会话的默认值」：已有关话在创建时已快照自己的目录，
 * 改这里不会静默改变历史会话的路径边界。
 */
export default function SettingsPage({ onChanged }: Props) {
  const [settings, setSettings] = useState<SettingsType>(EMPTY_SETTINGS)
  const [providers, setProviders] = useState<ProviderView[]>([])
  const [savedModel, setSavedModel] = useState<DefaultSessionModel | null>(null)
  const [defaultModel, setDefaultModel] = useState(AUTO_SESSION_MODEL)
  const [savingModel, setSavingModel] = useState(false)
  const [runtime, setRuntime] = useState<RuntimeInfo | null>(null)
  const [shells, setShells] = useState<ShellCatalog | null>(null)
  const [levels, setLevels] = useState<Record<string, string[]>>({})
  const [modes, setModes] = useState<string[]>([])
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [pickerOpen, setPickerOpen] = useState(false)
  const { message } = AntApp.useApp()
  const { mode, setMode } = useThemeMode()

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const [stored, info, levelList, modeList, shellList, selection, providerList] = await Promise.all([
        backend.getSettings(),
        backend.runtimeInfo(''),
        backend.protocolReasoningLevels(),
        backend.approvalModes(),
        backend.shellCatalog(),
        backend.getDefaultSessionModel(),
        backend.listProviders(),
      ])
      setSettings(stored)
      setRuntime(info)
      setLevels(levelList)
      setModes(modeList)
      setShells(shellList)
      setProviders(providerList)
      setSavedModel(selection)
      setDefaultModel(selection)
    } catch (err) {
      message.error(actionError('加载设置失败', err))
    } finally {
      setLoading(false)
    }
  }, [message])

  useEffect(() => {
    void load()
  }, [load])

  const save = async (next: Settings) => {
    setSaving(true)
    try {
      await backend.saveSettings(next)
      // 保存后重新读取：后端会补全绝对路径，前端必须展示生效值。
      const [stored, info, shellList] = await Promise.all([
        backend.getSettings(),
        backend.runtimeInfo(''),
        backend.shellCatalog(),
      ])
      setSettings(stored)
      setRuntime(info)
      if (!isWeb && shells?.effective?.id !== shellList.effective?.id) {
        // Replace the backend snapshot before remounting CLISettings for the new shell.
        await backend.refreshCLILocal().catch(err => message.error(actionError('刷新本机 CLI 失败', err)))
      }
      setShells(shellList)
      onChanged()
      message.success('设置已生效')
    } catch (err) {
      message.error(actionError('保存失败', err))
    } finally {
      setSaving(false)
    }
  }

  const modelGroups = providers.filter(provider => provider.models?.length)
  const groupFor = (id: string) => modelGroups.find(provider => provider.models?.some(model => model.id === id))
  const selectedProvider = groupFor(defaultModel.modelId)
  const selectedModel = selectedProvider?.models?.find(model => model.id === defaultModel.modelId)
  const changeDefaultModel = (modelId: string) => {
    const next = groupFor(modelId)?.models?.find(model => model.id === modelId)
    const { reasoning } = defaultModel
    setDefaultModel({ modelId, reasoning: next?.reasoningLevels.includes(reasoning) ? reasoning : '' })
  }
  const missingModel = !!defaultModel.modelId && !selectedModel
  const modelLevels = selectedModel?.reasoningLevels ?? []
  const invalidReasoning = !!selectedModel && !!defaultModel.reasoning && !modelLevels.includes(defaultModel.reasoning)
  const modelChanged = !!savedModel && (savedModel.modelId !== defaultModel.modelId || savedModel.reasoning !== defaultModel.reasoning)
  const saveModel = async () => {
    if (savingModel || !modelChanged || missingModel || invalidReasoning) return
    setSavingModel(true)
    try {
      await backend.saveDefaultSessionModel(defaultModel)
      setSavedModel(defaultModel)
      message.success('新会话默认模型已保存')
    } catch (err) {
      message.error(actionError('保存默认模型失败', err))
    } finally {
      setSavingModel(false)
    }
  }

  const handleQuit = () => {
    // 二次确认：这是不可撤销的动作，误点会直接终止正在跑的一轮对话。
    Modal.confirm({
      title: '退出 Lathe？',
      content: '正在进行的对话会被中断。退出会正常关闭数据库，不影响历史数据。',
      okText: '退出',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: () => {
        void backend.quit().catch((err: unknown) => {
          message.error(actionError('退出失败', err))
        })
      },
    })
  }

  if (loading) {
    return (
      <div className="page-pane">
        <div className="page-head">
          <div>
            <div className="page-title">设置</div>
            <div className="page-sub">正在读取本地配置…</div>
          </div>
        </div>
        <div className="settings-body">
          <Spin />
        </div>
      </div>
    )
  }

  return (
    <div className="page-pane">
      <div className="page-head">
        <div>
          <div className="page-title">设置</div>
          <div className="page-sub">
            运行设置保存在本地 SQLite；供应商与模型在「供应商」页维护
          </div>
        </div>
        <Button
          size="small"
          icon={<ReloadOutlined />}
          disabled={savingModel}
          loading={saving}
          onClick={() => void load()}
        >
          重新读取
        </Button>
      </div>

      <div className="settings-body">
        <div className="settings-column">
          <section className="settings-card">
            <div className="settings-card-head">
              <FolderOpenOutlined />
              <span>新建会话的默认工作目录</span>
            </div>
            <div className="settings-card-desc">
              只影响此后新建的会话；每个会话在创建时快照自己的目录，此后不可更改。
              留空表示沿用启动参数（<code>AGENT_WORK_DIR</code>）或进程当前目录。
            </div>
            <Space.Compact style={{ width: '100%' }}>
              <Input
                value={settings.workDir}
                placeholder={runtime?.workDir || '未设置'}
                onChange={(e) => setSettings((prev) => ({ ...prev, workDir: e.target.value }))}
              />
              <Button icon={<FolderOpenOutlined />} onClick={() => setPickerOpen(true)}>
                浏览
              </Button>
              <Button
                type="primary"
                loading={saving}
                onClick={() => void save({ ...settings, workDir: settings.workDir.trim() })}
              >
                应用
              </Button>
            </Space.Compact>
            <div className="settings-hint">
              当前默认：<code>{runtime?.workDir || '未确定'}</code>
              {runtime
                ? `（来源：${runtime.workDirSource === 'settings' ? '设置' : runtime.workDirSource === 'env' ? '启动参数' : '应用默认'}）`
                : ''}
            </div>
          </section>

          {!isWeb && shells && <CLISettings key={shells.effective?.id} />}

          <section className="settings-card" aria-labelledby="default-session-model-heading">
            <div id="default-session-model-heading" className="settings-card-head">新建会话的默认模型</div>
            <div className="settings-card-desc">只影响此后新建的会话，不改变已有会话。</div>
            <Select
              aria-label="新会话默认模型"
              showSearch
              optionFilterProp="searchText"
              disabled={!savedModel || savingModel}
              status={missingModel ? 'error' : undefined}
              value={defaultModel.modelId}
              labelRender={({ label }) => selectedModel ? `${selectedProvider?.name} / ${label}` : label}
              onChange={changeDefaultModel}
              options={[
                { value: '', label: AUTO_MODEL_LABEL, searchText: AUTO_MODEL_LABEL },
                ...(missingModel ? [{ value: defaultModel.modelId, label: '已不可用的模型', disabled: true }] : []),
                ...modelGroups.map(provider => ({
                  label: provider.name,
                  key: provider.id,
                  options: provider.models?.map(model => ({
                    value: model.id,
                    label: model.label || model.name,
                    searchText: `${provider.name} ${model.label} ${model.name}`,
                  })),
                })),
              ]}
              notFoundContent="没有匹配的模型"
            />
            <div className="settings-model-actions">
              <Select
                aria-label="新会话推理级别"
                value={invalidReasoning ? undefined : defaultModel.reasoning}
                placeholder="当前档位不可用"
                status={invalidReasoning ? 'error' : undefined}
                disabled={!selectedModel || savingModel}
                onChange={(reasoning: string) => setDefaultModel(prev => ({ ...prev, reasoning }))}
                options={[
                  { value: '', label: '跟随模型设置' },
                  ...modelLevels.map(level => ({ value: level, label: REASONING_LABELS[level] ?? level })),
                ]}
              />
              <Button type="primary" loading={savingModel} disabled={!modelChanged || missingModel || invalidReasoning}
                onClick={() => void saveModel()}>保存</Button>
            </div>
            {missingModel ? <div className="settings-card-desc" role="alert">原默认模型已不可用。请选择其他模型或恢复自动选择，再新建会话。</div>
              : invalidReasoning ? <div className="settings-card-desc" role="alert">原推理级别不适用于当前模型，请重新选择。</div>
              : modelGroups.length === 0 ? <div className="settings-hint">还没有可用模型，请先在「供应商」页添加。</div> : null}
          </section>

          <section className="settings-card">
            <div className="settings-card-head">默认润色模型</div>
            <div className="settings-card-desc">会话单独选择的模型优先。未配置时隐藏润色按钮。点击润色会将当前会话上下文、草稿与附件发送给所选模型。</div>
            <PolishModelPicker global providers={providers} value={runtime?.polishModelId ?? ''} save={async id => {
              await backend.saveDefaultPolishModel(id)
              setRuntime(prev => prev && { ...prev, polishModelId: id })
              onChanged()
            }} />
          </section>

          <section className="settings-card">
            <div className="settings-card-head">生成模型</div>
            <div className="settings-card-desc">分别为图片、音频与视频指定工具模型。会话可单独覆盖或关闭，未配置时不启用。</div>
            <GenerationPicker />
          </section>

          <section className="settings-card">
            <div className="settings-card-head">新建会话的默认审批档位</div>
            <div className="settings-card-desc">
              只影响此后新建的会话；已有会话在对话页顶部单独切换。
            </div>
            <Segmented
              size="small"
              value={settings.defaultApproval}
              onChange={(value) => void save({ ...settings, defaultApproval: value as string })}
              options={modes.map((mode) => ({
                value: mode,
                label: APPROVAL_LABELS[mode] ?? mode,
              }))}
            />
            <div className="settings-hint">
              {APPROVAL_HINTS[settings.defaultApproval] ?? ''}
            </div>
          </section>

          <section className="settings-card">
            <div className="settings-card-head">上下文上限与自动压缩</div>
            <div className="settings-card-desc">
              上下文占用达到上限的 95% 时自动压缩。设为 0 时跟随模型的上下文窗口。
              {runtime && `当前上限 ${runtime.contextTokens.toLocaleString()}，压缩阈值 ${runtime.compactionThreshold.toLocaleString()} tokens。`}
            </div>
            <Space>
              <InputNumber
                min={0}
                max={2000000}
                step={8000}
                style={{ width: 200 }}
                value={settings.contextTokens}
                addonAfter="tokens"
                onChange={(value) =>
                  setSettings((prev) => ({ ...prev, contextTokens: value ?? 0 }))
                }
              />
              <Button
                type="primary"
                loading={saving}
                onClick={() => void save({ ...settings, contextTokens: settings.contextTokens })}
              >
                保存
              </Button>
            </Space>
          </section>

          <section className="settings-card">
            <div className="settings-card-head">最大迭代次数</div>
            <div className="settings-card-desc">
              每轮最多调用模型多少次，包含最终回答。一次生成可并行调用多个工具。主会话和子代理分别计数，从下一轮生效。
            </div>
            <Space>
              <InputNumber
                aria-label="最大迭代次数"
                min={1}
                max={1000}
                precision={0}
                style={{ width: 160 }}
                value={settings.maxIterations}
                addonAfter="次"
                onChange={(value) =>
                  setSettings((prev) => ({ ...prev, maxIterations: value ?? EMPTY_SETTINGS.maxIterations }))
                }
              />
              <Button type="primary" loading={saving} onClick={() => void save(settings)}>
                保存
              </Button>
            </Space>
            <div className="settings-hint">
              可设 1–1000 次，默认 {EMPTY_SETTINGS.maxIterations} 次。调高上限可能增加耗时和费用。
            </div>
          </section>

          <section className="settings-card">
            <div className="settings-card-head">请求重试</div>
            <div className="settings-card-desc">
              对话和历史压缩共用此重试设置。思考或正文输出中断时，撤回当前请求的片段后重试。已交付工具调用的请求不重试。次数为 0 时关闭重试；
              重试间隔是两次请求之间的等待时间。重试过程会在对话区展开一个抽屉，
              逐条记录本轮每次失败的原始错误。
            </div>
            <Space>
              <InputNumber
                min={0}
                step={1}
                precision={0}
                style={{ width: 140 }}
                value={settings.retryMax}
                addonAfter="次"
                onChange={(value) =>
                  setSettings((prev) => ({ ...prev, retryMax: value ?? 0 }))
                }
              />
              <InputNumber
                min={0}
                max={30000}
                step={200}
                style={{ width: 160 }}
                value={settings.retryDelayMs}
                addonAfter="毫秒"
                onChange={(value) =>
                  setSettings((prev) => ({ ...prev, retryDelayMs: value ?? 0 }))
                }
              />
              <Button type="primary" loading={saving} onClick={() => void save(settings)}>
                保存
              </Button>
            </Space>
          </section>

          <section className="settings-card">
            <div className="settings-card-head">命令 shell</div>
            <div className="settings-card-desc">
              <code>bash</code> 与后台命令（<code>run_command_background</code>）用哪个 shell 执行。
              不可用的项会置灰并写明原因；
              选中的 shell 装不上时自动回落到第一个可用项，并在下方提示。
              这里改的是此后开始的命令，已在运行的不受影响。
            </div>
            <Space wrap>
              <Select
                style={{ width: 260 }}
                value={settings.commandShell || undefined}
                placeholder="跟随平台默认"
                onChange={(value) =>
                  setSettings((prev) => ({ ...prev, commandShell: value ?? '' }))
                }
                options={(shells?.choices ?? []).map((item) => ({
                  value: item.id,
                  disabled: !item.available,
                  label: item.isDefault ? `${item.label}（默认）` : item.label,
                }))}
              />
              <Button type="primary" loading={saving} onClick={() => void save(settings)}>
                保存
              </Button>
            </Space>
            <div className="settings-kv">
              <span>生效 shell</span>
              <span>
                {shells?.effective
                  ? `${shells.effective.label}${shells.fallback ? '（已回落）' : ''}`
                  : '没有可用的 shell'}
              </span>
            </div>
            {shells?.fallback ? (
              <div className="settings-card-desc">
                选中的 shell 当前不可用，已回落到生效 shell。原因：
                {shells.choices.find((item) => item.id === shells.configuredId)?.detail ?? '未找到'}
              </div>
            ) : null}
            {(shells?.choices ?? [])
              .filter((item) => !item.available)
              .map((item) => (
                <div key={item.id} className="settings-kv">
                  <span>{item.label}</span>
                  <span>{item.detail}</span>
                </div>
              ))}
          </section>
        </div>

        <div className="settings-column">
          <section className="settings-card">
            <div className="settings-card-head">外观主题</div>
            <div className="settings-card-desc">选择 Lathe 的亮色或暗色外观。主题偏好保存在此浏览器中。</div>
            <Segmented
              value={mode}
              onChange={(value) => setMode(value as 'dark' | 'light')}
              options={[
                { value: 'dark', label: '暗色' },
                { value: 'light', label: '亮色' },
              ]}
            />
          </section>
          <section className="settings-card">
            <div className="settings-card-head">项目规则注入</div>
            <div className="settings-card-desc">
              工作目录根部的 <code>AGENTS.md</code> 会完整注入系统提示词，不截断；仍受模型上下文窗口限制。
            </div>
            <div className="settings-kv">
              <span>状态</span>
              <span>{runtime?.agentsMDInjected ? '已注入' : '未找到或为空'}</span>
            </div>
            <div className="settings-kv">
              <span>路径</span>
              <code>{runtime?.agentsMDPath || '—'}</code>
            </div>
            <div className="settings-kv">
              <span>注入字符数</span>
              <span>
                {runtime?.agentsMDInjected ? runtime.agentsMDRunes.toLocaleString() : '0'}
              </span>
            </div>
          </section>

          <section className="settings-card">
            <div className="settings-card-head">协议、推理级别与审批档位</div>
            <div className="settings-card-desc">
              以下列出各协议的推理档位。具体模型的可选档位还会根据模型能力库筛选。
            </div>
            {Object.entries(PROTOCOL_LABELS).filter(([protocol]) => !isWeb || !isCLI(protocol)).map(([protocol, label]) => (
              <div key={protocol} className="settings-enum">
                <div className="settings-enum-label">
                  {label}
                  <span className="settings-enum-hint"> {PROTOCOL_HINTS[protocol] ?? ''}</span>
                </div>
                {(levels[protocol] ?? []).map((level) => (
                  <div key={level} className="settings-enum-row">
                    <span className="settings-enum-name">{REASONING_LABELS[level] ?? level}</span>
                    <span className="settings-enum-hint">{reasoningHint(protocol, level)}</span>
                  </div>
                ))}
              </div>
            ))}
            <div className="settings-enum">
              <div className="settings-enum-label">审批档位</div>
              {modes.map((mode) => (
                <div key={mode} className="settings-enum-row">
                  <span className="settings-enum-name">{APPROVAL_LABELS[mode] ?? mode}</span>
                  <span className="settings-enum-hint">{APPROVAL_HINTS[mode] ?? ''}</span>
                </div>
              ))}
            </div>
            <div className="settings-note">
              文件与命令工具都被限制在工作目录内；命令以当前用户身份执行，不提供沙箱，
              审批是唯一防线。
            </div>
          </section>

          {!isWeb && <section className="settings-card">
            <div className="settings-card-head">退出应用</div>
            <div className="settings-card-desc">
              点关闭只会收进托盘，不会退出；托盘图标被 Windows 收进溢出浮层或因故不可见时，
              可以用这里退出。退出会正常关闭数据库（合并 WAL），不会丢弃正在进行的写库。
            </div>
            <div className="settings-actions">
              <Button danger onClick={handleQuit}>
                退出应用
              </Button>
            </div>
          </section>}
        </div>
      </div>

      <DirectoryPicker
        open={pickerOpen}
        initialPath={settings.workDir.trim() || runtime?.workDir || ''}
        title="选择默认工作目录"
        confirmText="用作默认目录"
        onCancel={() => setPickerOpen(false)}
        onConfirm={(path) => {
          setSettings((prev) => ({ ...prev, workDir: path }))
          setPickerOpen(false)
        }}
      />
    </div>
  )
}
