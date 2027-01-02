// The DokForge website: the landing page (src/pages/index.astro) and the
// docs (Starlight, src/content/docs). See docs/adr/0046-website.md.
import { readFileSync } from 'node:fs'
import { defineConfig } from 'astro/config'
import starlight from '@astrojs/starlight'
import { unified } from '@astrojs/markdown-remark'

const api = JSON.parse(readFileSync(new URL('../internal/api/openapi.json', import.meta.url), 'utf8'))

// SITE and BASE say where the site is served. GitHub Pages serves it at
// https://disdemon.github.io/DokForge/; with a custom domain, set
// SITE_URL=https://dok.example.com and BASE=/ in the workflow.
const site = process.env.SITE_URL ?? 'https://disdemon.github.io'
const base = process.env.BASE ?? '/DokForge'

// withBase prefixes links that start with "/" with the base path, so pages
// link to /adr/0012-databases/ wherever the site is served.
function withBase() {
  // A remark plugin: the attacher returns the transformer, visit.
  const prefix = base.replace(/\/$/, '')
  const visit = (node) => {
    if ((node.type === 'link' || node.type === 'definition') && node.url?.startsWith('/') && !node.url.startsWith('//')) {
      if (prefix && !node.url.startsWith(prefix + '/')) node.url = prefix + node.url
    }
    node.children?.forEach(visit)
  }
  return visit
}

export default defineConfig({
  site,
  base,
  trailingSlash: 'always',
  markdown: { processor: unified({ remarkPlugins: [withBase] }) },
  integrations: [
    starlight({
      title: 'DokForge',
      description: 'Deploy apps, databases and preview environments to servers you own.',
      logo: { src: './src/assets/mark.svg', alt: '' },
      favicon: '/favicon.svg',
      social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/Disdemon/DokForge' }],
      editLink: { baseUrl: 'https://github.com/Disdemon/DokForge/edit/main/site/' },
      customCss: ['./src/styles/docs.css'],
      // The menu is long: show the part with the page one is on.
      head: [
        {
          tag: 'script',
          attrs: { type: 'module' },
          content:
            "const at = document.querySelector('#starlight__sidebar a[aria-current=page]'); const pane = document.getElementById('starlight__sidebar'); if (at && pane) { const a = at.getBoundingClientRect(), p = pane.getBoundingClientRect(); if (a.top < p.top || a.bottom > p.bottom) pane.scrollTop += a.top - p.top - p.height / 2 }",
        },
      ],
      sidebar: [
        { label: 'Start here', items: [{ autogenerate: { directory: 'start' } }] },
        { label: 'Guides', items: [{ autogenerate: { directory: 'guides' } }] },
        { label: 'Operations', items: [{ autogenerate: { directory: 'operations' } }] },
        { label: 'Reference', items: [{ autogenerate: { directory: 'reference' } }] },
        {
          label: 'API',
          items: [
            'api',
            ...api.tags.map((t) => ({ label: t.name, link: `/api/${t['x-slug']}/` })),
            { label: 'Objects', link: '/api/objects/' },
          ],
        },
        { label: 'Decisions (ADRs)', collapsed: true, items: [{ autogenerate: { directory: 'adr' } }] },
      ],
    }),
  ],
})
