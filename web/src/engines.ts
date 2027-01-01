import type { BackupSchedule, Engine } from './api'

// What there is to know about the databases DokForge runs: see
// docs/adr/0012-databases.md.

export const engines: { id: Engine; label: string; blurb: string; version: string; name: string }[] = [
  { id: 'postgres', label: 'PostgreSQL', blurb: 'The default for most apps', version: '17', name: 'postgres' },
  { id: 'mysql', label: 'MySQL', blurb: 'For apps that expect MySQL', version: '8.4', name: 'mysql' },
  { id: 'mariadb', label: 'MariaDB', blurb: 'The open MySQL, for WordPress and PHP apps', version: '11.8', name: 'mariadb' },
  { id: 'mongodb', label: 'MongoDB', blurb: 'Documents; transactions work', version: '8.0', name: 'mongo' },
  { id: 'redis', label: 'Redis', blurb: 'Cache, queues and sessions', version: '7.4', name: 'redis' },
  { id: 'garage', label: 'File storage', blurb: 'Uploads and pictures, S3-compatible', version: '2.6.0', name: 'files' },
]

export const schedules: { id: BackupSchedule; label: string }[] = [
  { id: '', label: 'Only when asked' },
  { id: 'hourly', label: 'Every hour' },
  { id: 'daily', label: 'Every day' },
  { id: 'weekly', label: 'Every week' },
]

// urlVar is the variable other services connect with.
export const urlVar = (e?: Engine) => (e === 'redis' ? 'REDIS_URL' : e === 'mongodb' ? 'MONGO_URL' : e === 'garage' ? 'AWS_ENDPOINT_URL_S3' : 'DATABASE_URL')

// connectVars are all the variables other services connect with: a database's
// address has everything in it, and S3 libraries read these by themselves.
export const connectVars = (e?: Engine) => (e === 'garage' ? ['AWS_ENDPOINT_URL_S3', 'AWS_ACCESS_KEY_ID', 'AWS_SECRET_ACCESS_KEY', 'AWS_REGION', 'S3_BUCKET'] : [urlVar(e)])

// whatOf names an engine in a sentence.
export const whatOf = (e: Engine) => (e === 'garage' ? 'file storage' : `${engines.find((x) => x.id === e)?.label ?? e} database`)

// drillNouns names what a drill counts in each engine.
export const drillNouns: Record<Engine, [string, string]> = {
  postgres: ['tables', 'rows'], mysql: ['tables', 'rows'], mariadb: ['tables', 'rows'],
  mongodb: ['collections', 'documents'], redis: ['databases', 'keys'], garage: ['buckets', 'files'],
}
