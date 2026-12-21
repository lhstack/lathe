import React from 'react'
import ReactDOM from 'react-dom/client'
import { App as AntApp } from 'antd'
import Markdown from '../src/components/Markdown'
import { DownloadProvider } from '../src/components/DownloadProvider'
import '../src/index.css'

const png = 'https://media.test/probe.png'
const content = `![Probe image](${png})

<audio controls preload="auto" src="https://media.test/network.mp3"></audio>

<audio controls preload="auto"><source src="https://media.test/source.wav" type="audio/wav"></audio>

<audio controls src="local.wav"></audio>

<video controls preload="auto" width="320" height="180" src="https://media.test/network.mp4"></video>

<video controls width="320" height="180"><source src="local.mp4" type="video/mp4"></video>`

ReactDOM.createRoot(document.getElementById('root')!).render(
  <AntApp>
    <DownloadProvider>
    <main style={{ width: 360, padding: 24 }}>
      <Markdown content={content} sessionId="e2e-session" />
      <span data-testid="media-e2e-ready" />
    </main>
    </DownloadProvider>
  </AntApp>,
)
