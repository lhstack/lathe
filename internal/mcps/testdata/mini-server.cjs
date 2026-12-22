// 一个最小的 MCP stdio 服务器，只为验证本项目的进程级联动。
//
// 不用官方 SDK：这里要验证的是「我们能不能拉起子进程、完成握手、列出工具、
// 调用工具」，不是第三方库的行为。零依赖也意味着这个测试不需要任何网络。
//
// 协议：stdio 上的换行分隔 JSON-RPC 2.0。

const readline = require('node:readline')

const serverInfo = { name: 'mini', version: '0.0.1' }

function reply(id, result) {
  process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, result }) + '\n')
}

function replyError(id, code, message) {
  process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, error: { code, message } }) + '\n')
}

const tools = [
  {
    name: 'echo',
    description: '把输入原样返回，用于验证调用链路',
    inputSchema: {
      type: 'object',
      properties: { text: { type: 'string' } },
      required: ['text'],
    },
  },
  {
    name: 'boom',
    description: '总是返回工具级错误',
    inputSchema: { type: 'object', properties: {} },
  },
  {
    name: '搜索文档',
    description: '按关键字搜索中文文档',
    inputSchema: {
      type: 'object',
      properties: { query: { type: 'string' } },
      required: ['query'],
    },
  },
]

const rl = readline.createInterface({ input: process.stdin })

rl.on('line', (line) => {
  const text = line.trim()
  if (!text) return

  let message
  try {
    message = JSON.parse(text)
  } catch {
    return
  }

  // 通知没有 id，不需要回复。
  if (message.id === undefined || message.id === null) return

  const { id, method, params } = message

  switch (method) {
    case 'initialize':
      reply(id, {
        protocolVersion: '2024-11-05',
        capabilities: { tools: {} },
        serverInfo,
      })
      return
    case 'tools/list':
      reply(id, { tools })
      return
    case 'tools/call': {
      const name = params?.name
      if (name === 'echo') {
        const value = params?.arguments?.text ?? ''
        reply(id, { content: [{ type: 'text', text: `echo: ${value}` }] })
        return
      }
      if (name === 'boom') {
        reply(id, {
          isError: true,
          content: [{ type: 'text', text: '故意失败' }],
        })
        return
      }
      if (name === '搜索文档') {
        const value = params?.arguments?.query ?? ''
        reply(id, { content: [{ type: 'text', text: `search: ${value}` }] })
        return
      }
      replyError(id, -32602, `未知工具 ${name}`)
      return
    }
    case 'ping':
      reply(id, {})
      return
    default:
      replyError(id, -32601, `未知方法 ${method}`)
  }
})
