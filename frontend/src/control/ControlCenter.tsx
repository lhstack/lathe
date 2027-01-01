import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { App, Button, Select, Switch, Tooltip } from 'antd'
import {
  AudioOutlined, CheckCircleOutlined, ClockCircleOutlined, CloseOutlined, ControlOutlined,
  DeploymentUnitOutlined, HistoryOutlined, MessageOutlined, PauseOutlined, QuestionCircleOutlined,
  RadarChartOutlined, ReloadOutlined, SettingOutlined, SoundOutlined,
} from '@ant-design/icons'
import { backend, type ControlProgress, type ControlReference, type ControlRequest, type ControlTask, type NativeTool, type ProviderView, type Session } from '../api/backend'
import { EVENT_APPROVAL, EVENT_CONTROL_BACKGROUND, onEvent, type ApprovalPayload } from '../api/events'
import { isWeb } from '../api/web'
import type { AttachmentDraft, AttachmentView, ToolCallView, ViewKey } from '../types/chat'
import { draftToAttachment, newDraftId } from '../lib/images'
import { useAttachmentInput } from '../components/useAttachmentInput'
import MessageComposer, { ComposerSendButton } from '../components/MessageComposer'
import AskDrawer from '../components/AskDrawer'
import MessageList, { type MessageListItem } from '../components/MessageList'
import PolishButton from '../components/PolishButton'
import NativeToolsButton from '../components/NativeToolsButton'
import { availableNativeTools } from '../lib/nativeTools'
import { interruptProgress, useControlProgress } from './useControlProgress'
import ControlMemoryPanel from './ControlMemoryPanel'
import RecordingCard, { type Recording } from './RecordingCard'
import { actionError, humanizeError } from '../lib/errors'
import { actions, commandPrefix, isAction, isMenu, localAction, modelOptions, type Action, type Panel } from './actions'
import ControlPanel, { taskName } from './ControlPanel'
import ControlModelPicker, { invalidControlLevel } from './ControlModelPicker'
import ControlSignal from './ControlSignal'
import ControlInteraction, { type InteractionTarget } from './ControlInteraction'
import { taskKey, useMonitor } from './useMonitor'
import { sourceOptions, useVoice, VoiceSettings } from './voice'
import type { VoicePrefs } from './capture'
import { encodeRecording } from './voiceJobs'
import './control.css'

interface Props {
  active: boolean
  sessions: Session[]
  providers: ProviderView[]
  navigate: (key: ViewKey) => void
  selectSession: (id: string) => void
  createSession: () => void
  deleteSession: (session: Session) => void
  onChanged: () => void
  onAdminChanged: () => void
}
interface Exchange {
  id: string
  runId?: string
  progressId?: string
  progress?: ControlProgress
  question: string
  answer: string
  receipts?: import('../api/backend').ControlRecord['receipts']
  scheduleSources?: import('../api/events').ScheduleSource[]
  recording?: Recording
  attachments?: AttachmentView[]
  seq?: number
  created: number
  stopped?: boolean
  error?: string
  proposal?: Action
  target?: ControlReference
  references?: ControlReference[]
  queries?: string[]
}

type Receipt = NonNullable<Exchange['receipts']>[number]
function mergeReceipts(old: Receipt[] = [], added: Receipt[] = []) {
  return [...new Map([...old, ...added].map(r => [r.callId, r])).values()]
}

const readOnlyTools = new Set(['control', 'session_list', 'session_history', 'session_search', 'session_inspect',
  'control_background_list', 'read', 'read_img', 'read_audio', 'read_video', 'ask_user'])

const modelKey = 'lathe.control.model'
const reasoningKey = 'lathe.control.reasoning'

function loadSelection() {
  try {
    const id = localStorage.getItem(modelKey) || undefined
    return { id, level: id ? localStorage.getItem(reasoningKey) || '' : '', issue: '' }
  } catch { return { id: undefined, level: '', issue: '无法读取主控模型偏好，请重新选择。' } }
}

function newRunId() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, '0')).join('')
}

export default function ControlCenter(props: Props) {
  const { active, sessions, providers, navigate, selectSession } = props
  const { message, modal } = App.useApp()
  const [panel, setPanel] = useState<Panel>()
  const [initialSession, setInitialSession] = useState<string>()
  const commandRequests = useRef(new Map<string, { requestId?: string; shown?: boolean }>())
  const [interaction, setInteraction] = useState<InteractionTarget>()
  const [command, setCommand] = useState('')
  const [config, setConfig] = useState<VoicePrefs['source'] | 'mic'>()
  const [draft, setDraft] = useState('')
  const [turns, setTurns] = useState<Exchange[]>([])
  const [pending, setPending] = useState<Exchange>()
  const [appending, setAppending] = useState(false)
  const { live: liveProgress, latest } = useControlProgress(pending?.progressId)
  const [pinned, setPinned] = useState(true)
  const [polishId, setPolishId] = useState('')
  const [polished, setPolished] = useState(false)
  const [network, setNetwork] = useState<{ key: string; tools: NativeTool[] }>()
  const [files, setFiles] = useState<AttachmentDraft[]>([])
  const { importFiles, dropTarget, readingAttachments } = useAttachmentInput('control', setFiles)
  const [localExcerpt, setLocalExcerpt] = useState(false)
  const [dictated, setDictated] = useState(false)
  const [cutting, setCutting] = useState(false)
  const [executing, setExecuting] = useState(false)
  const [selection, setSelection] = useState(loadSelection)
  const { id: chosen, level: reasoning } = selection
  const [stopping, setStopping] = useState('')
  const [expanded, setExpanded] = useState(false)
  const detailsButton = useRef<HTMLButtonElement>(null)
  const models = modelOptions(providers)
  const modelId = chosen ?? (models.length === 1 ? models[0].value : undefined)
  const selected = models.find(m => m.value === modelId)
  const invalidLevel = invalidControlLevel(selected, reasoning)
  const persistent = selected?.protocol === 'openai-responses' && (reasoning || selected.model.reasoning) === 'persistent'
  const recognized = useCallback((text: string, continuous: boolean) => {
    if (continuous) setDictated(true)
    setDraft(d => d ? `${d} ${text}` : text)
  }, [])
  const target = selected?.audioTarget
  const contextKey = selected?.contextKey
  const polishModel = models.find(m => m.value === polishId)
  const available = availableNativeTools(selected?.model)
  const enabled = network && network.key === contextKey ? available.filter(tool => network.tools.includes(tool)) : []
  const online = enabled.length > 0
  const inFlight = useRef<{ id: string; receipts: Receipt[] } | undefined>(undefined)
  useEffect(() => onEvent<Receipt & { turnId: string }>(EVENT_CONTROL_BACKGROUND, r => {
    const current = inFlight.current
    if (current?.id === r.turnId) current.receipts = mergeReceipts(current.receipts, [r])
    else setTurns(items => items.map(t => t.id === r.turnId ? { ...t, receipts: mergeReceipts(t.receipts, [r]) } : t))
    message.info('主控后台任务 ' + r.target + ' · ' + r.status + ' · ' + r.summary)
  }), [message])
  const [memoryOpen, setMemoryOpen] = useState(false)
  const [restoring, setRestoring] = useState(true)
  const [before, setBefore] = useState(0)
  const [historyError, setHistoryError] = useState('')
  const loadHistory = useCallback(async (cursor: number, stale: () => boolean, sync = false) => {
    if (!sync) setRestoring(true)
    try {
      const rows = await backend.controlHistory(cursor)
      if (stale()) return
      if (!sync) setBefore(rows.length === 40 ? rows[0].seq : 0)
      setHistoryError('')
      const restored: Exchange[] = rows.map(r => ({
        id: r.id, seq: r.seq, created: r.created, answer: r.answer, receipts: r.receipts,
        question: r.attachments?.length && r.question === '［附件］' ? '' : r.question,
        scheduleSources: r.scheduleSources,
        attachments: r.attachments, stopped: r.status === 'interrupted',
        error: ({ error: '这轮执行失败', unknown: '上次执行结果未确认，请核对后再继续', running: '正在执行' } as Record<string,string>)[r.status],
      }))
      setTurns(items => {
        if (!sync) return [...restored, ...items]
        // Keep rich local progress and local-only actions; merge scheduled turns by real ID.
        const known = new Set(items.map(t => t.id))
        const updated = items.map(t => t.error === '正在执行' || t.error === '上次执行结果未确认，请核对后再继续'
          ? restored.find(r => r.id === t.id) ?? t : t)
        return [...updated, ...restored.filter(r => !known.has(r.id) && r.id !== inFlight.current?.id)]
      })
    } catch (err) {
      if (!stale()) setHistoryError(actionError('读取主控历史失败', err))
    } finally { if (!sync && !stale()) setRestoring(false) }
  }, [])
  useEffect(() => {
    let stale = false
    void loadHistory(0, () => stale)
    return () => { stale = true }
  }, [loadHistory])
  const audioIssue = selected?.audioIssue ?? '请先选择支持音频输入的主控模型。'
  const covered = expanded || !!panel || !!interaction || memoryOpen
  const voice = useVoice(active && !config, covered, recognized, audioIssue, target && contextKey)
  const { snapshot, error, refresh, recent, record, outcomes, activity, noticeHolder } = useMonitor(active, sessions, review, voice.notify)
  const running = sessions.filter(s => activity.has(s.id))
  const name = (id: string) => sessions.find(s => s.id === id)?.title || id
  const { prefs, mic, speaking, live } = voice
  const listening = mic !== 'idle' && !live
  const appendId = pending?.progressId ?? (snapshot?.personalId && !turns.some(t => t.id === snapshot.personalId && t.error !== '正在执行') ? snapshot.personalId : undefined)
  const busy = !!pending || !!appendId || executing || restoring || cutting
  const canAppend = !!appendId && !appending && !stopping && !restoring && !executing && !cutting && !files.length
  useEffect(() => {
    if (!active || restoring || pending || (!snapshot?.personalId && !snapshot?.personalRevision)) return
    let stale = false
    void loadHistory(0, () => stale, true)
    return () => { stale = true }
  }, [active, restoring, pending, snapshot?.personalId, snapshot?.personalRevision, loadHistory])
  const dialogue = turns.length > 0 || !!pending
  const direct = prefs.voice && prefs.source === 'direct'
  const liveAudio = !!live && direct
  const recordingMode = liveAudio || !!voice.preview
  const recipient = target && `${target.providerName} · ${target.modelName}（${target.baseURL || 'Codex CLI 当前账号'}）`
  const decisions = snapshot ? snapshot.asks.length + snapshot.approvals.length : undefined
  const phase = live?.muted ? (covered ? '暂停收音' : '播放中 · 暂停收音') : live?.full ? '录音已满 · 暂停追加' : mic !== 'idle' ? {
    authorizing: '等待权限', starting: '正在启动', restarting: '正在重试启动', listening: '聆听中', transcribing: direct ? '处理录音' : '识别中',
  }[mic] : pending ? '思考中' : executing ? '执行中' : speaking ? '播报中' : '待机'
  const detail = mic === 'idle' ? voice.idleStatus
    : mic !== 'listening' ? '' : !live ? '单次录音中' : live.muted || live.full ? ''
    : live.inPhrase ? '正在录入' : live.processing ? '' : '等待说话'
  const mode = live?.muted || live?.full ? 'paused' : mic === 'listening' ? 'listening'
    : speaking ? 'speaking' : busy || mic !== 'idle' ? 'working' : 'idle'

  useEffect(() => {
    if (!active) return
    let closed = false
    setPolishId('')
    backend.controlPolishModel().then(id => { if (!closed) setPolishId(id) })
      .catch(err => { if (!closed) message.error(actionError('读取全局润色模型失败', err)) })
    return () => { closed = true }
  }, [active, message])

  useEffect(() => { setNetwork(undefined) }, [contextKey])

  useEffect(() => {
    if (!active) { setConfig(undefined); setPanel(undefined); setInteraction(undefined); setExpanded(false); setCommand('') }
    if (!active) setPinned(true)
  }, [active])

  // 宽屏自动展示两侧详情，收起按钮随容器布局隐藏后不能继续持有静音。
  useEffect(() => {
    const button = detailsButton.current
    if (!expanded || !button) return
    const observer = new ResizeObserver(() => { if (!button.getClientRects().length) setExpanded(false) })
    observer.observe(button)
    return () => observer.disconnect()
  }, [expanded])

  // 会话命令的绑定等待审批后才返回；只自动展开本人刚申请的、已出现在快照中的逐次审批。
  useEffect(() => {
    if (!active) return
    const requested = commandRequests.current
    const off = onEvent<ApprovalPayload>(EVENT_APPROVAL, p => {
      const command = requested.get(p.sessionId)
      if (command && !command.requestId && p.once && p.toolName === 'run_command_background' && p.requestId) {
        command.requestId = p.requestId
      }
    })
    return () => { off(); requested.clear() }
  }, [active])
  useEffect(() => {
    if (!active || interaction || panel || config || listening) return
    for (const item of snapshot?.approvals ?? []) {
      const command = commandRequests.current.get(item.sessionId)
      if (!command?.requestId || command.shown || item.toolName !== 'run_command_background' || command.requestId !== item.requestId) continue
      command.shown = true
      setInteraction({ ...item, kind: 'approval', requireOnce: true })
      return
    }
  }, [active, snapshot, interaction, panel, config, listening])

  function chooseModel(id: string, level: string) {
    if (id !== chosen && level && !models.find(m => m.value === id)?.levels.includes(level)) {
      message.info('新模型不支持原推理级别，已跟随模型默认值')
      level = ''
    }
    setSelection({ id, level, issue: '' })
    try {
      // 先移除旧覆盖值，写入失败也不会把上一模型的档位套到新模型上。
      localStorage.removeItem(reasoningKey)
      localStorage.setItem(modelKey, id)
      if (level) localStorage.setItem(reasoningKey, level)
    } catch { message.warning('无法保存主控模型与推理级别，修改仅当前窗口生效') }
  }

  const activeAsk = liveProgress?.progress?.ask
  const runId = pending?.runId ?? pending?.progressId
  useEffect(() => {
    if (!runId) return
    const leave = () => { void backend.stopControlReasoning(runId).catch(err => message.error(actionError('停止主控推理失败', err))) }
    window.addEventListener('pagehide', leave)
    return () => window.removeEventListener('pagehide', leave)
  }, [runId, message])

  async function stopReasoning(id: string) {
    if (stopping === id) return
    setStopping(id)
    try { await backend.stopControlReasoning(id) }
    catch (err) {
      setStopping(prev => prev === id ? '' : prev)
      message.error(actionError('停止主控推理失败', err))
    }
  }

  function targetName(ref: ControlReference) {
    return `${ref.ref} · ${name(ref.sessionId)}${ref.task ? ` · ${taskName(ref.task)}` : ''}`
  }

  function proposalCard(turn: Exchange) {
    const action = turn.proposal
    if (!action) return null
    const ref = turn.target
    const task = ref?.task
    const outcome = task && outcomes.get(taskKey(task))
    const missing = ref && !sessions.some(s => s.id === ref.sessionId)
    const expired = task && snapshot && !snapshot.tasks.some(t => taskKey(t) === taskKey(task))
    return <div className="cc-proposal">
      {ref && <span>{targetName(ref)}</span>}
      {outcome || missing || expired ? <strong>{outcome || (missing ? '目标会话已失效' : '任务已结束或目标已变化')}</strong>
        : <Button disabled={busy} onClick={() => task ? stop(task) : open(action, '', ref?.sessionId)}>{actions[action]} →</Button>}
    </div>
  }

  function review(item: InteractionTarget) {
    if (interaction || config) return
    if (listening) voice.cancel()
    setPanel(undefined)
    setInteraction(item)
  }

  function select(id: string) {
    setPanel(undefined)
    record('打开会话')
    selectSession(id)
  }

  function stop(task: ControlTask) {
    modal.confirm({
      title: '确认停止后台任务？',
      content: <div className="control-dialog">会话：{name(task.sessionId)} · {task.sessionId}<br />{taskName(task)}<br />将中止此任务，已产生的文件或其他更改不会撤回。</div>,
      okText: '停止任务', okButtonProps: { danger: true }, cancelText: '取消',
      onOk: async () => {
        setExecuting(true)
        try {
          const current = await backend.controlStatus()
          if (!current.tasks.some(t => taskKey(t) === taskKey(task))) throw new Error('该任务已结束或目标发生变化，请刷新后重试')
          if (task.kind === 'command') await backend.stopBackgroundTask(task.sessionId, task.id)
          else if (task.kind === 'subagent') await backend.stopSubagentTask(task.sessionId, task.id)
          else throw new Error('未知任务类型')
          record('已请求停止后台任务')
          message.success('已发送停止请求')
        } catch (e) { message.error(actionError('停止任务失败', e)) }
        finally { setExecuting(false); void refresh() }
      },
    })
  }

  function open(action: Action, userCommand = '', sessionId?: string) {
    if (!live || action === 'voice' || action === 'terminal' || action === 'create' || isMenu(action)) voice.cancel()
    record(`打开${actions[action]}`)
    if (action === 'voice') { setConfig(prefs.source); return }
    if (action === 'create') { props.createSession(); return }
    if (action === 'command') setCommand(userCommand)
    if (action === 'terminal') {
      modal.confirm({ title: '打开交互终端？', content: '将打开应用的本机终端。主控不会传入或执行命令，请在终端中自行核对工作目录和命令。',
        okText: '打开终端', cancelText: '取消', onOk: () => navigate('terminal') })
      return
    }
    if (isMenu(action)) { navigate(action); return }
    setInitialSession(sessionId)
    if (['status', 'approvals', 'questions', 'stop'].includes(action)) void refresh()
    setPanel(action)
  }

  async function requestCommand(id: string, text: string) {
    if (commandRequests.current.has(id)) { message.warning('此会话已有命令等待审批'); return }
    const command = {}
    commandRequests.current.set(id, command)
    setCommand('')
    setPanel(undefined)
    try {
      const started = await backend.requestControlCommand(id, text)
      const result = started ? '后台命令已启动' : '已拒绝执行后台命令'
      record(result)
      message.info(result)
    } catch (e) {
      record('后台命令申请未完成')
      message.error(actionError('后台命令申请未完成', e))
    } finally {
      if (commandRequests.current.get(id) === command) commandRequests.current.delete(id)
      void refresh()
    }
  }

  function append(turn: Exchange) {
    const current = inFlight.current
    const receipts = current?.id === turn.id ? mergeReceipts(turn.receipts, current.receipts) : turn.receipts
    setTurns(items => [...items, { ...turn, receipts }])
  }

  function insert(text: string) {
    if (!text.trim()) return message.warning('请先选择要加入草稿的内容')
    const next = draft ? `${draft}\n${text}` : text
    if (next.length > 8192) return message.warning('草稿最多 8192 个字符，请缩小选择范围')
    setDraft(next)
    setLocalExcerpt(true)
  }

  async function send(withRecording = false) {
    const text = draft.trim()
    if (appendId && !withRecording) {
      if (!canAppend || !text || listening || recordingMode || readingAttachments()) return
      setAppending(true)
      try {
        await backend.appendControl(appendId, text)
        setDraft(d => d === draft ? '' : d)
        setPending(p => p?.id === appendId ? { ...p, question: `${p.question}\n\n［追加］${text}` } : p)
        message.success('已追加到当前轮')
      } catch (err) { message.error(actionError('追加主控消息失败', err)) }
      finally { setAppending(false) }
      return
    }
    if (busy) return message.info('主控请求尚未结束，请稍后发送')
    if (listening || recordingMode !== withRecording || readingAttachments()) return
    if (draft.length > 8192) return message.warning('草稿超过 8192 个字符，请校对并分段发送')
    if (!text && !withRecording && !files.length) return
    if (files.length && withRecording) return message.warning('录音直发与附件请分开发送')
    if (files.length > 12 || files.reduce((total, f) => total + f.bytes, 0) > 32 * 1024 * 1024) {
      return message.warning('主控单次最多发送 12 个附件、合计 32 MiB')
    }
    const id = newDraftId()
    const question = text
    const skipShortcut = withRecording || files.length || localExcerpt || dictated || online || polished
    const local = skipShortcut ? undefined : localAction(text)
    const action = !isWeb && selected && local === 'command' && text.replace(commandPrefix, '').trim() ? undefined : local
    setPinned(true)
    voice.beforeSend()
    if (action) {
      setDraft('')
      if (action !== 'status') { open(action, action === 'command' ? question.replace(commandPrefix, '') : ''); return }
      setExecuting(true)
      const current = await refresh()
      setExecuting(false)
      if (!current) { setDraft(d => d || question); return }
      const answer = `运行中的会话 ${current.running} 个，后台任务 ${current.tasks.length} 项，排队消息 ${current.queued} 条，待审批 ${current.approvals.length} 项，待回答 ${current.asks.length} 项。`
      append({ id, question, answer, created: Date.now(), proposal: 'status' })
      record('查询运行状态')
      voice.reply(answer)
      return
    }
    if (!selected) { message.warning('请先选择主控对话模型，或输入「运行状态」等本地操作'); return }
    if (invalidLevel) return message.warning('主控推理级别不可用，请重新选择')
    const runId = persistent ? newRunId() : undefined
    let recording: Recording | undefined
    if (withRecording) {
      if (!target) return
      setCutting(true)
      try { recording = await voice.takeRecording() }
      finally { setCutting(false) }
      if (!recording) return
    }
    const audio = recording && target ? { ...target, mimeType: 'audio/wav' as const, base64Data: encodeRecording(recording.wav) } : undefined
    const progressId = newRunId()
    const request: ControlRequest = { modelId: selected.value, text, personal: true, history: [], progressId }
    if (online) request.nativeTools = enabled
    if (reasoning) request.reasoning = reasoning
    if (runId) request.runId = runId
    if (audio) request.audio = audio
    if (files.length) request.files = files.map(f => ({ name: f.name, mimeType: f.mimeType, base64Data: f.dataUrl }))
    const exchange: Exchange = {
      id: progressId, question, answer: '', created: Date.now(), attachments: files.map(draftToAttachment), recording, runId, progressId,
    }
    let finalProgress: ControlProgress | undefined
    inFlight.current = { id: progressId, receipts: [] }
    setPending(exchange)
    setDraft('')
    setLocalExcerpt(false)
    setPolished(false)
    setDictated(false)
    setFiles([])
    try {
      const result = await backend.controlChat(request)
      finalProgress = result.progress
      if (result.receipts) inFlight.current.receipts = mergeReceipts(result.receipts, inFlight.current.receipts)
      result.warnings?.forEach(warning => message.warning(warning))
      if (result.failure) throw new Error(result.failure)
      const completed = { ...exchange, question: result.question ?? question, scheduleSources: result.scheduleSources, progressId: undefined, progress: finalProgress, queries: result.queries }
      if (result.stopped) {
        append({ ...completed, recording: undefined, stopped: true, answer: '主控推理已停止' })
        record('主控推理已停止')
        return
      }
      if (result.proposal !== undefined) {
        if (!isAction(result.proposal)) throw new Error('未知操作，已拦截')
        const ref = result.references?.find(r => r.ref === result.targetRef)
        if (result.targetRef && (!ref?.sessionId || !['stop', 'sessions', 'model', 'tools', 'delete', 'command'].includes(result.proposal)
          || (result.proposal === 'stop') !== !!ref.task || (ref.task && ref.task.sessionId !== ref.sessionId))) throw new Error('无效的主控目标，已拦截')
        if (ref?.task) void refresh()
        append({ ...completed, answer: '请核对以下建议，尚未执行。', proposal: result.proposal, target: ref })
        voice.reply(`建议操作：${actions[result.proposal]}。请在屏幕上确认。`)
      } else {
        if (!result.text?.trim()) throw new Error('未收到主控回答')
        const ranBash = finalProgress?.tools?.some(tool => tool.name === 'bash')
        append({ ...completed, answer: result.text, references: result.references })
        voice.reply(ranBash || localExcerpt ? '主控已回复，请在屏幕上查看。' : result.text)
      }
      record('主控回复完成')
    } catch (e) {
      const interrupted = latest.current?.id === progressId ? interruptProgress(latest.current.progress) : undefined
      const progress = finalProgress ?? interrupted
      const attemptedAction = progress?.tools?.some(tool => !readOnlyTools.has(tool.name))
      append({ id: progressId, question, answer: '', created: exchange.created, progress,
        attachments: progress || attemptedAction ? exchange.attachments : undefined, error: humanizeError(e, '主控请求失败') })
      // 命令可能已产生副作用，后续请求失败时保留工具结果，不把它重新放进待发送草稿。
      if (!attemptedAction) {
        if (files.length) setFiles(prev => [...files, ...prev])
        setDraft(d => dictated && d && text ? `${text} ${d}` : d || text)
        if (localExcerpt) setLocalExcerpt(true)
        if (polished) setPolished(true)
        if (dictated) setDictated(true)
      }
      record('主控请求失败')
    } finally {
      const progress = finalProgress ?? (latest.current?.id === progressId ? latest.current.progress : undefined)
      const actions = [...(progress?.tools ?? []), ...(inFlight.current?.receipts ?? [])]
      inFlight.current = undefined
      setPending(undefined)
      setStopping('')
      if (actions.some(t => t.name === 'control_admin')) props.onAdminChanged()
      else if (actions.some(t => t.name.startsWith('session_') && !readOnlyTools.has(t.name))) props.onChanged()
      if (actions.some(t => t.name.startsWith('session_') || t.name === 'control_admin')) void refresh()
    }
  }

  const history = useMemo(() => turns.map(t => toMessages(t, t.progress)), [turns])

  // 切换页面时保留已发送问答，卸载播放器并释放麦克风。
  if (!active) return speaking ? <button aria-label="停止播报" className="cc-interrupt" onClick={voice.interrupt}><PauseOutlined /> 停止播报</button> : null
  const endLabel = direct ? '结束录音' : prefs.source === 'custom' ? '结束并上传识别' : '结束识别'
  const micLabel = !prefs.voice ? '设置语音对话' : listening ? endLabel : '开始语音输入'
  const microphone = live && <div className="cc-mic-pause" role="status">
    {live.muted ? '常驻麦克风 · 暂停收音' : '正在暂停收音…'}
    <Button size="small" danger onClick={voice.cancel}>关闭常驻麦克风</Button>
  </div>
  function changeSource(source: VoicePrefs['source']) {
    if (source === 'custom' || source === 'whisper') { setConfig(source); return }
    voice.save({ ...prefs, source, token: '' })
  }
  async function openMicrophoneSettings() {
    try { await backend.openMicrophoneSettings() }
    catch (err) { message.error(actionError('打开 Windows 麦克风设置失败', err)) }
  }
  async function clearLog() {
    setRestoring(true)
    try { await backend.newControlThread() }
    catch (err) { message.error(actionError('新建主控对话失败', err)); return }
    finally { setRestoring(false) }
    setBefore(0)
    setHistoryError('')
    voice.interrupt()
    if (liveAudio) voice.clearRecording()
    else if (!live) voice.cancel()
    setTurns([])
  }
  const items: MessageListItem[] = []
  function addMessages(t: Exchange, [user, assistant]: ReturnType<typeof toMessages>) {
    const recording = t.recording && (t === pending ? '正在发送录音…'
      : <RecordingCard recording={t.recording} onPlayback={voice.onPlayback} insert={insert} />)
    const progress = t === pending ? liveProgress?.progress : t.progress
    const notices = t.receipts?.filter(r => r.callId.startsWith('background:'))
    items.push(recording ? { ...user, extra: recording } : user)
    if (t !== pending && !progress?.limited && !t.queries?.length && !notices?.length && !t.proposal && !t.references?.length) {
      items.push(assistant)
      return
    }
    items.push({ ...assistant, extra: <>
      {t === pending && !activeAsk && <div className="cc-thinking" role="status">{stopping ? '正在停止…' : '主控思考中…'}</div>}
      {t === pending && liveProgress?.issue && <small role="alert">{liveProgress.issue}</small>}
      {progress?.limited && <small>过程内容较长，仅展示部分记录。</small>}
      {!!t.queries?.length && !assistant.tools.length && <small className="cc-caption">已查询：{t.queries.join(' / ')}</small>}
      {t === pending && t.progressId && progress?.providerInput && !stopping &&
        <ProviderInput key={progress.providerInput.requestId} progressId={t.progressId} target={progress.providerInput} />}
      {t === pending && activeAsk && t.progressId && !stopping && <AskDrawer asks={[activeAsk]} onAnswer={async (ask, answer) => {
        try { await backend.resolveControlAsk(t.progressId!, ask.requestId, answer) }
        catch (err) { message.error(actionError('提交主控回答失败', err)) }
      }} />}
      {!!notices?.length && <details><summary>执行记录 · {notices.length}</summary>{notices.map(r =>
        <div key={r.callId} style={{ overflowWrap: 'anywhere' }}>{r.name} · {r.status} {r.target} {r.summary}</div>)}</details>}
      {proposalCard(t)}
      {!!t.references?.length && <details><summary>对应会话与任务 · {t.references.length}</summary>
        {t.references.map(ref => <div key={ref.ref}>{targetName(ref)}</div>)}
      </details>}
    </> })
  }
  turns.forEach((turn, index) => addMessages(turn, history[index]))
  if (pending) addMessages(pending, toMessages(pending, liveProgress?.progress))
  return <main className="page-pane control-center" aria-label="主控中心">
    {noticeHolder}
    {memoryOpen && <ControlMemoryPanel close={() => setMemoryOpen(false)} />}
    <div className="cc-console" data-mode={mode}>
      <header className="cc-head page-head">
        <h1 className="page-title"><RadarChartOutlined />主控中心</h1>
        {models.length > 0 && <ControlModelPicker providers={providers} selected={selected} reasoning={reasoning}
          disabled={busy} change={chooseModel} />}
        {runId && <div className="cc-running" role="status">
          {activeAsk ? '等待回答' : pending?.runId ? '持久化推理中' : '执行中'}
          <Button danger size="small" disabled={stopping === runId} onClick={() => void stopReasoning(runId)}>
            {stopping === runId ? '正在停止…' : '停止推理'}
          </Button>
        </div>}
        <div className="cc-options">
          <Button size="small" type="text" onClick={() => setMemoryOpen(true)} aria-label="长期记忆">记忆</Button>
          <span><Switch size="small" aria-label="语音对话" checked={prefs.voice} onChange={voice.toggleVoice} /> 语音对话</span>
          <span><Switch size="small" aria-label="完成播报" checked={prefs.notice} onChange={voice.toggleNotice} /> 完成播报</span>
        </div>
        <div className="cc-head-actions">
          <Button type="text" aria-label="语音设置" onClick={() => open('voice')} icon={<SettingOutlined />} />
          <Tooltip title="新建主控对话，保留长期记忆和过往记录">
            <Button type="text" aria-label="新建主控对话" icon={<MessageOutlined />} disabled={busy || (!dialogue && !voice.preview)} onClick={clearLog} />
          </Tooltip>
        </div>
      </header>
      <div className={`cc-grid${expanded ? ' is-expanded' : ''}`}>
        <section className={`cc-core${dialogue ? ' is-compact' : ''}`} {...dropTarget(!recordingMode && !busy)}>
          <div className="cc-orbit">
            <ControlSignal level={mic === 'listening' && !live?.muted && !live?.full ? voice.level : undefined} />
            <div className="cc-readout">
              <div role="status">
                <strong>{phase}</strong>
                {detail && <span>{detail}</span>}
                {live?.processing && <span>本机转写中</span>}
              </div>
              {mic === 'listening' && voice.level !== undefined && <span className="cc-level" role="meter" aria-label="麦克风输入音量" aria-valuemin={0} aria-valuemax={100} aria-valuenow={voice.level}>
                <span style={{ width: `${voice.level}%` }} />
              </span>}
            </div>
            {(!voice.preview || live) && <div className="cc-source">
              {live ? <span className="cc-source-name">{sourceOptions.find(option => option.value === prefs.source)?.label}</span>
                : prefs.voice && <Select aria-label="麦克风输入方式" size="small" disabled={listening || busy} value={prefs.source} options={[...sourceOptions]} onChange={changeSource} />}
              {!live && <Button aria-label={micLabel} title={!prefs.voice || listening ? micLabel : '开始单次录音'} type={listening ? 'primary' : 'default'} disabled={busy || (listening && mic !== 'listening')}
                onClick={() => !prefs.voice ? setConfig('mic') : listening ? voice.finish() : voice.start()} icon={listening ? <PauseOutlined /> : <AudioOutlined />}>
                {!prefs.voice ? '设置语音' : listening ? endLabel : '单次录音'}
              </Button>}
              {prefs.voice && prefs.source === 'whisper' && !live && !listening && <Button size="small" onClick={() => open('voice')}>管理本地模型</Button>}
              {prefs.voice && prefs.source !== 'custom' && !listening && (live
                ? <Button danger size="small" onClick={voice.cancel}>关闭常驻麦克风</Button>
                : <Button size="small" disabled={busy} title="持续采集，自动分句，手动发送" onClick={() => {
                  if (direct && (files.length || readingAttachments())) return message.warning('录音直发与附件请分开发送')
                  voice.startListening()
                }}>开启常驻麦克风</Button>)}
              {listening && <Button size="small" onClick={voice.cancel}>{direct ? '取消录音' : '取消识别'}</Button>}
              {prefs.voice && prefs.source === 'custom' && <small>{mic === 'transcribing' ? '提交识别中' : '结束后上传至'} {prefs.endpoint}</small>}
            </div>}
          </div>
          {!!decisions && !listening && <button className="cc-decision" onClick={() => open('status')}>
            <ClockCircleOutlined /> {decisions} 项待你处理 <span>查看 →</span>
          </button>}
          {voice.hint && <div className="cc-hint" role="alert">
            {voice.hint}
            {voice.denied && <Button type="link" size="small" onClick={openMicrophoneSettings}>打开 Windows 麦克风设置</Button>}
            {voice.chooseInput && <>
              <Button type="link" size="small" disabled={busy} onClick={() => changeSource('whisper')}>配置本地 Whisper</Button>
              {target && <Button type="link" size="small" disabled={busy} onClick={() => changeSource('direct')}>切换到音频直发</Button>}
            </>}
          </div>}
          {historyError && <div className="cc-error" role="alert">{historyError} <Button size="small" disabled={busy} onClick={() => void loadHistory(before, () => false)}>重试</Button></div>}
          {selection.issue && <div className="cc-hint" role="alert">{selection.issue}</div>}
          {!models.length && <button className="cc-guide" onClick={() => open('providers')}>尚未配置对话模型 · 前往供应商配置</button>}
          {!!files.length && <small className="cc-hint">
            先向模型发送附件清单，包含文件名和绝对路径，按需读取内容。主控对话共用附件目录和默认工作目录，新建对话不会删除历史附件。
            {selected?.protocol === 'codex-cli' && 'Codex CLI 可能多次上传。'}
          </small>}
          {selected?.protocol === 'codex-cli' && direct && <small className="cc-hint">
            录音将直接发送。Codex CLI 可能多次上传；录音不写入主控历史。
          </small>}
          {!!models.length && !selected && chosen && <span className="cc-hint">上次的主控模型已不可用，请重新选择。</span>}
          {dialogue && <MessageList
            className="cc-log" role="log" textOnly attachmentScope="control"
            items={items}
            pinned={pinned} onAtBottomChange={setPinned}
            hasOlderMessages={before > 0} loadingOlderMessages={restoring}
            onLoadOlder={() => { if (!restoring) void loadHistory(before, () => false) }}
          />}
          {draft.length > 8192 && <small className="cc-error" role="alert">草稿超过 8192 个字符，请分段发送</small>}
          {recordingMode && (!!voice.preview || !!live?.duration) && <div className="cc-recording">
            <span>尚未发送 · 接收方：{recipient}</span>
            {live && <strong>{(live.duration / 1000).toFixed(1)} / 60 秒 · {live.full ? '已满，请发送或清空' : live.inPhrase ? '停顿后可试听' : '继续说话可追加'}</strong>}
            {voice.preview && <audio ref={voice.playback} controls controlsList="nodownload" aria-label="试听录音" src={voice.preview}
              onPlay={e => voice.onPlayback(e.currentTarget, true)} onPause={e => voice.onPlayback(e.currentTarget, false)}
              onEnded={e => voice.onPlayback(e.currentTarget, false)} onError={e => voice.onPlayback(e.currentTarget, false)} />}
            {live ? <button disabled={!live.duration || cutting} onClick={voice.clearRecording}>清空录音</button> : <>
              <button onClick={voice.start}>重新录制</button>
              <button onClick={voice.discard}>删除录音</button>
            </>}
          </div>}
          <MessageComposer
            aria-label="主控输入" placeholder={appendId ? '追加文字到当前轮' : recordingMode ? '补充文字（可选）' : '输入问题或操作，可粘贴或拖入附件'}
            value={draft} maxLength={8192} readOnly={cutting}
            onChange={e => {
              setDraft(e.target.value)
              if (!e.target.value) { setLocalExcerpt(false); setDictated(false); setPolished(false) }
            }}
            onEnter={recordingMode ? undefined : () => void send()}
            drafts={files} onRemove={id => setFiles(prev => prev.filter(file => file.id !== id))}
            hideAttachment={recordingMode} attachmentLabel="添加主控附件"
            importFiles={!recordingMode && !busy ? importFiles : undefined}
            hint={appendId ? 'Enter 追加文字 · 不代替审批或问题回答' : recordingMode ? '仅点击按钮发送录音' : 'Shift+Enter 换行 · 对话保存在本机，切换模型保留记忆'}
            tools={selected && <NativeToolsButton key={contextKey} available={available} enabled={enabled}
              saving={busy} running={false} deepSeek={selected.protocol === 'deepseek-responses'}
              reasoning={reasoning || selected.model.reasoning || ''} onChange={tools => setNetwork({ key: selected.contextKey, tools })} />}
          >
            {polishModel && !cutting && <PolishButton key={polishModel.value} sessionId={null} modelId={polishModel.value}
              modelLabel={polishModel.label} text={draft} files={files} reading={readingAttachments}
              apply={(text, attachments) => { setDraft(text); setFiles(attachments); setPolished(true) }} />}
            {speaking && <button type="button" className="stop-btn" aria-label="停止播报" onClick={voice.interrupt}><SoundOutlined /> 停止播报</button>}
            {recordingMode
              ? <Button type="primary" size="small" className="cc-send-audio" disabled={!target || busy || listening || (liveAudio && !live.duration)} onClick={() => void send(true)}>发送录音</Button>
              : appendId ? <ComposerSendButton hint="追加到当前轮 (Enter)" label={appending ? '正在追加' : '追加到当前轮'} disabled={!draft.trim() || !canAppend || listening} onClick={() => void send()} />
              : <ComposerSendButton label="发送主控消息" disabled={(!draft.trim() && !files.length) || busy || listening} onClick={() => void send()} />}
          </MessageComposer>
        </section>
        {expanded && !panel && !interaction && microphone}
        <button ref={detailsButton} className="cc-expand" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
          {expanded ? <CloseOutlined /> : <ControlOutlined />} 运行详情 · 会话 {running.length} / 任务 {snapshot?.tasks.length ?? '—'} / 待处理 {decisions ?? '—'}
        </button>
        <aside className="cc-side cc-left" aria-label="运行概览">
          <section><h2><MessageOutlined />活跃会话 <em>{running.length}</em>{!!snapshot?.queued && <small>排队 {snapshot.queued}</small>}</h2>
            {running.map(s => <button className="cc-session" key={s.id} onClick={() => select(s.id)}>
              <span>{s.title || '未命名'}</span>
              <small>{activity.get(s.id)}</small>
            </button>)}
          </section>
          <section><h2><DeploymentUnitOutlined />后台任务 <em>{snapshot?.tasks.length ?? '—'}</em><Button type="text" size="small" aria-label="刷新运行状态" onClick={() => void refresh()} icon={<ReloadOutlined />} /></h2>
            {error && <small role="alert">{error}</small>}
            {snapshot?.tasks.map(t => <button key={`${t.sessionId}:${t.kind}:${t.id}`} onClick={() => stop(t)}>{name(t.sessionId)} · {taskName(t)} · 停止</button>)}
          </section>
        </aside>
        <aside className="cc-side cc-right" aria-label="待办与动态">
          <section className={snapshot?.approvals.length ? 'has-decisions' : ''}><h2><CheckCircleOutlined />待审批 <em>{snapshot?.approvals.length ?? '—'}</em></h2>
            {snapshot?.approvals.map(a => <button key={a.requestId} onClick={() => review({ ...a, kind: 'approval' })}>{name(a.sessionId)} · {a.toolName} · 查看并审批 →</button>)}
          </section>
          <section className={snapshot?.asks.length ? 'has-decisions' : ''}>
            <h2><QuestionCircleOutlined />待回答 <em>{snapshot?.asks.length ?? '—'}</em></h2>
            {snapshot?.asks.map(a => <button key={a.requestId} onClick={() => review({ ...a, kind: 'ask' })}>{name(a.sessionId)} · 查看并回答 →</button>)}
          </section>
          <section className="cc-recent"><h2><HistoryOutlined />最近操作 <em>{recent.length}</em></h2>
            {recent.map((item, i) => <small key={i}>{item}</small>)}
          </section>
        </aside>
      </div>
    </div>
    {panel && <ControlPanel microphone={microphone} panel={panel} sessions={sessions} providers={providers} snapshot={snapshot} activity={activity} error={error}
      initialSession={initialSession} initialCommand={command} requestCommand={requestCommand} review={review}
      close={() => setPanel(undefined)} select={select} stop={stop} remove={props.deleteSession} changed={props.onChanged} record={record} />}
    {interaction && <ControlInteraction microphone={microphone} key={interaction.requestId} target={interaction} snapshot={snapshot}
      session={sessions.find(s => s.id === interaction.sessionId)} close={() => setInteraction(item => item === interaction ? undefined : item)}
      select={select} refresh={refresh} record={record} />}
    {config && <VoiceSettings prefs={prefs} initialSource={config === 'mic' ? prefs.source : config} enable={config === 'mic'}
      recipient={recipient} audioIssue={audioIssue} close={() => setConfig(undefined)} save={voice.save} />}
  </main>
}

function ProviderInput({ progressId, target }: { progressId: string; target: NonNullable<ControlProgress['providerInput']> }) {
  const { message } = App.useApp()
  const field = useRef<HTMLInputElement>(null)
  const [sent, setSent] = useState(false)
  async function submit(cancel: boolean) {
    const input = field.current
    if (!input || sent) return
    const key = cancel ? '' : input.value.trim()
    if (!cancel && !key) return message.warning('请输入 API Key 或取消保存')
    input.value = ''
    setSent(true)
    try { await backend.submitControlProviderKey(progressId, target.requestId, key) }
    catch { setSent(false); message.error('提交凭据失败，请核对供应商状态') }
  }
  return <form onSubmit={e => { e.preventDefault(); void submit(false) }} style={{ overflowWrap: 'anywhere' }}>
    <p>供应商：{target.name} · {target.protocol} · {target.baseURL || '协议默认地址'}</p>
    <p>密钥直接交给供应商设置，不发给主控模型。请核对服务地址。</p>
    <input type="password" aria-label="供应商 API Key" autoComplete="new-password" ref={field} disabled={sent} maxLength={8192} />
    <Button htmlType="submit" type="primary" disabled={sent}>保存供应商</Button>
    <Button htmlType="button" disabled={sent} onClick={() => void submit(true)}>取消保存</Button>
  </form>
}

function toMessages(turn: Exchange, progress?: ControlProgress): [MessageListItem, MessageListItem] {
  const user: MessageListItem = {
    id: `user-${turn.id}`, seq: turn.seq ?? 0, role: 'user', content: turn.question, attachments: turn.attachments ?? [],
    scheduleSources: turn.scheduleSources,
    createdAt: turn.created, pending: false, stopped: false, continued: false, error: '', feedback: '',
    reasoning: '', tools: [], durationMs: 0, promptTokens: 0, completionTokens: 0,
  }
  const assistant: MessageListItem = {
    ...user, id: `assistant-${turn.id}`, role: 'assistant', turnUserSeq: user.seq, attachments: [],
    content: [progress?.text, turn.answer].filter(Boolean).join('\n\n'),
    pending: !!turn.progressId, stopped: !!turn.stopped, error: turn.error ?? '',
    reasoning: progress?.reasoning ?? '', searches: progress?.searches,
    tools: controlTools(progress?.tools, turn.receipts),
  }
  return [user, assistant]
}

// 新回执携带工具卡的展示 ID。后台完成通知单独呈现，不重复计算为一次调用。
function controlTools(live: ToolCallView[] = [], receipts: Receipt[] = []): ToolCallView[] {
  const tools = new Map(live.map(tool => [tool.callId, tool]))
  for (const r of receipts) {
    if (r.callId.startsWith('background:')) continue
    if (r.tool) {
      if (!tools.has(r.tool.callId)) tools.set(r.tool.callId, r.tool)
      continue
    }
    // 旧记录只有目标、执行状态和摘要。没有保存的参数和输出保持为空。
    const callId = 'receipt-' + r.callId
    const status = receiptStatus(r.status)
    tools.set(callId, {
      callId, index: tools.size, name: r.name, arguments: r.target, content: r.summary,
      status, durationMs: 0, error: r.status === 'unknown' ? '上次执行结果未确认' : '',
    })
  }
  return [...tools.values()]
}

function receiptStatus(status: string): ToolCallView['status'] {
  switch (status) {
    case 'ok': case 'running': case 'interrupted': case 'denied': case 'cancelled': return status
    case 'success': return 'ok'
    case 'duplicate': return 'cancelled'
    case 'stopped': return 'interrupted'
    default: return 'error'
  }
}
