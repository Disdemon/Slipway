import assert from 'node:assert/strict'
import { test } from 'node:test'
import { pastedEnv } from '../src/dotenv.ts'
import { addLines, changeOf, formOf, harmless, looksSecret, newRow, paste, type Form } from '../src/variables.ts'

const lines = pastedEnv('# shop\nSTRIPE_KEY=sk_live_123\nexport MAIL_FROM="shop@example.com"\nDEBUG=false\r\nDEBUG=true\n')
const typing = (f: Form, secret = false): Form => ({ ...f, next: f.next + 1, rows: [...f.rows, newRow(f.next, { secret })] })

test('a pasted .env is its variables, and a name is a name', () => {
  assert.deepEqual(lines, [{ key: 'STRIPE_KEY', value: 'sk_live_123' }, { key: 'MAIL_FROM', value: 'shop@example.com' }, { key: 'DEBUG', value: 'true' }])
  assert.deepEqual(pastedEnv('PORT=3000'), [{ key: 'PORT', value: '3000' }])
  for (const text of ['STRIPE_KEY', 'two words', 'https://example.com/?a=b', '', '=x', 'A\nB']) assert.deepEqual(pastedEnv(text), [], text)
})

test('pasting fills the row it is in and adds the rest below it', () => {
  const f = paste(typing(formOf({ env: { A: '1' }, secrets: ['OLD'], scopes: {} })), 2, lines)
  assert.deepEqual(f.rows.map((r) => [r.id, r.key, r.secret]), [[0, 'A', false], [1, 'OLD', true], [2, 'STRIPE_KEY', true], [3, 'MAIL_FROM', false], [4, 'DEBUG', false]])
  assert.equal(f.next, 5)
  assert.deepEqual(changeOf(f).change, { change_env: { MAIL_FROM: 'shop@example.com', DEBUG: 'true' }, secrets: { STRIPE_KEY: 'sk_live_123' } })
})

test('pasting gives the variables that are there their new value', () => {
  const f = paste(typing(formOf({ env: { DEBUG: 'false' }, secrets: ['STRIPE_KEY'], scopes: {} })), 2, lines)
  assert.deepEqual(f.rows.map((r) => r.key), ['DEBUG', 'STRIPE_KEY', 'MAIL_FROM'])
  assert.deepEqual(changeOf(f).change, { change_env: { DEBUG: 'true', MAIL_FROM: 'shop@example.com' }, secrets: { STRIPE_KEY: 'sk_live_123' } })
})

test('all that is pasted into a secret is secret', () => {
  const f = paste(typing(formOf({ env: {}, secrets: [], scopes: {} }), true), 0, lines)
  assert.ok(f.rows.every((r) => r.secret))
})

test('a list takes pasted lines once each, in place of empty ones', () => {
  assert.deepEqual(addLines([{ key: '', value: '' }, { key: 'DEBUG', value: 'no' }], lines.slice(1)), [{ key: 'DEBUG', value: 'true' }, { key: 'MAIL_FROM', value: 'shop@example.com' }])
})

test('names of credentials are secrets, references are not', () => {
  assert.ok(looksSecret('STRIPE_KEY') && looksSecret('db_password') && !looksSecret('NEXT_PUBLIC_KEY') && !looksSecret('KEYBOARD'))
  assert.ok(harmless('${{shop-db.DATABASE_URL}}') && harmless('http://${{api.DOKFORGE_PRIVATE_HOST}}:4000') && !harmless('sk_live'))
})
