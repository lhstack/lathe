import { App as AntApp, Button, Space, Typography } from 'antd'
import { CloseOutlined, PlayCircleOutlined } from '@ant-design/icons'
import { FitAddon } from '@xterm/addon-fit'
import { Terminal } from '@xterm/xterm'
import { useEffect, useRef, useState } from 'react'
import { backend, type TerminalSnapshot } from '../api/backend'
import { isWeb } from '../api/web'
import { actionError } from '../lib/errors'
import { useThemeMode } from '../theme'
import '@xterm/xterm/css/xterm.css'

const { Text } = Typography

export default function TerminalPanel() {
  const { message } = AntApp.useApp()
  const { mode } = useThemeMode()
  const host = useRef<HTMLDivElement>(null)
  const terminalRef = useRef<Terminal | null>(null)
  const fitRef = useRef<FitAddon | null>(null)
  const sessionRef = useRef('')
  const offsetRef = useRef(0)
  const [starting, setStarting] = useState(true)
  const [running, setRunning] = useState(false)
  const [generation, setGeneration] = useState(0)
  const [info, setInfo] = useState<TerminalSnapshot | null>(null)

  useEffect(() => {
    const terminal = new Terminal({
      cursorBlink: true,
      cursorStyle: 'bar',
      cursorWidth: 2,
      convertEol: true,
      fontFamily: "ui-monospace, 'SFMono-Regular', 'SF Mono', Menlo, Monaco, Consolas, 'Liberation Mono', monospace",
      fontSize: 12,
      lineHeight: 1.2,
      letterSpacing: 0,
      scrollback: 2000,
      theme: {
        background: mode === 'light' ? '#f4f6f9' : '#0d0d0f',
        foreground: mode === 'light' ? '#20242b' : '#ededf2',
        cursor: mode === 'light' ? '#356fd1' : '#5b8def',
        selectionBackground: mode === 'light' ? 'rgba(53, 111, 209, 0.22)' : 'rgba(91, 141, 239, 0.28)',
      },
    })
    const fit = new FitAddon()
    terminal.loadAddon(fit)
    terminalRef.current = terminal
    fitRef.current = fit
    if (host.current) terminal.open(host.current)

    let active = true
    const copyDesktopSelection = async (text: string) => {
      try {
        if (!await window.runtime?.ClipboardSetText(text)) throw new Error('系统剪贴板写入失败')
      } catch (err) {
        if (active) message.error(actionError('复制终端选区失败', err))
      }
    }
    terminal.attachCustomKeyEventHandler(event => {
      if (event.type !== 'keydown' || event.altKey || !(event.ctrlKey || event.metaKey)) return true
      const key = event.key.toLowerCase()
      const copy = key === 'c' && terminal.hasSelection()
      if (!isWeb) {
        if (!copy || !event.ctrlKey || event.metaKey) return true
        // 拦截必须同步完成，剪贴板失败也不能把 Ctrl+C 送给前台进程。
        event.preventDefault()
        void copyDesktopSelection(terminal.getSelection())
        return false
      }
      if (!copy && key !== 'v') return true
      const clipboard = navigator.clipboard
      // 非安全上下文由浏览器原生 copy/paste 事件交给 xterm，不能把 Ctrl+V 作为控制字节发送。
      if (!clipboard) {
        if (event.shiftKey) message.warning('剪贴板不可用，请使用浏览器菜单复制或粘贴')
        return false
      }
      event.preventDefault()
      const id = sessionRef.current
      const operation = copy ? clipboard.writeText(terminal.getSelection()) : clipboard.readText().then(text => {
        if (active && id && id === sessionRef.current) terminal.paste(text)
      })
      void operation.catch(err => {
        if (active) message.error(actionError(`${copy ? '复制' : '粘贴'}失败，请允许剪贴板访问或使用浏览器菜单`, err))
      })
      return false
    })
    const writeSnapshot = (snapshot: TerminalSnapshot) => {
      // 主屏清除可能连同退出备用屏的序列一起被裁掉；先终止半截 CSI，再回到主屏。
      if (snapshot.cleared) terminal.write('\x18\x1b[?1049l\x1b[H\x1b[2J\x1b[3J')
      if (snapshot.outputTruncated) terminal.writeln('\r\n[终端输出过多，较早内容已截断]')
      if (snapshot.output) terminal.write(snapshot.output)
    }
    let inputBuffer = ''
    let inputTimer = 0
    let inputSending = false
    const sendInput = async () => {
      if (!active || inputSending) return
      const id = sessionRef.current
      if (!id || !inputBuffer) return
      inputSending = true
      try {
        while (active && sessionRef.current === id && inputBuffer) {
          const data = inputBuffer
          inputBuffer = ''
          await backend.writeTerminal(id, data)
        }
      } catch (err) {
        if (active) message.error(actionError('发送终端输入失败', err))
      } finally {
        inputSending = false
      }
    }
    const input = terminal.onData((data) => {
      inputBuffer += data
      window.clearTimeout(inputTimer)
      inputTimer = window.setTimeout(() => void sendInput(), 8)
    })

    let resizeTimer = 0
    let sentCols = 0
    let sentRows = 0
    const fitAndResize = () => {
      if (!active || !sessionRef.current) return
      try {
        fit.fit()
        if (terminal.cols === sentCols && terminal.rows === sentRows) return
        sentCols = terminal.cols
        sentRows = terminal.rows
        void backend.resizeTerminal(sessionRef.current, sentCols, sentRows).catch(() => {})
      } catch { /* 容器尚未布局完成，下一次 observer 会再试。 */ }
    }
    const observer = new ResizeObserver(() => {
      window.clearTimeout(resizeTimer)
      resizeTimer = window.setTimeout(fitAndResize, 60)
    })
    if (host.current) observer.observe(host.current)

    void (async () => {
      try {
        fit.fit()
        const session = await backend.startTerminal()
        if (!active) return
        sessionRef.current = session.id
        offsetRef.current = session.offset
        writeSnapshot(session)
        setInfo(session)
        setRunning(true)
        setStarting(false)
        fitAndResize()
        const poll = async () => {
          if (!active || !sessionRef.current) return
          try {
            const snapshot = await backend.pollTerminal(sessionRef.current, offsetRef.current)
            if (!active) return
            writeSnapshot(snapshot)
            offsetRef.current = snapshot.offset
            if (snapshot.exited) {
              setRunning(false)
              if (snapshot.exitText) terminal.writeln(`\r\n[终端已退出：${snapshot.exitText}]`)
              const stoppedId = sessionRef.current
              sessionRef.current = ''
              if (stoppedId) void backend.stopTerminal(stoppedId).catch(() => {})
              return
            }
            // PollTerminal 在真实宿主中会等待输出；即使测试绑定或异常宿主立即返回，也要把循环让回事件循环。
            await new Promise<void>((resolve) => window.setTimeout(resolve, 0))
            if (!active) return
            void poll()
          } catch (err) {
            if (active) {
              terminal.writeln(`\r\n[终端连接失败：${String(err)}]`)
              setRunning(false)
              sessionRef.current = ''
            }
          }
        }
        void poll()
      } catch (err) {
        if (active) {
          setStarting(false)
          message.error(actionError('启动终端失败', err))
          terminal.writeln(`[启动失败：${String(err)}]`)
        }
      }
    })()

    return () => {
      active = false
      window.clearTimeout(inputTimer)
      window.clearTimeout(resizeTimer)
      inputBuffer = ''
      observer.disconnect()
      input.dispose()
      sessionRef.current = ''
      terminal.dispose()
      host.current?.replaceChildren()
      terminalRef.current = null
      fitRef.current = null
    }
  }, [message, generation])

  useEffect(() => {
    const terminal = terminalRef.current
    if (!terminal) return
    const styles = getComputedStyle(document.documentElement)
    terminal.options.theme = {
      ...terminal.options.theme,
      background: styles.getPropertyValue('--bg-root').trim(),
      foreground: styles.getPropertyValue('--text-primary').trim(),
      cursor: styles.getPropertyValue('--accent').trim(),
      selectionBackground: styles.getPropertyValue('--accent-soft').trim(),
    }
  }, [mode, generation])

  const stop = async () => {
    const id = sessionRef.current
    if (!id) return
    try {
      await backend.stopTerminal(id)
      sessionRef.current = ''
      setRunning(false)
    } catch (err) {
      message.error(actionError('关闭终端失败', err))
    }
  }

  const restart = () => {
    setStarting(true)
    setRunning(false)
    setInfo(null)
    offsetRef.current = 0
    setGeneration((value) => value + 1)
  }

  return (
    <main className="page-pane terminal-pane">
      <header className="page-head">
        <div>
          <div className="page-title">终端</div>
          <Text type="secondary" className="page-sub terminal-subtitle">
            {info ? `${info.shellId} · ${info.workDir}` : '使用设置中的 shell，启动目录为全局默认工作目录'}
          </Text>
        </div>
        <Space>
          {!running && !starting ? <Button icon={<PlayCircleOutlined />} onClick={restart}>重新启动</Button> : null}
          {running ? <Button danger icon={<CloseOutlined />} onClick={() => void stop()}>关闭终端</Button> : null}
        </Space>
      </header>
      <div className="terminal-host" ref={host} />
      {starting ? <div className="terminal-status">正在启动 shell…</div> : null}
    </main>
  )
}
