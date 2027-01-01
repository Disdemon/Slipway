import assert from 'node:assert/strict'
import { test } from 'node:test'
import { changed } from '../src/changed.ts'
import { changeOf, formOf, fromText, merge, newRow, unsaved, type Form, type Row, type Saved } from '../src/variables.ts'

const saved = (env: Record<string, string>, secrets: string[] = [], scopes: Saved['scopes'] = {}): Saved => ({ env, secrets, scopes })
const edit = (f: Form, key: string, patch: Partial<Row>): Form => ({ ...f, rows: f.rows.map((r) => (r.key === key ? { ...r, ...patch } : r)) })
const add = (f: Form, r: Partial<Row>): Form => ({ ...f, next: f.next + 1, rows: [...f.rows, newRow(f.next, r)] })
const keys = (f: Form) => f.rows.map((r) => r.key)

test('only what was typed is sent', () => {
  const f = formOf(saved({ A: '1', B: '2', OLD: 'x' }, ['KEY']))
  assert.deepEqual(changeOf(f), { change: {}, names: [] })
  const g = add(edit(edit(f, 'A', { value: '9' }), 'OLD', { removed: true }), { key: 'NEW', value: 'n' })
  assert.deepEqual(changeOf(g).change, { change_env: { A: '9', NEW: 'n', OLD: null } })
  assert.deepEqual(changeOf(edit(f, 'A', { key: 'C' })).change, { change_env: { C: '1', A: null } })
})

test('a variable becomes a secret, and a secret is replaced or removed', () => {
  const f = formOf(saved({ A: '1' }, ['KEY', 'GONE']))
  assert.deepEqual(changeOf(edit(f, 'A', { secret: true })).change, { change_env: { A: null }, secrets: { A: '1' } })
  assert.deepEqual(changeOf(edit(edit(f, 'KEY', { replace: true, value: 'n' }), 'GONE', { removed: true })).change, { secrets: { KEY: 'n', GONE: null } })
  // The secret goes, and a plain variable takes its name.
  assert.deepEqual(changeOf(add(edit(f, 'KEY', { removed: true }), { key: 'KEY', value: 'p' })).change, { change_env: { KEY: 'p' }, secrets: { KEY: null } })
  // ... or a new secret does.
  assert.deepEqual(changeOf(add(edit(f, 'KEY', { removed: true }), { key: 'KEY', value: 's', secret: true })).change, { secrets: { KEY: 's' } })
})

test('who builds get is sent only when it changed', () => {
  const f = formOf(saved({ A: '1' }, [], { A: 'build' }))
  assert.deepEqual(changeOf(edit(f, 'A', { scope: 'build' })).names, [])
  assert.deepEqual(changeOf(edit(f, 'A', { scope: 'runtime' })).change, { build: { A: 'runtime' } })
})

test('a deploy by somebody else leaves what is typed', () => {
  const f = add(edit(formOf(saved({ A: '1', B: '2' }, ['KEY'])), 'A', { value: 'mine' }), { key: 'NEW', value: 'n' })
  const { form, clashes } = merge(f, saved({ A: '1', B: '3', C: 'theirs' }, ['KEY', 'THEIRS']))
  assert.deepEqual(clashes, [])
  assert.deepEqual(keys(form), ['A', 'B', 'C', 'KEY', 'NEW', 'THEIRS'])
  assert.equal(form.rows[1].value, '3')
  assert.deepEqual(changeOf(form).change, { change_env: { A: 'mine', NEW: 'n' } })
  assert.equal(new Set(form.rows.map((r) => r.id)).size, form.rows.length)
})

test('what both changed is said', () => {
  const f = edit(edit(formOf(saved({ A: '1', B: '2', C: '3' })), 'A', { value: 'mine' }), 'B', { value: 'mine too' })
  const { form, clashes } = merge(f, saved({ A: 'theirs', C: '3' }))
  assert.deepEqual(clashes, ['A', 'B'])
  assert.deepEqual(changeOf(form).change, { change_env: { A: 'mine', B: 'mine too' } })
})

test('what somebody else removed goes, unless it was being changed', () => {
  const f = edit(formOf(saved({ A: '1', B: '2' }, ['KEY'])), 'B', { removed: true })
  const { form, clashes } = merge(f, saved({}))
  assert.deepEqual([form.rows, clashes, changeOf(form).names], [[], [], []])
})

test('the same variable added twice is there once', () => {
  const f = add(formOf(saved({})), { key: 'A', value: '1' })
  assert.deepEqual(changeOf(merge(f, saved({ A: '1' })).form).names, [])
  const other = merge(f, saved({ A: '2' }))
  assert.deepEqual([keys(other.form), other.clashes, changeOf(other.form).change], [['A'], ['A'], { change_env: { A: '1' } }])
  const secret = merge(f, saved({}, ['A']))
  assert.deepEqual([keys(secret.form), secret.clashes, changeOf(secret.form).change], [['A'], ['A'], { change_env: { A: '1' }, secrets: { A: null } }])
})

test('after saving, the form is what was saved', () => {
  const f = formOf(saved({ A: '9' }))
  const { form, clashes } = merge(f, saved({ A: '9' }))
  assert.deepEqual([form.rows, clashes], [f.rows, []])
  assert.ok(form.rows.every((r) => !unsaved(r, form.saved)))
})

test('the raw editor changes the lines that were changed', () => {
  const f = formOf(saved({ A: '1', KEY: 'two\r\nlines', GONE: 'x' }, ['S'], { A: 'build' }))
  const g = fromText(f, [{ key: 'KEY', value: 'two\nlines' }, { key: 'A', value: '2' }, { key: 'N', value: '3' }])
  assert.deepEqual(changeOf(g), { change: { change_env: { A: '2', N: '3', GONE: null } }, names: ['A', 'N', 'GONE'] })
})

test('a form sends the fields that changed', () => {
  assert.deepEqual(changed({ a: 1, b: [1, 2], c: { x: 1, y: 2 }, d: '' }, { a: 1, b: [1], c: { y: 2, x: 1 }, d: 'n' }), { b: [1], d: 'n' })
  assert.deepEqual(changed<{ a?: number }>({ a: 1 }, { a: undefined }), { a: undefined })
})

test('what both changed to the same is saved already', () => {
  const f = edit(formOf(saved({ A: '1' })), 'A', { value: '2' })
  const { form, clashes } = merge(f, saved({ A: '2' }))
  assert.deepEqual(clashes, [])
  assert.deepEqual(changeOf(form), { change: {}, names: [] })
})
