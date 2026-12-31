import { randomBytes } from 'node:crypto'
import { defineConfig, mergeConfig } from 'vite'
import base from '../vite.config'

// Chromium may send <a download> outside Playwright's page routing. Serve the
// native GET on the same origin, only in the isolated Playwright dev server.
export default mergeConfig(base, defineConfig({
  plugins: [{
    name: 'e2e-downloads',
    configureServer(server) {
      const tickets = new Map<string, string>()
      server.middlewares.use(async (req, res, next) => {
        const path = req.url ?? ''
        if (path === '/api/download' && req.method === 'POST' && req.headers.authorization) {
          let payload = ''
          for await (const chunk of req) payload += chunk
          const { name, body } = JSON.parse(payload)
          const url = '/api/download/' + randomBytes(32).toString('hex')
          tickets.set(url, body)
          res.setHeader('Content-Type', 'application/json')
          res.end(JSON.stringify({ name, url }))
          return
        }
        if (!path.startsWith('/api/download/')) return next()
        if (req.method !== 'GET' || req.headers.authorization || !tickets.has(path)) {
          res.writeHead(400).end()
          return
        }
        res.setHeader('Content-Type', 'application/octet-stream')
        res.setHeader('Content-Disposition', 'attachment')
        res.end(tickets.get(path))
        tickets.delete(path)
      })
    },
  }],
}))
