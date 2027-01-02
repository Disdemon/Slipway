// Types and calls for the dokd API (docs/adr). Every call is same-origin;
// changes carry X-Dokforge-Request, which dokd requires with a session.

import type { HomePanel } from './home'

// The shapes dokd sends are named here from api.gen.ts, which is made from
// internal/api/openapi.json: run `pnpm api-types` after that changes. Where
// the document says less than the dashboard relies on, a type is narrowed or
// written out.
type S = components['schemas']
// Narrow is T with the fields of N in place of its own.
type Narrow<T, N> = Omit<T, keyof N> & N

import type { components } from './api.gen'

// Role is what a member may do, most first (ADR-031).
export type Role = 'owner' | 'admin' | 'developer' | 'viewer'
export type User = Narrow<S['User'], { role: Role; signed_in_at?: string }>

const rank: Record<Role, number> = { viewer: 1, developer: 2, admin: 3, owner: 4 }

// can reports whether a member's role is at least role.
export const can = (u: Pick<User, 'role'>, role: Role) => (rank[u.role] ?? 0) >= rank[role]

export const roleTitle = (r: Role) => r[0].toUpperCase() + r.slice(1)

// TeamSettings are the rules for every member.
// Brand is the team's own name and look; logo names the picture's content.
export type Brand = { name?: string; look?: string; accent?: string; logo?: string }
export type TeamSettings = { require_totp: boolean; require_sso?: boolean; updated_at?: string }
// password is empty for a member who signs in only with single sign-on.
export type NewMember = { email: string; password: string; role: Role; all_projects: boolean; projects: string[] }

// Single sign-on and passkeys (ADR-045).
export type SSOButton = { id: string; name: string }
export type SignInOptions = { sso: SSOButton[]; passkeys: boolean; dashboard_url?: string }
export type SSOProviderID = 'google' | 'github' | 'oidc'
export type SSOProvider = Narrow<S['SSOProviderView'], { id: SSOProviderID; join_role: 'developer' | 'viewer' }>
export type SSOSettings = { providers: SSOProvider[]; callback_base: string; require_sso: boolean }
export type SSOProviderInput = Omit<SSOProvider, 'id' | 'has_secret' | 'callback_url' | 'updated_at'> & { client_secret: string }
// PasskeyChallenge's options go to navigator.credentials (see webauthn.ts).
export type PasskeyChallenge = { challenge: string; options: { publicKey: Record<string, unknown> } }
export type PasskeyAnswer = { challenge: string; credential: unknown }
// Device is a browser that gets the member's notifications (ADR 0115).
export type Want = 'alerts' | 'approvals' | 'updates'
export type Device = { id: string; name: string; wants: Want[]; created_at: string; sent_at?: string; error?: string; gone?: boolean }
export type Passkey = { id: string; name: string; created_at: string; last_used_at?: string | null }

// TOTPSetup is a secret to add to an authenticator app (ADR-022); qr is an
// SVG of its otpauth:// link.
export type TOTPSetup = { secret: string; uri: string; qr: string }

export type SettingsChange = { command?: string; entrypoint?: string; user?: string; keep_running?: boolean; run_container?: boolean; no_trace?: boolean } & Partial<Pick<Spec, 'trace' | 'site' | 'once' | 'wait_for' | 'stop_first' | 'container' | 'health' | 'memory_bytes' | 'cpu_millis' | 'memory_reserved_bytes' | 'cpu_reserved_millis' | 'volumes' | 'ports'>>
export type FreeDomain = S['FreeDomain']
// A one-time token for a new server, and the command that uses it.
export type JoinToken = S['IssuedToken']

// Moving in from another platform, and copying a database from another server.
export type MoveInItem = Narrow<S['Item'], { kind: 'app' | 'database' | 'compose' | 'bucket'; engine?: Engine; domains: string[]; data: string[]; notes: string[] }>
export type MoveInProject = Narrow<S['MoveinProject'], { environments: Narrow<S['MoveinEnvironment'], { items: MoveInItem[] }>[] }>
export type MoveInSurvey = Narrow<S['MoveInSurvey'], { projects: MoveInProject[] }>
export type MoveInResult = Narrow<S['MoveInResult'], { status: 'made' | 'exists' | 'failed' }>
export type DataCopy = Narrow<S['DataCopy'], { status?: 'running' | 'succeeded' | 'failed' }>
// proxied sends the domain's records through Cloudflare's proxy, when
// DokForge manages its DNS (ADR-044).
// no_cache asks Cloudflare to store none of its answers (ADR-087).
export type Domain = { host: string; port?: number; proxied?: boolean; no_cache?: boolean; rules?: EdgeRules }
// What the proxy does for a domain beyond routing it (ADR-053). A password is
// only ever sent; password_set says a user has one.
export type Redirect = { from?: string; to: string; status?: number }
export type BasicAuthUser = { username: string; password?: string; password_set?: boolean }
export type HeaderRule = { action: 'set' | 'add' | 'remove'; name: string; value?: string }
// A path of a domain, and everything under it, that another service answers;
// without service, another port of the domain's own (ADR-079).
export type PathRoute = { path: string; service?: string; port?: number; strip?: boolean }
export type EdgeRules = { paths?: PathRoute[]; redirects?: Redirect[]; basic_auth?: BasicAuthUser[]; headers?: HeaderRule[] }
// A service in maintenance mode answers visitors with a 503 page.
export type Maintenance = {
  enabled: boolean; title?: string; message?: string; retry_after_seconds?: number; allow?: string[]
  since?: string; ended_at?: string
}

export type Port = { host_ip?: string; host_port: number; container_port: number; protocol?: string }

export type Spec = {
  name: string
  image: string
  // The version of the image DokForge looked up last, sha256:<hex>.
  digest?: string
  command?: string[]
  // entrypoint replaces the image's, with command as its arguments; user is
  // who the container runs as, user[:group] (ADR-077).
  entrypoint?: string[]
  user?: string
  // container is what few images need of their container (ADR-080).
  container?: Container
  env?: Record<string, string>
  ports?: Port[]
  volumes?: { name: string; path: string; read_only?: boolean }[]
  memory_bytes?: number
  cpu_millis?: number
  // What its server keeps for it when it is short of either (ADR-059).
  memory_reserved_bytes?: number
  cpu_reserved_millis?: number
  health?: { path?: string; port?: number; timeout_seconds?: number; no_restart?: boolean }
  // pre_deploy runs once per deploy before the new version gets traffic.
  pre_deploy?: PreDeploy
  // once has it run once per deploy and stop. wait_for names the services
  // whose latest deploys must end well before a new version starts (ADR-078).
  once?: Once
  wait_for?: string[]
  // site has the edge proxy serve it from files, without a container
  // (ADR-121). found is what its build said, and DokForge's to fill in.
  site?: { folder?: string; fallback?: string; assets?: string; found?: FoundSite | null }
  // trace has its requests followed through the apps (ADR-122).
  trace?: { language?: string; every?: number }
  // stop_first has the old version stop before a new one starts, so that two
  // never run at once (ADR-116).
  stop_first?: boolean
  // files are written into the container; variable names what holds the
  // content, a variable or a secret.
  files?: { path: string; variable: string }[]
}

// Hosts maps a name to an IP address, or host-gateway for the service's own
// server. A limit of -1 is none.
export type Container = {
  work_dir?: string
  hostname?: string
  hosts?: Record<string, string>
  limits?: Record<string, { soft: number; hard: number }>
  no_new_privileges?: boolean
  drop_capabilities?: string[]
  keep_capabilities?: string[]
}

export type Once = S['Once']

export type PreDeploy = { command: string; timeout_seconds?: number }

// PreDeployLog is what a deploy's pre-deploy command did; output is the end
// of what it printed, once it finished.
export type PreDeployLog = S['PreDeployLog']
// DeployOutput is the end of what the container of a failed deploy wrote.
export type DeployOutput = S['DeployOutput']
export type PreDeployStatus = 'succeeded' | 'failed'

export type DeployStatus = 'pending' | 'succeeded' | 'failed' | 'superseded'

export type DeploySummary = S['DeploySummary']

// Known holes in images (ADR-107).
export type Hole = S['Hole']
export type HoleCounts = S['HoleCounts']
export type ImageScan = S['ImageScan']
export type ScanSettings = S['ScanSettings']
export type ServiceScan = S['ServiceScan']

export type Deploy = DeploySummary & { spec: Spec; created_at: string; finished_at?: string; changes?: string[]; has_output?: boolean }

// waiting and ci_failed are builds held by CI (ADR-052): neither was built.
export type BuildStatus = 'waiting' | 'queued' | 'running' | 'succeeded' | 'failed' | 'canceled' | 'ci_failed'

// progress is what a running build does now; step of steps counts within one
// stage of its Dockerfile, so it is no share of the whole.
export type FoundSite = S['FoundSite']
export type BuildSummary = { number: number; status?: BuildStatus; commit?: string; message?: string; ci_url?: string; site?: FoundSite | null
  progress?: { started_at: string; doing?: string; step?: number; steps?: number } }

export type GitSource = { repository: string; branch?: string; dockerfile?: string; context?: string; builder?: 'dockerfile' | 'railpack'; watch?: string[]; wait_for_ci?: boolean; ci_timeout_seconds?: number; ci_min_wait_seconds?: number; timeout_seconds?: number }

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

export type WorkloadStatus = { state: string; container_id?: string; message?: string; current: boolean; trouble?: Trouble; sleep?: SleepStatus }

// When a service that may sleep did, and how long its last wake took.
export type SleepStatus = { asleep_since?: string; woken_at?: string; wake_ms?: number }

// What is wrong with a running container, or went wrong in the last day.
export type Trouble = S['Trouble']

// One copy of a service that runs as several (replicas).
export type BuildScope = 'runtime' | 'build' | 'build-only'

// leaving is one that gets no more visitors and goes soon.
export type ReplicaStatus = { ordinal: number; node_id?: string; workload: string; leaving?: boolean; status?: WorkloadStatus }

// Autoscale has the number of copies follow how busy a service is (ADR-086).
export type Autoscale = { min: number; max: number; cpu_percent?: number; requests_per_minute?: number }

// AutoscaleStatus is what each copy does now, and what keeps it from as many
// as it wants, if anything.
export type AutoscaleStatus = { replicas: number; wanted: number; cpu_percent?: number; requests_per_minute?: number; measured_at?: string; note?: string }

export type Service = {
  // holes counts those in the image it runs, once it was scanned (ADR-107).
  holes?: HoleCounts
  id: string
  project: string
  // environment is the project's environment the service runs in (ADR-010).
  environment: string
  name: string
  // secret_keys names the service's secrets; their values are never sent.
  secret_keys?: string[]
  spec: Spec
  // build_vars names the variables the service's builds get; the rest reach
  // only its containers.
  build_vars?: Record<string, Exclude<BuildScope, 'runtime'>>
  // review_changes is true when changes saved here wait for review, and held
  // has those that wait (ADR-065).
  review_changes?: boolean
  held?: HeldView
  pinned_node?: string
  node_id?: string
  domains: Domain[]
  maintenance?: Maintenance
  // sleep_after_minutes without a visitor put it to sleep; none means never.
  // cannot_sleep says why it does not, whatever the setting (ADR-070).
  sleep_after_minutes?: number
  cannot_sleep?: string
  deploy: DeploySummary
  // waits are the services the pending deploy still waits for.
  // path_of are the paths of other services' domains that lead to it.
  path_of?: { host: string; path: string; service: string }[]
  waits?: { service: string; state: 'deploying' | 'building' | 'failed' | 'new' }[]
  git?: GitSource
  git_token_set?: boolean
  // preview is true for a service of a pull request's preview.
  preview?: boolean
  // database is set when DokForge runs the service as a database (ADR-012).
  database?: Database
  // public is a database's public port (ADR-036).
  public?: PublicAccess
  // volume_backup is how a service's volumes are backed up (ADR-037).
  volume_backup?: VolumeBackup
  // drill is how a database's restore drills run; unset runs them daily
  // (ADR-042).
  drill?: DrillSettings
  // last_drill is a database's newest finished restore drill.
  last_drill?: DrillSummary
  // pitr is set while a Postgres database ships its write-ahead log.
  pitr?: { keep: number }
  // failover is a Postgres database's second copy on another server
  // (ADR-109), and failover_status how it does now.
  failover?: Failover
  failover_status?: FailoverStatus
  // upgrades are a database's newest move to a newer version, or practice of
  // one, and older ones that left data behind; the newest is last (ADR-119).
  upgrades?: Upgrade[]
  password_changed_at?: string
  // query_stats is set while a Postgres or MariaDB database counts its queries.
  query_stats?: boolean
  // restored_from is set on a database a point-in-time restore made.
  restored_from?: RestoredFrom
  // stack names the Compose stack that made the service (ADR-019).
  stack?: string
  build: BuildSummary
  created_at: string
  updated_at: string
  status?: WorkloadStatus
  // moves are its newest move to another server, and older ones that left
  // something there (ADR-060).
  moves?: Move[]
  // replicas is how many copies run, on different servers while there are enough.
  replicas: number
  // autoscale has their number follow how busy it is.
  autoscale?: Autoscale
  autoscale_status?: AutoscaleStatus
  // in_use is what it uses now, or its hungriest replica; only the list has it.
  in_use?: { memory: number; cpu: number }
  // replica_status has each copy's state; it is present only when replicas > 1.
  replica_status?: ReplicaStatus[]
}

export type Failover = S['Failover']
export type Upgrade = S['Upgrade']

// LeftDatabase is a deleted database whose files are still on a server.
export type LeftDatabase = S['LeftDatabase']
export type NewLogin = S['NewLogin']
export type FailoverStatus = S['FailoverStatus']
export type CopyStatus = S['CopyStatus']

// Move is a service's move from one server to another.
export type Move = {
  number: number
  from_node: string
  to_node: string
  volumes?: string[]
  // returning: it did not start there, and goes back once that server has
  // stopped it.
  status: 'preparing' | 'copying' | 'starting' | 'returning' | 'succeeded' | 'failed'
  message?: string
  bytes: number
  total_bytes: number
  files: number
  created_at: string
  stopped_at?: string
  finished_at?: string
  // cleanup is the state of the copy it left over: on from_node, or on
  // to_node if it failed.
  cleanup?: 'kept' | 'deleting'
  // stray: the files the service has now do not come from that copy, so it may
  // be the only one with what is in it.
  stray?: boolean
  // copied_at is not set for a copy that may not be whole.
  copied_at?: string
  // use_copy: it starts on the files to_node already has.
  use_copy?: boolean
  cleanup_error?: string
  // forwarding is true while from_node passes the service's visitors on.
  forwarding?: boolean
}

// MoveDNS is where a moved service's domains point: at its server, at one it
// moved off, or elsewhere.
export type MoveDNS = {
  // address is its server's public one, when DokForge knows it.
  address?: string
  hosts: {
    host: string
    points: 'new' | 'old' | 'other' | 'none' | 'unknown'
    // free is a name that holds its server's address, so it never changes.
    free?: boolean
    managed?: boolean
  }[]
  // keep is every reason not to delete yet what the moves left.
  keep?: string[]
}

export type BesideDomain = S['BesideDomain']
export type OldPlatform = S['OldPlatform']
export type OldPlatformApp = S['OldPlatformApp']
export type OldGroup = S['OldGroup']
export type OldMove = S['OldMove']
export type Node = {
  id: string
  // How far its clock is ahead of DokForge's, or behind when negative; not
  // there when it is right.
  clock_ahead_seconds?: number
  // The size of its services' settings when they are too large to send.
  state_too_large?: number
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
  // tunnel is set when visitors come to it through Cloudflare (ADR-087).
  // beside is set when it is shared with Dokploy or Coolify (ADR 0120).
  beside?: S['NodeBeside']
  // former is the one that was there and was deleted (ADR 0124).
  former?: S['NodeFormer']
  tunnel?: { state: 'starting' | 'connected' | 'disconnected' | 'failed' | 'stopping'; message?: string; name: string; domains: string[]; created_at: string }
  last_cleanup?: Cleanup
  // cloud is set when DokForge made the server at a provider (ADR-044).
  cloud?: NodeCloud
  // capacity is missing until the server has sent metrics (ADR-059).
  capacity?: NodeCapacity
  // system is missing until the server's agent has said what it runs, and
  // from agents too old to say (ADR-075).
  system?: NodeSystem
}

export type NodeSystem = {
  name: string
  kernel: string
  booted_at?: string
  unsupported?: string
  checked_at?: string
  check_error?: string
  updates: number
  security: number
  docker: number
  restart_required: boolean
  automatic: boolean
  control_plane: boolean
  installing: boolean
}

export type NodeSystemDetails = NodeSystem & {
  packages: { name: string; from: string; to: string; security: boolean; docker: boolean }[]
  install?: { started_at: string; finished_at?: string; count: number; security_only: boolean; docker: boolean; error?: string; output?: string }
}

export type NodeCapacity = S['NodeCapacity']

// What a service used in the last days, and a limit to suggest from it. CPU
// is a percentage of one core.
export type ServiceUsage = S['ServiceUsage']

export type NodeCloud = S['NodeCloud']

// Cloud servers, DNS records and wildcard certificates (ADR-044).
export type CloudProvider = S['CloudProvider']
export type CloudServer = Narrow<S['CloudServer'], { status: 'creating' | 'booting' | 'ready' | 'failed' | 'destroying' }>
export type CloudSize = {
  id: string
  cpus: number
  memory_mb: number
  disk_gb: number
  arch: string
  monthly: number
  currency: string
  regions: string[]
  prices?: Record<string, number>
}
export type CloudOptions = { regions: { id: string; name: string }[]; sizes: CloudSize[]; images: { id: string; name: string }[] }
export type HostDNS = {
  host: string
  project: string
  environment: string
  service: string
  proxied: boolean
  zone?: string
  state: 'managed' | 'conflict' | 'no_zone' | 'no_address' | 'waiting' | 'error'
  message?: string
  records?: string[]
  // kind is set for a domain of DokForge's own.
  kind?: 'dashboard' | 'status_page'
  // tunnel is set when visitors come through a server's tunnel (ADR-087).
  tunnel?: boolean
  note?: string
  cache_cleared_at?: string
  cache_error?: string
}
export type DNSStatus = { configured: boolean; updated_at?: string; zones: { id: string; name: string; account?: { id: string; name: string } }[]; hosts: HostDNS[]; checked_at?: string; error?: string
  // tunnels is whether the token may make tunnels, if that is known.
  tunnels?: boolean
}
// The addresses of the dashboard itself (ADR-133). state is missing for the one
// DokForge was installed with, which always works.
export type PanelAddress = Narrow<S['PanelAddress'], { state?: 'waiting' | 'working' | 'failing'; dns?: HostDNS }>
export type PanelAddresses = Narrow<S['PanelAddresses'], { addresses: PanelAddress[] }>
export type WildcardCert = { name: string; auto: boolean; not_after?: string; issued_at?: string; status: 'pending' | 'issued' | 'failed'; message?: string; next_try?: string }

// An image cleanup on a server (ADR-025).
export type Cleanup = Narrow<S['Cleanup'], { trigger: 'daily' | 'disk' | 'request' | '' }>

// Preview environments (ADR-009).
export type PreviewSettings = S['PreviewSettings']

export type Preview = S['Preview']
export type PreviewOf = S['PreviewOf']
export type PreviewMade = S['PreviewMade']
export type BranchList = S['BranchList']

// Environment is one copy of a project's services (ADR-010).
export type Environment = {
  name: string
  created_at: string
  review_changes?: boolean
  // preview is set for the preview of a pull request, a branch or an image.
  preview?: Preview
}

export const PRODUCTION = 'production'

export type Project = {
  id: string
  name: string
  created_at: string
  // environments lists the project's environments, production first.
  environments: Environment[]
  // previews is set when the project's pull requests get previews.
  previews?: PreviewSettings
}

// EnvironmentCopy is what making an environment did.
export type EnvironmentCopy = { environment: Environment; services: Service[]; building?: string[]; notes?: string[] }

export type Token = {
  id: string
  name: string
  prefix: string
  created_at: string
  last_used_at?: string | null
  current?: boolean
  read_only?: boolean
  projects?: string[]
  expires_at?: string
  // An AI tool that signed in with the account, not a token somebody made.
  app?: boolean
}
// AIRequest is what an AI tool that asks to sign in put in the address.
export type AIRequest = { client_id: string; redirect_uri: string; response_type: string; code_challenge: string; code_challenge_method: string; resource?: string; state?: string }
// AISignIn says who asks. site vouches for the name; returns_to is empty for an app on this computer.
export type AISignIn = { tool: { name: string; site?: string }; returns_to?: string }
export type ConnectAnswer = { request: AIRequest; allow: boolean; read_only?: boolean; projects?: string[] }
export type TokenScope = { read_only?: boolean; projects?: string[]; expires_in_days?: number }

export class APIError extends Error {
  constructor(
    message: string,
    readonly status: number,
    // totpRequired marks a sign-in with the right password that needs the
    // code from an authenticator app too.
    readonly totpRequired = false,
    // body is the whole answer, for the fields some errors carry.
    readonly body: Record<string, unknown> = {},
  ) {
    super(message)
  }
}

// noAnswer is for when dokd is not there, or only the proxy before it is.
const noAnswer = 'DokForge does not answer right now. Try again in a moment.'

async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = {}
  if (method !== 'GET') headers['X-Dokforge-Request'] = '1'
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  const res = await fetch(path, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
    credentials: 'same-origin',
  }).catch(() => { throw new APIError(noAnswer, 0) })
  if (res.status === 204) return undefined as T
  const data = await res.json().catch(() => ({}))
  if (!res.ok) {
    // A 403 with a gate means a password change or two-factor setup must
    // come first; looking at the session again shows that screen.
    if ((res.status === 401 && !path.startsWith('/api/v1/auth/')) || (res.status === 403 && data.gate)) onUnauthorized()
    throw new APIError(data.error ?? (res.status >= 502 && res.status <= 504 ? noAnswer : `dokd answered ${res.status}`), res.status, data.totp_required === true, data)
  }
  return data as T
}

let onUnauthorized = () => {}

// setUnauthorizedHandler sets what happens when a session ends mid-use.
export function setUnauthorizedHandler(f: () => void) {
  onUnauthorized = f
}

const proj = (project: string) => `/api/v1/projects/${encodeURIComponent(project)}`

// svc is a service's API path, followed by suffix; the environment goes in the
// query.
const svc = (project: string, env: string, name: string, suffix = '') =>
  `${proj(project)}/services/${encodeURIComponent(name)}${suffix}` +
  (env && env !== PRODUCTION ? `?environment=${encodeURIComponent(env)}` : '')

// filePath is the API path of a service's files.
const filePath = (project: string, env: string, name: string, suffix: string, q: Record<string, string> = {}) => {
  if (env && env !== PRODUCTION) q = { ...q, environment: env }
  const query = new URLSearchParams(q).toString()
  return `${proj(project)}/services/${encodeURIComponent(name)}/files${suffix}${query && '?' + query}`
}

// inEnv is an API path of one environment of a project.
const inEnv = (project: string, env: string, suffix: string) =>
  proj(project) + suffix + (env && env !== PRODUCTION ? `?environment=${encodeURIComponent(env)}` : '')

// stk is a Compose stack's API path, followed by suffix.
const stk = (project: string, env: string, name: string, suffix = '') =>
  `${proj(project)}/stacks/${encodeURIComponent(name)}${suffix}` +
  (env && env !== PRODUCTION ? `?environment=${encodeURIComponent(env)}` : '')

// StackGit is where a stack's Compose file is: a path in a branch.
export type StackGit = { repository: string; branch?: string; path?: string }

// Stack is a Compose file or a dokforge.toml deployed into an environment
// (ADR-019, ADR-020). removed names the services it made that the file no
// longer has.
export type Stack = {
  id: string
  project: string
  environment: string
  name: string
  kind: 'compose' | 'dokforge'
  git?: StackGit
  uploads?: Record<string, string>
  content: string
  content_hidden?: boolean // a Viewer does not see the file
  commit?: string
  services: string[]
  warnings: string[]
  error?: string
  removed: string[]
  // template is what it was deployed from, if its file is still that one's;
  // update is set when that has a newer version (ADR-083).
  template?: { name: string; title: string; catalogue?: string }
  update?: boolean
  created_at: string
  applied_at: string
}
// AppUpdate is what updating an app to its template's newer version does.
export type AppUpdateService = Narrow<S['AppUpdateService'], { changes: HeldChange[]; kept: HeldChange[] }>
export type AppUpdate = Narrow<S['AppUpdate'], { asks: TemplateInput[]; services: AppUpdateService[] }>

// FileEntry is a file or folder in a service's container (ADR-069).
export type FileEntry = Narrow<S['Entry'], { kind: 'file' | 'folder' | 'other' }>
// FileListing is what a folder holds. total is set when that is more than entries.
export type FileListing = Narrow<S['Listing'], { entries: FileEntry[] }>
// version changes when the file does; saveFile takes it back.
export type FileContent = S['Content']

// Template is an app DokForge deploys in a step (ADR-021): a verified one,
// built in and deploy-tested, or a community one from a catalogue, which is
// not (ADR-038). A community template in the list comes without its file,
// notes and parts.
export type TemplateInput = Narrow<S['Input'], { kind: 'domain' | 'email' | 'text' | 'secret' }>
export type TemplatePart = Narrow<S['Part'], { engine?: Engine }>
// OwnTemplateDraft is what saving an environment as a template would do
// (ADR-084): a value is kept, made anew or asked for.
export type OwnTemplateChoice = 'keep' | 'new' | 'ask'
export type OwnTemplateValue = Narrow<S['OwnTemplateValue'], { choice: OwnTemplateChoice }>
export type OwnTemplateDraft = {
  name: string; title: string; description: string; category: string; replaces?: boolean
  services: string[]; domains: string[]; values: OwnTemplateValue[]; notes: string[]
}
export type Template = {
  // made are the secrets made for it when it is deployed, by service.
  made?: Record<string, string[]>
  saved?: { project: string; environment: string; by?: string; at: string }
  name: string
  title: string
  description: string
  category: string
  website: string
  inputs: TemplateInput[]
  services: string[]
  databases: string[] | null
  images: string[]
  volumes: string[] | null
  ports: string[] | null
  // parts are what it runs, only on the template itself, not in the list.
  parts?: TemplatePart[]
  // logo is the start of its logo's hash.
  logo?: string
  file: string
  notes: string
  tier: 'verified' | 'community' | 'own'
  catalogue?: string
  tags?: string[]
  source?: string
  // tried is what starting it on a test server gave, if it was tried as it is.
  tried?: { at: string; ok: boolean; why?: string }
}
// TemplateCatalogue is a community catalogue DokForge fetches every hour.
export type TemplateCatalogue = {
  id: string
  title: string
  url: string
  token_set: boolean
  enabled: boolean
  builtin: boolean
  fetched_at?: string
  checked_at?: string
  error?: string
  created_at: string
  templates: number
  skipped?: string[]
}
// TemplateDeploy is a deployed template, with the credentials it generated,
// shown this once.
export type TemplateDeploy = { stack: Stack; notes: string; credentials: { service: string; key: string; value: string }[] }

// Ejected is what runs an environment without DokForge (ADR-020): files by
// path, and notes on what to do by hand.
export type Ejected = { files: Record<string, string>; notes: string[] }

const filled = (q: object) => Object.entries(q).filter(([, v]) => v !== undefined && v !== '').map(([k, v]) => [k, String(v)])

// withQuery adds params to a path that may already have a query.
const withQuery = (path: string, params: URLSearchParams) => `${path}${path.includes('?') ? '&' : '?'}${params}`

// held asks dokd to keep a change for review where the environment does so.
const held = (path: string) => withQuery(path, new URLSearchParams({ review: 'auto' }))

// PutService creates or replaces a service: its spec, domains and source.
// new refuses a name that is taken already.
export type PutService = Partial<Spec> & {
  new?: boolean; domains?: Domain[]; git?: GitSource; pinned_node?: string; database?: Database
  build_vars?: Record<string, Exclude<BuildScope, 'runtime'>>
  // Only for a new service.
  secrets?: Record<string, string>
}

// What a repository or an image says about how to run it (ADR-089). example
// is what the file says where that is no value to deploy with.
export type LookedVariable = {
  key: string; value?: string; example?: string; hint?: string
  secret?: boolean; build?: boolean; generate?: boolean; own_address?: boolean; database?: Engine
  // from is which of the file storage's variables has the value.
  from?: string
}
export type RepositoryLook = {
  repository: string; branch: string; dockerfile?: string; port?: number; port_from?: string
  variables: LookedVariable[]; variables_from?: string; compose?: string; databases?: Engine[]
}
export type ImageLook = S['ImageLook']

// garage is file storage, S3-compatible, rather than a database (ADR-092).
export type Engine = 'postgres' | 'mysql' | 'mariadb' | 'mongodb' | 'redis' | 'garage'

// PublicAccess is a database's TCP port on its server, with TLS on (ADR-036).
// allow lists the IPv4 networks that may connect; none means any. url leaves
// the password as PASSWORD, the secret password_secret names; it and host are
// missing until the server's address is known.
export type PublicAccess = S['PublicAccess']
export type BackupSchedule = '' | 'hourly' | 'daily' | 'weekly'
export type Database = { engine: Engine; version?: string; backup?: BackupSchedule; keep?: number }
export type VolumeBackup = Narrow<S['VolumeBackup'], { schedule?: BackupSchedule }>
export type DrillSchedule = 'daily' | 'weekly' | 'off'
export type DrillSettings = Narrow<S['DrillSettings'], { schedule?: DrillSchedule }>
export type DrillSummary = {
  number: number
  status: Backup['status']
  finished_at?: string
  backup: number
  message?: string
  // verified is when a drill of the database last passed.
  verified?: string
}
export type RestoredFrom = { service_id: string; service: string; target?: string; base: number; ready: boolean; switched_at?: string }
export type PITRView = {
  on: boolean
  keep: number
  // from and until bound the times it can be restored to.
  from?: string
  until?: string
  // gaps are times in between it cannot be restored to, as part of the log is
  // missing. The last may still be open.
  gaps?: { from: string; until?: string }[]
  pending: number
  oldest_pending?: string
  error?: string
  reported_at?: string
  segments: number
  bytes: number
  last_shipped?: string
  last_base?: Backup
}
export type Backup = {
  number: number
  // A drill restores a backup into a throwaway copy and checks it; base is
  // the base backup point-in-time recovery starts from; pitr fills a new
  // database restored to a time.
  kind: 'backup' | 'restore' | 'drill' | 'base' | 'pitr'
  // counts is what a backup held when it was made, or what a drill's copy
  // held.
  counts?: { objects: number; rows: number }
  // databases are those in the backup, or in the one a restore restores.
  databases?: string[]
  target_time?: string
  // before-restore is the backup a volume restore makes of what is there.
  trigger: 'manual' | 'schedule' | 'before-restore'
  status: 'queued' | 'running' | 'succeeded' | 'failed'
  engine: Engine | 'volumes'
  key: string
  restore_of?: number
  // after is the backup a volume restore waits for.
  after?: number
  size?: number
  // restic is a volume backup that sends only what changed, encrypted: size
  // is what the volumes hold, and added what was new.
  format?: 'restic'
  added?: number
  message?: string
  created_at: string
  finished_at?: string
}
export type BackupRepository = S['BackupRepositoryView']
export type BackupStorage = S['BackupStorageView']
export type BackupStorageInput = {
  endpoint: string
  region?: string
  bucket: string
  prefix?: string
  path_style?: boolean
  access_key: string
  secret_key?: string
}

// AI diagnosis: see docs/adr/0013-ai-diagnosis.md.
export type AISettings = Narrow<S['AISettingsView'], { provider: 'anthropic' | '' }>
export type AISettingsInput = { provider?: 'anthropic'; model?: string; api_key?: string }
export type DiagnosisSubject = 'deploy' | 'build' | 'service'
export type Diagnosis = {
  number: number
  subject: DiagnosisSubject
  subject_number?: number
  status: 'running' | 'succeeded' | 'failed'
  requested_by?: string
  alert_id?: number
  prompt?: string
  result?: string
  message?: string
  model?: string
  input_tokens?: number
  output_tokens?: number
  created_at: string
  finished_at?: string
}
// AI actions: see docs/adr/0039-ai-actions.md.
export type AIToolName = 'restart_service' | 'rollback_service' | 'scale_service' | 'set_env_var' | 'unset_env_var' | 'deploy_image' | 'change_settings' | 'open_pull_request' | 'close_pull_request'
export type PolicyMode = 'auto' | 'approve' | 'off'
export type PlanStatus = 'writing' | 'no_action' | 'proposed' | 'blocked' | 'running' | 'succeeded' | 'failed' | 'denied' | 'expired' | 'undoing' | 'undone'
export type PlanAction = Narrow<S['PlanAction'], { tool: AIToolName }>
export type PlanStep = Narrow<S['PlanStep'], { tool: AIToolName; decision: PolicyMode; status?: 'done' | 'failed' | 'skipped' | 'undone'; undo?: PlanAction; change?: CodeChange }>
// Code fixes: see docs/adr/0118-code-fixes.md.
export type CodeChange = S['CodeChange']
export type CodeFixAccess = S['CodeFixAccess']
export type Plan = {
  id: number
  project: string
  environment: string
  service: string
  diagnosis_number: number
  alert_id?: number
  summary: string
  steps: PlanStep[]
  status: PlanStatus
  requested_by?: string
  decided_by?: string
  decided_at?: string
  auto?: boolean
  undone_by?: string
  verification?: string
  message?: string
  created_at: string
  finished_at?: string
  // code says it changes the app's code, and code_fix that the cause is there;
  // doing is what the AI is at while it writes such a fix.
  code?: boolean
  code_fix?: boolean
  doing?: string
}
export type AIPolicy = Narrow<S['AIPolicy'], { tools?: AIToolName[]; mode: PolicyMode }>
export type AIPolicyInput = Omit<AIPolicy, 'id' | 'created_by' | 'created_at'>
// AskRequest is a question for the search box, or a change asked for there.
export type AskRequest = { question: string; project?: string; environment?: string; service?: string; earlier?: { question: string; answer: string }[] }
// AskChanged is what now waits for a yes: a service's changes, or a plan.
export type AskChanged = { project: string; environment?: string; service?: string; plan?: number }
export type AskEvent = { kind: 'step' | 'text' | 'answer' | 'error'; text?: string; tool?: string; input?: Record<string, unknown>; changed?: AskChanged[]; model?: string; input_tokens?: number; output_tokens?: number }
export type AITool = { name: AIToolName; title: string; description: string; decision?: { mode: PolicyMode; policy?: number; reason: string } }
export type PlanQuery = { environment?: string; service?: string; diagnosis?: number; status?: PlanStatus[]; limit?: number }

export type WorkloadLogs = S['WorkloadLogs']

// The project timeline (ADR-043): what changed and what broke, newest first.
export type TimelineKind = 'deploy' | 'rollback' | 'change' | 'alert' | 'backup' | 'restore' | 'move' | 'cron' | 'ai' | 'action' | 'skip' | 'ci'
export type TimelineEvent = {
  at: string
  kind: TimelineKind
  project: string
  environment: string
  service?: string
  node_id?: string
  title: string
  // changes says what changed, by name; never a value.
  changes?: string[]
  status?: 'ok' | 'failed' | 'pending' | 'superseded' | 'firing' | 'resolved' | 'skipped' | 'waiting' | 'ci_failed'
  message?: string
  number?: number
  // commit and commit_title are what a deploy was built from.
  commit?: string
  commit_title?: string
  url?: string
  until?: string
  // actor and address are shown to admins only.
  actor?: string
  address?: string
}
export type TimelinePage = { events: TimelineEvent[]; next?: string }
export type TimelineQuery = { environment?: string; service?: string; since?: string; before?: string; range?: MetricsRange; limit?: number }

// Observability (ADR-014).
// Every project's deploys, backups and requests (ADR-099).
export type RecordQuery = { project?: string; environment?: string; status?: string; kind?: string; q?: string; before?: string; limit?: number }
type RecordOf = { service_id: string; project: string; environment: string; service: string }
// A build that made no deploy has build, and number 0.
export type DeployRecord = RecordOf & DeploySummary & { created_at: string; finished_at?: string; changes?: string[]; commit?: string; commit_title?: string; build?: number; build_status?: BuildStatus; actor?: string }
export type BackupRecord = RecordOf & Backup
export type RequestsNow = S['RequestsNow']
export type MetricsRange = '1h' | '6h' | '24h' | '7d' | '30d'
export type MetricPoint = S['MetricPoint']
export type Metrics = Narrow<S['Metrics'], { range: MetricsRange }>
// Traffic (ADR-073): requests by how they were answered.
export type Requests = S['Requests']
export type TrafficPoint = S['TrafficPoint']
export type Traffic = Narrow<S['Traffic'], { range: MetricsRange }>
export type TrafficPage = S['TrafficPage']
export type TrafficPages = { range: MetricsRange; pages: TrafficPage[]; others?: number; since?: string; unavailable?: { server: string; error: string }[] }
export type EnvTraffic = {
  range: MetricsRange
  step_seconds: number
  total: Requests
  points: TrafficPoint[]
  services: { service: string; total: Requests; counts: number[]; failed: number[] }[]
  off?: boolean
}
// What services send each other (ADR-102).
export type ServiceLink = S['Link']
export type EnvLinks = { range: MetricsRange; step_seconds: number; from: string; links: ServiceLink[]; uncounted?: { server: string; error?: string }[] }
export type LogQuery = { lines?: number; since?: string; q?: string; searchLines?: number }
export type Alert = {
  id: number
  rule: string
  subject: string
  project?: string
  environment?: string
  service?: string
  node_id?: string
  message: string
  firing: boolean
  started_at: string
  resolved_at?: string
}
// InboxItem is one thing in the member's own inbox (ADR-068).
export type InboxItem = Narrow<S['InboxItem'], { kind: 'alert' | 'approval' | 'update'; plan_status?: PlanStatus; ended_at?: string }>
// Overview is what the home page shows of the member's projects (ADR-074).
export type ProjectRequests = S['ProjectRequests']
export type Overview = { traffic: ProjectRequests[]; events: TimelineEvent[] }
// AlertValueSource is where a rule's value comes from (ADR-054).
export type AlertValueSource = 'default' | 'global' | 'project'
export type AlertRule = {
  id: string
  name: string
  description: string
  enabled: boolean
  scope: 'project' | 'server'
  enabled_from: AlertValueSource
  // threshold and for_seconds are only there for rules that have them.
  threshold?: number
  unit?: 'percent' | 'restarts' | 'days'
  threshold_from?: AlertValueSource
  for_seconds?: number
  for_from?: AlertValueSource
}
// A field left out keeps its value; null inherits it again.
export type AlertRulePatch = { enabled?: boolean; threshold?: number | null; for_seconds?: number | null }

// Uptime checks, probes, status pages and incidents (ADR-041).
export type UptimeStatus = 'up' | 'down' | 'unknown' | 'maintenance'
export type UptimeDay = S['UptimeDay']
export type UptimeLocation = S['UptimeLocation']
export type UptimeCheck = {
  id: number; project: string; environment?: string; service?: string; domain?: string; auto: boolean
  name: string; kind: 'http' | 'keyword' | 'tcp'; target: string; expected_status: number; keyword?: string
  interval_seconds: number; timeout_seconds: number; enabled: boolean
  status: UptimeStatus; status_since?: string; last_checked_at?: string; last_latency_ms: number; last_error?: string
  cert_expires_at?: string; created_at: string
  /** A domain check that meets a password prompt: its 401 counts as up. */
  password_protected?: boolean
  uptime: Record<'1d' | '7d' | '30d' | '90d', number>
  locations: UptimeLocation[]
  days?: UptimeDay[]
}
export type UptimeCheckInput = {
  name?: string; kind?: 'http' | 'keyword' | 'tcp'; target?: string; expected_status?: number; keyword?: string
  interval_seconds?: number; timeout_seconds?: number; enabled?: boolean
}
export type Probe = { id: string; name: string; prefix: string; created_at: string; last_seen_at?: string; last_address?: string }
export type StatusComponent = { check_id: number; name: string }
export type StatusGroup = { name: string; components: StatusComponent[] }
export type StatusPage = {
  id: number; slug: string; title: string; domain?: string; description?: string; logo_url?: string; accent?: string
  groups: StatusGroup[]; created_at: string; updated_at: string
}
export type StatusPageInput = Omit<StatusPage, 'id' | 'created_at' | 'updated_at'>
export type IncidentStatus = 'investigating' | 'identified' | 'monitoring' | 'resolved'
export type IncidentUpdate = Narrow<S['IncidentUpdate'], { status: IncidentStatus }>
export type Incident = {
  id: number; check_id?: number; page_id?: number; title: string; status: IncidentStatus
  impact: 'minor' | 'major' | 'maintenance'; auto: boolean; started_at: string; resolved_at?: string; updates: IncidentUpdate[]
}

// SMTPSettings is the mail server alert emails go through (ADR-023).
export type SMTPSettings = {
  configured: boolean
  host?: string
  port?: number
  security?: 'starttls' | 'tls' | 'none'
  username?: string
  from?: string
  password_set?: boolean
}
export type AlertChannel = {
  id: string
  kind: 'discord' | 'slack' | 'teams' | 'googlechat' | 'mattermost' | 'telegram' | 'email' | 'ntfy' | 'gotify' | 'pushover' | 'pagerduty' | 'webhook'
  name: string
  url: string
  // chat_id is the chat a Telegram channel's bot writes to.
  chat_id?: string
  // recipients are an email channel's addresses.
  recipients?: string[]
  // rules are the rules the channel gets; null is every rule.
  rules: string[] | null
  created_at: string
  last_sent_at?: string
  last_error?: string
  secret?: string
}

// EnvChange changes variables: those named, and no others. null removes one.
export type EnvChange = { change_env?: Record<string, string | null>; secrets?: Record<string, string | null>; build?: Record<string, BuildScope> }

// SharedVariables are what an environment's services can refer to as
// ${{shared.NAME}}; used_by names the services that do. notes come back from
// a change.
export type SharedVariables = { env?: Record<string, string>; secret_keys?: string[]; used_by?: Record<string, string[]>; notes?: string[]; review_changes?: boolean; held?: HeldView; store?: SecretStore | null }
// SecretStore is the outside store some of the secrets come from.
export type SecretStore = S['SecretStoreView']

// HeldChange is one change that waits to be deployed.
export type HeldChange = Narrow<S['HeldChange'], { kind: 'variable' | 'file' | 'setting'; action: 'add' | 'change' | 'remove'; at?: string }>
// HeldView is a service's changes that wait, and its settings with them made.
export type HeldView = { changes: HeldChange[]; spec: Spec; secret_keys: string[]; build_vars?: Record<string, BuildScope> }
export type HeldService = Narrow<S['HeldService'], { changes: HeldChange[] }>
export type HeldEffect = S['HeldEffect']
export type HeldChanges = Narrow<S['HeldChanges'], { services: HeldService[] }>

// Comparison is what the environment from has that to does not. Secrets are
// the names to has no value for: values are never copied.
export type Comparison = Narrow<S['Comparison'], { services: Difference[] }>
export type Difference = Narrow<S['Difference'], { status: 'new' | 'changed' | 'extra'; changes: HeldChange[] }>
type OfService = { service?: string; shared?: boolean }
export type CopyRequest = {
  from: string
  revision: string
  changes: (OfService & { change: string })[]
  new: string[]
  secrets: (OfService & { name: string; value: string })[]
}
export type ChangesCopied = S['ChangesCopied']

export type GitHubApp = S['GitHubApp']
export type GitHubInstallation = S['Installation']
export type GitHubInfo = {
  connected: boolean
  app?: GitHubApp
  installations: GitHubInstallation[]
  install_url?: string
  webhook_url?: string
  blocked?: string
}
// Found is what GitHub or Docker Hub gave; unavailable says why it could not
// be asked.
export type Found<T> = { results: T[]; unavailable?: string }
export type FoundRepository = { full_name: string; url: string; default_branch: string; description?: string; language?: string; stars: number; archived?: boolean; pushed_at?: string }
export type FoundImage = { name: string; description?: string; stars: number; pulls: number; official?: boolean }

export type GitHubRepository = { full_name: string; url: string; default_branch: string; private: boolean; pushed_at?: string }
// DeployLink is empty while a service has none.
export type DeployLink = { url?: string; path?: string; created_at?: string; used_at?: string }

export type Webhook = {
  url?: string
  path: string
  secret: string
  repository: string
  branch: string
  token_set: boolean
  via_app: boolean
  provider?: 'github' | 'gitlab' | 'gitea' | 'bitbucket'
  connection?: string
  via_connection: boolean
}

export type GitProvider = 'gitlab' | 'gitea' | 'bitbucket'
export type GitConnection = {
  id: string
  provider: GitProvider
  base_url: string
  workspace?: string
  account: string
  created_at: string
  hook_url?: string
}

// RegistryLogin is a saved sign-in for private images: those under address,
// a registry or a part of one.
export type RegistryLogin = S['RegistryLoginView']

export interface UpgradeServer {
  node_id: string
  hostname: string
  from?: string
  state: 'waiting' | 'upgrading' | 'done' | 'rolled_back' | 'skipped'
  message?: string
  wave: number
}

export interface UpgradeStatus {
  id: string
  from?: string
  to: string
  started_by?: string
  started_at: string
  finished_at?: string
  state: 'downloading' | 'upgrading' | 'rolling_back' | 'rolled_back' | 'failed' | 'upgrading_servers' | 'servers_stopped' | 'done'
  step?: string
  message?: string
  servers?: UpgradeServer[]
}

export interface UpgradeInfo {
  version: string
  latest?: { version: string; url?: string; published?: string; summary?: string; security?: boolean }
  available: boolean
  checked_at?: string
  check_error?: string
  blocked?: string
  status?: UpgradeStatus
  servers: { node_id: string; hostname: string; version: string; connected: boolean }[]
}

export const upgradeActive = (s?: UpgradeStatus) =>
  !!s && ['downloading', 'upgrading', 'rolling_back', 'upgrading_servers'].includes(s.state)

export type ControlPlaneBackupRun = Narrow<S['ControlPlaneBackupRun'], { trigger: 'manual' | 'nightly' | 'upgrade' | 'new repository' }>

export interface ControlPlaneBackup {
  available: boolean
  blocked?: string
  storage_configured: boolean
  enabled: boolean
  key_id?: string
  key_set_at?: string
  key_set_by?: string
  last_run?: ControlPlaneBackupRun
  last_success_at?: string
  running?: string
  next_at?: string
  folder?: string
  backups: { name: string; size: number; time: string }[]
  list_error?: string
}

export interface AuditEntry {
  seq: number
  at: string
  actor_kind: 'user' | 'token' | 'anonymous' | 'system'
  actor_id?: string
  actor: string
  token?: string
  address?: string
  user_agent?: string
  action: string
  project?: string
  environment?: string
  target?: string
  status?: number
  details?: Record<string, unknown>
  hash: string
}

export interface AuditFilter {
  actor?: string
  action?: string
  project?: string
  since?: string
  before?: number
  limit?: number
}

export type AuditCheck = S['AuditCheck']

const auditQuery = (f: AuditFilter, extra: Record<string, string> = {}) => {
  const q = new URLSearchParams(extra)
  for (const [k, v] of Object.entries(f)) if (v) q.set(k, String(v))
  return q
}

// auditExportURL is where the browser downloads the entries that match f.
export const auditExportURL = (f: AuditFilter, format: 'csv' | 'json') =>
  withQuery('/api/v1/audit/export', auditQuery({ ...f, before: undefined, limit: undefined }, { format }))

// Cron jobs: a command run on a schedule in a fresh container of the service's image.
export type CronOverlap = 'skip' | 'queue' | 'replace'
export type CronRunStatus = 'queued' | 'running' | 'succeeded' | 'failed' | 'timed_out' | 'skipped' | 'missed' | 'cancelled'
export type CronRun = {
  number: number
  trigger: 'schedule' | 'manual' | 'retry'
  attempt: number
  status: CronRunStatus
  node_id?: string
  scheduled_for?: string
  started_at?: string
  finished_at?: string
  exit_code?: number
  message?: string
  // hold says what the run waits, or waited, for: its service's pre-deploy
  // command. held_at without released_at is a run still waiting.
  hold?: string
  held_at?: string
  released_at?: string
  // output is only on a single run, the end of stdout and stderr.
  output?: string
  created_at: string
}
export type CronJob = {
  name: string
  schedule: string
  timezone: string
  command: string
  overlap: CronOverlap
  timeout_seconds: number
  retries: number
  enabled: boolean
  next_runs: string[]
  last_run?: CronRun
  created_at: string
  updated_at: string
}
export type CronInput = {
  name?: string
  schedule?: string
  timezone?: string
  command?: string
  overlap?: CronOverlap
  timeout_seconds?: number
  retries?: number
  enabled?: boolean
}

// The logs and metrics of a whole environment (ADR-062).
export type EnvLogLine = S['EnvLogLine']
export type EnvLogs = S['EnvLogs']
export type ServiceSeries = S['ServiceSeries']
export type EnvMetrics = { range: MetricsRange; step_seconds: number; services: ServiceSeries[] }

function logSearchParams(q: LogSearchQuery): URLSearchParams {
  const p = new URLSearchParams({ source: q.source, limit: String(q.limit ?? 200) })
  if (q.since) p.set('since', q.since)
  if (q.until) p.set('until', q.until)
  if (q.q) p.set('q', q.q)
  if (q.level) p.set('level', q.level)
  for (const f of q.fields ?? []) p.append('field', f)
  return p
}

// What is in a database (ADR-061). A null cell is NULL.
export type DatabaseHealth = S['Health']
export type QueryStat = S['QueryStat']
export type DataTable = { schema?: string; name: string; kind: 'table' | 'view' | 'collection' | 'keys'; rows?: number; bytes?: number }
export type DataColumn = S['Column']
export type DataRequest = { schema?: string; table: string; column?: string; op?: string; value?: string; sort?: string; desc?: boolean; after?: string }
export type DataPage = {
  columns: DataColumn[]
  rows: (string | null)[][]
  // cut lists the cells whose text is longer than what is here.
  cut?: [number, number][]
  next?: string
  total?: number
  more?: boolean
  editable: boolean
}
export type DataResult = { statement: string; columns?: string[]; rows?: (string | null)[][]; affected?: number; truncated?: boolean }
export type DataChange = {
  schema?: string
  table: string
  action: 'insert' | 'update' | 'delete'
  key?: Record<string, string>
  values?: Record<string, string | null>
}

// Stored logs and log drains (ADR-051).
export type LogSearchQuery = {
  source: 'app' | 'http' | 'all'
  since?: string
  until?: string
  q?: string
  fields?: string[]
  // level keeps the lines at least that bad.
  level?: 'warn' | 'error'
  limit?: number
}

// service is set in a search of a whole environment.
export type LogLine = Narrow<S['LogLine'], { stream: 'http' | 'stdout' | 'stderr' }>

export type LogSearch = {
  entries: LogLine[]
  more_before?: string
  unavailable?: { server: string; error: string }[]
  damaged?: { server: string; error: string }[]
}

// Requests followed through the apps (ADR-122).
export type TraceSummary = S['TraceSummary']
export type TraceStep = Narrow<S['TraceStep'], { type: 'visit' | 'app' | 'call' | 'database' | 'outside' | 'queue' }>
export type TraceShare = Narrow<S['TraceShare'], { type: TraceStep['type'] }>
export type TraceRepeat = Narrow<S['TraceRepeat'], { type: TraceStep['type'] }>
export type TraceRecorder = S['TraceRecorder']
export type TraceList = S['TraceList']
export type FollowedRequest = Narrow<S['ControlplaneTrace'], { steps: TraceStep[]; shares: TraceShare[]; repeats?: TraceRepeat[] }>
export type TraceQuery = { services?: string[]; since?: string; until?: string; min_ms?: number; failed?: boolean; q?: string; sort?: 'newest' | 'slowest'; limit?: number }

// How many lines a search has over time, for the bars above it (ADR-101).
export type LogCounts = S['LogCounts']

export type LogSettings = {
  retention_days: number
  max_mb: number
  http_logs: boolean
  servers: { server: string; connected: boolean; bytes: number; oldest?: string; dropped: number; error?: string }[]
}

export type LogDrain = {
  id: string
  name: string
  url: string
  headers: string[]
  format: 'ndjson' | 'json'
  app: boolean
  http: boolean
  projects: string[]
  servers: { server: string; last_sent?: string; error?: string; sent: number; dropped: number }[]
}

export type LogDrainInput = {
  name?: string
  url: string
  headers?: Record<string, string>
  format?: 'ndjson' | 'json'
  app?: boolean
  http?: boolean
  projects?: string[]
}

// alertRulesPath is where a project's alert rules are, or everyone's.
const alertRulesPath = (project?: string) =>
  project ? `/api/v1/projects/${encodeURIComponent(project)}/alert-rules` : '/api/v1/alert-rules'

export const api = {
  session: async (): Promise<{ user?: User; setup_needed: boolean; totp_setup_required?: boolean; sign_in?: SignInOptions; brand?: Brand }> => {
    const res = await fetch('/api/v1/auth/session', { credentials: 'same-origin', signal: AbortSignal.timeout(10_000) }).catch(() => { throw new APIError(noAnswer, 0) })
    const data = await res.json().catch(() => ({}))
    // Being signed out is a 401 with an answer in it. Anything else is not
    // dokd, or dokd in trouble, and says nothing about who is signed in.
    if (typeof data.setup_needed !== 'boolean') throw new APIError(data.error ?? noAnswer, res.status)
    return data
  },
  login: (email: string, password: string, code?: string, passkey?: PasskeyAnswer) =>
    call<{ user: User }>('POST', '/api/v1/auth/login', { email, password, ...(code ? { code } : {}), ...(passkey ? { passkey } : {}) }),
  passkeyLoginBegin: () => call<PasskeyChallenge>('POST', '/api/v1/auth/passkey/begin'),
  passkeyLoginFinish: (a: PasskeyAnswer) => call<{ user: User }>('POST', '/api/v1/auth/passkey/finish', a),
  passkeys: () => call<{ passkeys: Passkey[]; available: boolean; dashboard_url: string }>('GET', '/api/v1/passkeys'),
  passkeyRegisterBegin: () => call<PasskeyChallenge>('POST', '/api/v1/passkeys/begin'),
  addPasskey: (a: PasskeyAnswer, name: string) => call<Passkey>('POST', '/api/v1/passkeys', { ...a, name }),
  removePasskey: (id: string) => call<void>('DELETE', `/api/v1/passkeys/${encodeURIComponent(id)}`),
  devices: () => call<Device[]>('GET', '/api/v1/devices'),
  deviceKey: () => call<{ key: string }>('GET', '/api/v1/devices/key'),
  addDevice: (d: { name: string; url: string; keys: { p256dh: string; auth: string }; wants: Want[]; replaces?: string }) => call<Device>('POST', '/api/v1/devices', d),
  setDeviceWants: (id: string, wants: Want[]) => call<void>('PATCH', `/api/v1/devices/${encodeURIComponent(id)}`, { wants }),
  removeDevice: (id: string) => call<void>('DELETE', `/api/v1/devices/${encodeURIComponent(id)}`),
  testDevice: (id: string) => call<void>('POST', `/api/v1/devices/${encodeURIComponent(id)}/test`),
  sso: () => call<SSOSettings>('GET', '/api/v1/sso'),
  addSSOProvider: (id: SSOProviderID, p: SSOProviderInput) => call<SSOProvider>('PUT', `/api/v1/sso/${id}`, p),
  // A PATCH takes only what changes; the rest stays as it is.
  changeSSOProvider: (id: SSOProviderID, p: Partial<SSOProviderInput>) => call<SSOProvider>('PATCH', `/api/v1/sso/${id}`, p),
  deleteSSOProvider: (id: SSOProviderID) => call<void>('DELETE', `/api/v1/sso/${id}`),
  totpStatus: () => call<{ enabled: boolean; recovery_codes: number }>('GET', '/api/v1/auth/totp'),
  totpSetup: () => call<TOTPSetup>('POST', '/api/v1/auth/totp/setup'),
  totpEnable: (secret: string, code: string) =>
    call<{ recovery_codes: string[] }>('POST', '/api/v1/auth/totp/enable', { secret, code }).then((r) => r.recovery_codes),
  totpDisable: (password: string, code: string) => call<void>('POST', '/api/v1/auth/totp/disable', { password, code }),
  totpRecoveryCodes: (password: string, code: string) =>
    call<{ recovery_codes: string[] }>('POST', '/api/v1/auth/totp/recovery-codes', { password, code }).then((r) => r.recovery_codes),
  setup: (code: string, email: string, password: string) =>
    call<{ user: User }>('POST', '/api/v1/auth/setup', { code, email, password }),
  logout: () => call<void>('POST', '/api/v1/auth/logout'),
  home: () => call<{ panels?: HomePanel[] }>('GET', '/api/v1/home'),
  setTeamHome: (panels: HomePanel[]) => call<{ panels?: HomePanel[] }>('PUT', '/api/v1/home', { panels }),
  setBrand: (b: Pick<Brand, 'name' | 'look' | 'accent'>) => call<Brand>('PUT', '/api/v1/brand', b),
  setBrandLogo: async (file: Blob): Promise<Brand> => {
    const res = await fetch('/api/v1/brand/logo', { method: 'PUT', headers: { 'X-Dokforge-Request': '1', 'Content-Type': 'application/octet-stream' }, body: file, credentials: 'same-origin' })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new APIError(data.error ?? `dokd answered ${res.status}`, res.status, false, data)
    return data
  },
  removeBrandLogo: () => call<Brand>('DELETE', '/api/v1/brand/logo'),
  prefs: () => call<Record<string, unknown>>('GET', '/api/v1/prefs'),
  changePrefs: (change: Record<string, unknown>) => call<Record<string, unknown>>('PATCH', '/api/v1/prefs', change),
  changePassword: (current: string, password: string) =>
    call<{ user: User; totp_setup_required?: boolean }>('POST', '/api/v1/auth/password', { current_password: current, password }),
  members: () => call<{ members: User[] }>('GET', '/api/v1/members').then((r) => r.members),
  addMember: (m: NewMember) => call<User>('POST', '/api/v1/members', m),
  updateMember: (id: string, m: { role?: Role; all_projects?: boolean; projects?: string[] }) =>
    call<User>('PATCH', `/api/v1/members/${encodeURIComponent(id)}`, m),
  resetMemberPassword: (id: string, password: string) =>
    call<User>('POST', `/api/v1/members/${encodeURIComponent(id)}/password`, { password }),
  resetMemberTOTP: (id: string) => call<void>('DELETE', `/api/v1/members/${encodeURIComponent(id)}/totp`),
  removeMember: (id: string) => call<void>('DELETE', `/api/v1/members/${encodeURIComponent(id)}`),
  team: () => call<TeamSettings>('GET', '/api/v1/team'),
  setTeam: (t: { require_totp?: boolean; require_sso?: boolean }) => call<TeamSettings>('PUT', '/api/v1/team', t),

  nodes: () => call<{ nodes: Node[] }>('GET', '/api/v1/nodes').then((r) => r.nodes),
  pruneNode: (id: string) => call<Cleanup>('POST', `/api/v1/nodes/${encodeURIComponent(id)}/prune`),
  nodeSystem: (id: string) => call<NodeSystemDetails>('GET', `/api/v1/nodes/${encodeURIComponent(id)}/system`),
  checkUpdates: (id: string) => call<NodeSystemDetails>('POST', `/api/v1/nodes/${encodeURIComponent(id)}/updates/check`),
  installUpdates: (id: string, what: { security_only?: boolean; docker?: boolean }) => call<NodeSystemDetails>('POST', `/api/v1/nodes/${encodeURIComponent(id)}/updates/install`, what),
  restartNode: (id: string) => call<void>('POST', `/api/v1/nodes/${encodeURIComponent(id)}/restart`),
  // Limits of 0 mean half the server's cores or memory.
  setBuilder: (id: string, limits: { cpu_millis?: number; memory_bytes?: number }) => call<Node>('PUT', `/api/v1/nodes/${encodeURIComponent(id)}/builder`, limits),
  unsetBuilder: (id: string) => call<Node>('DELETE', `/api/v1/nodes/${encodeURIComponent(id)}/builder`),
  nodeRemoval: (id: string) => call<S['NodeRemoval']>('GET', `/api/v1/nodes/${encodeURIComponent(id)}/removal`),
  // losing are the services whose files may go, as nodeRemoval names them.
  removeNode: (id: string, keep = false, losing: string[] = []) => {
    const q = new URLSearchParams({ ...(keep && { keep: 'true' }), ...(losing.length && { losing: losing.join(',') }) })
    return call<void>('DELETE', `/api/v1/nodes/${encodeURIComponent(id)}${q.size ? `?${q}` : ''}`)
  },
  cloud: () => call<{ providers: CloudProvider[]; servers: CloudServer[] }>('GET', '/api/v1/cloud'),
  setCloudToken: (provider: string, token: string) => call<void>('PUT', `/api/v1/cloud/providers/${encodeURIComponent(provider)}/token`, { token }),
  deleteCloudToken: (provider: string) => call<void>('DELETE', `/api/v1/cloud/providers/${encodeURIComponent(provider)}/token`),
  cloudOptions: (provider: string) => call<CloudOptions>('GET', `/api/v1/cloud/providers/${encodeURIComponent(provider)}/options`),
  createCloudServer: (req: { provider: string; name: string; region: string; size: string; image?: string }) =>
    call<CloudServer>('POST', '/api/v1/cloud/servers', req),
  removeCloudServer: (id: string) => call<void>('DELETE', `/api/v1/cloud/servers/${encodeURIComponent(id)}`),
  setDomainCloudflare: (project: string, host: string, change: { proxied?: boolean; no_cache?: boolean }) =>
    call<void>('PUT', `/api/v1/projects/${encodeURIComponent(project)}/domains/${encodeURIComponent(host)}`, change),
  clearCache: (project: string, host: string) =>
    call<void>('POST', `/api/v1/projects/${encodeURIComponent(project)}/domains/${encodeURIComponent(host)}/clear-cache`),
  projectDNS: (project: string) => call<DNSStatus>('GET', `/api/v1/projects/${encodeURIComponent(project)}/dns`),
  enableTunnel: (node: string, account?: string) => call<Node>('PUT', `/api/v1/nodes/${encodeURIComponent(node)}/tunnel`, account ? { account_id: account } : {}),
  disableTunnel: (node: string) => call<void>('DELETE', `/api/v1/nodes/${encodeURIComponent(node)}/tunnel`),
  // switchDomain has a domain's visitors come to DokForge on a shared server,
  // and takePorts has DokForge take ports 80 and 443.
  switchDomain: (node: string, host: string, here: boolean) => call<Node>('POST', `/api/v1/nodes/${encodeURIComponent(node)}/beside/domains`, { host, here }),
  takePorts: (node: string, take: boolean) => call<Node>('POST', `/api/v1/nodes/${encodeURIComponent(node)}/beside/ports`, { take }),
  // oldPlatform is all the other platform runs there, and changeOldPlatform
  // turns it off or on, or deletes it.
  oldPlatform: (node: string) => call<OldPlatform>('GET', `/api/v1/nodes/${encodeURIComponent(node)}/beside/platform`),
  changeOldPlatform: (node: string, change: S['OldPlatformRequest']) => call<OldPlatform>('POST', `/api/v1/nodes/${encodeURIComponent(node)}/beside/platform`, change),
  // oldGroups is what moves over together there. moveOld moves a service over
  // with its group, and backOld stops that, or undoes it.
  oldGroups: (node: string) => call<S['OldGroupList']>('GET', `/api/v1/nodes/${encodeURIComponent(node)}/beside/apps`),
  moveOld: (node: string, at: S['MoveOldRequest']) => call<OldGroup>('POST', `/api/v1/nodes/${encodeURIComponent(node)}/beside/apps`, at),
  backOld: (node: string, at: S['OldGroupRequest']) => call<OldGroup>('POST', `/api/v1/nodes/${encodeURIComponent(node)}/beside/apps/back`, at),
  copyOld: (project: string, env: string, name: string) => call<DataCopy>('POST', svc(project, env, name, '/copy-old')),
  setDomainRules: (project: string, host: string, rules: EdgeRules) =>
    call<EdgeRules>('PUT', `/api/v1/projects/${encodeURIComponent(project)}/domains/${encodeURIComponent(host)}/rules`, rules),
  // Fields left out keep what the service has.
  setMaintenance: (project: string, env: string, name: string, m: Omit<Maintenance, 'since' | 'ended_at'>) =>
    call<Service>('PUT', svc(project, env, name, '/maintenance'), m),
  setSleep: (project: string, env: string, name: string, minutes: number) =>
    call<Service>('PUT', svc(project, env, name, '/sleep'), { after_minutes: minutes }),
  // Answers once the service is awake.
  wake: (project: string, env: string, name: string) => call<Service>('POST', svc(project, env, name, '/wake')),
  dns: () => call<DNSStatus>('GET', '/api/v1/dns'),
  setDNSToken: (token: string) => call<DNSStatus>('PUT', '/api/v1/dns', { token }),
  deleteDNSToken: () => call<void>('DELETE', '/api/v1/dns'),
  // For somebody who just changed something at Cloudflare.
  checkDNS: () => call<DNSStatus>('POST', '/api/v1/dns/check'),
  addresses: () => call<PanelAddresses>('GET', '/api/v1/addresses'),
  addAddress: (domain: string) => call<PanelAddresses>('PUT', `/api/v1/addresses/${encodeURIComponent(domain)}`),
  removeAddress: (domain: string) => call<PanelAddresses>('DELETE', `/api/v1/addresses/${encodeURIComponent(domain)}`),
  setMainAddress: (domain: string) => call<PanelAddresses>('POST', `/api/v1/addresses/${encodeURIComponent(domain)}/main`),
  certificates: () => call<{ certificates: WildcardCert[] }>('GET', '/api/v1/certificates').then((r) => r.certificates),
  addCertificate: (name: string) => call<WildcardCert>('POST', '/api/v1/certificates', { name }),
  removeCertificate: (name: string) => call<void>('DELETE', `/api/v1/certificates/${encodeURIComponent(name)}`),
  renewCertificate: (name: string) => call<void>('POST', `/api/v1/certificates/${encodeURIComponent(name)}/renew`),
  projects: () => call<{ projects: Project[] }>('GET', '/api/v1/projects').then((r) => r.projects),
  services: () => call<{ services: Service[] }>('GET', '/api/v1/services').then((r) => r.services),
  service: (project: string, env: string, name: string) => call<Service>('GET', svc(project, env, name)),
  deploys: (project: string, env: string, name: string) =>
    call<{ deploys: Deploy[] }>('GET', svc(project, env, name, '/deploys')).then((r) => r.deploys),
  builds: (project: string, env: string, name: string) =>
    call<{ builds: Build[] }>('GET', svc(project, env, name, '/builds')).then((r) => r.builds),
  build: (project: string, env: string, name: string, n: number) => call<Build>('GET', svc(project, env, name, `/builds/${n}`)),

  cancelBuild: (project: string, env: string, name: string, n: number) => call<Build>('POST', svc(project, env, name, `/builds/${n}/cancel`)),

  // newest asks the registry for the newest version of its image first.
  redeploy: (project: string, env: string, name: string, newest = false) => call<Service>('POST', svc(project, env, name, '/redeploy'), newest ? { newest } : undefined),
  rollback: (project: string, env: string, name: string, to: number) =>
    call<Service>('POST', svc(project, env, name, '/rollback'), { to }),
  // Adds the domain, or changes its port; everything else stays.
  setServiceDomain: (project: string, env: string, name: string, host: string, port?: number) =>
    call<Service>('PUT', svc(project, env, name, `/domains/${encodeURIComponent(host)}`), { port }),
  removeServiceDomain: (project: string, env: string, name: string, host: string) =>
    call<Service>('DELETE', svc(project, env, name, `/domains/${encodeURIComponent(host)}`)),
  // An address that needs no DNS, for a service that may not exist yet; host
  // is empty, and message says why, when there is none.
  freeDomain: (project: string, env: string, name: string) =>
    call<FreeDomain>('GET', svc(project, env, name, '/free-domain')),
  setImage: (project: string, env: string, name: string, image: string) =>
    call<Service>('PUT', held(svc(project, env, name, '/image')), { image }),
  // Fields left out stay as they are; an empty one takes the setting away.
  changeSettings: (project: string, env: string, name: string, change: SettingsChange) =>
    call<Service>('PATCH', held(svc(project, env, name, '/settings')), change),
  serviceUsage: (project: string, env: string, name: string) =>
    call<ServiceUsage>('GET', svc(project, env, name, '/usage')),
  setFile: (project: string, env: string, name: string, file: { path: string; content: string; secret: boolean }) =>
    call<Service>('PUT', held(svc(project, env, name, '/files')), file),
  removeFile: (project: string, env: string, name: string, path: string) =>
    call<Service>('DELETE', held(withQuery(svc(project, env, name, '/files'), new URLSearchParams({ path })))),
  createJoinToken: () => call<JoinToken>('POST', '/api/v1/join-tokens', {}),
  // An empty command removes it.
  setPreDeploy: (project: string, env: string, name: string, p: PreDeploy) =>
    call<Service>('PUT', held(svc(project, env, name, '/pre-deploy')), p),
  preDeployLog: (project: string, env: string, name: string, deploy: number) =>
    call<PreDeployLog>('GET', svc(project, env, name, `/deploys/${deploy}/pre-deploy`)),
  deployOutput: (project: string, env: string, name: string, deploy: number) =>
    call<DeployOutput>('GET', svc(project, env, name, `/deploys/${deploy}/output`)),
  // Builds from it, and keeps everything else about the service.
  setSource: (project: string, env: string, name: string, source: { repository: string; branch?: string; context?: string; dockerfile?: string; builder?: string; git_token?: string }) =>
    call<Service>('PUT', svc(project, env, name, '/source'), source),
  scaleService: (project: string, env: string, name: string, replicas: number) =>
    call<Service>('PUT', svc(project, env, name, '/replicas'), { replicas }),
  setAutoscale: (project: string, env: string, name: string, a: Autoscale) => call<Service>('PUT', svc(project, env, name, '/autoscale'), a),
  // It keeps the copies it has now.
  stopAutoscale: (project: string, env: string, name: string) => call<Service>('DELETE', svc(project, env, name, '/autoscale')),
  moveService: (project: string, env: string, name: string, to: string, useCopy: boolean) =>
    call<Service>('POST', svc(project, env, name, '/move'), { to, use_copy: useCopy }),
  // DokForge chooses the servers that are left empty.
  setFailover: (project: string, env: string, name: string, second: string, third: string) => call<Service>('PUT', svc(project, env, name, '/failover'), { second, third }),
  removeFailover: (project: string, env: string, name: string) => call<Service>('DELETE', svc(project, env, name, '/failover')),
  switchFailover: (project: string, env: string, name: string) => call<Service>('POST', svc(project, env, name, '/failover/switch')),
  replaceFailover: (project: string, env: string, name: string, lost: string, to: string) => call<Service>('POST', svc(project, env, name, '/failover/replace'), { lost, to }),
  dbPasswordUse: (project: string, env: string, name: string) => call<S['PasswordUse']>('GET', svc(project, env, name, '/password')),
  changeDbPassword: (project: string, env: string, name: string) => call<Service>('POST', svc(project, env, name, '/password')),
  dbLogins: (project: string, env: string, name: string) => call<S['Logins']>('GET', svc(project, env, name, '/logins')),
  addDbLogin: (project: string, env: string, name: string, who: string) => call<NewLogin>('POST', svc(project, env, name, '/logins'), { who }),
  removeDbLogin: (project: string, env: string, name: string, login: string) => call<void>('DELETE', svc(project, env, name, `/logins/${encodeURIComponent(login)}`)),
  dbUpgradeChoice: (project: string, env: string, name: string) => call<S['UpgradeChoice']>('GET', svc(project, env, name, '/upgrade')),
  upgradeDb: (project: string, env: string, name: string, to: string, practice: boolean) => call<Service>('POST', svc(project, env, name, '/upgrade'), { to, practice }),
  cancelDbUpgrade: (project: string, env: string, name: string) => call<Service>('DELETE', svc(project, env, name, '/upgrade')),
  upgradeDbBack: (project: string, env: string, name: string) => call<Service>('POST', svc(project, env, name, '/upgrade/back')),
  cleanDbUpgrade: (project: string, env: string, name: string) => call<Service>('DELETE', svc(project, env, name, '/upgrade/left')),
  dbPool: (project: string, env: string, name: string) => call<S['PoolStatus']>('GET', svc(project, env, name, '/pool')),
  setDbPool: (project: string, env: string, name: string, apps: string[]) => call<S['PoolResult']>('PUT', held(svc(project, env, name, '/pool')), { apps }),
  removeDbPool: (project: string, env: string, name: string) => call<S['PoolResult']>('DELETE', svc(project, env, name, '/pool')),
  cancelMove: (project: string, env: string, name: string, force: boolean) => call<Service>('POST', svc(project, env, name, '/move/cancel'), { force }),
  cleanUpMoves: (project: string, env: string, name: string, seen: string[]) => call<Service>('POST', svc(project, env, name, '/move/cleanup'), { force: seen.length > 0, seen }),
  moveDNS: (project: string, env: string, name: string) => call<MoveDNS>('GET', svc(project, env, name, '/move/dns')),
  // changeBackupSchedule is for all that is backed up, databases too.
  changeBackupSchedule: (project: string, env: string, name: string, v: VolumeBackup) =>
    call<Service>('PATCH', svc(project, env, name, '/backup-schedule'), v),
  setPublicAccess: (project: string, env: string, name: string, enabled: boolean, allow: string[] = []) =>
    call<Service>('PUT', svc(project, env, name, '/public'), { enabled, allow }),
  startBuild: (project: string, env: string, name: string) => call<Build>('POST', svc(project, env, name, '/builds')),
  setEnv: (project: string, env: string, name: string, change: EnvChange) =>
    call<Service>('PUT', held(svc(project, env, name, '/env')), change),

  shared: (project: string, env: string) => call<SharedVariables>('GET', inEnv(project, env, '/shared')),
  setSecretStore: (project: string, env: string, store: S['SetSecretStore']) => call<SharedVariables>('PUT', inEnv(project, env, '/secret-store'), store),
  syncSecretStore: (project: string, env: string) => call<SharedVariables>('POST', inEnv(project, env, '/secret-store/sync')),
  removeSecretStore: (project: string, env: string) => call<SharedVariables>('DELETE', inEnv(project, env, '/secret-store')),
  setShared: (project: string, env: string, change: EnvChange) => call<SharedVariables>('PUT', held(inEnv(project, env, '/shared')), change),
  // check tries the changes that wait, and says what deploying them does.
  changes: (project: string, env: string, check = false) =>
    call<HeldChanges>('GET', check ? withQuery(inEnv(project, env, '/changes'), new URLSearchParams({ check: 'true' })) : inEnv(project, env, '/changes')),
  deployChanges: (project: string, env: string, revision: string, message: string) =>
    call<HeldChanges>('POST', inEnv(project, env, '/changes/deploy'), { revision, message }),
  discardChanges: (project: string, env: string, what: { service?: string; shared?: boolean; change?: string }) =>
    call<HeldChanges>('POST', inEnv(project, env, '/changes/discard'), what),
  compare: (project: string, from: string, to: string) =>
    call<Comparison>('GET', withQuery(inEnv(project, to, '/changes/compare'), new URLSearchParams({ from }))),
  copyChanges: (project: string, to: string, req: CopyRequest) => call<ChangesCopied>('POST', held(inEnv(project, to, '/changes/copy')), req),
  setReviewChanges: (project: string, env: string, on: boolean) =>
    call<void>('PATCH', `${proj(project)}/environments/${encodeURIComponent(env)}`, { review_changes: on }),
  duplicate: (project: string, env: string, from: string, name: string) =>
    call<Service & { notes?: string[] }>('POST', svc(project, env, from, '/duplicate'), { name }),

  readMoveIn: (from: S['MoveInRequest']) => call<MoveInSurvey>('POST', '/api/v1/move-in', from),
  makeMoveIn: (id: string, what: S['MoveInMake']) => call<MoveInResult[]>('POST', `/api/v1/move-in/${encodeURIComponent(id)}`, what),
  createProject: (name: string) => call<Project>('POST', '/api/v1/projects', { name }),
  // services is how many go with it: all it has, previews' aside, or nothing does.
  deleteProject: (name: string, services = 0) => call<void>('DELETE', proj(name), services ? { services } : undefined),
  putService: (project: string, env: string, name: string, body: PutService) =>
    call<Service>('PUT', svc(project, env, name), body),
  deleteService: (project: string, env: string, name: string) => call<void>('DELETE', svc(project, env, name)),
  // The databases that were deleted here, and whose files are still there.
  leftDatabases: (project: string, env: string) =>
    call<{ databases: LeftDatabase[] }>('GET', inEnv(project, env, '/left-databases')).then((r) => r.databases),
  useLeftDatabase: (project: string, env: string, id: string, name: string, node = '') =>
    call<Service>('POST', inEnv(project, env, `/left-databases/${encodeURIComponent(id)}`), { name, node }),

  createEnvironment: (project: string, name: string, from: string) =>
    call<EnvironmentCopy>('POST', `${proj(project)}/environments`, { name, from: from || undefined }),
  deleteEnvironment: (project: string, name: string) =>
    call<void>('DELETE', `${proj(project)}/environments/${encodeURIComponent(name)}`),

  tokens: () => call<{ tokens: Token[] }>('GET', '/api/v1/tokens').then((r) => r.tokens),
  createToken: (name: string, scope: TokenScope = {}) => call<Token & { token: string }>('POST', '/api/v1/tokens', { name, ...scope }),
  checkConnect: (request: AIRequest) => call<AISignIn>('POST', '/api/v1/auth/connect/check', request),
  answerConnect: (a: ConnectAnswer) => call<{ redirect: string }>('POST', '/api/v1/auth/connect', a),
  revokeToken: (id: string) => call<void>('DELETE', `/api/v1/tokens/${encodeURIComponent(id)}`),

  github: () => call<GitHubInfo>('GET', '/api/v1/github'),
  githubManifest: (origin: string, organization: string, writes: boolean) =>
    call<{ url: string; manifest: string }>('POST', '/api/v1/github/manifest', { origin, organization: organization || undefined, writes: writes || undefined }),
  githubConnect: (code: string, state: string) => call<GitHubInfo>('POST', '/api/v1/github/connect', { code, state }),
  githubInstalled: (id: number) => call<GitHubInfo>('POST', '/api/v1/github/installations', { installation_id: id }),
  githubDisconnect: () => call<void>('DELETE', '/api/v1/github'),
  githubRepositories: () => call<GitHubRepository[]>('GET', '/api/v1/github/repositories'),
  findRepositories: (q: string) => call<Found<FoundRepository>>('GET', `/api/v1/discover/repositories?q=${encodeURIComponent(q)}`),
  findImages: (q: string) => call<Found<FoundImage>>('GET', `/api/v1/discover/images?q=${encodeURIComponent(q)}`),
  lookAtRepository: (repository: string, branch: string, context: string) =>
    call<RepositoryLook>('GET', withQuery('/api/v1/discover/repository', new URLSearchParams({ repository, ...(branch && { branch }), ...(context && { context }) }))),
  lookAtImage: (image: string) => call<ImageLook>('GET', withQuery('/api/v1/discover/image', new URLSearchParams({ image }))),
  imageTags: (image: string) => call<Found<string>>('GET', `/api/v1/discover/tags?image=${encodeURIComponent(image)}`),
  registries: () => call<{ logins: RegistryLogin[]; old_servers?: string[] }>('GET', '/api/v1/registries'),
  // saveRegistry replaces the sign-in for the same address. unchecked saves
  // one DokForge could not check.
  saveRegistry: (l: { address: string; username: string; password: string; unchecked?: boolean }) => call<RegistryLogin>('POST', '/api/v1/registries', l),
  removeRegistry: (id: string) => call<void>('DELETE', `/api/v1/registries/${encodeURIComponent(id)}`),
  gitConnections: () => call<GitConnection[]>('GET', '/api/v1/git/connections'),
  addGitConnection: (c: { provider: GitProvider; url?: string; workspace?: string; token: string }) =>
    call<GitConnection>('POST', '/api/v1/git/connections', c),
  removeGitConnection: (id: string) => call<void>('DELETE', `/api/v1/git/connections/${encodeURIComponent(id)}`),
  gitConnectionRepositories: (id: string) =>
    call<GitHubRepository[]>('GET', `/api/v1/git/connections/${encodeURIComponent(id)}/repositories`),
  deployLink: (project: string, env: string, name: string) => call<DeployLink>('GET', svc(project, env, name, '/deploy-link')),
  newDeployLink: (project: string, env: string, name: string) => call<DeployLink>('POST', svc(project, env, name, '/deploy-link')),
  deleteDeployLink: (project: string, env: string, name: string) => call<void>('DELETE', svc(project, env, name, '/deploy-link')),
  webhook: (project: string, env: string, name: string) => call<Webhook>('GET', svc(project, env, name, '/webhook')),
  setWatch: (project: string, env: string, name: string, watch: string[]) =>
    call<Service>('PUT', svc(project, env, name, '/watch'), { watch }),
  setCIGate: (project: string, env: string, name: string, enabled: boolean, timeoutSeconds = 0, minWaitSeconds = 0) =>
    call<Service>('PUT', svc(project, env, name, '/wait-for-ci'), { enabled, timeout_seconds: timeoutSeconds, min_wait_seconds: minWaitSeconds }),
  setBuildLimit: (project: string, env: string, name: string, timeoutSeconds: number) =>
    call<Service>('PUT', svc(project, env, name, '/build-limit'), { timeout_seconds: timeoutSeconds }),

  backups: (project: string, env: string, name: string) =>
    call<{ backups: Backup[] }>('GET', svc(project, env, name, '/backups')).then((r) => r.backups),
  backupNow: (project: string, env: string, name: string) => call<Backup>('POST', svc(project, env, name, '/backups')),
  copyOf: (project: string, env: string, name: string) => call<DataCopy>('GET', svc(project, env, name, '/copy-from')),
  copyFrom: (project: string, env: string, name: string, from: S['Source']) => call<DataCopy>('POST', svc(project, env, name, '/copy-from'), from),
  drillNow: (project: string, env: string, name: string, backup?: number) =>
    call<Backup>('POST', svc(project, env, name, '/drills'), backup ? { backup } : {}),
  setDrill: (project: string, env: string, name: string, d: Partial<DrillSettings>) =>
    call<Service>('PATCH', svc(project, env, name, '/drill'), d),
  pitr: (project: string, env: string, name: string) => call<PITRView>('GET', svc(project, env, name, '/pitr')),
  setPITR: (project: string, env: string, name: string, on: boolean, keep?: number) =>
    call<Service>('PUT', svc(project, env, name, '/pitr'), on ? { on, keep } : { on }),
  restoreToTime: (project: string, env: string, name: string, r: { name?: string; time?: string }) =>
    call<Service>('POST', svc(project, env, name, '/pitr/restore'), r),
  switchDatabase: (project: string, env: string, name: string) =>
    call<{ switched: string[] }>('POST', svc(project, env, name, '/switch')).then((r) => r.switched ?? []),

  crons: (project: string, env: string, name: string) =>
    call<{ crons: CronJob[] }>('GET', svc(project, env, name, '/crons')).then((r) => r.crons ?? []),
  createCron: (project: string, env: string, name: string, c: CronInput) => call<CronJob>('POST', svc(project, env, name, '/crons'), c),
  updateCron: (project: string, env: string, name: string, job: string, c: CronInput) =>
    call<CronJob>('PATCH', svc(project, env, name, `/crons/${encodeURIComponent(job)}`), c),
  deleteCron: (project: string, env: string, name: string, job: string) =>
    call<void>('DELETE', svc(project, env, name, `/crons/${encodeURIComponent(job)}`)),
  runCron: (project: string, env: string, name: string, job: string) =>
    call<CronRun>('POST', svc(project, env, name, `/crons/${encodeURIComponent(job)}/run`)),
  cronRuns: (project: string, env: string, name: string, job: string) =>
    call<{ runs: CronRun[] }>('GET', svc(project, env, name, `/crons/${encodeURIComponent(job)}/runs`)).then((r) => r.runs ?? []),
  cronRun: (project: string, env: string, name: string, job: string, n: number) =>
    call<CronRun>('GET', svc(project, env, name, `/crons/${encodeURIComponent(job)}/runs/${n}`)),
  cronPreview: (schedule: string, timezone: string) =>
    call<{ next_runs: string[] }>('GET', `/api/v1/cron/preview?${new URLSearchParams({ schedule, timezone })}`).then((r) => r.next_runs ?? []),
  restoreBackup: (project: string, env: string, name: string, n: number) =>
    call<Backup>('POST', svc(project, env, name, `/backups/${n}/restore`)),
  backupDownload: (project: string, env: string, name: string, n: number) =>
    call<{ url: string }>('GET', svc(project, env, name, `/backups/${n}/download`)).then((r) => r.url),
  // A restic backup has no link of its own: the address itself sends it.
  backupArchive: (project: string, env: string, name: string, n: number) => svc(project, env, name, `/backups/${n}/download`),
  backupRepositories: () => call<{ repositories: BackupRepository[] }>('GET', '/api/v1/backup-repositories').then((r) => r.repositories ?? []),
  repositoryPassword: (id: string) =>
    call<{ password: string }>('GET', `/api/v1/backup-repositories/${encodeURIComponent(id)}/password`).then((r) => r.password),
  backupStorage: () => call<BackupStorage>('GET', '/api/v1/backup-storage'),
  setBackupStorage: (b: BackupStorageInput) => call<BackupStorage>('PUT', '/api/v1/backup-storage', b),
  deleteBackupStorage: () => call<void>('DELETE', '/api/v1/backup-storage'),

  aiSettings: () => call<AISettings>('GET', '/api/v1/ai'),
  plans: (project?: string, q: PlanQuery = {}) => {
    const p = new URLSearchParams()
    if (q.environment) p.set('environment', q.environment)
    if (q.service) p.set('service', q.service)
    if (q.diagnosis) p.set('diagnosis', String(q.diagnosis))
    if (q.status?.length) p.set('status', q.status.join(','))
    if (q.limit) p.set('limit', String(q.limit))
    const qs = p.toString()
    return call<{ plans: Plan[] }>('GET', `${project ? proj(project) : '/api/v1'}/ai/plans${qs ? '?' + qs : ''}`).then((r) => r.plans)
  },
  // ask tells heard what happens while the question is being answered: a
  // line of JSON for each.
  ask: async (req: AskRequest, heard: (e: AskEvent) => void, signal: AbortSignal): Promise<void> => {
    const res = await fetch('/api/v1/ai/ask', {
      method: 'POST', signal, credentials: 'same-origin', headers: { 'X-Dokforge-Request': '1', 'Content-Type': 'application/json' }, body: JSON.stringify(req),
    })
    if (!res.ok) {
      const data = await res.json().catch(() => ({}))
      if (res.status === 401 || (res.status === 403 && data.gate)) onUnauthorized()
      throw new APIError(data.error ?? `dokd answered ${res.status}`, res.status, false, data)
    }
    const from = res.body!.pipeThrough(new TextDecoderStream()).getReader()
    let rest = ''
    for (;;) {
      const { done, value } = await from.read()
      if (done) return
      const lines = (rest + value).split('\n')
      rest = lines.pop()!
      for (const l of lines) if (l) heard(JSON.parse(l) as AskEvent)
    }
  },
  codeFixAccess: (project: string, env: string, name: string) => call<CodeFixAccess>('GET', svc(project, env, name, '/code-fix')),
  writeFix: (project: string, env: string, name: string, diagnosis: number) => call<Plan>('POST', svc(project, env, name, `/diagnoses/${diagnosis}/fix`)),
  plan: (project: string, id: number) => call<Plan>('GET', `${proj(project)}/ai/plans/${id}`),
  decidePlan: (project: string, id: number, verb: 'approve' | 'deny' | 'undo') => call<Plan>('POST', `${proj(project)}/ai/plans/${id}/${verb}`),
  aiTools: (project?: string, env?: string) =>
    call<{ tools: AITool[] }>('GET', `/api/v1/ai/tools${project ? `?project=${encodeURIComponent(project)}&environment=${encodeURIComponent(env ?? '')}` : ''}`).then((r) => r.tools),
  aiPolicies: () => call<{ policies: AIPolicy[] }>('GET', '/api/v1/ai/policies').then((r) => r.policies),
  addAIPolicy: (p: AIPolicyInput) => call<AIPolicy>('POST', '/api/v1/ai/policies', p),
  deleteAIPolicy: (id: number) => call<void>('DELETE', `/api/v1/ai/policies/${id}`),
  setAISettings: (a: AISettingsInput) => call<AISettings>('PUT', '/api/v1/ai', a),
  deleteAISettings: () => call<void>('DELETE', '/api/v1/ai'),
  databaseHealth: (project: string, env: string, name: string) => call<DatabaseHealth>('GET', svc(project, env, name, '/data/health')),
  setQueryStats: (project: string, env: string, name: string, on: boolean) => call<Service>('PUT', svc(project, env, name, '/query-stats'), { on }),
  dataTables: (project: string, env: string, name: string) =>
    call<{ tables: DataTable[] }>('GET', svc(project, env, name, '/data/tables')).then((r) => r.tables),
  dataRows: (project: string, env: string, name: string, r: DataRequest) => call<DataPage>('POST', svc(project, env, name, '/data/rows'), r),
  dataQuery: (project: string, env: string, name: string, sql: string, write: boolean) =>
    call<{ results: DataResult[] }>('POST', svc(project, env, name, '/data/query'), { sql, write }).then((r) => r.results),
  changeData: (project: string, env: string, name: string, c: DataChange) => call<void>('POST', svc(project, env, name, '/data/change'), c),
  files: (project: string, env: string, name: string, path: string) => call<FileListing>('GET', filePath(project, env, name, '', { path })),
  fileContent: (project: string, env: string, name: string, path: string) => call<FileContent>('GET', filePath(project, env, name, '/content', { path })),
  // saveFile's version is the one fileContent gave, "new" or "any".
  saveFile: (project: string, env: string, name: string, f: { path: string; text: string; version: string }) =>
    call<{ version: string }>('PUT', filePath(project, env, name, '/content'), f).then((r) => r.version),
  changeFiles: (project: string, env: string, name: string, c: { action: 'folder' | 'move' | 'delete'; path: string; to?: string }) =>
    call<void>('POST', filePath(project, env, name, '/change'), c),
  // fetch cannot say how much of an upload is through, so this is the older
  // way of sending.
  uploadFile: (project: string, env: string, name: string, path: string, file: File, replace: boolean, progress: (done: number) => void, signal: AbortSignal) =>
    new Promise<void>((resolve, reject) => {
      const x = new XMLHttpRequest()
      x.open('POST', filePath(project, env, name, '/upload', { path, ...(replace && { replace: 'true' }) }))
      x.setRequestHeader('X-Dokforge-Request', '1')
      x.setRequestHeader('Content-Type', 'application/octet-stream')
      x.responseType = 'json'
      x.upload.onprogress = (e) => progress(e.loaded)
      x.onload = () => {
        if (x.status < 300) return resolve()
        if (x.status === 401) onUnauthorized()
        reject(new APIError(x.response?.error ?? `dokd answered ${x.status}`, x.status, false, x.response ?? {}))
      }
      x.onerror = () => reject(new Error('the upload was cut off'))
      x.onabort = () => reject(new Error('stopped'))
      signal.addEventListener('abort', () => x.abort())
      x.send(file)
    }),
  downloadFile: async (project: string, env: string, name: string, path: string, progress: (done: number, total?: number) => void, signal: AbortSignal) => {
    const res = await fetch(filePath(project, env, name, '/download', { path }), { signal, credentials: 'same-origin' })
    if (!res.ok) {
      const data = await res.json().catch(() => ({}))
      if (res.status === 401) onUnauthorized()
      throw new APIError(data.error ?? `dokd answered ${res.status}`, res.status, false, data)
    }
    const total = Number(res.headers.get('Content-Length')) || undefined
    const parts: Uint8Array<ArrayBuffer>[] = []
    let done = 0
    const from = res.body!.getReader()
    try {
      for (;;) {
        const { done: end, value } = await from.read()
        if (end) break
        parts.push(value)
        progress((done += value.length), total)
      }
    } catch (e) {
      throw signal.aborted ? e : new Error('the download was cut off')
    }
    return new Blob(parts)
  },
  logs: (project: string, env: string, name: string, q: LogQuery = {}) => {
    const params = new URLSearchParams({ lines: String(q.lines ?? 200) })
    if (q.since) params.set('since', q.since)
    if (q.q) params.set('q', q.q)
    if (q.q && q.searchLines) params.set('search_lines', String(q.searchLines))
    return call<WorkloadLogs>('GET', withQuery(svc(project, env, name, '/logs'), params))
  },
  searchLogs: (project: string, env: string, name: string, q: LogSearchQuery) =>
    call<LogSearch>('GET', withQuery(svc(project, env, name, '/logs/search'), logSearchParams(q))),
  imageScans: () => call<S['ImageScansView']>('GET', '/api/v1/image-scans'),
  setImageScans: (s: ScanSettings) => call<ScanSettings>('PUT', '/api/v1/image-scans', s),
  // deploy 0 is the version that runs.
  imageScan: (project: string, env: string, name: string, deploy = 0) =>
    call<S['ImageScanView']>('GET', withQuery(svc(project, env, name, '/scan'), new URLSearchParams(deploy ? { deploy: String(deploy) } : {}))),
  startImageScan: (project: string, env: string, name: string) => call<S['ImageScanView']>('POST', svc(project, env, name, '/scan')),
  acceptHoles: (project: string, env: string, name: string, req: { holes: string[]; accept: boolean; deploy?: number }) =>
    call<S['ImageScanView']>('POST', svc(project, env, name, '/scan/accept'), req),
  logSettings: () => call<LogSettings>('GET', '/api/v1/log-settings'),
  setLogSettings: (s: { retention_days?: number; max_mb?: number; http_logs?: boolean }) => call<LogSettings>('PATCH', '/api/v1/log-settings', s),
  logDrains: () => call<{ drains: LogDrain[] }>('GET', '/api/v1/log-drains').then((r) => r.drains),
  addLogDrain: (d: LogDrainInput) => call<LogDrain>('POST', '/api/v1/log-drains', d),
  deleteLogDrain: (id: string) => call<void>('DELETE', `/api/v1/log-drains/${encodeURIComponent(id)}`),
  testLogDrain: (id: string) =>
    call<{ servers: { server: string; error?: string }[] }>('POST', `/api/v1/log-drains/${encodeURIComponent(id)}/test`).then((r) => r.servers),
  serviceMetrics: (project: string, env: string, name: string, range: MetricsRange) =>
    call<Metrics>('GET', withQuery(svc(project, env, name, '/metrics'), new URLSearchParams({ range }))),
  serviceTraffic: (project: string, env: string, name: string, range: MetricsRange) =>
    call<Traffic>('GET', withQuery(svc(project, env, name, '/traffic'), new URLSearchParams({ range }))),
  trafficPages: (project: string, env: string, name: string, range: MetricsRange) =>
    call<TrafficPages>('GET', withQuery(svc(project, env, name, '/traffic/pages'), new URLSearchParams({ range }))),
  envLinks: (project: string, env: string, range: MetricsRange) =>
    call<EnvLinks>('GET', `${proj(project)}/traffic/between?${new URLSearchParams({ environment: env, range })}`),
  envTraffic: (project: string, env: string, range: MetricsRange) =>
    call<EnvTraffic>('GET', `${proj(project)}/traffic?${new URLSearchParams({ environment: env, range })}`),
  envLogs: (project: string, env: string, q: { services?: string[]; q?: string; lines?: number; after?: Record<string, string> }) => {
    const p = new URLSearchParams({ environment: env, lines: String(q.lines ?? 100) })
    if (q.q) p.set('q', q.q)
    for (const s of q.services ?? []) p.append('service', s)
    for (const [s, at] of Object.entries(q.after ?? {})) p.append('after', `${s}@${at}`)
    return call<EnvLogs>('GET', `${proj(project)}/logs?${p}`)
  },
  searchEnvLogs: (project: string, env: string, q: LogSearchQuery, services: string[] = []) => {
    const p = logSearchParams(q)
    p.set('environment', env)
    for (const s of services) p.append('service', s)
    return call<LogSearch>('GET', `${proj(project)}/logs/search?${p}`)
  },
  traces: (project: string, env: string, { services = [], ...q }: TraceQuery) => {
    const p = new URLSearchParams({ environment: env })
    for (const s of services) p.append('service', s)
    for (const [k, v] of Object.entries(q)) if (v) p.set(k, String(v))
    return call<TraceList>('GET', `${proj(project)}/traces?${p}`)
  },
  trace: (project: string, env: string, id: string, at?: string) => {
    const p = new URLSearchParams({ environment: env })
    if (at) p.set('at', at)
    return call<FollowedRequest>('GET', `${proj(project)}/traces/${encodeURIComponent(id)}?${p}`)
  },
  logCounts: (project: string, env: string, name: string, q: LogSearchQuery) =>
    call<LogCounts>('GET', withQuery(svc(project, env, name, '/logs/counts'), logSearchParams(q))),
  envLogCounts: (project: string, env: string, q: LogSearchQuery, services: string[] = []) => {
    const p = logSearchParams(q)
    p.set('environment', env)
    for (const s of services) p.append('service', s)
    return call<LogCounts>('GET', `${proj(project)}/logs/counts?${p}`)
  },
  envMetrics: (project: string, env: string, range: MetricsRange) =>
    call<EnvMetrics>('GET', `${proj(project)}/metrics?${new URLSearchParams({ environment: env, range })}`),
  timeline: (project: string, q: TimelineQuery = {}) => {
    const p = new URLSearchParams()
    for (const [k, v] of Object.entries(q)) if (v !== undefined && v !== '') p.set(k, String(v))
    return call<TimelinePage>('GET', withQuery(`${proj(project)}/timeline`, p))
  },
  nodeTimeline: (id: string, range: MetricsRange) =>
    call<TimelinePage>('GET', `/api/v1/nodes/${encodeURIComponent(id)}/timeline?range=${range}`).then((r) => r.events),
  nodeMetrics: (id: string, range: MetricsRange) =>
    call<Metrics>('GET', `/api/v1/nodes/${encodeURIComponent(id)}/metrics?range=${range}`),
  alerts: (firing = false) => call<{ alerts: Alert[] }>('GET', `/api/v1/alerts${firing ? '?firing=1' : ''}`).then((r) => r.alerts),
  overview: () => call<Overview>('GET', '/api/v1/overview'),
  allDeploys: (q: RecordQuery) => call<{ deploys: DeployRecord[]; next?: string }>('GET', withQuery('/api/v1/deploys', new URLSearchParams(filled(q)))),
  allBackups: (q: RecordQuery) => call<{ backups: BackupRecord[]; next?: string }>('GET', withQuery('/api/v1/backups', new URLSearchParams(filled(q)))),
  newestBackups: () => call<{ backups: BackupRecord[] }>('GET', '/api/v1/backups/newest').then((r) => r.backups),
  requestsNow: () => call<{ services: RequestsNow[] }>('GET', '/api/v1/requests').then((r) => r.services),
  inbox: () => call<{ items: InboxItem[]; unread: number }>('GET', '/api/v1/inbox'),
  readInbox: (items: string[]) => call<void>('POST', '/api/v1/inbox/read', { items }),
  alertRules: (project?: string) => call<{ rules: AlertRule[] }>('GET', alertRulesPath(project)).then((r) => r.rules),
  setAlertRule: (id: string, patch: AlertRulePatch, project?: string) =>
    call<AlertRule>('PUT', `${alertRulesPath(project)}/${encodeURIComponent(id)}`, patch),
  resetAlertRule: (id: string, project?: string) =>
    call<AlertRule>('DELETE', `${alertRulesPath(project)}/${encodeURIComponent(id)}`),
  alertChannels: () => call<{ channels: AlertChannel[] }>('GET', '/api/v1/alert-channels').then((r) => r.channels),
  addAlertChannel: (req: {
    kind: AlertChannel['kind']; name: string; url?: string; recipients?: string[]; bot_token?: string; chat_id?: string; token?: string; user_key?: string; rules?: string[]
  }) =>
    call<AlertChannel>('POST', '/api/v1/alert-channels', req),
  setAlertChannelRules: (id: string, rules: string[] | null) =>
    call<AlertChannel>('PUT', `/api/v1/alert-channels/${encodeURIComponent(id)}/rules`, { rules }),
  smtp: () => call<SMTPSettings>('GET', '/api/v1/smtp'),
  setSMTP: (s: { host: string; port?: number; security: string; username?: string; password?: string; from: string }) =>
    call<SMTPSettings>('PUT', '/api/v1/smtp', s),
  deleteSMTP: () => call<void>('DELETE', '/api/v1/smtp'),
  testSMTP: (to: string) => call<{ sent: boolean }>('POST', '/api/v1/smtp/test', { to }),
  deleteAlertChannel: (id: string) => call<void>('DELETE', `/api/v1/alert-channels/${encodeURIComponent(id)}`),
  testAlertChannel: (id: string) => call<{ sent: boolean }>('POST', `/api/v1/alert-channels/${encodeURIComponent(id)}/test`),
  diagnoses: (project: string, env: string, name: string) =>
    call<{ diagnoses: Diagnosis[] }>('GET', svc(project, env, name, '/diagnoses')).then((r) => r.diagnoses),
  diagnosis: (project: string, env: string, name: string, n: number) =>
    call<Diagnosis>('GET', svc(project, env, name, `/diagnoses/${n}`)),
  startDiagnosis: (project: string, env: string, name: string, subject?: { subject: DiagnosisSubject; number?: number }) =>
    call<Diagnosis>('POST', svc(project, env, name, '/diagnoses'), subject ?? {}),

  stacks: (project: string, env: string) =>
    call<{ stacks: Stack[] }>('GET', withQuery(`${proj(project)}/stacks`, new URLSearchParams({ environment: env }))).then((r) => r.stacks),
  putStack: (project: string, env: string, name: string, body: { git?: StackGit; content?: string; variables?: Record<string, string> }) =>
    call<Stack>('PUT', stk(project, env, name), body),
  applyStack: (project: string, env: string, name: string) => call<Stack>('POST', stk(project, env, name, '/apply')),
  appUpdate: (project: string, env: string, name: string) => call<AppUpdate>('GET', stk(project, env, name, '/update')),
  updateApp: (project: string, env: string, name: string, revision: string, inputs: Record<string, string>) =>
    call<Stack>('POST', stk(project, env, name, '/update'), { revision, inputs }),
  deleteStack: (project: string, env: string, name: string) => call<void>('DELETE', stk(project, env, name)),
  templates: () => call<{ templates: Template[] }>('GET', '/api/v1/templates').then((r) => r.templates),
  template: (name: string, catalogue?: string) =>
    call<Template>('GET', `/api/v1/templates/${encodeURIComponent(name)}${catalogue ? `?catalogue=${encodeURIComponent(catalogue)}` : ''}`),
  // Where the logo is, for an img: its hash is in it, so browsers keep it.
  templateLogo: (t: Pick<Template, 'name' | 'logo' | 'catalogue'>) =>
    `/api/v1/templates/${encodeURIComponent(t.name)}/logo?${new URLSearchParams({ ...(t.catalogue ? { catalogue: t.catalogue } : {}), v: t.logo ?? '' })}`,
  draftTemplate: (project: string, env: string) => call<OwnTemplateDraft>('GET', `${proj(project)}/template?environment=${encodeURIComponent(env)}`),
  saveTemplate: (project: string, env: string, body: { name: string; title: string; description: string; category: string; choices: Record<string, OwnTemplateChoice> }) =>
    call<Template>('POST', `${proj(project)}/template?environment=${encodeURIComponent(env)}`, body),
  removeTemplate: (name: string) => call<void>('DELETE', `/api/v1/own-templates/${encodeURIComponent(name)}`),
  deployTemplate: (project: string, env: string, name: string, body: { stack?: string; inputs: Record<string, string> }, catalogue?: string) =>
    call<TemplateDeploy>('POST', `${proj(project)}/templates/${encodeURIComponent(name)}${catalogue ? `?catalogue=${encodeURIComponent(catalogue)}` : ''}`,
      { environment: env, ...body }),
  catalogues: () => call<{ catalogues: TemplateCatalogue[] }>('GET', '/api/v1/template-catalogues').then((r) => r.catalogues),
  addCatalogue: (body: { id: string; title: string; url: string; token?: string }) => call<TemplateCatalogue>('POST', '/api/v1/template-catalogues', body),
  updateCatalogue: (id: string, body: { title?: string; url?: string; token?: string; clear_token?: boolean; enabled?: boolean }) =>
    call<TemplateCatalogue>('PUT', `/api/v1/template-catalogues/${encodeURIComponent(id)}`, body),
  removeCatalogue: (id: string) => call<void>('DELETE', `/api/v1/template-catalogues/${encodeURIComponent(id)}`),
  refreshCatalogues: (id?: string) =>
    call<{ catalogues: TemplateCatalogue[] }>('POST', `/api/v1/template-catalogues/refresh${id ? `?id=${encodeURIComponent(id)}` : ''}`).then((r) => r.catalogues),
  exportManifest: (project: string, env: string) =>
    call<{ content: string }>('GET', withQuery(`${proj(project)}/manifest`, new URLSearchParams({ environment: env }))).then((r) => r.content),
  eject: (project: string, env: string, withSecrets: boolean) =>
    call<Ejected>('POST', `${proj(project)}/eject`, { environment: env, with_secrets: withSecrets }),

  setPreviews: (project: string, settings: PreviewSettings) => call<Project>('PUT', `${proj(project)}/previews`, settings),
  changePreviews: (project: string, settings: Partial<PreviewSettings>) => call<Project>('PATCH', `${proj(project)}/previews`, settings),
  disablePreviews: (project: string) => call<Project>('DELETE', `${proj(project)}/previews`),
  // createPreview makes a preview of a branch or an image, or brings the one
  // there is up to date and starts its time over.
  createPreview: (project: string, of: PreviewOf) => call<PreviewMade>('POST', `${proj(project)}/previews`, of),
  branches: (project: string, env: string, name: string) =>
    call<BranchList>('GET', svc(project, env, name, '/branches')),
  removePreview: (project: string, env: string) =>
    call<void>('DELETE', `${proj(project)}/previews/${encodeURIComponent(env)}`),

  upgrade: () => call<UpgradeInfo>('GET', '/api/v1/upgrade'),
  startUpgrade: (version?: string) => call<UpgradeStatus>('POST', '/api/v1/upgrade', version ? { version } : {}),
  upgradeServers: () => call<UpgradeStatus>('POST', '/api/v1/upgrade/servers'),

  controlPlaneBackup: () => call<ControlPlaneBackup>('GET', '/api/v1/control-plane-backup'),
  newRecoveryKey: () => call<{ recovery_key: string }>('POST', '/api/v1/control-plane-backup/key'),
  disableControlPlaneBackup: () => call<void>('DELETE', '/api/v1/control-plane-backup/key'),
  runControlPlaneBackup: () => call<void>('POST', '/api/v1/control-plane-backup/run'),

  audit: (f: AuditFilter) => call<{ entries: AuditEntry[]; next?: number }>('GET', withQuery('/api/v1/audit', auditQuery(f))),
  verifyAudit: () => call<AuditCheck>('GET', '/api/v1/audit/verify'),
  auditRetention: () => call<{ retention_days: number }>('GET', '/api/v1/audit/settings').then((r) => r.retention_days),
  setAuditRetention: (days: number) => call<void>('PUT', '/api/v1/audit/settings', { retention_days: days }),

  uptimeChecks: () => call<{ checks: UptimeCheck[] }>('GET', '/api/v1/uptime/checks').then((r) => r.checks),
  uptimeCheck: (project: string, id: number) => call<UptimeCheck>('GET', `${proj(project)}/uptime/checks/${id}`),
  addUptimeCheck: (project: string, c: UptimeCheckInput) => call<UptimeCheck>('POST', `${proj(project)}/uptime/checks`, c),
  updateUptimeCheck: (project: string, id: number, c: UptimeCheckInput) => call<UptimeCheck>('PATCH', `${proj(project)}/uptime/checks/${id}`, c),
  removeUptimeCheck: (project: string, id: number) => call<void>('DELETE', `${proj(project)}/uptime/checks/${id}`),
  probes: () => call<{ probes: Probe[] }>('GET', '/api/v1/uptime/probes').then((r) => r.probes),
  createProbe: (name: string) => call<Probe & { token: string }>('POST', '/api/v1/uptime/probes', { name }),
  removeProbe: (id: string) => call<void>('DELETE', `/api/v1/uptime/probes/${encodeURIComponent(id)}`),
  statusPages: () => call<{ pages: StatusPage[] }>('GET', '/api/v1/status-pages').then((r) => r.pages),
  addStatusPage: (p: StatusPageInput) => call<StatusPage>('POST', '/api/v1/status-pages', p),
  updateStatusPage: (id: number, p: Partial<StatusPageInput>) => call<StatusPage>('PATCH', `/api/v1/status-pages/${id}`, p),
  removeStatusPage: (id: number) => call<void>('DELETE', `/api/v1/status-pages/${id}`),
  incidents: () => call<{ incidents: Incident[] }>('GET', '/api/v1/incidents').then((r) => r.incidents),
  openIncident: (pageID: number, i: { title: string; impact: Incident['impact']; status: IncidentStatus; message: string }) =>
    call<Incident>('POST', `/api/v1/status-pages/${pageID}/incidents`, i),
  updateIncident: (id: number, u: { status: IncidentStatus; message: string }) => call<Incident>('POST', `/api/v1/incidents/${id}/updates`, u),
}
