import { useRef, useState, type ReactNode } from 'react'
import { api, type Brand } from '../api'
import { BrandMark, keepBrand, useBrand } from '../brand'
import { clock, clockSeconds } from '../clock'
import { accents, lookOf, looks, varsOf, type Look, type Mode } from '../looks'
import { setPrefs, usePrefs } from '../prefs'
import { useCan } from '../me'
import { chosen, modeOf, setTheme } from '../theme'
import { Button, Card, ErrorNote, Icon, Input, Switch, toast } from '../ui'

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
  const team = useBrand()
  const { look: id, accent } = chosen(p)
  const look = lookOf(id)
  const usual = lookOf(team.look)
  const example = new Date(2026, 0, 1, 14, 5, 9)
  const own = accent && !accents.includes(accent)
  return (
    <>
      <Card title="Theme" actions={<Choice label="Light or dark" value={p.mode ?? 'system'} options={[['system', 'System'], ['light', 'Light'], ['dark', 'Dark']]} onChange={setTheme} />}>
        <div role="radiogroup" aria-label="Theme" className="grid grid-cols-2 gap-3 p-5 sm:grid-cols-3 lg:grid-cols-2 xl:grid-cols-4 3xl:grid-cols-3 min-[140rem]:grid-cols-4">
          {looks.map((l) => (
            <button key={l.id} type="button" role="radio" aria-checked={l === look} onClick={() => setPrefs({ look: l === usual ? undefined : l.id })}
              className={`overflow-hidden rounded-xl border text-left transition ${l === look ? 'border-accent ring-2 ring-accent/30' : 'border-line hover:border-line-strong'}`}>
              <Sample look={l} mode={mode} accent={accent} />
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
          <Row title="Accent" about="For buttons and what is selected. DokForge adjusts it slightly where it would be hard to read.">
            <div className="flex flex-wrap items-center gap-2">
              {accents.map((c) => (
                <button key={c} type="button" aria-label={`Accent ${c}`} aria-pressed={accent === c} onClick={() => setPrefs({ accent: c })}
                  className={`size-7 rounded-full border-2 transition hover:scale-110 ${accent === c ? 'border-zinc-100' : 'border-transparent'}`} style={{ background: c }} />
              ))}
              <label title="Another color" className={`relative grid size-7 place-items-center rounded-full border-2 ${own ? 'border-zinc-100' : 'border-dashed border-line-strong text-zinc-400 hover:text-zinc-100'}`} style={own ? { background: accent } : undefined}>
                {!own && <Icon name="plus" className="size-3.5" />}
                <input type="color" aria-label="Another color" value={accent ?? look[mode].accent} onChange={(e) => setPrefs({ accent: e.target.value })} className="absolute inset-0 size-full cursor-pointer opacity-0" />
              </label>
              <Button size="sm" variant="ghost" aria-pressed={!p.accent} onClick={() => setPrefs({ accent: undefined })}>{!p.accent && <Icon name="check" className="size-3.5 text-accent-strong" />}The theme's own</Button>
            </div>
          </Row>
        </div>
      </Card>
      <Card title="Text and spacing">
        <div className="divide-y divide-line">
          <Row title="Text size" about="Everything grows and shrinks with it.">
            <Choice label="Text size" value={p.size ?? 100} options={[[93.75, 'Small'], [100, 'Normal'], [112.5, 'Large'], [125, 'Larger']]} onChange={(v) => setPrefs({ size: v === 100 ? undefined : v })} />
          </Row>
          <Row title="Spacing" about="Compact shows more at once.">
            <Choice label="Spacing" value={p.space ?? 100} options={[[86, 'Compact'], [100, 'Normal'], [114, 'Roomy']]} onChange={(v) => setPrefs({ space: v === 100 ? undefined : v })} />
          </Row>
          <Row title="Clock" about={<>In lists and charts: {clock(example)}. In logs: {clockSeconds(example)}.</>}>
            <Choice label="Clock" value={String(p.clock ?? '')} options={[['', 'Browser default'], ['24', '24 hours'], ['12', 'AM and PM']]} onChange={(v) => setPrefs({ clock: v === '24' ? 24 : v === '12' ? 12 : undefined })} />
          </Row>
        </div>
      </Card>
      {useCan('admin') && <BrandCard />}
    </>
  )
}

// BrandCard is for the whole team: the name and logo on every page and on the
// sign-in page, and the look members start with.
function BrandCard() {
  const b = useBrand()
  const p = usePrefs()
  const [name, setName] = useState(b.name ?? '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const file = useRef<HTMLInputElement>(null)
  const mine = chosen(p)
  const shared = b.look === mine.look && b.accent === mine.accent && !!(b.look || b.accent)
  const run = async (change: () => Promise<Brand>, done: string) => {
    setBusy(true)
    setError('')
    try {
      keepBrand({ ...(await change()) })
      toast(done)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  const save = (change: Partial<Brand>, done: string) => run(() => api.setBrand({ name: b.name ?? '', look: b.look ?? '', accent: b.accent ?? '', ...change }), done)
  const pick = (f?: File) => {
    if (!f) return
    if (f.size > 512 << 10) return setError('A logo weighs at most 512 KB. Try a smaller picture, or an SVG.')
    void run(() => api.setBrandLogo(f), 'Logo changed')
  }
  return (
    <Card title="For everyone here">
      <div className="divide-y divide-line">
        <Row title="Name" about="In the corner of every page, on the browser's tab and on the sign-in page, where anyone can see it.">
          <form className="flex items-center gap-2" onSubmit={(e) => { e.preventDefault(); void save({ name }, 'Name changed') }}>
            <Input aria-label="Name" maxLength={40} placeholder="DokForge" value={name} onChange={(e) => setName(e.target.value)} className="w-52" />
            <Button size="sm" type="submit" busy={busy} disabled={name.trim() === (b.name ?? '')}>Save</Button>
          </form>
        </Row>
        <Row title="Logo" about="PNG, JPEG, WebP or SVG, at most 512 KB. It is shown 28 pixels high.">
          <div className="flex items-center gap-2">
            <span className="mr-1 grid h-11 min-w-11 place-items-center rounded-lg border border-line bg-canvas px-2"><BrandMark /></span>
            <input ref={file} type="file" accept="image/png,image/jpeg,image/webp,image/svg+xml" className="hidden" onChange={(e) => { pick(e.target.files?.[0]); e.target.value = '' }} />
            <Button size="sm" busy={busy} onClick={() => file.current?.click()}><Icon name="upload" className="size-3.5" />{b.logo ? 'Change' : 'Choose a picture'}</Button>
            {b.logo && <Button size="sm" variant="ghost" disabled={busy} onClick={() => void run(api.removeBrandLogo, 'DokForge’s logo is back')}>Remove</Button>}
          </div>
        </Row>
        <Row title="Start everyone with your theme" about="The theme and accent you use now, for members who have not chosen theirs, and for the sign-in page.">
          <Switch aria-label="Start everyone with your theme" checked={shared} disabled={busy || (!shared && !mine.look && !mine.accent)}
            onChange={(e) => void save(e.target.checked ? { look: mine.look ?? '', accent: mine.accent ?? '' } : { look: '', accent: '' }, e.target.checked ? 'New members start with your theme' : 'New members start with DokForge’s own look')} />
        </Row>
      </div>
      {error && <div className="border-t border-line p-5"><ErrorNote>{error}</ErrorNote></div>}
    </Card>
  )
}
