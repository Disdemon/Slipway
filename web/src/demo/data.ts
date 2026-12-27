import { APIError, type DatabaseHealth, type DataChange, type DataColumn, type DataPage, type DataRequest, type DataResult, type DataTable, type Service } from '../api'
import { DAY, HOUR, MIN, MiB, dice, iso, pick } from './time'
import { key } from './world'

// What is in the demo's databases. The people in it are made up.

type Table = { kind: DataTable['kind']; rows: number; bytes: number; columns: DataColumn[]; list: (string | null)[][] }
type Tables = Record<string, Table>

const first = ['Ada', 'Ben', 'Carla', 'Dario', 'Elif', 'Femi', 'Greta', 'Hugo', 'Iris', 'Jan', 'Kira', 'Leo', 'Mona', 'Nils', 'Olga', 'Pia']
const last = ['Berg', 'Castro', 'Demir', 'Eriksen', 'Fischer', 'Garcia', 'Haas', 'Ito', 'Jensen', 'Kovac']
const goods: [string, string][] = [['Linen shirt', '49.00'], ['Oak chair', '189.00'], ['Wool blanket', '79.00'], ['Desk lamp', '64.00'], ['Clay bowl', '22.00'], ['Canvas bag', '35.00'], ['Brass hook', '9.50'], ['Beeswax candle', '14.00'], ['Cork board', '28.00'], ['Glass jar', '11.00']]
const stamp = (t: number) => iso(t).replace('T', ' ').slice(0, 19) + '+00'
const many = (n: number, row: (i: number) => (string | null)[]) => Array.from({ length: n }, (_, i) => row(i + 1))
const col = (name: string, type: string, more: Partial<DataColumn> = {}): DataColumn => ({ name, type, ...more })
const id = col('id', 'bigint', { key: true, default: true })

function shop(small: boolean): Tables {
  const customers = small ? 24 : 240, orders = small ? 40 : 600
  const at = (i: number, of: number) => Date.now() - (of - i) * 47 * MIN - dice(i, 'at') * 30 * MIN
  return {
    customers: { kind: 'table', rows: customers, bytes: 98_304, columns: [id, col('name', 'text'), col('email', 'text'), col('city', 'text', { nullable: true }), col('created_at', 'timestamp with time zone', { default: true })],
      list: many(customers, (i) => {
        const [a, b] = [pick(first, i, 'f'), pick(last, i, 'l')]
        return [String(i), `${a} ${b}`, `${a}.${b}${i}@example.net`.toLowerCase(), dice(i, 'c') > 0.2 ? pick(['Lisbon', 'Hamburg', 'Oslo', 'Turin', 'Ghent'], i) : null, stamp(Date.now() - (customers - i) * 19 * HOUR - dice(i, 'joined') * 17 * HOUR)]
      }) },
    orders: { kind: 'table', rows: orders, bytes: 212_992, columns: [id, col('customer_id', 'bigint'), col('status', 'text'), col('total', 'numeric(10,2)'), col('note', 'text', { nullable: true }), col('created_at', 'timestamp with time zone', { default: true })],
      list: many(orders, (i) => [String(i), String(1 + Math.floor(dice(i, 'who') * customers)), i > orders - 9 ? pick(['new', 'paid'], i) : pick(['paid', 'packed', 'shipped', 'shipped', 'shipped', 'returned'], i), (11 + dice(i, 't') * 240).toFixed(2), dice(i, 'n') > 0.85 ? 'Leave it with the neighbour' : null, stamp(at(i, orders))]) },
    products: { kind: 'table', rows: goods.length, bytes: 32_768, columns: [id, col('name', 'text'), col('price', 'numeric(10,2)'), col('stock', 'integer'), col('picture', 'text', { nullable: true })],
      list: goods.map(([name, price], i) => [String(i + 1), name, price, String(Math.floor(dice(name) * 160)), `products/${name.toLowerCase().replace(' ', '-')}.webp`]) },
    ...(!small && { visits: { kind: 'table', rows: 86_532, bytes: 61 * MiB, columns: [id, col('path', 'text'), col('customer_id', 'bigint', { nullable: true }), col('seen_at', 'timestamp with time zone', { default: true })],
      list: many(86_532, (i) => [String(i), pick(['/', '/cart', '/products/oak-chair', '/products/linen-shirt', '/search'], i), i % 5 ? null : String(1 + i % customers), stamp(Date.now() - (86_532 - i) * 31_000)]) } satisfies Table }),
    gift_cards: { kind: 'table', rows: 18, bytes: 16_384, columns: [id, col('balance', 'numeric(10,2)'), col('expires_on', 'date', { nullable: true })], list: many(18, (i) => [String(i), pick(['25.00', '50.00', '100.00', '12.40'], i), iso(Date.now() + (200 + i) * DAY).slice(0, 10)]) },
    open_orders: { kind: 'view', rows: 8, bytes: 0, columns: [col('id', 'bigint'), col('status', 'text'), col('total', 'numeric(10,2)')], list: many(8, (i) => [String(orders - i + 1), 'new', (30 + 90 * dice(i)).toFixed(2)]) },
  }
}

const mysql = (): Tables => ({
  posts: { kind: 'table', rows: 5, bytes: 65_536, columns: [col('id', 'varchar(24)', { key: true }), col('title', 'varchar(2000)'), col('slug', 'varchar(191)'), col('status', 'varchar(50)'), col('published_at', 'datetime', { nullable: true })],
    list: [['A chair that lasts', 9], ['How we pack', 21], ['Winter colours', 34], ['Meet the workshop', 58], ['Gift cards are coming', 0]].map(([t, d], i) => [`65f1c0${i}a9e4b2d7c18f30${i}2`, String(t), String(t).toLowerCase().replaceAll(' ', '-'), d ? 'published' : 'draft', d ? stamp(Date.now() - Number(d) * DAY).slice(0, 19) : null]) },
  members: { kind: 'table', rows: 60, bytes: 49_152, columns: [col('id', 'int', { key: true, default: true }), col('email', 'varchar(191)'), col('name', 'varchar(191)', { nullable: true })], list: many(60, (i) => [String(i), `reader${i}@example.net`, dice(i) > 0.4 ? pick(first, i) : null]) },
})

const statistics = (): Tables => ({
  website: { kind: 'table', rows: 2, bytes: 16_384, columns: [col('website_id', 'uuid', { key: true }), col('name', 'character varying(100)'), col('domain', 'character varying(500)', { nullable: true })], list: [['7d1c6a02-41f5-4c1e-9a30-2f5b7e0d8c11', 'Shop', 'shop.example.com'], ['b2f90e6d-08a4-4d57-8e6b-91c3aa5f7d20', 'Blog', 'blog.example.com']] },
  website_event: { kind: 'table', rows: 140_598, bytes: 102 * MiB, columns: [col('event_id', 'uuid', { key: true }), col('url_path', 'character varying(500)'), col('created_at', 'timestamp with time zone', { default: true })], list: many(140_598, (i) => [`${i.toString(16).padStart(8, '0')}-41f5-4c1e-9a30-2f5b7e0d8c11`, pick(['/', '/cart', '/products/oak-chair', '/products/linen-shirt', '/search'], i), stamp(Date.now() - (140_598 - i) * 21_000)]) },
})

const redis = (): Tables => ({
  db0: { kind: 'keys', rows: 180, bytes: 0, columns: [col('key', '', { key: true }), col('type', ''), col('expires in', ''), col('size', ''), col('value', '')],
    list: many(180, (i) => i % 3 ? [`cart:${1000 + i}`, 'hash', `${1 + (i % 23)}h`, String(1 + (i % 4)), `["${pick(goods, i)[0]}","${1 + (i % 3)}"]`] : i % 2 ? [`stock:${i}`, 'string', '5m', '3', String(Math.floor(dice(i) * 160))] : [`session:${i}`, 'string', '7d', '212', '{"customer":' + i + '}']) },
})

const stores = new Map<string, Tables>()
export function tablesOf(s: Service): Tables {
  let t = stores.get(key(s))
  if (!t) {
    const e = s.database?.engine
    t = e === 'redis' ? redis() : s.name === 'shop-db' ? shop(s.environment !== 'production') : s.name === 'ghost-db' ? mysql() : s.name === 'umami-db' ? statistics() : {}
    stores.set(key(s), t)
  }
  return t
}

export const listTables = (s: Service): DataTable[] => Object.entries(tablesOf(s)).map(([name, t]) => ({
  name, kind: t.kind, rows: t.kind === 'view' ? undefined : t.list.length, bytes: t.bytes || undefined, ...(s.database?.engine === 'postgres' && { schema: 'public' }),
}))

// What a database says of itself: its size and queries, as the tables above
// would make them. Times are in milliseconds.
type Asked = [text: string, callsAnHour: number, mean: number, max: number, scan?: boolean]
const asked: Record<string, Asked[]> = {
  'shop-db': [
    ['SELECT o.id, o.status, o.total, c.name, c.email\nFROM orders o\nJOIN customers c ON c.id = o.customer_id\nWHERE o.created_at > now() - $1::interval\nORDER BY o.created_at DESC', 62, 212.4, 1840],
    ['SELECT id, name, price, stock, picture FROM products WHERE stock > $1 ORDER BY name LIMIT $2', 4100, 1.9, 48],
    ['SELECT count(*) FROM orders WHERE customer_id = $1 AND status = ANY($2)', 940, 6.2, 131],
    ['UPDATE products SET stock = stock - $1 WHERE id = $2 AND stock >= $1 RETURNING stock', 118, 11.8, 402],
    ['INSERT INTO orders (customer_id, status, total, note) VALUES ($1, $2, $3, $4) RETURNING id, created_at', 118, 3.4, 77],
    ['SELECT id, name, email, city FROM customers WHERE lower(email) = lower($1)', 760, 0.9, 22],
    ['SELECT date_trunc($1, created_at) AS day, sum(total), count(*)\nFROM orders\nWHERE status <> $2\nGROUP BY day\nORDER BY day', 1, 486, 1210],
    ['SELECT balance, expires_on FROM gift_cards WHERE id = $1 FOR UPDATE', 14, 0.6, 9],
    ['UPDATE orders SET status = $1 WHERE id = $2', 236, 0.8, 34],
    ['DELETE FROM carts WHERE updated_at < now() - $1::interval', 1, 38, 96],
  ],
  'ghost-db': [
    ['SELECT `posts` . * FROM `posts` WHERE `posts` . `status` = ? AND `posts` . `type` = ? ORDER BY `published_at` DESC LIMIT ?', 210, 5.8, 94],
    ['SELECT COUNT ( * ) AS `aggregate` FROM `members` WHERE `status` = ?', 34, 12.6, 88],
    ['UPDATE `members` SET `last_seen_at` = ? WHERE `id` = ?', 21, 1.7, 19],
  ],
  'umami-db': [
    ['SELECT url_path, count(*) FROM website_event WHERE website_id = $1 AND created_at BETWEEN $2 AND $3 GROUP BY url_path ORDER BY 2 DESC LIMIT $4', 46, 74.5, 612],
    ['INSERT INTO website_event (event_id, website_id, url_path, created_at) VALUES ($1, $2, $3, $4)', 830, 0.7, 28],
  ],
  cache: [['KEYS session:*', 0.25, 24.6, 31], ['HGETALL cart:*', 0.4, 11.2, 14]],
}
export function databaseHealth(s: Service, up: number): DatabaseHealth {
  const engine = s.database!.engine
  const prod = !s.environment || s.environment === 'production'
  const redis = engine === 'redis', counts = redis || engine === 'mysql' || !!s.query_stats
  const since = Math.min(up, 6 * DAY)
  const list = prod ? asked[s.name] ?? [] : []
  const tables = redis ? [] : listTables(s).filter((t) => t.kind === 'table').sort((a, b) => (b.bytes ?? 0) - (a.bytes ?? 0))
  const wave = Math.round(3 * dice(s.name, Math.floor(Date.now() / 30_000)))
  return {
    version: { postgres: '17.6', mysql: '8.4.6', redis: '7.4.5' }[engine as string] ?? s.database!.version,
    up_seconds: Math.round(up / 1000),
    bytes: prod ? { 'shop-db': 71 * MiB, 'ghost-db': 26 * MiB, 'umami-db': 111 * MiB, cache: 41 * MiB }[s.name] ?? 12 * MiB : 9 * MiB,
    connections: (prod ? { 'shop-db': 21, 'ghost-db': 6, 'umami-db': 9, cache: 8 }[s.name] ?? 2 : 2) + wave,
    max_connections: redis ? 10_000 : engine === 'mysql' ? 151 : 100,
    cache_hits: redis ? 0.934 : 0.9962,
    running: [],
    largest: tables.map((t) => ({ ...t, schema: t.schema ?? '' })),
    queries: {
      on: counts, ...(redis && { slow_only: true, slow_ms: 10 }), ...(counts && !redis && { since: iso(Date.now() - since) }),
      list: counts ? list.map(([text, each, mean_ms, max_ms, scan]) => {
        const calls = Math.max(1, Math.round(each * since / HOUR))
        return { text, calls, mean_ms, max_ms, total_ms: calls * mean_ms, scan }
      }) : [],
    },
  }
}

const PAGE = 100
const like = (v: string, pattern: string) => new RegExp('^' + pattern.replace(/[.+?^${}()|[\]\\]/g, '\\$&').replace(/[%*]/g, '.*') + '$', 'i').test(v)

export function page(s: Service, r: DataRequest): DataPage {
  const t = tablesOf(s)[r.table]
  if (!t) throw new APIError(`there is no ${r.table}`, 404)
  let rows = t.list
  if (r.value !== undefined && r.value !== '' && !r.column) rows = rows.filter((x) => like(x[0] ?? '', r.value!.includes('*') ? r.value! : `*${r.value}*`))
  if (r.column) {
    const at = t.columns.findIndex((c) => c.name === r.column)
    rows = rows.filter((x) => holds(x[at], r.op ?? 'contains', r.value ?? ''))
  }
  if (r.sort) {
    const at = t.columns.findIndex((c) => c.name === r.sort)
    rows = [...rows].sort((a, b) => compare(a[at], b[at]) * (r.desc ? -1 : 1))
  }
  const from = Number(r.after ?? 0)
  const next = from + PAGE < rows.length ? String(from + PAGE) : undefined
  return { columns: t.columns, rows: rows.slice(from, from + PAGE), next, total: rows.length, editable: t.kind === 'table' }
}

const compare = (a: string | null, b: string | null) => {
  if (a === null || b === null) return a === b ? 0 : a === null ? 1 : -1
  const [x, y] = [Number(a), Number(b)]
  return Number.isNaN(x) || Number.isNaN(y) ? a.localeCompare(b) : x - y
}
// The names are those of the filter's choices, and what SQL calls them.
function holds(v: string | null, op: string, want: string): boolean {
  if (op === 'null') return v === null
  if (op === 'notnull') return v !== null
  if (v === null) return false
  const c = compare(v, want)
  switch (op) {
    case 'eq': case '=': return c === 0
    case 'ne': case '!=': case '<>': return c !== 0
    case 'gt': case '>': return c > 0
    case 'lt': case '<': return c < 0
    case '>=': return c >= 0
    case '<=': return c <= 0
  }
  return v.toLowerCase().includes(want.replaceAll('%', '').toLowerCase())
}

// query answers the questions people try first; the real thing asks the database.
const simple = () => new APIError('The demo has no real database, and answers only simple questions, such as: select * from orders where status = \'new\' limit 10', 400)
export function query(s: Service, sql: string): DataResult[] {
  const said = sql.split(';').map((q) => q.trim()).filter(Boolean)
  return said.map((statement) => {
    const m = /^select\s+(.+?)\s+from\s+(?:public\.)?"?(\w+)"?(?:\s+where\s+"?(\w+)"?\s*(=|!=|<>|>=|<=|>|<|like|ilike)\s*'?([^']*?)'?)?(?:\s+group\s+by\s+"?(\w+)"?)?(?:\s+order\s+by\s+"?(\w+)"?(?:\(\s*\*\s*\))?(\s+desc|\s+asc)?)?(?:\s+limit\s+(\d+))?$/is.exec(statement.replace(/\s+/g, ' '))
    if (!m) throw simple()
    const [, what, table, column, op, value, group, sort, dir, limit] = m
    const t = tablesOf(s)[table.toLowerCase()]
    if (!t) throw new APIError(`relation "${table}" does not exist`, 400)
    const index = (name: string) => {
      const at = t.columns.findIndex((c) => c.name === name.replaceAll('"', '').trim().toLowerCase())
      if (at < 0) throw new APIError(`column "${name.trim()}" does not exist`, 400)
      return at
    }
    let rows = column ? t.list.filter((r) => holds(r[index(column)], /like/i.test(op) ? 'contains' : op, value)) : t.list
    if (/^count\(\s*(\*|\w+)\s*\)$/i.test(what)) return { statement, columns: ['count'], rows: [[String(rows.length)]] }
    if (group) {
      const by = index(group)
      if (!/^"?(\w+)"?\s*,\s*count\(\s*(\*|\w+)\s*\)$/i.test(what) || index(what.split(',')[0]) !== by) throw simple()
      const counts = new Map<string | null, number>()
      for (const r of rows) counts.set(r[by], (counts.get(r[by]) ?? 0) + 1)
      const by2 = sort && sort.toLowerCase() !== 'count' ? 0 : 1
      let out = [...counts].map(([k, n]): (string | null)[] => [k, String(n)])
      if (sort) out = out.sort((a, b) => compare(a[by2], b[by2]) * (/desc/i.test(dir ?? '') ? -1 : 1))
      return { statement, columns: [t.columns[by].name, 'count'], rows: out.slice(0, Number(limit ?? 500)) }
    }
    if (sort) rows = [...rows].sort((a, b) => compare(a[index(sort)], b[index(sort)]) * (/desc/i.test(dir ?? '') ? -1 : 1))
    const at = what === '*' ? t.columns.map((_, i) => i) : what.split(',').map(index)
    const most = Math.min(Number(limit ?? 500), 500)
    return { statement, columns: at.map((i) => t.columns[i].name), rows: rows.slice(0, most).map((r) => at.map((i) => r[i])), truncated: !limit && rows.length > most }
  })
}

export function change(s: Service, c: DataChange) {
  const t = tablesOf(s)[c.table]
  const is = (r: (string | null)[]) => Object.entries(c.key ?? {}).every(([k, v]) => r[t.columns.findIndex((x) => x.name === k)] === v)
  if (c.action === 'delete') t.list = t.list.filter((r) => !is(r))
  if (c.action === 'update') t.list = t.list.map((r) => (is(r) ? t.columns.map((x, i) => (c.values && x.name in c.values ? c.values[x.name] : r[i])) : r))
  if (c.action === 'insert') {
    const next = String(Math.max(0, ...t.list.map((r) => Number(r[0]) || 0)) + 1)
    t.list = [...t.list, t.columns.map((x, i) => c.values?.[x.name] ?? (i === 0 ? next : x.type?.startsWith('timestamp') ? stamp(Date.now()) : null))]
  }
}
