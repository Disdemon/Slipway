import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

export default defineConfig({
  plugins: [react(), tailwindcss()],
  build: {
    // slipd embeds the dashboard from here (internal/webui).
    outDir: '../internal/webui/dist',
    emptyOutDir: true,
  },
  server: {
    // Forward API calls to a local slipd during development.
    proxy: { '/api': { target: 'http://localhost:7070', ws: true } },
  },
})
