// readEnv reads KEY=value lines, as a .env file has them, without comments.
export function readEnv(text: string): { key: string; value: string }[] {
  const out: { key: string; value: string }[] = []
  for (const line of text.split('\n')) {
    const t = line.trim().replace(/^export\s+/, '')
    if (!t || t.startsWith('#')) continue
    const i = t.indexOf('=')
    const value = i < 0 ? '' : t.slice(i + 1).trim()
    out.push({ key: (i < 0 ? t : t.slice(0, i)).trim(), value: /^(["']).*\1$/.test(value) ? value.slice(1, -1) : value })
  }
  return out
}
