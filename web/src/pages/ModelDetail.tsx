import { useMemo, useState } from 'react'
import { Link, useParams, useSearchParams } from 'react-router'
import { ArrowLeft, KeyRound } from 'lucide-react'
import { useInfo, useModel } from '../api/hooks'
import type { ModelDetail } from '../api/types'
import { Playground } from '../components/Playground'
import { Badge, Card, CapBadges, CodeBlock, CopyField, ErrorBox, InlineCode, ModelStatus, PageHead, Segmented, Skeleton, Tabs } from '../components/ui'
import { boundsText, describeSchema, formatValue } from '../lib/schemaForm'
import type { OptionField } from '../lib/schemaForm'
import { buildSnippets, KEY_ENV, mcpConfig } from '../lib/snippets'
import type { Lang, McpClient } from '../lib/snippets'

type Tab = 'playground' | 'api' | 'options' | 'mcp'

export function usePublicBase(): string {
  const info = useInfo()
  return (info.data?.public_url || location.origin).replace(/\/+$/, '')
}

export function ModelDetailPage() {
  const { slug = '' } = useParams()
  const model = useModel(slug)
  const [params, setParams] = useSearchParams()
  const tab = (params.get('tab') as Tab) || 'playground'
  const setTab = (t: Tab) => setParams({ tab: t }, { replace: true })
  const back = (
    <Link to="/models" className="back">
      <ArrowLeft size={14} /> Models
    </Link>
  )

  if (model.isPending)
    return (
      <div className="page">
        {back}
        <Skeleton lines={2} />
        <Skeleton card lines={6} />
      </div>
    )
  if (model.isError)
    return (
      <div className="page">
        {back}
        <ErrorBox error={model.error} retry={() => model.refetch()} />
      </div>
    )
  const m = model.data

  return (
    <div className="page">
      <PageHead
        back={back}
        title={
          <span className="row gap-sm wrap">
            {m.name} <ModelStatus ready={m.ready} phase={m.phase} />
          </span>
        }
        sub={m.description}
      />
      <Endpoints m={m} />
      <Tabs<Tab>
        label="Model sections"
        value={tab}
        onChange={setTab}
        tabs={[
          { id: 'playground', label: 'Playground' },
          { id: 'api', label: 'API' },
          { id: 'options', label: 'Parameters' },
          { id: 'mcp', label: 'MCP' },
        ]}
      />
      <div role="tabpanel">
        {tab === 'playground' && <Playground model={m} />}
        {tab === 'api' && <ApiDocs m={m} />}
        {tab === 'options' && <OptionsTable m={m} />}
        {tab === 'mcp' && <McpDocs m={m} />}
      </div>
    </div>
  )
}

function Endpoints({ m }: { m: ModelDetail }) {
  const base = usePublicBase()
  return (
    <Card className="endpoints">
      <div className="endpoint-grid">
        <div>
          <span className="field-label">Model name (OpenAI <code>model</code>)</span>
          <CopyField value={m.endpoints?.openai_model ?? m.slug} label="model name" />
        </div>
        <div>
          <span className="field-label">OpenAI-compatible base URL</span>
          <CopyField value={`${base}/v1`} label="OpenAI base URL" />
        </div>
        <div>
          <span className="field-label">Native API</span>
          <CopyField value={`${base}${m.endpoints?.native ?? `/api/v1/models/${m.slug}`}`} label="native API URL" />
        </div>
        <div>
          <span className="field-label">MCP server</span>
          <CopyField value={`${base}${m.endpoints?.mcp ?? `/mcp/${m.slug}`}`} label="MCP URL" />
        </div>
      </div>
      <div className="between wrap gap-sm">
        <span className="row gap-sm wrap">
          <CapBadges caps={m.capabilities} />
          <span className="muted small">{m.driver === 'whispercpp' ? 'whisper.cpp' : 'Ollama'}</span>
          {m.license && <span className="muted small">License: {m.license}</span>}
        </span>
        <Link to="/keys?new=1" className="btn btn-sm">
          <KeyRound size={14} /> Create API key
        </Link>
      </div>
    </Card>
  )
}

function ApiDocs({ m }: { m: ModelDetail }) {
  const base = usePublicBase()
  const [lang, setLang] = useState<Lang>('curl')
  const fields = useMemo(() => describeSchema(m.options_schema), [m.options_schema])
  const snippets = useMemo(() => buildSnippets({ slug: m.slug, capabilities: m.capabilities, fixedPrompt: !!m.system_prompt }, base, fields.map((f) => f.name)), [m, base, fields])
  return (
    <div className="stack">
      <div className="between wrap gap-sm">
        <p className="muted">
          All requests need an API key with scope <code>inference</code>: <code>Authorization: Bearer mbx_…</code>. The examples read it from{' '}
          <code>${KEY_ENV}</code>.
        </p>
        <Segmented<Lang>
          label="Language"
          value={lang}
          onChange={setLang}
          options={[
            { id: 'curl', label: 'curl' },
            { id: 'python', label: 'Python' },
            { id: 'javascript', label: 'JavaScript' },
          ]}
        />
      </div>
      {snippets.map((s) => (
        <Card key={s.id} title={s.title}>
          <p className="muted small">
            <InlineCode text={s.description} />
          </p>
          <CodeBlock code={s.code[lang]} label={lang === 'curl' ? 'shell' : lang} />
        </Card>
      ))}
      <Card title="Errors and limits">
        <ul className="list">
          <li>
            Unknown options or values outside the bounds listed under <em>Parameters</em> are rejected with <code>400 invalid_option</code>.
          </li>
          <li>
            <code>429 rate_limited</code> includes a <code>Retry-After</code> header; <code>503 unavailable</code> means the model is not ready or its node is offline.
          </li>
          <li>
            Every response carries <code>X-Request-Id</code>; include it when reporting problems.
          </li>
        </ul>
      </Card>
    </div>
  )
}

function typeLabel(f: OptionField): string {
  switch (f.kind) {
    case 'enum':
      return (f.enum ?? []).join(' | ')
    case 'bool_or_enum':
      return `boolean | ${(f.enum ?? []).join(' | ')}`
    case 'string_list':
      return 'string | string[]'
    case 'duration':
      return 'duration | seconds'
    case 'fixed':
      return 'fixed'
    default:
      return f.kind
  }
}

function OptionsTable({ m }: { m: ModelDetail }) {
  const fields = useMemo(() => describeSchema(m.options_schema), [m.options_schema])
  const [q, setQ] = useState('')
  const list = fields.filter((f) => !q || f.name.includes(q.toLowerCase()) || f.description.toLowerCase().includes(q.toLowerCase()))
  return (
    <Card
      title="Adjustable parameters"
      actions={<input type="search" className="input-sm" placeholder="Filter" aria-label="Filter parameters" value={q} onChange={(e) => setQ(e.target.value)} />}
    >
      <p className="muted small">
        Send any of these in the <code>options</code> object (native API, MCP tools) or as <code>options</code> extension (OpenAI API). Defaults are this deployment&apos;s
        effective defaults; bounds include the deployment limits.
      </p>
      <div className="table-wrap">
        <table className="table">
          <thead>
            <tr>
              <th scope="col">Name</th>
              <th scope="col">Type</th>
              <th scope="col">Default</th>
              <th scope="col">Allowed</th>
              <th scope="col">Description</th>
            </tr>
          </thead>
          <tbody>
            {list.map((f) => (
              <tr key={f.name}>
                <td className="nowrap">
                  <code>{f.name}</code>
                  {f.loadTime && (
                    <>
                      {' '}
                      <Badge tone="warn" title="Changing this option reloads the model">
                        reload
                      </Badge>
                    </>
                  )}
                </td>
                <td className="muted small">{typeLabel(f)}</td>
                <td>
                  <code>{f.hasDefault ? formatValue(f.default) : '–'}</code>
                </td>
                <td className="nowrap small">{f.kind === 'fixed' ? <Badge>fixed</Badge> : boundsText(f) || (f.maxLength ? `≤ ${f.maxLength} chars` : '–')}</td>
                <td className="small">{f.description}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </Card>
  )
}

function McpDocs({ m }: { m: ModelDetail }) {
  const base = usePublicBase()
  const [client, setClient] = useState<McpClient>('claude-code')
  const cfg = mcpConfig(client, base, m.slug)
  return (
    <div className="stack">
      <Card title="Model Context Protocol">
        <p className="muted">
          AI assistants can use this model as a tool through its MCP server (Streamable HTTP). Create an API key with scope <code>mcp</code> and add the server to your client.
          The aggregate server <code>{base}/mcp</code> exposes all models your key can use.
        </p>
        <div className="row gap-sm wrap">
          <span className="field-label">Tools:</span>
          {m.mcp_tools.length ? m.mcp_tools.map((t) => <code key={t} className="tag">{t}</code>) : <span className="muted">derived from capabilities</span>}
        </div>
      </Card>
      <Card title="Client configuration">
        <Segmented<McpClient>
          label="MCP client"
          value={client}
          onChange={setClient}
          options={[
            { id: 'claude-code', label: 'Claude Code' },
            { id: 'claude-desktop', label: 'Claude Desktop' },
            { id: 'vscode', label: 'VS Code' },
            { id: 'generic', label: 'Other clients' },
          ]}
        />
        <p className="muted small">{cfg.note}</p>
        <CodeBlock code={cfg.code} label={cfg.lang} />
      </Card>
    </div>
  )
}
