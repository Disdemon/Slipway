import { Suspense, useCallback, useEffect, useState } from 'react'
import type { Node, Project, Service } from './api'
import { worst } from './cluster'
import type { Drag } from './Dragging'
import { later } from './later'
import { accents } from './looks'
import { inOrder, setProjects, useProjectPrefs, type ProjectOrder } from './projects'
import { Link, projectPath } from './router'
import { ContextMenu, Icon, MenuChoice, MenuItem, MenuRule, StatusDot } from './ui'

const Dragging = later(() => import('./Dragging'), 'Dragging')

// The projects in the sidebar: drag them into an order, pin and color them
// (ADR-098).
export function SidebarProjects({ projects, services, nodes, current }: { projects: Project[]; services: Service[]; nodes: Node[]; current?: string }) {
  const prefs = useProjectPrefs()
  const shown = inOrder(projects, services, prefs)
  const [menu, setMenu] = useState<{ name: string; x: number; y: number } | null>(null)
  // What drags them comes a moment after the start, or when it may be needed.
  const [dragging, setDragging] = useState(false)
  const soon = () => setDragging(true)
  useEffect(() => {
    const t = window.setTimeout(soon, 2500)
    return () => window.clearTimeout(t)
  }, [])
  const [drags, setDrags] = useState<Record<string, Drag | undefined>>({})
  const onDrag = useCallback((name: string, d?: Drag) => setDrags((all) => ({ ...all, [name]: d })), [])
  return (
    <div role="group" aria-label="Projects" className="flex flex-col gap-0.5 pb-2" onPointerEnter={soon} onFocus={soon}>
      {shown.map((p) => (
        <Row key={p.id} name={p.name} active={p.name === current} open={menu?.name === p.name} color={prefs.colors?.[p.name]} pinned={!!prefs.pinned?.includes(p.name)} drag={drags[p.name]}
          health={worst(services.filter((s) => s.project === p.name), nodes)} onMenu={(x, y) => setMenu({ name: p.name, x, y })} />
      ))}
      {dragging && <Suspense><Dragging names={shown.map((p) => p.name)} onDrag={onDrag} onOrder={(order) => setProjects(prefs, { sort: 'own', order })} /></Suspense>}
      {menu && <ProjectMenu key={menu.name} name={menu.name} at={menu} onClose={() => setMenu(null)} />}
    </div>
  )
}

function Row({ name, active, open, color, pinned, drag, health: h, onMenu }: { name: string; active: boolean; open: boolean; color?: string; pinned: boolean; drag?: Drag; health: ReturnType<typeof worst>; onMenu: (x: number, y: number) => void }) {
  return (
    <div ref={drag?.ref} style={{ transform: drag?.move, transition: drag?.transition }} {...drag?.listeners} onDragStart={(e) => e.preventDefault()}
      onContextMenu={(e) => { e.preventDefault(); onMenu(e.clientX, e.clientY) }}
      className={`group/project relative rounded-lg transition-colors ${drag?.held ? 'z-10 bg-raised shadow-lg shadow-black/30' : active ? 'bg-raised' : open ? 'bg-raised/60 ring-1 ring-line-strong' : 'hover:bg-raised/60 has-[:focus-visible]:bg-raised/60'}`}>
      <Link to={projectPath(name)} describedBy={drag?.describedBy}
        className={`flex h-8 items-center gap-2.5 rounded-lg pl-9 pr-2.5 text-sm ${active ? 'text-zinc-100' : 'text-zinc-400 group-hover/project:text-zinc-100'}`}>
        <span className="absolute left-[13px] grid size-3 place-items-center">
          {color ? <span className="size-2.5 rounded-[3px]" style={{ background: color }} /> : pinned && <Icon name="pin" className="size-3 text-zinc-600" />}
        </span>
        <span className="truncate">{name}</span>
        {h && h.tone !== 'ok' && h.tone !== 'idle' && <span className="ml-auto group-hover/project:invisible" title={h.label}><StatusDot tone={h.tone} /></span>}
      </Link>
      <button type="button" aria-label={`Pin, color and order ${name}`} title="Pin, color and order" onPointerDown={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}
        onClick={(e) => { const r = e.currentTarget.getBoundingClientRect(); onMenu(r.left, r.bottom + 4) }}
        className="absolute right-1 top-1 grid size-6 place-items-center rounded-md text-zinc-500 opacity-0 hover:bg-hover hover:text-zinc-100 focus-visible:opacity-100 group-hover/project:opacity-100 pointer-coarse:hidden">
        <Icon name="dots" className="size-3.5" />
      </button>
    </div>
  )
}

const orders: { value: ProjectOrder; title: string; label: string }[] = [
  { value: 'name', title: 'By name', label: 'Name' }, { value: 'changed', title: 'The one changed last first', label: 'Changed' }, { value: 'own', title: 'As you drag them', label: 'My own' },
]

function ProjectMenu({ name, at, onClose }: { name: string; at: { x: number; y: number }; onClose: () => void }) {
  const p = useProjectPrefs()
  const pinned = !!p.pinned?.includes(name)
  const color = p.colors?.[name]
  const paint = (c?: string) => {
    const { [name]: _, ...rest } = p.colors ?? {}
    setProjects(p, { colors: c ? { ...rest, [name]: c } : rest })
  }
  return (
    <ContextMenu at={at} label={`${name} in the sidebar`} onClose={onClose}>
      <div className="max-w-56 truncate px-2.5 pb-1.5 pt-1 text-sm font-medium text-zinc-100">{name}</div>
      <MenuItem onClick={() => setProjects(p, { pinned: pinned ? p.pinned!.filter((n) => n !== name) : [...(p.pinned ?? []), name] })}>
        <Icon name="pin" className="text-zinc-500" />{pinned ? 'Unpin' : 'Pin to the top'}
      </MenuItem>
      <MenuRule />
      <div className="px-2.5 pb-1.5 pt-1 text-xs text-zinc-500">Color</div>
      <MenuChoice label="Color" value={color ?? ''} onChange={(c) => paint(c || undefined)}
        options={[{ value: '', title: 'None', label: <Icon name="x" className="size-3" /> }, ...accents.map((c, i) => ({ value: c, title: colorNames[i], label: <span className="size-3.5 rounded-[4px]" style={{ background: c }} /> }))]} />
      <MenuRule />
      <div className="px-2.5 pb-1.5 pt-1 text-xs text-zinc-500">Order of all projects</div>
      <MenuChoice label="Order of projects" value={p.sort ?? 'name'} onChange={(sort) => setProjects(p, { sort })} options={orders} />
    </ContextMenu>
  )
}

const colorNames = ['Blue', 'Cyan', 'Green', 'Yellow', 'Orange', 'Red', 'Pink', 'Purple']
