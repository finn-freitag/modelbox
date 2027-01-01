import { describe, expect, it } from 'vitest'
import { buildSnippets, exampleOptions, mcpConfig, nodeSetupCommands } from './snippets'

describe('buildSnippets', () => {
  it('chat models get OpenAI + native snippets in all languages', () => {
    const s = buildSnippets({ slug: 'gemma4-e4b', capabilities: ['chat', 'vision', 'tools'] }, 'https://ai.example.com')
    expect(s.map((x) => x.id)).toEqual(['openai-chat', 'native-chat', 'openai-vision'])
    expect(s[0].code.curl).toContain('https://ai.example.com/v1/chat/completions')
    expect(s[0].code.curl).toContain('"model": "gemma4-e4b"')
    expect(s[0].code.python).toContain('base_url="https://ai.example.com/v1"')
    expect(s[0].code.javascript).toContain("baseURL: 'https://ai.example.com/v1'")
    expect(s[1].code.curl).toContain('/api/v1/models/gemma4-e4b/chat')
    for (const x of s) for (const code of Object.values(x.code)) expect(code).not.toContain('mbx_')
  })
  it('embeddings, OCR and STT', () => {
    expect(buildSnippets({ slug: 'bge', capabilities: ['embeddings'] }, 'h').map((x) => x.id)).toEqual(['openai-embeddings'])
    const ocr = buildSnippets({ slug: 'ocr', capabilities: ['ocr', 'vision'], fixedPrompt: true }, 'h')
    expect(ocr.map((x) => x.id)).toEqual(['native-ocr'])
    expect(ocr[0].code.curl).not.toContain('prompt=')
    expect(buildSnippets({ slug: 'w', capabilities: ['stt'] }, 'h').map((x) => x.id)).toEqual(['openai-transcription', 'native-transcribe'])
  })
  it('image models', () => {
    const s = buildSnippets({ slug: 'flux', capabilities: ['image-gen', 'image-edit'] }, 'https://h')
    expect(s.map((x) => x.id)).toEqual(['openai-image', 'native-image-job', 'native-image-edit'])
    expect(s[1].code.curl).toContain('Prefer: respond-async')
    expect(s[1].code.curl).toContain('https://h/api/v1/jobs/$JOB')
    expect(s[2].code.python).toContain('"keep_unmasked": "true"')
  })
  it('image tools', () => {
    const s = buildSnippets({ slug: 'x', capabilities: ['image-upscale', 'image-cutout', 'image-layers'] }, 'https://h')
    expect(s.map((x) => x.id)).toEqual(['native-image-upscale', 'native-image-cutout', 'native-image-layers'])
    expect(s[0].code.curl).toContain(`-F 'options={"scale":2}' \\\n  | jq`)
    expect(s[1].code.curl).toContain('/images/cutout')
    expect(s[1].code.curl).not.toContain('options')
    expect(s[2].code.javascript).toContain('`layer-${i}.png`')
  })
  it('only uses options the model accepts', () => {
    expect(exampleOptions('chat', ['temperature'])).toEqual({ temperature: 0.2 })
    expect(exampleOptions('chat', [])).toEqual({ temperature: 0.2, num_ctx: 8192 })
  })
})

describe('mcpConfig', () => {
  it('builds configs per client', () => {
    expect(mcpConfig('claude-code', 'https://x', 'm').code).toContain('claude mcp add --transport http modelbox-m https://x/mcp/m')
    const desktop = JSON.parse(mcpConfig('claude-desktop', 'https://x', 'm').code)
    expect(desktop.mcpServers['modelbox-m'].args).toContain('https://x/mcp/m')
    const vs = JSON.parse(mcpConfig('vscode', 'https://x').code)
    expect(vs.servers.modelbox.url).toBe('https://x/mcp')
  })
})

describe('nodeSetupCommands', () => {
  it('includes token, endpoint and GPU overlay', () => {
    const c = nodeSetupCommands('mbx1.a.b', 'dash.example.com:7443', 'nvidia')
    expect(c).toContain('MODELBOX_NODE_ENROLL_TOKEN=mbx1.a.b')
    expect(c).toContain('MODELBOX_NODE_DASHBOARD=dash.example.com:7443')
    expect(c).toContain('docker compose -f docker-compose.yml -f docker-compose.nvidia.yml up -d')
    expect(nodeSetupCommands('t', 'e')).toContain('docker compose up -d')
    expect(nodeSetupCommands('t', 'e')).not.toContain('sdcpp')
    expect(nodeSetupCommands('t', 'e', 'none', { images: true })).toContain('COMPOSE_PROFILES=images\n')
    const both = nodeSetupCommands('t', 'e', 'none', { images: true, cutout: true })
    expect(both).toContain('COMPOSE_PROFILES=images,cutout\nMODELBOX_NODE_DRIVERS=ollama,whispercpp,sdcpp,rembg\n')
  })
})
