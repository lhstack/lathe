import { App as AntApp, Button, Space, Typography } from 'antd'
import { CloseOutlined, PlayCircleOutlined } from '@ant-design/icons'
import { FitAddon } from '@xterm/addon-fit'
import { Terminal } from '@xterm/xterm'
import { useEffect, useRef, useState } from 'react'
import { backend, type TerminalSnapshot } from '../api/backend'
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
  const writeChainRef = useRef(Promise.resolve())
  const [starting, setStarting] = useState(true)
  const [running, setRunning] = useState(false)
  const [generation, setGeneration] = useState(0)
  const [info, setInfo] = useState<TerminalSnapshot | null>(null)

  useEffect(() => {
    const terminal = new Terminal({
      cursorBlink: true,
      convertEol: true,
      fontFamily: 'var(--font-mono, Menlo, Consolas, monospace)',
      fontSize: 13,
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
    const input = terminal.onData((data) => {
      const id = sessionRef.current
      if (id) {
        writeChainRef.current = writeChainRef.current
          .then(() => backend.writeTerminal(id, data))
          .catch((err) => { message.error(actionError('发送终端输入失败', err)) })
      }
    })
    let active = true
    let timer = 0
    let resizeTimer = 0
    const fitAndResize = () => {
      if (!active || !sessionRef.current) return
      try {
        fit.fit()
        void backend.resizeTerminal(sessionRef.current, terminal.cols, terminal.rows).catch(() => {})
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
        if (session.output && active) terminal.write(session.output)
        setInfo(session)
        setRunning(true)
        setStarting(false)
        fitAndResize()
        const poll = async () => {
          if (!active || !sessionRef.current) return
          try {
            const snapshot = await backend.pollTerminal(sessionRef.current, offsetRef.current)
            if (!active) return
            const output = snapshot.output
            if (snapshot.outputTruncated) terminal.writeln('\r\n[终端输出过多，较早内容已截断]')
            if (output && active) terminal.write(output)
            offsetRef.current = snapshot.offset
            if (snapshot.exited) {
              setRunning(false)
              if (snapshot.exitText) terminal.writeln(`\r\n[终端已退出：${snapshot.exitText}]`)
              const stoppedId = sessionRef.current
              sessionRef.current = ''
              if (stoppedId) void backend.stopTerminal(stoppedId).catch(() => {})
              return
            }
          } catch (err) {
            if (active) {
              terminal.writeln(`\r\n[终端连接失败：${String(err)}]`)
              setRunning(false)
              sessionRef.current = ''
            }
            return
          }
          timer = window.setTimeout(() => void poll(), 100)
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
      window.clearTimeout(timer)
      window.clearTimeout(resizeTimer)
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
