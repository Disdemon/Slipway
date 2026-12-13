// The Slipway website: the landing page (src/pages/index.astro) and the
// docs (Starlight, src/content/docs). See docs/adr/0046-website.md.
import { defineConfig } from 'astro/config'
import starlight from '@astrojs/starlight'
import { unified } from '@astrojs/markdown-remark'

// SITE and BASE say where the site is served. GitHub Pages serves it at
// https://disdemon.github.io/Slipway/; with a custom domain, set
// SITE_URL=https://slipway.example.com and BASE=/ in the workflow.
const site = process.env.SITE_URL ?? 'https://disdemon.github.io'
const base = process.env.BASE ?? '/Slipway'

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
      title: 'Slipway',
      description: 'Deploy apps, databases and preview environments to servers you own.',
      logo: { src: './src/assets/mark.svg', alt: '' },
      favicon: '/favicon.svg',
      social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/Disdemon/Slipway' }],
      editLink: { baseUrl: 'https://github.com/Disdemon/Slipway/edit/main/site/' },
      customCss: ['./src/styles/docs.css'],
      sidebar: [
        { label: 'Start here', items: [{ autogenerate: { directory: 'start' } }] },
        { label: 'Guides', items: [{ autogenerate: { directory: 'guides' } }] },
        { label: 'Operations', items: [{ autogenerate: { directory: 'operations' } }] },
        { label: 'Reference', items: [{ autogenerate: { directory: 'reference' } }] },
        { label: 'Decisions (ADRs)', collapsed: true, items: [{ autogenerate: { directory: 'adr' } }] },
      ],
    }),
  ],
})
