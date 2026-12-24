import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

// The live demo on the website (ADR-093): the dashboard with src/demo in
// place of slipd. `pnpm demo` builds it into the site.

// Node's own, without its types for the sake of one line.
declare const process: { env: Record<string, string | undefined> }

const site = (process.env.BASE ?? '/Slipway').replace(/\/$/, '')

const asIndex: Plugin = {
  name: 'demo-as-index',
  enforce: 'post',
  generateBundle(_, bundle) {
    const page = bundle['demo.html']
    if (page) page.fileName = 'index.html'
  },
}

export default defineConfig({
  base: `${site}/demo/`,
  plugins: [react(), tailwindcss(), asIndex],
  build: {
    outDir: '../site/public/demo',
    emptyOutDir: true,
    rollupOptions: { input: 'demo.html' },
  },
})
