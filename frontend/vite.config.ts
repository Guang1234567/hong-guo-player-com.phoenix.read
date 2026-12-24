import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { fileURLToPath, URL } from 'node:url'

export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
      '@bindings': fileURLToPath(new URL('./bindings', import.meta.url)),
    },
  },
  server: {
    host: '0.0.0.0',
    port: 5173,
    proxy: {
      '/api': {
        // 后端同源 HTTP 服务默认监听 7788（见 main.go HGPP_WEB_ADDR）；
        // 原生 <video>.src 的媒体 Range 请求走本代理，必须与后端端口一致。
        target: process.env.HGPP_API_TARGET || 'http://127.0.0.1:7788',
        changeOrigin: true,
      },
    },
  },
  worker: {
    format: 'es',
  },
  build: {
    // 产物输出到 frontend/dist，由 Go 的 //go:embed all:frontend/dist 内嵌进二进制。
    outDir: 'dist',
    emptyOutDir: true,
    sourcemap: false,
  },
})
