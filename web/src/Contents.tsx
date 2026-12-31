import { useEffect, useRef, useState } from 'react'

// Beside the page when there is room, and above it otherwise. A page with wide
// rows needs more room than a form.
const beside = {
  form: '@2xl:[mask-image:none] @2xl:top-6 @2xl:mx-0 @2xl:w-36 @2xl:shrink-0 @2xl:flex-col @2xl:self-start @2xl:border-0 @2xl:p-0',
  rows: '@3xl:[mask-image:none] @3xl:top-6 @3xl:mx-0 @3xl:w-36 @3xl:shrink-0 @3xl:flex-col @3xl:self-start @3xl:border-0 @3xl:p-0',
}

// Contents jumps to a group of a long page, and marks the one in view.
export function Contents({ groups, label: name, of = 'form' }: { groups: [id: string, label: string][]; label: string; of?: keyof typeof beside }) {
  const [at, setAt] = useState(groups[0][0])
  const ids = groups.map(([id]) => id).join()
  const nav = useRef<HTMLElement>(null)
  useEffect(() => {
    const seen = new Set<string>()
    const io = new IntersectionObserver((es) => {
      for (const e of es) if (e.isIntersecting) seen.add(e.target.id); else seen.delete(e.target.id)
      const first = ids.split(',').find((id) => seen.has(id))
      if (first) setAt(first)
    // What is under the panel's header and this list is not in view.
    }, { rootMargin: `-${Math.round((nav.current?.closest('.overflow-y-auto')?.getBoundingClientRect().top ?? 120) + 60)}px 0px -25% 0px` })
    for (const id of ids.split(',')) {
      const el = document.getElementById(id)
      if (el) io.observe(el)
    }
    return () => io.disconnect()
  }, [ids])
  // On a phone the list is wider than the screen.
  useEffect(() => {
    const list = nav.current, on = list?.querySelector<HTMLElement>('[aria-current]')
    if (list && on && list.scrollWidth > list.clientWidth) list.scrollTo({ left: on.offsetLeft - 16 })
  }, [at])
  return (
    <nav ref={nav} aria-label={name} className={`sticky top-0 z-10 -mx-4 scroll-fade-x flex gap-1 overflow-x-auto border-b border-line bg-panel px-3 py-2 [scrollbar-width:none] sm:-mx-6 sm:px-5 ${beside[of]}`}>
      {groups.map(([id, label]) => (
        <button key={id} type="button" aria-current={at === id || undefined}
          onClick={() => { document.getElementById(id)?.scrollIntoView({ block: 'start' }); setAt(id) }}
          className={`shrink-0 whitespace-nowrap rounded-lg px-2.5 py-1.5 text-left text-xs transition-colors ${at === id ? 'bg-raised font-medium text-zinc-100' : 'text-zinc-400 hover:text-zinc-100'}`}>
          {label}
        </button>
      ))}
    </nav>
  )
}
