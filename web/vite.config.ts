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
  build: {
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (!id.includes('node_modules')) return undefined
          if (
            id.includes('/react/') ||
            id.includes('/react-dom/') ||
            id.includes('/react-router') ||
            id.includes('/scheduler/')
          ) {
            return 'vendor-react'
          }
          if (id.includes('/@tanstack/')) {
            return 'vendor-query'
          }
          if (id.includes('/@radix-ui/') || id.includes('/cmdk/') || id.includes('/sonner/')) {
            return 'vendor-ui'
          }
          if (id.includes('/lucide-react/')) {
            return 'vendor-icons'
          }
          if (id.includes('/qrcode/')) {
            return 'vendor-qrcode'
          }
          return undefined
        },
      },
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
