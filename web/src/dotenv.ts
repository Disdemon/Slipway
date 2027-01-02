// Variables as the lines of a .env file, read and written so that every value
// comes back as it was: also one of several lines, such as a private key.

export type EnvLine = { key: string; value: string }

// readEnv reads KEY=value lines. A value in quotes may go on over several
// lines; comments are left out. line is the first line of each, for a message.
export function readEnv(text: string): (EnvLine & { line: string })[] {
  const out: (EnvLine & { line: string })[] = []
  let rest = text.replace(/\r\n?/g, '\n')
  while (rest) {
    const end = rest.indexOf('\n')
    const line = end < 0 ? rest : rest.slice(0, end)
    const after = end < 0 ? '' : rest.slice(end + 1)
    const t = line.trim().replace(/^export\s+/, '')
    if (!t || t.startsWith('#')) {
      rest = after
      continue
    }
    const i = t.indexOf('=')
    const key = (i < 0 ? t : t.slice(0, i)).trim()
    const value = i < 0 ? '' : t.slice(i + 1).trim()
    const quoted = /^["']/.test(value) ? readQuoted(rest.slice(rest.indexOf(value, rest.indexOf('=')))) : undefined
    out.push({ key, value: quoted?.value ?? unquote(value), line: t })
    rest = quoted ? quoted.rest : after
  }
  return out
}

// pastedEnv is the variables in a text that somebody pasted where a name goes,
// and nothing if it is a name or anything else. The last one of a name counts.
export function pastedEnv(text: string): EnvLine[] {
  const out = new Map<string, string>()
  for (const { key, value, line } of readEnv(text)) if (/^[A-Za-z_][\w.-]*$/.test(key) && line.includes('=')) out.set(key, value)
  return [...out].map(([key, value]) => ({ key, value }))
}

// readQuoted reads a value up to the quote that ends it, if nothing but a
// comment comes after that on its line. In double quotes \" is a quote; any
// other backslash is only itself, as in C:\new.
function readQuoted(text: string): { value: string; rest: string } | undefined {
  const q = text[0]
  let value = ''
  for (let i = 1; i < text.length; i++) {
    if (text[i] === q) {
      const tail = /^[^\S\n]*(?:#[^\n]*)?(?:\n|$)/.exec(text.slice(i + 1))
      return tail ? { value, rest: text.slice(i + 1 + tail[0].length) } : undefined
    }
    if (q === '"' && text[i] === '\\') {
      let n = 1
      while (text[i + n] === '\\') n++
      // Backslashes before a quote stand for half as many.
      if (text[i + n] === '"') {
        value += '\\'.repeat(n >> 1) + (n % 2 ? '"' : '')
        i += n - 1 + (n % 2)
      } else {
        value += '\\'.repeat(n)
        i += n - 1
      }
    } else value += text[i]
  }
}

// unquote takes the quotes around a value of one line off, or the comment
// after it.
function unquote(v: string): string {
  if (v.length > 1 && /^(["']).*\1$/.test(v)) return v.slice(1, -1)
  const i = v.search(/\s#/)
  return i < 0 ? v : v.slice(0, i).trim()
}

// writeEnv writes what readEnv reads, in quotes only where it must.
export const writeEnv = (list: EnvLine[]) => list.map(writeLine).join('\n')

function writeLine({ key, value }: EnvLine): string {
  const v = value.replace(/\r\n?/g, '\n')
  const same = (line: string) => {
    const back = readEnv(line)
    return back.length === 1 && back[0].key === key && back[0].value === v
  }
  const plain = `${key}=${v}`
  if (!/^["']/.test(v) && same(plain)) return plain
  for (const q of ['"', "'"]) {
    const line = `${key}=${q}${v}${q}`
    if (!v.includes(q) && !v.endsWith('\\') && same(line)) return line
  }
  return `${key}="${v.replace(/(\\*)("|$)/g, (_, b: string, end: string) => b + b + (end && '\\"'))}"`
}
