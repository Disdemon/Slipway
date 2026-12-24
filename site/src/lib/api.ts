// The API reference, from internal/api/openapi.json, in the shape its pages
// draw. See docs/adr/0085-api-reference.md.
import doc from '../../../internal/api/openapi.json'

export type Schema = {
  $ref?: string
  type?: string | string[]
  description?: string
  items?: Schema
  properties?: Record<string, Schema>
  additionalProperties?: Schema
  required?: string[]
  enum?: string[]
  anyOf?: Schema[]
  format?: string
  contentEncoding?: string
}
export type Param = { name: string; in: 'path' | 'query'; description: string; required?: boolean; schema: Schema }
type Media = { schema?: Schema; example?: unknown }
type Operation = {
  summary: string
  description?: string
  operationId: string
  tags: string[]
  security?: unknown[]
  'x-role'?: string
  parameters?: Param[]
  requestBody?: { required: boolean; content: Record<string, Media> }
  responses: Record<string, { description: string; content?: Record<string, Media> }>
}
export type Route = Operation & { method: string; path: string; slug: string }
export type Group = { slug: string; title: string; about: string; routes: Route[] }

export const schemas = doc.components.schemas as unknown as Record<string, Schema>
const paths = doc.paths as unknown as Record<string, Record<string, Operation>>

export const slugOf = (text: string) => text.toLowerCase().replace(/'/g, '').replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '')

const all: Route[] = Object.entries(paths).flatMap(([path, methods]) =>
  Object.entries(methods).map(([method, op]) => ({ ...op, method, path, slug: slugOf(op.summary) })),
)

export const groups: Group[] = doc.tags.map((t) => ({
  slug: t['x-slug'],
  title: t.name,
  about: t.description,
  routes: t['x-order'].map((id) => all.find((r) => r.operationId === id)!),
}))

export const refName = (s?: Schema) => s?.$ref?.split('/').pop()

// kind says what a value is, in words, and the object it links to.
export function kind(s: Schema): { text: string; ref?: string } {
  const ref = refName(s)
  if (ref) return { text: ref, ref }
  if (s.anyOf) {
    const k = kind(s.anyOf[0])
    return { text: `${k.text} or null`, ref: k.ref }
  }
  const [type, nullable] = Array.isArray(s.type) ? [s.type[0], s.type.includes('null')] : [s.type, false]
  const or = nullable ? ' or null' : ''
  if (type === 'array') {
    const k = kind(s.items ?? {})
    return { text: `list of ${k.text}${or}`, ref: k.ref }
  }
  if (type === 'object' && s.additionalProperties) {
    const k = kind(s.additionalProperties)
    return { text: `map to ${k.text}${or}`, ref: k.ref }
  }
  if (s.format === 'date-time') return { text: `time${or}` }
  if (s.contentEncoding) return { text: `base64${or}` }
  return { text: (type ?? 'any') + or }
}

// allowed are the values something can have, also inside a list or a map.
export const allowed = (s: Schema): string[] => s.enum ?? s.items?.enum ?? s.additionalProperties?.enum ?? []

export type Field = { name: string; schema: Schema; required: boolean }
export const fieldsOf = (s?: Schema): Field[] =>
  Object.entries(s?.properties ?? {}).map(([name, schema]) => ({ name, schema, required: !!s?.required?.includes(name) }))

const samples: Record<string, string> = {
  project: 'shop', environment: 'staging', host: 'shop.example.com', number: '12', job: 'nightly', rule: 'disk_full',
  provider: 'hetzner', slug: 'status', secret: 'SECRET', id: 'ID', from: 'staging', schedule: '0+3+*+*+*', image: 'nginx',
  path: '/data/app.conf',
}

// curl is a request to a route, as one would type it.
export function curl(r: Route): string {
  const path = r.path.replace(/([a-z-]+)\/\{name\}/g, (_, of) => `${of}/${{ templates: 'nextcloud', certificates: 'example.com' }[of as string] ?? 'web'}`)
    .replace('sso/{provider}', 'sso/google')
    .replace(/\{([a-z]+)\}/g, (_, k) => samples[k] ?? k)
  const query = (r.parameters ?? []).filter((p) => p.in === 'query' && p.required).map((p) => `${p.name}=${samples[p.name] ?? '...'}`).join('&')
  const url = `https://slip.example.com${path}${query && `?${query}`}`
  const parts = [`curl ${r.method === 'get' ? '' : `-X ${r.method.toUpperCase()} `}${query ? `"${url}"` : url}`]
  if (r['x-role']) parts.push('-H "Authorization: Bearer $SLIP_TOKEN"')
  const json = r.requestBody?.content['application/json']
  if (json?.example) parts.push(`-d '${JSON.stringify(json.example)}'`)
  else if (r.requestBody?.required) parts.push(json ? '-d @body.json' : '--data-binary @file')
  return parts.join(' \\\n  ')
}

export const answerOf = (r: Route) => {
  const [status, a] = Object.entries(r.responses).find(([s]) => s !== 'default')!
  const [type, media] = Object.entries(a.content ?? {})[0] ?? []
  return { status, text: a.description, type, schema: media?.schema }
}
