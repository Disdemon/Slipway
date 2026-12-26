import type { ReactNode } from 'react'
import { clock, clockSeconds } from '../clock'
import { accents, lookOf, looks, varsOf, type Look, type Mode } from '../looks'
import { setPrefs, usePrefs } from '../prefs'
import { modeOf, setTheme } from '../theme'
import { Button, Card, Icon } from '../ui'

function Choice<T extends string | number>({ label, value, options, onChange }: { label: string; value: T; options: [T, string][]; onChange: (v: T) => void }) {
  return (
    <div role="radiogroup" aria-label={label} className="flex w-fit rounded-lg border border-line bg-canvas p-0.5">
      {options.map(([v, name]) => (
        <button key={v} type="button" role="radio" aria-checked={value === v} onClick={() => onChange(v)}
          className={`h-7 whitespace-nowrap rounded-md px-3 text-xs transition-colors ${value === v ? 'bg-raised font-medium text-zinc-100 shadow-sm' : 'text-zinc-500 hover:text-zinc-200'}`}>
          {name}
        </button>
      ))}
    </div>
  )
}

const Row = ({ title, about, children }: { title: string; about: ReactNode; children: ReactNode }) => (
  <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 px-5 py-4">
    <div className="min-w-0">
      <div className="text-sm font-medium text-zinc-100">{title}</div>
      <div className="mt-0.5 text-xs text-zinc-500">{about}</div>
    </div>
    {children}
  </div>
)

// Sample is a small dashboard in a look's own colours.
function Sample({ look, mode, accent }: { look: Look; mode: Mode; accent?: string }) {
  const s = look[mode]
  const a = varsOf(look.id, mode, accent)['--color-accent'] ?? s.accent
  const bar = (w: string, c: string, h = 4) => <span className="block rounded-full" style={{ width: w, height: h, background: c }} />
  return (
    <span aria-hidden className="flex h-24 w-full overflow-hidden" style={{ background: s.canvas }}>
      <span className="flex w-1/4 flex-col gap-1.5 border-r p-2" style={{ background: s.panel, borderColor: s.line }}>
        {bar('70%', s.text)}{bar('90%', s.raised, 7)}{bar('60%', s.muted)}{bar('75%', s.muted)}
      </span>
      <span className="flex flex-1 flex-col gap-2 p-2.5">
        <span className="flex items-center justify-between">{bar('35%', s.text, 5)}{bar('18%', a, 9)}</span>
        <span className="flex flex-1 flex-col justify-between rounded-md border p-2" style={{ background: s.panel, borderColor: s.line }}>
          {bar('45%', s.muted)}
          <span className="flex h-6 items-end gap-[3px]">
            {[40, 62, 50, 78, 60, 92, 74, 100, 66, 84].map((h, i) => <span key={i} className="flex-1 rounded-t-[2px]" style={{ height: `${h}%`, background: s.chart }} />)}
          </span>
        </span>
      </span>
    </span>
  )
}

export function AppearanceCards() {
  const p = usePrefs()
  const mode = modeOf(p)
  const look = lookOf(p.look)
  const example = new Date(2026, 0, 1, 14, 5, 9)
  const own = p.accent && !accents.includes(p.accent)
  return (
    <>
      <Card title="Theme" actions={<Choice label="Light or dark" value={p.mode ?? 'system'} options={[['system', 'System'], ['light', 'Light'], ['dark', 'Dark']]} onChange={setTheme} />}>
        <div role="radiogroup" aria-label="Theme" className="grid grid-cols-2 gap-3 p-5 sm:grid-cols-3 lg:grid-cols-2 xl:grid-cols-4 3xl:grid-cols-3 min-[140rem]:grid-cols-4">
          {looks.map((l) => (
            <button key={l.id} type="button" role="radio" aria-checked={l === look} onClick={() => setPrefs({ look: l === looks[0] ? undefined : l.id })}
              className={`overflow-hidden rounded-xl border text-left transition ${l === look ? 'border-accent ring-2 ring-accent/30' : 'border-line hover:border-line-strong'}`}>
              <Sample look={l} mode={mode} accent={p.accent} />
              <span className="flex items-center justify-between gap-2 border-t border-line px-3 py-2">
                <span className="min-w-0">
                  <span className="block truncate text-sm font-medium text-zinc-100">{l.name}</span>
                  <span className="block truncate text-xs text-zinc-500">{l.about}</span>
                </span>
                {l === look && <Icon name="check" className="size-4 shrink-0 text-accent-strong" />}
              </span>
            </button>
          ))}
        </div>
        <div className="border-t border-line">
          <Row title="Accent" about="For buttons and what is selected. Moved a little where it could not be read.">
            <div className="flex flex-wrap items-center gap-2">
              {accents.map((c) => (
                <button key={c} type="button" aria-label={`Accent ${c}`} aria-pressed={p.accent === c} onClick={() => setPrefs({ accent: c })}
                  className={`size-7 rounded-full border-2 transition hover:scale-110 ${p.accent === c ? 'border-zinc-100' : 'border-transparent'}`} style={{ background: c }} />
              ))}
              <label title="Another color" className={`relative grid size-7 place-items-center rounded-full border-2 ${own ? 'border-zinc-100' : 'border-dashed border-line-strong text-zinc-400 hover:text-zinc-100'}`} style={own ? { background: p.accent } : undefined}>
                {!own && <Icon name="plus" className="size-3.5" />}
                <input type="color" aria-label="Another color" value={p.accent ?? look[mode].accent} onChange={(e) => setPrefs({ accent: e.target.value })} className="absolute inset-0 size-full cursor-pointer opacity-0" />
              </label>
              {p.accent && <Button size="sm" variant="ghost" onClick={() => setPrefs({ accent: undefined })}>The theme's own</Button>}
            </div>
          </Row>
        </div>
      </Card>
      <Card title="Text and room">
        <div className="divide-y divide-line">
          <Row title="Text size" about="Everything grows and shrinks with it.">
            <Choice label="Text size" value={p.size ?? 100} options={[[93.75, 'Small'], [100, 'Normal'], [112.5, 'Large'], [125, 'Larger']]} onChange={(v) => setPrefs({ size: v === 100 ? undefined : v })} />
          </Row>
          <Row title="Spacing" about="Compact shows more at once.">
            <Choice label="Spacing" value={p.space ?? 100} options={[[86, 'Compact'], [100, 'Normal'], [114, 'Roomy']]} onChange={(v) => setPrefs({ space: v === 100 ? undefined : v })} />
          </Row>
          <Row title="Clock" about={<>In lists and charts: {clock(example)}. In logs: {clockSeconds(example)}.</>}>
            <Choice label="Clock" value={String(p.clock ?? '')} options={[['', 'As the browser'], ['24', '24 hours'], ['12', 'AM and PM']]} onChange={(v) => setPrefs({ clock: v === '24' ? 24 : v === '12' ? 12 : undefined })} />
          </Row>
        </div>
      </Card>
    </>
  )
}
