// Types and calls for the slipd API (docs/adr). Every call is same-origin;
// changes carry X-Slipway-Request, which slipd requires with a session.

export type User = { id: string; email: string; role: string; created_at: string }

export type Domain = { host: string; port?: number }

export type Port = { host_ip?: string; host_port: number; container_port: number; protocol?: string }

export type Spec = {
  name: string
  image: string
  command?: string[]
  env?: Record<string, string>
  ports?: Port[]
  volumes?: { name: string; path: string; read_only?: boolean }[]
  memory_bytes?: number
  cpu_millis?: number
  health?: { path?: string; port?: number; timeout_seconds?: number }
}

export type DeployStatus = 'pending' | 'succeeded' | 'failed' | 'superseded'

export type DeploySummary = {
  number: number
  status: DeployStatus
  message?: string
  rollback_of?: number
  automatic?: boolean
}

export type Deploy = DeploySummary & { spec: Spec; created_at: string; finished_at?: string }

export type BuildStatus = 'queued' | 'running' | 'succeeded' | 'failed' | 'canceled'

export type BuildSummary = { number: number; status?: BuildStatus; commit?: string; message?: string }

export type GitSource = { repository: string; branch?: string; dockerfile?: string; context?: string }

export type Build = BuildSummary & {
  source: GitSource
  trigger: string
  title?: string
  image: string
  deploy?: number
  log?: string
  log_size: number
  created_at: string
  started_at?: string
  finished_at?: string
}

export type WorkloadStatus = { state: string; container_id?: string; message?: string; current: boolean }

export type Service = {
  id: string
  project: string
  name: string
  spec: Spec
  pinned_node?: string
  node_id?: string
  domains: Domain[]
  deploy: DeploySummary
  git?: GitSource
  git_token_set?: boolean
  // preview is true for a service of a pull request's preview.
  preview?: boolean
  build: BuildSummary
  created_at: string
  updated_at: string
  status?: WorkloadStatus
}

export type Node = {
  id: string
  hostname: string
  os: string
  arch: string
  agent_version: string
  enrolled_at: string
  generation: number
  builder?: { cpu_millis: number; memory_bytes: number }
  connected: boolean
  last_seen?: string
  proxy?: { state: string; message?: string }
}

// Preview environments (ADR-009).
export type PreviewSettings = { domain: string; ttl_seconds: number; max: number; env?: Record<string, string> }

export type Preview = {
  project: string
  parent: string
  repository: string
  pr: number
  branch: string
  commit: string
  title?: string
  url?: string
  author?: string
  created_at: string
  updated_at: string
  expires_at: string
}

export type Project = {
  id: string
  name: string
  created_at: string
  // previews is set when the project's pull requests get previews.
  previews?: PreviewSettings
  // preview is set when the project is itself a preview.
  preview?: Preview
}

export type Token = {
  id: string
  name: string
  prefix: string
  created_at: string
  last_used_at?: string | null
  current?: boolean
}

export class APIError extends Error {
  constructor(
    message: string,
    readonly status: number,
  ) {
    super(message)
  }
}

async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = {}
  if (method !== 'GET') headers['X-Slipway-Request'] = '1'
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  const res = await fetch(path, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
    credentials: 'same-origin',
  })
  if (res.status === 204) return undefined as T
  const data = await res.json().catch(() => ({}))
  if (!res.ok) {
    if (res.status === 401 && !path.startsWith('/api/v1/auth/')) onUnauthorized()
    throw new APIError(data.error ?? `slipd answered ${res.status}`, res.status)
  }
  return data as T
}

let onUnauthorized = () => {}

// setUnauthorizedHandler sets what happens when a session ends mid-use.
export function setUnauthorizedHandler(f: () => void) {
  onUnauthorized = f
}

const svc = (project: string, name: string) =>
  `/api/v1/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(name)}`

export const api = {
  session: async (): Promise<{ user?: User; setup_needed: boolean }> => {
    const res = await fetch('/api/v1/auth/session', { credentials: 'same-origin' })
    return res.json()
  },
  login: (email: string, password: string) =>
    call<{ user: User }>('POST', '/api/v1/auth/login', { email, password }),
  setup: (code: string, email: string, password: string) =>
    call<{ user: User }>('POST', '/api/v1/auth/setup', { code, email, password }),
  logout: () => call<void>('POST', '/api/v1/auth/logout'),

  nodes: () => call<{ nodes: Node[] }>('GET', '/api/v1/nodes').then((r) => r.nodes),
  projects: () => call<{ projects: Project[] }>('GET', '/api/v1/projects').then((r) => r.projects),
  services: () => call<{ services: Service[] }>('GET', '/api/v1/services').then((r) => r.services),
  service: (project: string, name: string) => call<Service>('GET', svc(project, name)),
  deploys: (project: string, name: string) =>
    call<{ deploys: Deploy[] }>('GET', svc(project, name) + '/deploys').then((r) => r.deploys),
  builds: (project: string, name: string) =>
    call<{ builds: Build[] }>('GET', svc(project, name) + '/builds').then((r) => r.builds),
  build: (project: string, name: string, n: number) => call<Build>('GET', `${svc(project, name)}/builds/${n}`),

  redeploy: (project: string, name: string) => call<Service>('POST', svc(project, name) + '/redeploy'),
  rollback: (project: string, name: string, to: number) =>
    call<Service>('POST', svc(project, name) + '/rollback', { to }),
  startBuild: (project: string, name: string) => call<Build>('POST', svc(project, name) + '/builds'),
  setEnv: (project: string, name: string, env: Record<string, string>) =>
    call<Service>('PUT', svc(project, name) + '/env', { env }),

  tokens: () => call<{ tokens: Token[] }>('GET', '/api/v1/tokens').then((r) => r.tokens),
  createToken: (name: string) => call<Token & { token: string }>('POST', '/api/v1/tokens', { name }),
  revokeToken: (id: string) => call<void>('DELETE', `/api/v1/tokens/${encodeURIComponent(id)}`),

  removePreview: (name: string) => call<void>('DELETE', `/api/v1/previews/${encodeURIComponent(name)}`),
}
