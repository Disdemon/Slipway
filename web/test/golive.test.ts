import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { Deploy, Service } from '../src/api.ts'
import { justLive } from '../src/golive.ts'

const now = Date.parse('2030-01-02T00:00:00Z')
const at = (number: number, status: string, finished_at = '2030-01-01T23:00:00Z') => ({ number, status, created_at: finished_at, finished_at }) as Deploy
const app = (number: number, status = 'succeeded') => ({ id: 'a', deploy: { number, status } }) as Service

test('only the first deploy that worked is news, and for a day', () => {
  assert.ok(justLive(app(1), [at(1, 'succeeded')], now))
  assert.ok(justLive(app(3), [at(3, 'succeeded'), at(2, 'failed'), at(1, 'superseded')], now))
  assert.ok(!justLive(app(2), [at(2, 'succeeded'), at(1, 'succeeded')], now))
  assert.ok(!justLive(app(2, 'pending'), [at(2, 'pending'), at(1, 'succeeded')], now))
  assert.ok(!justLive(app(1), [at(1, 'succeeded', '2029-12-31T23:00:00Z')], now))
  assert.ok(!justLive(app(1), [], now))
})
