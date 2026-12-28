import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

export default defineConfig({
  plugins: [react()],
  // Whisper 只用 CPU，避免把未使用的 WebGPU/JSEP 运行时一起打进桌面包。
  resolve: { alias: [{ find: /^onnxruntime-web$/, replacement: 'onnxruntime-web/wasm' }] },
  worker: { format: 'es' },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    // 桌面端从本地磁盘加载，单包体积不是致命问题，
    // 但拆开高频变更的正文渲染与体积最大的编辑器类依赖能明显加快首屏。
    //
    // 900 → 1400：`markdown` 块里装的是 highlight.js **整包**（193 种语言，
    // 约 1.1 MB / gzip 366 kB），这是「文件预览要支持尽量多的格式」的直接代价，
    // 不是漏拆导致。再往下拆会把同一份核心逻辑复制成两份，得不偿失。
    chunkSizeWarningLimit: 1400,
    rollupOptions: {
      output: {
        manualChunks: {
          // antd 与图标库体积最大且极少变动，单独成块便于缓存。
          antd: ['antd', '@ant-design/icons'],
          // Markdown 渲染链路与语法高亮只在渲染消息时才需要。
          // highlight.js 引用的是整包（`highlight.js`）而不是 `lib/common`：
          // 预览弹窗要支持尽量多的文件格式，整包才能认全 193 种语言。
          markdown: ['react-markdown', 'remark-gfm', 'highlight.js'],
          math: ['katex'],
          // 文档解码器单独分块，避免把 PDF.js、表格与 DOCX 解析器塞进入口包。
          documents: ['pdfjs-dist', '@e965/xlsx', 'mammoth']
        },
      },
    },
  },
})
