import assert from 'node:assert/strict'
import { test } from 'node:test'
import { fetched, pauseOf, untilBack } from '../src/back.ts'

// The two that it listens to, as plain event targets.
Object.assign(globalThis, { window: new EventTarget(), document: Object.assign(new EventTarget(), { visibilityState: 'visible' }) })

const settle = async () => { for (let i = 0; i < 5; i++) await Promise.resolve() }

test('the pauses grow, up to fifteen seconds', () => {
  assert.deepEqual([0, 1, 2, 3, 4, 50].map(pauseOf), [1000, 2000, 4000, 8000, 15000, 15000])
})

test('it asks until it is back, and then no more', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  let asked = 0
  const answers = [Promise.reject(new Error('down')), Promise.resolve(false), Promise.resolve(true)]
  answers[0].catch(() => {})
  untilBack(() => answers[asked++])
  t.mock.timers.tick(999)
  assert.equal(asked, 0)
  for (const [ms, want] of [[1, 1], [1999, 1], [1, 2], [4000, 3], [60_000, 3]]) {
    t.mock.timers.tick(ms)
    await settle()
    assert.equal(asked, want, `after ${ms} more`)
  }
  window.dispatchEvent(new Event('online'))
  assert.equal(asked, 3)
})

test('the network coming back is a reason to ask at once', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  let asked = 0
  const wait = untilBack(async () => { asked++; return false })
  window.dispatchEvent(new Event('online'))
  await settle()
  assert.equal(asked, 1)
  wait.stop()
  t.mock.timers.tick(60_000)
  assert.equal(asked, 1)
})

test('a file of the dashboard is waited for while slipd is away', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  let up = false
  let renewed = 0
  const page = fetched(async () => { if (!up) throw new Error('502'); return 'page' }, async () => up, () => { renewed++; return true })
  await settle()
  t.mock.timers.tick(1000)
  await settle()
  up = true
  t.mock.timers.tick(2000)
  assert.equal(await page, 'page')
  assert.equal(renewed, 0)
})

test('a file that an upgrade took away loads the dashboard again, once', async () => {
  let renewed = 0
  const page = fetched(async () => { throw new Error('404') }, async () => true, () => { renewed++; return false })
  await assert.rejects(page, /404/)
  assert.equal(renewed, 1)
})
