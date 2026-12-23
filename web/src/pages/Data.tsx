import { useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { api, type DataColumn, type DataPage, type DataResult, type DataRequest, type DataTable, type Service } from '../api'
import { bytes } from '../charts'
import { Button, Confirm, CopyButton, ErrorNote, Icon, Input, Loading, Modal, toast } from '../ui'
import { Link, servicePath } from '../router'

// What is in a database: its tables, their rows, and a place to write SQL.
// Every look runs the database's own client in its container, so nothing
// here fetches by itself, only when asked. See docs/adr/0061-database-data.md.

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))
const idOf = (t: { schema?: string; name: string }) => `${t.schema ?? ''}\u0000${t.name}`
const count = (n: number) => n.toLocaleString()
const short = (n: number) => (n < 10_000 ? count(n) : Intl.NumberFormat(undefined, { notation: 'compact', maximumFractionDigits: 1 }).format(n))

export function DataTab({ s }: { s: Service }) {
  const engine = s.database!.engine
  const sql = engine === 'postgres' || engine === 'mysql' || engine === 'mariadb'
  const [tables, setTables] = useState<DataTable[]>()
  const [error, setError] = useState('')
  const [open, setOpen] = useState<DataTable | 'query' | null>(null)
  const [search, setSearch] = useState('')
  const { project, environment: env, name } = s

  const load = useCallback(async () => {
    setError('')
    try {
      const list = await api.dataTables(project, env, name)
      setTables(list)
      setOpen((o) => (o === 'query' ? o : (o && list.find((t) => idOf(t) === idOf(o))) || (list[0] ?? (sql ? 'query' : null))))
    } catch (e) {
      setError(message(e))
    }
  }, [project, env, name, sql])
  useEffect(() => void load(), [load])

  if (error && !tables) {
    return (
      <div className="space-y-4 p-4 sm:p-6">
        <ErrorNote>{error}</ErrorNote>
        <Button onClick={() => { setError(''); void load() }}><Icon name="refresh" /> Try again</Button>
      </div>
    )
  }
  if (!tables) return <Loading rows={6} />

  const schemas = [...new Set(tables.map((t) => t.schema ?? ''))]
  const shown = tables.filter((t) => t.name.toLowerCase().includes(search.trim().toLowerCase()))
  const what = engine === 'mongodb' ? 'collections' : engine === 'redis' ? 'databases' : 'tables'
  const pick = (v: string) => setOpen(v === 'query' ? 'query' : tables.find((t) => idOf(t) === v) ?? null)

  return (
    <div className="flex h-full min-h-96 max-md:flex-col">
      <div className="flex gap-2 border-b border-line p-3 md:hidden">
        <select value={open === 'query' ? 'query' : open ? idOf(open) : ''} onChange={(e) => pick(e.target.value)} aria-label="Table"
          className="h-8 min-w-0 flex-1 rounded-lg border border-line-strong bg-raised px-2 text-sm outline-none focus:border-accent">
          {sql && <option value="query">Write a query</option>}
          {tables.map((t) => <option key={idOf(t)} value={idOf(t)}>{schemas.length > 1 ? `${t.schema}.` : ''}{t.name}</option>)}
        </select>
      </div>
      <nav aria-label="Tables" className="flex w-56 shrink-0 flex-col border-r border-line max-md:hidden">
        <div className="space-y-2 p-3">
          {sql && (
            <button type="button" onClick={() => setOpen('query')} aria-current={open === 'query'}
              className={`flex h-8 w-full items-center gap-2 rounded-lg px-2.5 text-sm transition-colors ${open === 'query' ? 'bg-raised text-zinc-100' : 'text-zinc-400 hover:bg-hover hover:text-zinc-100'}`}>
              <Icon name="code" className="text-zinc-500" /> Write a query
            </button>
          )}
          {tables.length > 5 && <Input value={search} onChange={(e) => setSearch(e.target.value)} placeholder={`Find ${what}`} aria-label={`Find ${what}`} />}
        </div>
        <div className="min-h-0 flex-1 overflow-y-auto px-3 pb-3">
          {schemas.map((schema) => {
            const list = shown.filter((t) => (t.schema ?? '') === schema)
            return list.length > 0 && (
              <div key={schema} className="mb-3">
                <div className="px-2.5 pb-1 pt-1 text-xs text-zinc-500">{schemas.length > 1 ? schema : what[0].toUpperCase() + what.slice(1)}</div>
                {list.map((t) => {
                  const on = open !== 'query' && !!open && idOf(open) === idOf(t)
                  return (
                    <button key={idOf(t)} type="button" onClick={() => setOpen(t)} aria-current={on}
                      title={[t.kind, t.rows !== undefined && `about ${count(t.rows)} ${t.kind === 'keys' ? 'keys' : 'rows'}`, t.bytes !== undefined && bytes(t.bytes)].filter(Boolean).join(' · ')}
                      className={`flex h-7 w-full items-center gap-2 rounded-lg px-2.5 text-left font-mono text-xs transition-colors ${on ? 'bg-accent/10 text-accent-strong' : 'text-zinc-300 hover:bg-hover'}`}>
                      <Icon name={t.kind === 'view' ? 'eye' : t.kind === 'keys' ? 'key' : 'table'} className="size-3.5 shrink-0 text-zinc-500" />
                      <span className="min-w-0 flex-1 truncate">{t.name}</span>
                      {t.rows !== undefined && <span className="shrink-0 font-sans tabular-nums text-zinc-500">{short(t.rows)}</span>}
                    </button>
                  )
                })}
              </div>
            )
          })}
          {tables.length === 0 && <p className="px-2.5 py-2 text-xs text-zinc-500">No {what} yet. Your app makes them, or a query does.</p>}
          {tables.length > 0 && shown.length === 0 && <p className="px-2.5 py-2 text-xs text-zinc-500">Nothing is called that.</p>}
        </div>
      </nav>
      <div className="flex min-h-0 min-w-0 flex-1 flex-col">
        {open === 'query' ? <Query s={s} tables={tables} onChanged={load} />
          : open ? <Rows key={idOf(open)} s={s} table={open} onChanged={load} />
            : <p className="p-10 text-center text-sm text-zinc-500">It is empty.</p>}
      </div>
    </div>
  )
}

const ops = [
  { id: 'contains', label: 'contains' }, { id: 'eq', label: 'is' }, { id: 'ne', label: 'is not' }, { id: 'gt', label: 'is more than' },
  { id: 'lt', label: 'is less than' }, { id: 'null', label: 'is empty (NULL)' }, { id: 'notnull', label: 'is not empty' },
]

type Shown = { request: DataRequest; page: DataPage }

function Rows({ s, table, onChanged }: { s: Service; table: DataTable; onChanged: () => void }) {
  const { project, environment: env, name } = s
  const engine = s.database!.engine
  const [shown, setShown] = useState<Shown>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  // before holds the start of each page gone through, to go back to.
  const [before, setBefore] = useState<string[]>([])
  const [column, setColumn] = useState('')
  const [op, setOp] = useState('contains')
  const [value, setValue] = useState('')
  const [edit, setEdit] = useState<{ row?: (string | null)[]; index: number } | null>(null)
  const latest = useRef(0)
  const top = useRef<HTMLDivElement>(null)

  const load = useCallback(async (request: DataRequest, back: string[] = []) => {
    const mine = ++latest.current
    setBusy(true)
    setError('')
    try {
      const page = await api.dataRows(project, env, name, request)
      if (mine !== latest.current) return
      setShown({ request, page })
      setBefore(back)
      top.current?.scrollTo(0, 0)
    } catch (e) {
      if (mine === latest.current) setError(message(e))
    } finally {
      if (mine === latest.current) setBusy(false)
    }
  }, [project, env, name])
  useEffect(() => void load({ schema: table.schema, table: table.name }), [load, table.schema, table.name])

  const page = shown?.page
  const request = shown?.request ?? { schema: table.schema, table: table.name }
  const sqlish = engine !== 'mongodb' && engine !== 'redis'
  const cols = page?.columns ?? []
  const filterBy = column || (cols.find((c) => !c.key && /char|text/.test(c.type ?? '')) ?? cols[0])?.name || ''
  const filtered = !!(request.column || request.value)
  const search = (e: FormEvent) => {
    e.preventDefault()
    const base = { schema: table.schema, table: table.name, sort: request.sort, desc: request.desc }
    if (!sqlish) return void load({ ...base, value: value.trim() || undefined })
    void load(value === '' && op !== 'null' && op !== 'notnull' ? base : { ...base, column: filterBy, op, value })
  }
  const clear = () => {
    setValue('')
    void load({ schema: table.schema, table: table.name, sort: request.sort, desc: request.desc })
  }
  const sort = (c: DataColumn) => {
    if (engine === 'redis') return
    const next = request.sort !== c.name ? { sort: c.name, desc: false } : !request.desc ? { sort: c.name, desc: true } : { sort: undefined, desc: undefined }
    void load({ ...request, ...next, after: undefined })
  }
  const again = () => void load(request, before)
  const first = before.length * 50 + 1
  const rows = page?.rows ?? []
  const isCut = (i: number, j: number) => page?.cut?.some(([a, b]) => a === i && b === j) ?? false
  const things = engine === 'redis' ? 'keys' : engine === 'mongodb' ? 'documents' : 'rows'

  return (
    <>
      <form onSubmit={search} className="flex flex-wrap items-center gap-2 border-b border-line p-3">
        {sqlish && (
          <>
            <Pick label="Column to filter by" value={filterBy} onChange={setColumn} options={cols.map((c) => ({ id: c.name, label: c.name }))} />
            <Pick label="Comparison" value={op} onChange={setOp} options={ops} />
          </>
        )}
        {(!sqlish || (op !== 'null' && op !== 'notnull')) && (
          <Input value={value} onChange={(e) => setValue(e.target.value)} mono className="w-40 min-w-32 flex-1"
            aria-label="Filter" placeholder={engine === 'redis' ? 'user:*' : engine === 'mongodb' ? '{"status": "paid"}' : 'a value'} />
        )}
        <Button type="submit" size="sm" className="h-8" disabled={!page}>Filter</Button>
        {filtered && <Button size="sm" variant="ghost" className="h-8" onClick={clear}>Clear</Button>}
        <span className="ml-auto flex items-center gap-2">
          <button type="button" onClick={again} aria-label="Reload" title="Reload" className="grid size-8 place-items-center rounded-lg text-zinc-400 hover:bg-hover hover:text-zinc-100">
            <Icon name="refresh" className={busy ? 'animate-spin' : ''} />
          </button>
          {sqlish && table.kind === 'table' && <Button variant="accent" disabled={!page} onClick={() => setEdit({ index: -1 })}><Icon name="plus" /> Add row</Button>}
        </span>
      </form>
      {error && <div className="p-3"><ErrorNote>{error}</ErrorNote></div>}
      {!page ? !error && <Loading rows={6} /> : (
        <>
          <Grid scroll={top} columns={cols} rows={rows} isCut={isCut} busy={busy} sort={request.sort} desc={request.desc} onSort={engine === 'redis' ? undefined : sort}
            onOpen={(i) => setEdit({ row: rows[i], index: i })}
            nothing={engine === 'redis' ? 'never' : engine === 'mongodb' ? '—' : undefined}
            empty={filtered ? `No ${things} match.` : `No ${things} yet.`} />
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border-t border-line px-3 py-2 text-xs text-zinc-500">
            <span className="tabular-nums">
              {rows.length === 0 ? `No ${things}` : engine === 'redis'
                ? `${count(rows.length)} keys here${page.total !== undefined ? `, ${count(page.total)} in all` : ''}`
                : `${count(first)}–${count(first + rows.length - 1)} of ${count(page.total ?? 0)}${page.more ? '+' : ''}`}
            </span>
            {sqlish && table.kind === 'table' && !page.editable && <span>Without a primary key, rows can only be changed with a query.</span>}
            {!sqlish && <span className="max-sm:hidden">To change something, use <Link to={servicePath(project, env, name, 'shell')} className="text-zinc-300 underline">its console</Link>.</span>}
            <span className="ml-auto flex gap-1.5">
              <Button size="sm" disabled={busy || before.length === 0} onClick={() => void load({ ...request, after: before[before.length - 1] || undefined }, before.slice(0, -1))}>Previous</Button>
              <Button size="sm" disabled={busy || !page.next} onClick={() => void load({ ...request, after: page.next }, [...before, request.after ?? ''])}>Next</Button>
            </span>
          </div>
        </>
      )}
      {edit && page && (
        <RowDialog s={s} table={table} columns={cols} row={edit.row} cut={cols.map((_, j) => isCut(edit.index, j))}
          editable={sqlish && table.kind === 'table' && (!edit.row || page.editable)} onClose={() => setEdit(null)}
          onSaved={(text) => {
            setEdit(null)
            toast(text)
            again()
            if (text !== 'Row saved') onChanged()
          }} />
      )}
    </>
  )
}

function Pick({ label, value, onChange, options }: { label: string; value: string; onChange: (v: string) => void; options: { id: string; label: string }[] }) {
  return (
    <select value={value} onChange={(e) => onChange(e.target.value)} aria-label={label}
      className="h-8 max-w-40 rounded-lg border border-line-strong/70 bg-raised px-2 text-xs text-zinc-200 outline-none focus:border-accent">
      {options.map((o) => <option key={o.id} value={o.id}>{o.label}</option>)}
    </select>
  )
}

const numeric = /^(tinyint|smallint|mediumint|int|bigint|integer|decimal|numeric|float|double|real|money)\b/

function Grid({ columns, rows, isCut, busy, sort, desc, onSort, onOpen, empty, nothing = 'NULL', scroll }: {
  columns: DataColumn[]
  rows: (string | null)[][]
  isCut?: (row: number, col: number) => boolean
  busy?: boolean
  sort?: string
  desc?: boolean
  onSort?: (c: DataColumn) => void
  onOpen?: (row: number) => void
  empty: string
  // nothing is how a cell without a value reads.
  nothing?: string
  scroll?: React.RefObject<HTMLDivElement | null>
}) {
  return (
    <div ref={scroll} className={`min-h-0 flex-1 overflow-auto scroll-fade-x transition-opacity ${busy ? 'opacity-60' : ''}`}>
      <table className="w-max min-w-full border-separate border-spacing-0 text-left text-xs">
        <thead>
          <tr>
            {columns.map((c, j) => (
              <th key={j} scope="col" aria-sort={sort === c.name ? (desc ? 'descending' : 'ascending') : undefined}
                className="sticky top-0 z-10 border-b border-line-strong bg-raised p-0 font-medium">
                <HeadCell onClick={onSort && (() => onSort(c))}>
                  {c.key && <span title="Primary key"><Icon name="key" className="size-3 text-amber-300" /></span>}
                  <span className="font-mono text-zinc-200">{c.name}</span>
                  {c.type && <span className="font-normal text-zinc-500">{c.type}</span>}
                  {sort === c.name && <Icon name="chevron" className={`size-3 text-accent-strong ${desc ? '' : 'rotate-180'}`} />}
                </HeadCell>
              </th>
            ))}
          </tr>
        </thead>
        <tbody className="font-mono text-zinc-300">
          {rows.map((r, i) => (
            <tr key={i} onClick={onOpen && (() => onOpen(i))} tabIndex={onOpen ? 0 : undefined}
              onKeyDown={onOpen && ((e) => e.key === 'Enter' && onOpen(i))}
              className={onOpen ? 'cursor-pointer hover:bg-hover focus-visible:bg-hover focus-visible:outline-none' : 'hover:bg-hover'}>
              {columns.map((c, j) => (
                <td key={j} className={`max-w-80 truncate border-b border-line px-3 py-1.5 ${numeric.test(c.type ?? '') ? 'text-right tabular-nums' : ''}`}>
                  <Cell v={r[j]} cut={isCut?.(i, j)} nothing={nothing} />
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
      {rows.length === 0 && <p className="px-4 py-10 text-center text-sm text-zinc-500">{empty}</p>}
    </div>
  )
}

function HeadCell({ onClick, children }: { onClick?: () => void; children: ReactNode }) {
  const cls = 'flex h-8 w-full items-center gap-1.5 whitespace-nowrap px-3'
  return onClick ? <button type="button" title="Sort" onClick={onClick} className={`${cls} hover:bg-hover`}>{children}</button> : <span className={cls}>{children}</span>
}

function Cell({ v, cut, nothing }: { v: string | null | undefined; cut?: boolean; nothing: string }) {
  if (v === null || v === undefined) return <span className="italic text-zinc-500">{nothing}</span>
  if (v === '') return <span className="text-zinc-600">“”</span>
  // A cell shows one line; its row has all of it.
  return <>{v.length > 200 ? v.slice(0, 200) + '…' : v.replace(/\s*\n\s*/g, ' ↵ ')}{cut && v.length <= 200 && '…'}</>
}

// RowDialog shows a whole row, and changes it where the table can tell its
// rows apart. Without a row it makes one.
function RowDialog({ s, table, columns, row, cut, editable, onClose, onSaved }: {
  s: Service
  table: DataTable
  columns: DataColumn[]
  row?: (string | null)[]
  cut: boolean[]
  editable: boolean
  onClose: () => void
  onSaved: (text: string) => void
}) {
  // A missing name is a column left as it is, or to its default.
  const [values, setValues] = useState<Record<string, string | null>>({})
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [remove, setRemove] = useState(false)
  const key = () => Object.fromEntries(columns.flatMap((c, i) => (c.key && row ? [[c.name, row[i] ?? '']] : [])))
  const change = (action: 'insert' | 'update' | 'delete') => api.changeData(s.project, s.environment, s.name, {
    schema: table.schema, table: table.name, action, key: row && key(), values: action === 'delete' ? undefined : values,
  })
  const save = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await change(row ? 'update' : 'insert')
      onSaved(row ? 'Row saved' : 'Row added')
    } catch (err) {
      setError(message(err))
      setBusy(false)
    }
  }
  const set = (c: DataColumn, i: number, v: string | null | undefined) => setValues((m) => {
    const next = { ...m }
    if (v === undefined || (row && v === row[i])) delete next[c.name]
    else next[c.name] = v
    return next
  })
  const changed = Object.keys(values).length

  if (remove) {
    return (
      <Confirm title="Delete this row?" danger confirm="Delete row"
        body={<>The row with {Object.entries(key()).map(([k, v]) => `${k} ${v}`).join(', ')} is deleted from {table.name}. This cannot be undone.</>}
        onConfirm={async () => {
          await change('delete')
          onSaved('Row deleted')
        }}
        onClose={() => setRemove(false)} />
    )
  }
  return (
    <Modal wide title={row ? (editable ? 'Edit row' : 'Row') : `Add a row to ${table.name}`} onClose={onClose}>
      <form onSubmit={save} className="space-y-4">
        <div className="scroll-fade -mx-1 max-h-[60vh] space-y-3 overflow-y-auto px-1 pb-3">
          {columns.map((c, i) => {
            const own = c.name in values
            const v = own ? values[c.name] : row ? row[i] : undefined
            const locked = !editable || c.read_only || cut[i]
            const long = (v?.length ?? 0) > 60 || !!v?.includes('\n') || /json|text/.test(c.type ?? '')
            const field = {
              'aria-label': c.name, value: v ?? '', readOnly: locked,
              placeholder: v === null ? 'NULL' : !row ? (c.default ? 'Filled in by the database' : c.nullable ? 'NULL' : 'Needs a value') : '',
              onChange: (e: { target: { value: string } }) => set(c, i, !row && e.target.value === '' ? undefined : e.target.value),
              className: `w-full rounded-lg border bg-canvas px-2.5 font-mono text-xs text-zinc-100 placeholder:italic placeholder:text-zinc-600 focus:border-accent focus:outline-none focus:ring-2 focus:ring-accent/20 ${own ? 'border-accent/60' : 'border-line-strong/70'} ${locked ? 'text-zinc-400' : ''}`,
            }
            return (
              <div key={c.name}>
                <div className="mb-1.5 flex items-center gap-2 text-xs">
                  {c.key && <span title="Primary key"><Icon name="key" className="size-3 text-amber-300" /></span>}
                  <span className="font-mono text-zinc-200">{c.name}</span>
                  {!row && !c.default && !c.nullable && !c.read_only && <span className="text-amber-300">required</span>}
                  <span className="truncate text-zinc-500">{c.type}</span>
                  <span className="ml-auto flex shrink-0 items-center gap-1">
                    {editable && !locked && c.nullable && v !== null && (row || own) && (
                      <button type="button" onClick={() => set(c, i, null)} className="rounded px-1.5 py-0.5 text-zinc-500 hover:bg-hover hover:text-zinc-200">Set to NULL</button>
                    )}
                    {row && v && <CopyButton text={v} />}
                  </span>
                </div>
                {long ? <textarea {...field} rows={Math.min(8, Math.max(2, Math.ceil((v?.length ?? 0) / 80), (v?.split('\n').length ?? 0)))} spellCheck={false} className={`${field.className} py-2`} />
                  : <input {...field} spellCheck={false} className={`${field.className} h-8`} />}
                {cut[i] && <p className="mt-1 text-xs text-zinc-500">Only the first 4,000 characters are shown, so it cannot be edited here.</p>}
                {editable && c.read_only && !cut[i] && <p className="mt-1 text-xs text-zinc-500">The database computes it, or it is not text.</p>}
              </div>
            )
          })}
        </div>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex items-center gap-2">
          {editable && row && <Button variant="danger" onClick={() => setRemove(true)}><Icon name="trash" /> Delete row</Button>}
          <span className="ml-auto" />
          <Button variant="ghost" onClick={onClose}>{editable ? 'Cancel' : 'Close'}</Button>
          {editable && <Button type="submit" variant="accent" busy={busy} disabled={changed === 0}>{row ? (changed > 1 ? `Save ${changed} changes` : 'Save') : 'Add row'}</Button>}
        </div>
      </form>
    </Modal>
  )
}

const csv = (r: DataResult) => [r.columns ?? [], ...(r.rows ?? [])]
  .map((row) => row.map((v) => (v === null ? '' : /[",\n]/.test(v) ? `"${v.replace(/"/g, '""')}"` : v)).join(',')).join('\n')

function Query({ s, tables, onChanged }: { s: Service; tables: DataTable[]; onChanged: () => void }) {
  const { project, environment: env, name } = s
  // What was written stays while the browser tab is open.
  const store = `slipway:query:${s.id}`
  const [sql, setSQL] = useState(() => sessionStorage.getItem(store) ?? '')
  const [write, setWrite] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [results, setResults] = useState<{ list: DataResult[]; ms: number }>()
  const example = `SELECT * FROM ${tables.find((t) => t.kind === 'table')?.name ?? 'users'} LIMIT 20`

  const run = async () => {
    if (busy || !sql.trim()) return
    setBusy(true)
    setError('')
    const from = performance.now()
    try {
      const list = await api.dataQuery(project, env, name, sql, write)
      setResults({ list, ms: performance.now() - from })
      if (write) onChanged()
    } catch (e) {
      setResults(undefined)
      setError(message(e))
    } finally {
      setBusy(false)
    }
  }
  const last = results?.list[results.list.length - 1]
  const readOnly = /read.?only/i.test(error) && !write
  return (
    <>
      <div className="border-b border-line p-3">
        <textarea value={sql} onChange={(e) => { setSQL(e.target.value); sessionStorage.setItem(store, e.target.value) }} aria-label="SQL" spellCheck={false} autoFocus placeholder={example}
          onKeyDown={(e) => {
            if (e.key !== 'Enter' || !(e.ctrlKey || e.metaKey)) return
            e.preventDefault()
            void run()
          }}
          className="block h-32 w-full resize-y rounded-lg border border-line-strong/70 bg-canvas p-3 font-mono text-[13px] leading-relaxed text-zinc-100 outline-none placeholder:text-zinc-600 focus:border-accent focus:ring-2 focus:ring-accent/20" />
        <div className="mt-2.5 flex flex-wrap items-center gap-x-4 gap-y-2">
          <label className="flex items-center gap-2 text-xs text-zinc-300">
            <input type="checkbox" checked={write} onChange={(e) => setWrite(e.target.checked)} className="accent-[var(--color-accent)]" />
            Allow changes
          </label>
          <span className="text-xs text-zinc-500 max-sm:order-last max-sm:basis-full">{write ? 'It can now change and delete data. Each statement takes effect at once.' : 'Only reads: the database refuses anything that would change data.'}</span>
          <Button variant="accent" className="ml-auto" busy={busy} disabled={!sql.trim()} onClick={() => void run()} title="Ctrl+Enter">Run</Button>
        </div>
      </div>
      {error && (
        <div className="space-y-2 p-3">
          <ErrorNote><span className="whitespace-pre-wrap font-mono text-xs">{error}</span></ErrorNote>
          {readOnly && <p className="text-xs text-zinc-400">This query changes data. Tick “Allow changes” if that is what you want.</p>}
        </div>
      )}
      {results && (
        <>
          <ol className="empty:hidden">
            {results.list.slice(0, -1).map((r, i) => (
              <li key={i} className="flex gap-3 border-b border-line px-3 py-1.5 text-xs"><span className="min-w-0 flex-1 truncate font-mono text-zinc-400">{r.statement}</span><span className="shrink-0 text-zinc-500">{summary(r)}</span></li>
            ))}
          </ol>
          {last && (last.affected !== undefined
            ? <p className="flex items-center gap-2 p-4 text-sm text-zinc-300"><Icon name="check" className="text-emerald-300" /> Done. {summary(last)}.</p>
            : <Grid columns={(last.columns ?? []).map((n) => ({ name: n }))} rows={last.rows ?? []} empty="It returned no rows." />)}
          <div className="mt-auto flex items-center gap-3 border-t border-line px-3 py-2 text-xs text-zinc-500">
            <span className="tabular-nums">{last && summary(last)} · {(results.ms / 1000).toFixed(1)} s</span>
            {last?.truncated && <span>There is more: add a LIMIT or a WHERE.</span>}
            {!!last?.rows?.length && <span className="ml-auto"><CopyButton text={csv(last)} label="Copy as CSV" /></span>}
          </div>
        </>
      )}
      {!results && !error && <p className="p-10 text-center text-sm text-zinc-500">{busy ? 'Running…' : <>Write SQL and press Run, or <kbd className="rounded border border-line-strong bg-raised px-1.5 py-0.5 font-sans text-xs">Ctrl Enter</kbd>.</>}</p>}
    </>
  )
}

const summary = (r: DataResult) => r.affected !== undefined ? `${count(r.affected)} row${r.affected === 1 ? '' : 's'} affected`
  : r.truncated ? `The first ${count(r.rows?.length ?? 0)} rows` : `${count(r.rows?.length ?? 0)} row${r.rows?.length === 1 ? '' : 's'}`
