import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

const envPort = (globalThis as { process?: { env?: Record<string, string | undefined> } }).process
  ?.env?.API_PORT
const apiTarget = `http://localhost:${envPort || '8080'}`
const srcPath = decodeURIComponent(
  new URL('./src', (import.meta as unknown as { url: string }).url).pathname
)

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      '@': srcPath,
    },
  },
  server: {
    proxy: {
      '/api': apiTarget,
      '/uploads': apiTarget,
      '/mcp': apiTarget,
    },
  },
})
