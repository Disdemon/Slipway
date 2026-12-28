import type { Hole, HoleCounts, ImageScan, ScanSettings, Service, ServiceScan } from '../api'
import { HOUR, MIN, ago, iso, now } from './time'
import { PROD, builds, deploys, key, services } from './world'

// What the demo's scans found. The holes are real ones of packages the
// made-up apps could have.

export const scanSettings: ScanSettings & { enabled: boolean; stop_at: string } = { enabled: true, stop_at: 'critical' }
const accepted = new Map<string, Set<string>>()
export const looking = new Set<string>()
const looked = new Map<string, string>()

const hole = (id: string, severity: string, kind: string, name: string, version: string, fixed_in: string | undefined, about: string, more: Partial<Hole> = {}): Hole =>
  ({ id, severity, about, url: `https://nvd.nist.gov/vuln/detail/${id}`, packages: [{ name, version, kind, ...(fixed_in && { fixed_in }) }], ...more })
const zlib = hole('CVE-2023-45853', 'critical', 'deb', 'zlib1g', '1:1.2.13.dfsg-1', undefined, 'A very long file name in a ZIP file can make MiniZip, a part of zlib, write past the end of its memory.')
const base = [
  hole('CVE-2023-31484', 'high', 'deb', 'perl-base', '5.36.0-7', undefined, 'CPAN.pm, which installs Perl modules, does not check the certificate of the site it downloads from.'),
  hole('CVE-2011-3374', 'low', 'deb', 'apt', '2.6.1', undefined, 'apt-key does not check signing keys well enough, which can let someone in between change what is downloaded.'),
]
const tar = hole('CVE-2024-28863', 'medium', 'npm', 'tar', '6.2.0', '6.2.1', 'Unpacking an archive with very many folders inside each other can use up all memory and stop the app.')
const semver = hole('CVE-2022-25883', 'high', 'npm', 'semver', '7.5.1', '7.5.2', 'A crafted version number can keep the app busy for a very long time, when it reads one from outside.')
const found: Record<string, Hole[]> = {
  web: [
    hole('CVE-2024-21538', 'high', 'npm', 'cross-spawn', '7.0.3', '7.0.5', 'A very large, crafted text can keep the app busy until it stops answering.'),
    hole('CVE-2024-4067', 'medium', 'npm', 'micromatch', '4.0.5', '4.0.8', 'A crafted pattern can make matching file names take so long that the app hangs.'), tar,
  ],
  api: [zlib, hole('CVE-2023-44487', 'high', 'deb', 'libnghttp2-14', '1.52.0-1', '1.52.0-1+deb12u1', 'Opening and cancelling many HTTP/2 requests quickly can overload a server.', { attacked: true }), semver, base[0], tar, base[1]],
  worker: [zlib, semver, base[0], tar, base[1]],
}
const bad = hole('CVE-2025-7783', 'critical', 'npm', 'form-data', '4.0.0', '4.0.4', 'The line between the parts of a form can be guessed, so an attacker may be able to add fields to requests the app sends.')

// A new version of the staging API was stopped, and mended since.
const held = services.find((s) => s.project === 'storefront' && s.environment === 'staging' && s.name === 'api')!
const list = deploys.get(key(held))!
const good = list[1]
const at = Date.parse(list[0].created_at) - 50 * MIN
for (const d of [list[0]]) d.number += 2
const mended = builds.get(key(held))?.[0]
if (mended) mended.deploy = list[0].number
held.deploy.number = list[0].number
export const stopped = good.number + 1
list.splice(1, 0,
  { number: stopped + 1, status: 'succeeded', spec: good.spec, created_at: iso(at + 41_000), finished_at: iso(at + 52_000), changes: [], automatic: true, rollback_of: good.number, message: `deploy #${stopped} was stopped by the image scan` },
  { number: stopped, status: 'failed', scan: 'stopped', spec: { ...good.spec, image: good.spec.image.replace(/:[^:]*$/, ':9c41d07be2aa') }, created_at: iso(at), finished_at: iso(at + 40_000), changes: ['image to 9c41d07be2aa'], message: 'stopped by the image scan: 1 critical hole that has a fix (CVE-2025-7783)' },
)

const fixable = (h: Hole) => h.packages.some((p) => p.fixed_in)

export function scanOf(s: Service, deploy = 0): ImageScan | undefined {
  if (!s.spec.image) return undefined
  const mine = accepted.get(s.id)
  const app = s.git ? s.name.replace(/-.*/, '') : ''
  const holes = [...(s === held && deploy === stopped ? [bad] : []), ...(found[app] ?? [])].map((h) => {
    const ok = mine?.has(h.id)
    return { ...h, ...(ok && { accepted: true }), ...(!ok && fixable(h) && (h.severity === 'critical' ? !!scanSettings.stop_at : h.severity === 'high' && scanSettings.stop_at === 'high') && { stops: true }) }
  })
  const open = holes.filter((h) => !h.accepted)
  const n = (severity: string, fix = false) => open.filter((h) => h.severity === severity && (!fix || fixable(h))).length
  const counts: HoleCounts = { critical: n('critical'), high: n('high'), medium: n('medium'), low: n('low'), unknown: 0, critical_fixable: n('critical', true), high_fixable: n('high', true), attacked: open.filter((h) => h.attacked).length, accepted: holes.length - open.length }
  // A version is scanned just before it goes live, and those of before again each day.
  const its = deploys.get(key(s))?.find((d) => d.number === (deploy || s.deploy.number))
  const fresh = its && (deploy || Date.parse(its.created_at) > Date.now() - 3 * HOUR) ? its.finished_at ?? its.created_at : undefined
  const at = looked.get(s.id) ?? fresh ?? ago(s.environment === PROD ? 5 * HOUR : 3 * HOUR)
  return { deploy: deploy || s.deploy.number, image: its?.spec.image ?? s.spec.image, holes, counts, total: holes.length, scanned_at: at, tried_at: at, list_built_at: iso(Math.floor(Date.now() / 86_400_000) * 86_400_000 - 18 * HOUR) }
}

export const scansOf = (): ServiceScan[] => services.flatMap((s) => {
  const i = scanOf(s)
  return i ? [{ project: s.project, environment: s.environment, service: s.name, deploy: i.deploy, image: i.image, counts: i.counts, scanned_at: i.scanned_at, tried_at: i.tried_at }] : []
})

export function accept(s: Service, holes: string[], yes: boolean) {
  const mine = accepted.get(s.id) ?? new Set()
  for (const h of holes) if (yes) mine.add(h); else mine.delete(h)
  accepted.set(s.id, mine)
}
// stops are the holes that stop a new version of a service.
export const stops = (s: Service) => (scanSettings.enabled && !s.database ? scanOf(s)?.holes.filter((h) => h.stops) ?? [] : [])
export const scanned = (s: Service) => { looking.delete(s.id); looked.set(s.id, now()) }
