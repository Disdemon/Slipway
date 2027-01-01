import { useState, type ReactNode } from 'react'
import { api, type Token } from '../api'
import { useResource } from '../live'
import { Link } from '../router'
import { Button, Card, Code, Confirm, CopyButton, Empty, ErrorNote, Loading, Tabs, Time } from '../ui'

function Line({ text }: { text: string }) {
  return (
    <div className="flex items-start gap-2 rounded-lg border border-line bg-canvas py-1 pl-3 pr-1">
      <code className="min-w-0 flex-1 whitespace-pre-wrap py-1.5 font-mono text-xs text-zinc-200 [overflow-wrap:anywhere]">{text}</code>
      <CopyButton text={text} />
    </div>
  )
}

type Kind = 'claude-code' | 'claude' | 'cursor' | 'vscode' | 'other'

const kinds: { id: Kind; label: string }[] = [
  { id: 'claude-code', label: 'Claude Code' }, { id: 'claude', label: 'Claude app' }, { id: 'cursor', label: 'Cursor' }, { id: 'vscode', label: 'VS Code' }, { id: 'other', label: 'Others' },
]

// AIToolsCards are the AI tools of Settings: how to connect one, and those
// that are.
export function AIToolsCards() {
  const [kind, setKind] = useState<Kind>('claude-code')
  const [out, setOut] = useState<Token | null>(null)
  const tokens = useResource(['tokens'], api.tokens)
  const tools = tokens.data?.filter((t) => t.app)
  const at = `${window.location.origin}/mcp`
  const plain = window.location.protocol === 'http:' && !['localhost', '127.0.0.1'].includes(window.location.hostname)
  const steps: Record<Kind, ReactNode> = {
    'claude-code': <><p>Run this once in a terminal:</p><Line text={`claude mcp add --transport http dokforge ${at}`} /><p>Then type <Code>/mcp</Code> in Claude Code, choose <b className="font-medium text-zinc-200">dokforge</b> and sign in.</p></>,
    claude: <><p>On claude.ai or in the Claude app, open <b className="font-medium text-zinc-200">Settings</b>, then <b className="font-medium text-zinc-200">Connectors</b>, add a custom connector and paste this address:</p><Line text={at} /><p>Claude reaches it from the internet, so the dashboard needs a public address.</p></>,
    cursor: <><p>Add this to <Code>~/.cursor/mcp.json</Code>, then sign in from Cursor's MCP settings. If the file has <Code>mcpServers</Code> already, add only the <Code>dokforge</Code> part inside it.</p><Line text={JSON.stringify({ mcpServers: { dokforge: { url: at } } }, null, 2)} /></>,
    vscode: <><p>Run <b className="font-medium text-zinc-200">MCP: Add Server</b> from the command palette, choose HTTP and paste this address:</p><Line text={at} /></>,
    other: <><p>Any tool that speaks MCP over HTTP and can sign in works. Give it this address:</p><Line text={at} /></>,
  }
  return (
    <>
      <Card title="Connect a tool">
        <div className="h-11 overflow-hidden border-b border-line px-2"><Tabs tabs={kinds} value={kind} onChange={setKind} className="h-full overflow-x-auto whitespace-nowrap [scrollbar-width:none]" /></div>
        <div className="space-y-3 px-5 py-4 text-sm text-zinc-400">
          {steps[kind]}
          <p>Your browser opens this dashboard, and you choose what the tool may do. No key to copy.</p>
          {kind === 'other' && <p>For a tool that cannot sign in, make an <Link to="/settings#tokens" className="text-zinc-200 underline">API token</Link> and have it send <Code>Authorization: Bearer</Code> with it.</p>}
          {plain && <p className="text-amber-300">This dashboard has no HTTPS yet, and most tools refuse to sign in without it. Give it a domain first.</p>}
        </div>
      </Card>
      <Card title="Connected">
        {tokens.error && <div className="p-4"><ErrorNote>{tokens.error}</ErrorNote></div>}
        {!tokens.data && !tokens.error ? <Loading rows={2} /> : tools?.length === 0 ? (
          <Empty>No tool is connected.</Empty>
        ) : (
          <ul className="divide-y divide-line text-sm">
            {tools?.map((t) => (
              <li key={t.id} className="flex items-center justify-between gap-4 px-5 py-3">
                <div className="min-w-0">
                  <div className="truncate text-zinc-100">{t.name}</div>
                  <div className="text-xs text-zinc-500">
                    {t.read_only ? 'Only looks' : 'Looks and changes'} · {t.projects?.length ? `only ${t.projects.join(', ')}` : 'every project'} · connected <Time iso={t.created_at} />
                    {t.last_used_at ? <> · used <Time iso={t.last_used_at} /></> : ' · not used yet'}
                  </div>
                </div>
                <Button variant="ghost" size="sm" onClick={() => setOut(t)}>Disconnect</Button>
              </li>
            ))}
          </ul>
        )}
        <p className="border-t border-line px-5 py-3 text-xs text-zinc-500">A tool nobody used for 30 days is disconnected by itself.</p>
      </Card>
      {out && (
        <Confirm title={`Disconnect ${out.name}?`} body="It loses access at once. To use it again, connect it again." confirm="Disconnect" danger
          onConfirm={async () => { await api.revokeToken(out.id); tokens.reload() }} onClose={() => setOut(null)} />
      )}
    </>
  )
}
