import assert from 'node:assert/strict'
import { test } from 'node:test'
import { matches, plainLog, step } from '../src/buildlog.ts'
import { gitPages, wellKnown } from '../src/githost.ts'

test('finds words in a log, whatever their case and signs', () => {
  const log = '#4 RUN npm ci\nERROR: failed\n#5 error (a.b*c)\n'
  assert.deepEqual(matches(log, 'error').map(([a, b]) => log.slice(a, b)), ['ERROR', 'error'])
  assert.deepEqual(matches(log, '(a.b*c)').map(([a, b]) => log.slice(a, b)), ['(a.b*c)'])
  assert.deepEqual(matches(log, '  '), [])
  assert.deepEqual(matches(log, 'nothing'), [])
  // A letter that gets longer in lower case does not move what comes after it.
  const odd = 'İİİ error'
  assert.deepEqual(matches(odd, 'error').map(([a, b]) => odd.slice(a, b)), ['error'])
  assert.equal(matches('a'.repeat(5000), 'a').length, 1000)
})

test('goes from match to match and round again', () => {
  assert.deepEqual([step(0, 1, 3), step(2, 1, 3), step(0, -1, 3), step(0, 1, 0)], [1, 0, 2, 0])
})

test('a log without its colours', () => assert.equal(plainLog('\u001b[32mok\u001b[0m done'), 'ok done'))

test('links to a commit on the site of its repository', () => {
  const pages = (repository: string, connected?: Parameters<typeof gitPages>[1]) => {
    const p = gitPages(repository, connected)
    return p && [p.commit('b'), p.compare('a', 'b')]
  }
  assert.deepEqual(pages('https://github.com/acme/shop.git'), ['https://github.com/acme/shop/commit/b', 'https://github.com/acme/shop/compare/a...b'])
  assert.deepEqual(pages('git@gitlab.com:acme/team/shop.git'), ['https://gitlab.com/acme/team/shop/-/commit/b', 'https://gitlab.com/acme/team/shop/-/compare/a...b'])
  assert.deepEqual(pages('https://bitbucket.org/acme/shop/'), ['https://bitbucket.org/acme/shop/commits/b', 'https://bitbucket.org/acme/shop/branches/compare/b..a'])
  const own = [{ provider: 'gitea' as const, base_url: 'https://git.example.com:3000' }]
  assert.deepEqual(pages('https://me:secret@git.example.com:3000/acme/shop', own), ['https://git.example.com:3000/acme/shop/commit/b', 'https://git.example.com:3000/acme/shop/compare/a...b'])
  for (const bad of ['https://git.example.com/acme/shop', 'https://github.com/acme', 'not an address', 'javascript:alert(1)', '']) assert.equal(pages(bad), undefined, bad)
  assert.ok(wellKnown('https://codeberg.org/a/b') && !wellKnown('https://git.example.com/a/b'))
})
