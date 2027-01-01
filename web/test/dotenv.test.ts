import assert from 'node:assert/strict'
import { test } from 'node:test'
import { readEnv, writeEnv } from '../src/dotenv.ts'

const read = (text: string) => readEnv(text).map(({ key, value }) => ({ key, value }))

const value = (text: string) => {
  const list = read(text)
  assert.equal(list.length, 1, text)
  return list[0].value
}

test('reads what people paste', () => {
  assert.deepEqual(read('# a comment\n\nexport A=1\r\n B = two words \nC\n'), [
    { key: 'A', value: '1' }, { key: 'B', value: 'two words' }, { key: 'C', value: '' }])
  assert.equal(value('A="x y" # why'), 'x y')
  assert.equal(value('A=x # why'), 'x')
  assert.equal(value('A=#fff'), '#fff')
  assert.equal(value('A=https://x.test/#top'), 'https://x.test/#top')
  assert.equal(value(`A='it is "so"'`), 'it is "so"')
  assert.equal(value('A="say \\"hi\\""'), 'say "hi"')
  assert.equal(value('A="C:\\new\\\\x"'), 'C:\\new\\\\x')
  assert.equal(value('A={"a":"b"}'), '{"a":"b"}')
  assert.equal(value('A="{"a":"b"}"'), '{"a":"b"}')
})

test('a key of several lines stays one value', () => {
  const pem = '-----BEGIN KEY-----\n# not a comment\nMIIE=\n\n-----END KEY-----\n'
  assert.deepEqual(read(`A="${pem}"\nB=2`), [{ key: 'A', value: pem }, { key: 'B', value: '2' }])
})

test('a quote that nothing ends takes only its own line', () => {
  assert.deepEqual(read('A="half\nB=2'), [{ key: 'A', value: '"half' }, { key: 'B', value: '2' }])
  assert.deepEqual(read('A="run" --fast\nB="2"'), [{ key: 'A', value: '"run" --fast' }, { key: 'B', value: '2' }])
  assert.deepEqual(read('A="C:\\dir\\"\nB="2"'), [{ key: 'A', value: 'C:\\dir\\' }, { key: 'B', value: '2' }])
})

test('plain values are written plain', () => {
  assert.equal(writeEnv([{ key: 'A', value: '1' }, { key: 'B', value: '${{db.URL}}?x=1' }]), 'A=1\nB=${{db.URL}}?x=1')
})

test('every value comes back as it was', () => {
  const parts = ['', ' ', 'a', '"', "'", '\\', '\n', '#', ' #', '=', '\t', '$', 'n', '`']
  const all: { key: string; value: string }[] = []
  for (const a of parts) for (const b of parts) for (const c of parts) for (const d of parts) all.push({ key: `K${all.length}`, value: a + b + c + d })
  for (const one of all) assert.deepEqual(read(writeEnv([one])), [one], JSON.stringify(one.value))
  assert.deepEqual(read(writeEnv(all)), all)
})

test('says how a variable was written, for a message about it', () => {
  assert.deepEqual(readEnv('# a comment\nA="one\ntwo"\nB=2').map(({ key, line }) => [key, line]), [['A', 'A="one'], ['B', 'B=2']])
})
