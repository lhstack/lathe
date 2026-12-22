import { Fragment, useEffect, useMemo, useState } from 'react'
import { App as AntApp, Empty, Spin } from 'antd'
import { backend, type CacheDiagnostic, type SessionUsage, type SessionUsageRow } from '../api/backend'
import { EVENT_USAGE, onEvent } from '../api/events'
import { actionError } from '../lib/errors'
import { formatRelativeTime, formatTokens } from '../types/chat'

const nativeUsage = [['webSearchRequests', '联网搜索'], ['webFetchRequests', '网页抓取'], ['imageSearchRequests', '图片搜索']] as const

const missReasons: Record<string, string> = {
  model_changed: '模型变化', prompt_cache_key_changed: '缓存键变化', tools_changed: '工具列表变化',
  text_format_changed: '文本格式变化', reasoning_effort_changed: '推理档位变化', verbosity_changed: '详略设置变化',
  context_compacted: '上下文已压缩', input_changed: '输入变化', service_tier_changed: '服务等级变化',
}

function diagnosticLabel(d: CacheDiagnostic) {
  const status = {
    cache_hit: '命中', cache_miss: '未命中', comparison_response_not_found: '未找到对比响应', unavailable: '服务端暂不可用',
  }[d.type]
  return [status, d.reason && missReasons[d.reason],
    d.missedTokens != null && `未命中 ${d.missedTokens} token`,
    d.reusableTokens != null && `对比前缀可复用 ${d.reusableTokens} token`,
  ].filter(Boolean).join(' · ')
}

function writeDetails(usage: SessionUsage | SessionUsageRow) {
  return [usage.cacheWrite30m != null && `30 分钟 ${formatTokens(usage.cacheWrite30m)}`,
    usage.cacheWrite12h != null && `12 小时 ${formatTokens(usage.cacheWrite12h)}`].filter(Boolean).join(' · ')
}

// 先汇总实际回报了缓存读数的输入，再计算比率。未上报不能当成 0% 或计入分母。
function cacheSummary({ cachedTokens: hit, cacheInputTokens: known, promptTokens }: SessionUsage | SessionUsageRow) {
  if (!known) return { rate: '—', note: '未上报缓存命中数', title: '没有可统计的缓存读数' }
  if (hit < 0 || hit > known) return { rate: '—', note: '缓存读数异常', title: `${hit} 命中 / ${known} 已知输入 token` }
  const omitted = promptTokens > known ? `，另有 ${promptTokens - known} 输入 token 未上报缓存读数` : ''
  return {
    rate: `${(100 * hit / known).toFixed(1)}%`,
    note: `${formatTokens(hit)} 命中 / ${formatTokens(known)} 已知输入`,
    title: `${hit} 命中 / ${known} 已知输入 token${omitted}`,
  }
}

/** 用量页：跨会话聚合 token 消耗，按总量倒序。 */
export default function UsagePanel() {
  const [totals, setTotals] = useState<SessionUsage>({ promptTokens: 0, completionTokens: 0, cachedTokens: 0, cacheInputTokens: 0 })
  const [rows, setRows] = useState<SessionUsageRow[]>([])
  const [loading, setLoading] = useState(true)
  const { message } = AntApp.useApp()

  useEffect(() => {
    let cancelled = false
    let revision = 0
    let timer: ReturnType<typeof setTimeout> | undefined
    const load = async () => {
      const current = ++revision
      try {
        const [all, bySession] = await Promise.all([
          backend.usageTotals(),
          backend.usageBySession(50),
        ])
        if (cancelled || current !== revision) return
        setTotals(all)
        setRows(bySession)
      } catch (err) {
        if (!cancelled && current === revision) message.error(actionError('加载用量失败', err))
      } finally {
        if (!cancelled && current === revision) setLoading(false)
      }
    }
    void load()
    // 其它会话可能仍在运行。事件只含单会话快照，合并短时间内的更新后重新取全局汇总。
    const off = onEvent(EVENT_USAGE, () => {
      if (timer != null) return
      timer = setTimeout(() => {
        timer = undefined
        void load()
      }, 250)
    })
    return () => {
      cancelled = true
      clearTimeout(timer)
      off()
    }
  }, [message])

  const total = totals.promptTokens + totals.completionTokens
  const cache = cacheSummary(totals)
  // 单条基准取最大消耗，用来画相对条形图。
  const peak = useMemo(
    () => rows.reduce((max, row) => Math.max(max, row.promptTokens + row.completionTokens), 0),
    [rows],
  )

  if (loading) {
    return (
      <div className="page-pane">
        <div className="workspace-loading">
          <Spin size="small" />
        </div>
      </div>
    )
  }

  return (
    <div className="page-pane">
      <div className="page-head">
        <div>
          <div className="page-title">用量</div>
          <div className="page-sub">跨会话累计 token 消耗，仅统计模型回报过的用量</div>
        </div>
      </div>

      <div className="usage-body">
        <div className="usage-cards">
          <div className="usage-card">
            <div className="usage-card-label">总 token</div>
            <div className="usage-card-value">{total ? formatTokens(total) : '—'}</div>
            <div className="usage-card-note">{total ? `${total} tokens` : '暂无数据'}</div>
          </div>
          <div className="usage-card">
            <div className="usage-card-label">输入 token</div>
            <div className="usage-card-value">
              {totals.promptTokens ? formatTokens(totals.promptTokens) : '—'}
            </div>
            <div className="usage-card-note">提示词与上下文</div>
          </div>
          <div className="usage-card">
            <div className="usage-card-label">输出 token</div>
            <div className="usage-card-value">
              {totals.completionTokens ? formatTokens(totals.completionTokens) : '—'}
            </div>
            <div className="usage-card-note">模型生成内容</div>
          </div>
          <div className="usage-card" title={cache.title}>
            <div className="usage-card-label">缓存命中率</div>
            <div className="usage-card-value">{cache.rate}</div>
            <div className="usage-card-note">{cache.note}</div>
          </div>
          <div className="usage-card" title={totals.cacheWriteTokens != null ? `${totals.cacheWriteTokens} token，已含在输入中` : '供应商未回报'}>
            <div className="usage-card-label">缓存写入 token</div>
            <div className="usage-card-value">{totals.cacheWriteTokens == null ? '—' : formatTokens(totals.cacheWriteTokens)}</div>
            <div className="usage-card-note">{writeDetails(totals) || (totals.cacheWriteTokens == null ? '未上报缓存写入量' : '已含在输入中')}</div>
          </div>
          {nativeUsage.map(([field, label]) => (
            <div className="usage-card" key={field}>
              <div className="usage-card-label">{label}</div>
              <div className="usage-card-value">{totals[field] == null ? '—' : `${totals[field]} 次`}</div>
              <div className="usage-card-note">供应商上报的请求次数</div>
            </div>
          ))}
          <div className="usage-card">
            <div className="usage-card-label">会话数</div>
            <div className="usage-card-value">{totals.sessionCount ?? rows.length}</div>
            <div className="usage-card-note">
              {totals.usedSessionCount ?? rows.filter((row) => row.promptTokens > 0 || row.completionTokens > 0).length} 个有用量
            </div>
          </div>
        </div>

        {rows.length === 0 ? (
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description={<span style={{ fontSize: 12 }}>还没有会话用量</span>}
            style={{ marginTop: 40 }}
          />
        ) : (
          <div className="usage-table">
            <div className="usage-row usage-header">
              <span>会话</span>
              <span>消息</span>
              <span>输入</span>
              <span>输出</span>
              <span title="命中 token ÷ 已上报缓存读数的输入 token。— 表示没有可统计的读数。">缓存命中率</span>
              <span>合计</span>
            </div>
            {rows.map((row) => {
              const used = row.promptTokens + row.completionTokens
              const ratio = peak > 0 ? Math.max(used / peak, 0.02) : 0
              const rowCache = cacheSummary(row)
              return (
                <Fragment key={row.sessionId}>
                  <div className="usage-row">
                    <span className="usage-name" title={row.title}>
                      {row.title || '未命名'}
                      <span className="usage-time">{formatRelativeTime(row.updatedAt)}</span>
                    </span>
                    <span>{row.messages}</span>
                    <span>{row.promptTokens ? formatTokens(row.promptTokens) : '—'}</span>
                    <span>{row.completionTokens ? formatTokens(row.completionTokens) : '—'}</span>
                    <span className="usage-cache" title={rowCache.title}>
                      {rowCache.rate}
                      <small>{row.cacheInputTokens ? `${formatTokens(row.cachedTokens)} / ${formatTokens(row.cacheInputTokens)}` : '未上报'}</small>
                    </span>
                    <span className="usage-total">
                      <span className="usage-bar" style={{ width: `${ratio * 100}%` }} />
                      <span className="usage-bar-text">{used ? formatTokens(used) : '—'}</span>
                    </span>
                  </div>
                  {(row.cacheWriteTokens != null || nativeUsage.some(([field]) => row[field] != null) || row.cacheDiagnostic) && (
                    <div className="usage-report">
                      {row.cacheWriteTokens != null && <span title={writeDetails(row)}>缓存写入 {row.cacheWriteTokens} token</span>}
                      {nativeUsage.map(([field, label]) => row[field] != null && <span key={field}>{label} {row[field]} 次</span>)}
                      {row.cacheDiagnostic && <span>最近缓存诊断：{diagnosticLabel(row.cacheDiagnostic)}</span>}
                    </div>
                  )}
                </Fragment>
              )
            })}
          </div>
        )}
      </div>
    </div>
  )
}
