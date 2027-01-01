// Code snippets for the per-model API docs (pure, unit tested).
import type { Capability } from '../api/types'

export interface SnippetModel {
  slug: string
  capabilities: Capability[]
  /** True when the template has a fixed OCR prompt (custom prompts are rejected). */
  fixedPrompt?: boolean
}

export type Lang = 'curl' | 'python' | 'javascript'
export interface Snippet {
  id: string
  title: string
  description: string
  code: Record<Lang, string>
}

export const KEY_ENV = 'MODELBOX_API_KEY'

/** Picks a few illustrative options for examples (only ones the model accepts). */
export function exampleOptions(cap: 'chat' | 'embed' | 'stt', available: string[]): Record<string, unknown> {
  const want: Record<string, unknown> =
    cap === 'chat' ? { temperature: 0.2, num_ctx: 8192 } : cap === 'embed' ? { truncate: true } : { language: 'auto', response_format: 'json' }
  return Object.fromEntries(Object.entries(want).filter(([k]) => available.length === 0 || available.includes(k)))
}

const pyDict = (o: Record<string, unknown>) =>
  '{' +
  Object.entries(o)
    .map(([k, v]) => `"${k}": ${typeof v === 'boolean' ? (v ? 'True' : 'False') : JSON.stringify(v)}`)
    .join(', ') +
  '}'

/** Snippets for every API surface the model supports. `base` is the public URL without trailing slash. */
export function buildSnippets(m: SnippetModel, base: string, optionNames: string[] = []): Snippet[] {
  const caps = new Set(m.capabilities)
  const out: Snippet[] = []
  const v1 = `${base}/v1`
  const native = `${base}/api/v1/models/${m.slug}`
  const auth = `-H "Authorization: Bearer $${KEY_ENV}"`

  if (caps.has('chat') || caps.has('completion')) {
    const opts = exampleOptions('chat', optionNames)
    const optsJson = JSON.stringify(opts)
    out.push({
      id: 'openai-chat',
      title: 'Chat completion (OpenAI-compatible)',
      description: 'Works with every OpenAI SDK and most tools that let you set a base URL. Ollama options go into the `options` extension object.',
      code: {
        curl: `curl ${v1}/chat/completions \\
  ${auth} \\
  -H "Content-Type: application/json" \\
  -d '{
    "model": "${m.slug}",
    "messages": [{"role": "user", "content": "Summarize the benefits of local AI in three bullet points."}],
    "stream": false${Object.keys(opts).length ? `,\n    "options": ${optsJson}` : ''}
  }'`,
        python: `# pip install openai
import os
from openai import OpenAI

client = OpenAI(base_url="${v1}", api_key=os.environ["${KEY_ENV}"])

stream = client.chat.completions.create(
    model="${m.slug}",
    messages=[{"role": "user", "content": "Summarize the benefits of local AI in three bullet points."}],
    stream=True,${Object.keys(opts).length ? `\n    extra_body={"options": ${pyDict(opts)}},` : ''}
)
for chunk in stream:
    print(chunk.choices[0].delta.content or "", end="", flush=True)`,
        javascript: `// npm install openai
import OpenAI from 'openai'

const client = new OpenAI({ baseURL: '${v1}', apiKey: process.env.${KEY_ENV} })

const stream = await client.chat.completions.create({
  model: '${m.slug}',
  messages: [{ role: 'user', content: 'Summarize the benefits of local AI in three bullet points.' }],
  stream: true,${Object.keys(opts).length ? `\n  // @ts-expect-error modelbox extension: any option of the model schema\n  options: ${optsJson},` : ''}
})
for await (const chunk of stream) process.stdout.write(chunk.choices[0]?.delta?.content ?? '')`,
      },
    })
    out.push({
      id: 'native-chat',
      title: 'Chat (native API)',
      description: 'Every option of the schema below is accepted in `options`. With `"stream": true` the response is NDJSON (one JSON object per line).',
      code: {
        curl: `curl ${native}/chat \\
  ${auth} \\
  -H "Content-Type: application/json" \\
  -d '{
    "messages": [{"role": "user", "content": "Hello!"}],
    "options": ${optsJson}
  }'`,
        python: `# pip install requests
import os, requests

r = requests.post(
    "${native}/chat",
    headers={"Authorization": f"Bearer {os.environ['${KEY_ENV}']}"},
    json={"messages": [{"role": "user", "content": "Hello!"}], "options": ${pyDict(opts)}},
    timeout=300,
)
r.raise_for_status()
print(r.json()["message"]["content"])`,
        javascript: `const res = await fetch('${native}/chat', {
  method: 'POST',
  headers: { Authorization: \`Bearer \${process.env.${KEY_ENV}}\`, 'Content-Type': 'application/json' },
  body: JSON.stringify({ messages: [{ role: 'user', content: 'Hello!' }], options: ${optsJson} }),
})
const data = await res.json()
console.log(data.message.content)`,
      },
    })
  }

  if (caps.has('vision') && !caps.has('ocr')) {
    out.push({
      id: 'openai-vision',
      title: 'Image input (OpenAI-compatible)',
      description: 'Images must be sent as base64 data URLs; remote image URLs are not fetched.',
      code: {
        curl: `IMG=$(base64 -w0 photo.jpg)
curl ${v1}/chat/completions \\
  ${auth} \\
  -H "Content-Type: application/json" \\
  -d '{"model": "${m.slug}", "messages": [{"role": "user", "content": [
        {"type": "text", "text": "What is in this picture?"},
        {"type": "image_url", "image_url": {"url": "data:image/jpeg;base64,'"$IMG"'"}}]}]}'`,
        python: `import base64, os
from openai import OpenAI

client = OpenAI(base_url="${v1}", api_key=os.environ["${KEY_ENV}"])
img = base64.b64encode(open("photo.jpg", "rb").read()).decode()
resp = client.chat.completions.create(
    model="${m.slug}",
    messages=[{"role": "user", "content": [
        {"type": "text", "text": "What is in this picture?"},
        {"type": "image_url", "image_url": {"url": f"data:image/jpeg;base64,{img}"}},
    ]}],
)
print(resp.choices[0].message.content)`,
        javascript: `import fs from 'node:fs'
import OpenAI from 'openai'

const client = new OpenAI({ baseURL: '${v1}', apiKey: process.env.${KEY_ENV} })
const img = fs.readFileSync('photo.jpg').toString('base64')
const resp = await client.chat.completions.create({
  model: '${m.slug}',
  messages: [{ role: 'user', content: [
    { type: 'text', text: 'What is in this picture?' },
    { type: 'image_url', image_url: { url: \`data:image/jpeg;base64,\${img}\` } },
  ] }],
})
console.log(resp.choices[0].message.content)`,
      },
    })
  }

  if (caps.has('embeddings')) {
    out.push({
      id: 'openai-embeddings',
      title: 'Embeddings (OpenAI-compatible)',
      description: 'Pass a string or a list of strings. The native endpoint `POST …/embed` additionally accepts options such as `dimensions` and `truncate`.',
      code: {
        curl: `curl ${v1}/embeddings \\
  ${auth} \\
  -H "Content-Type: application/json" \\
  -d '{"model": "${m.slug}", "input": ["First document", "Second document"]}'`,
        python: `import os
from openai import OpenAI

client = OpenAI(base_url="${v1}", api_key=os.environ["${KEY_ENV}"])
resp = client.embeddings.create(model="${m.slug}", input=["First document", "Second document"])
print(len(resp.data[0].embedding))`,
        javascript: `import OpenAI from 'openai'

const client = new OpenAI({ baseURL: '${v1}', apiKey: process.env.${KEY_ENV} })
const resp = await client.embeddings.create({ model: '${m.slug}', input: ['First document', 'Second document'] })
console.log(resp.data[0].embedding.length)`,
      },
    })
  }

  if (caps.has('ocr') || (caps.has('vision') && caps.has('ocr'))) {
    const prompt = m.fixedPrompt ? '' : `\n  -F prompt="Extract all text as Markdown" \\`
    out.push({
      id: 'native-ocr',
      title: 'OCR (native API)',
      description: m.fixedPrompt
        ? 'Upload a PNG/JPEG/WebP image; the model uses its fixed OCR prompt and returns Markdown. PDFs must be rendered to images first.'
        : 'Upload a PNG/JPEG/WebP image and get Markdown back. PDFs must be rendered to images first.',
      code: {
        curl: `curl ${native}/ocr \\
  ${auth} \\${prompt}
  -F file=@scan.png`,
        python: `import os, requests

with open("scan.png", "rb") as f:
    r = requests.post(
        "${native}/ocr",
        headers={"Authorization": f"Bearer {os.environ['${KEY_ENV}']}"},
        files={"file": f},
        timeout=300,
    )
r.raise_for_status()
print(r.json()["text"])`,
        javascript: `import fs from 'node:fs'

const form = new FormData()
form.append('file', new Blob([fs.readFileSync('scan.png')], { type: 'image/png' }), 'scan.png')
const res = await fetch('${native}/ocr', {
  method: 'POST',
  headers: { Authorization: \`Bearer \${process.env.${KEY_ENV}}\` },
  body: form,
})
console.log((await res.json()).text)`,
      },
    })
  }

  if (caps.has('image-gen')) {
    out.push({
      id: 'openai-image',
      title: 'Create an image (OpenAI-compatible)',
      description: 'Returns base64 data. Any option of the schema can be added in an `options` object. Creating an image can take minutes on a CPU: raise the timeout of your client or use a background job (next example).',
      code: {
        curl: `curl ${v1}/images/generations \\
  ${auth} \\
  -H "Content-Type: application/json" \\
  -d '{"model": "${m.slug}", "prompt": "A red fox in a snowy forest, photo", "size": "1024x1024"}' \\
  | jq -r '.data[0].b64_json' | base64 -d > fox.png`,
        python: `import base64, os
from openai import OpenAI

client = OpenAI(base_url="${v1}", api_key=os.environ["${KEY_ENV}"], timeout=1800)
img = client.images.generate(model="${m.slug}", prompt="A red fox in a snowy forest, photo", size="1024x1024")
open("fox.png", "wb").write(base64.b64decode(img.data[0].b64_json))`,
        javascript: `import fs from 'node:fs'
import OpenAI from 'openai'

const client = new OpenAI({ baseURL: '${v1}', apiKey: process.env.${KEY_ENV}, timeout: 1800_000 })
const img = await client.images.generate({ model: '${m.slug}', prompt: 'A red fox in a snowy forest, photo', size: '1024x1024' })
fs.writeFileSync('fox.png', Buffer.from(img.data[0].b64_json, 'base64'))`,
      },
    })
    out.push({
      id: 'native-image-job',
      title: 'Create an image in the background (native API)',
      description: 'With the header `Prefer: respond-async` the request returns at once. Poll the job for its progress; the result is kept for 10 minutes. `DELETE` cancels a job.',
      code: {
        curl: `JOB=$(curl -s ${native}/images/generate \\
  ${auth} \\
  -H "Content-Type: application/json" -H "Prefer: respond-async" \\
  -d '{"prompt": "A red fox in a snowy forest, photo"}' | jq -r .id)
# repeat until "status" is "done"
curl ${base}/api/v1/jobs/$JOB ${auth}`,
        python: `import base64, os, time, requests

s = requests.Session()
s.headers["Authorization"] = f"Bearer {os.environ['${KEY_ENV}']}"
job = s.post("${native}/images/generate", headers={"Prefer": "respond-async"},
             json={"prompt": "A red fox in a snowy forest, photo"}).json()
while job["status"] in ("queued", "running"):
    time.sleep(2)
    job = s.get(f"${base}/api/v1/jobs/{job['id']}").json()
    print(job["status"], job.get("progress"))
open("fox.png", "wb").write(base64.b64decode(job["result"]["images"][0]["b64_json"]))`,
        javascript: `import fs from 'node:fs'

const headers = { Authorization: \`Bearer \${process.env.${KEY_ENV}}\` }
let job = await (await fetch('${native}/images/generate', {
  method: 'POST',
  headers: { ...headers, 'Content-Type': 'application/json', Prefer: 'respond-async' },
  body: JSON.stringify({ prompt: 'A red fox in a snowy forest, photo' }),
})).json()
while (job.status === 'queued' || job.status === 'running') {
  await new Promise((r) => setTimeout(r, 2000))
  job = await (await fetch(\`${base}/api/v1/jobs/\${job.id}\`, { headers })).json()
}
fs.writeFileSync('fox.png', Buffer.from(job.result.images[0].b64_json, 'base64'))`,
      },
    })
  }

  if (caps.has('image-edit')) {
    out.push({
      id: 'native-image-edit',
      title: 'Edit an image (native API)',
      description:
        'White areas of the optional mask are redrawn. `keep_unmasked` copies everything else unchanged from the original. Further `image` fields are references. The OpenAI-compatible endpoint is `/v1/images/edits`; there the transparent areas of the mask are redrawn.',
      code: {
        curl: `curl ${native}/images/edit \\
  ${auth} \\
  -F image=@room.png \\
  -F mask=@mask.png -F keep_unmasked=true \\
  -F prompt="Replace the plant with a blue vase" \\
  | jq -r '.images[0].b64_json' | base64 -d > edited.png`,
        python: `import base64, os, requests

with open("room.png", "rb") as image, open("mask.png", "rb") as mask:
    r = requests.post(
        "${native}/images/edit",
        headers={"Authorization": f"Bearer {os.environ['${KEY_ENV}']}"},
        files={"image": image, "mask": mask},
        data={"prompt": "Replace the plant with a blue vase", "keep_unmasked": "true"},
        timeout=1800,
    )
r.raise_for_status()
open("edited.png", "wb").write(base64.b64decode(r.json()["images"][0]["b64_json"]))`,
        javascript: `import fs from 'node:fs'

const form = new FormData()
form.append('image', new Blob([fs.readFileSync('room.png')]), 'room.png')
form.append('mask', new Blob([fs.readFileSync('mask.png')]), 'mask.png')
form.append('keep_unmasked', 'true')
form.append('prompt', 'Replace the plant with a blue vase')
const res = await fetch('${native}/images/edit', {
  method: 'POST',
  headers: { Authorization: \`Bearer \${process.env.${KEY_ENV}}\` },
  body: form,
})
fs.writeFileSync('edited.png', Buffer.from((await res.json()).images[0].b64_json, 'base64'))`,
      },
    })
  }

  const tools = [
    { cap: 'image-upscale', path: 'upscale', title: 'Enlarge an image (native API)', file: 'large', description: 'The option `scale` is the factor. For large images use a background job: send the header `Prefer: respond-async` and poll `/api/v1/jobs/{id}`.', options: { scale: 2 } },
    { cap: 'image-cutout', path: 'cutout', title: 'Remove the background (native API)', file: 'cutout', description: 'Returns a PNG with transparency. With the option `mask_only` it returns the mask, which can be used to edit only the object or only the background.', options: null },
    { cap: 'image-layers', path: 'layers', title: 'Split an image into layers (native API)', file: 'layer', description: 'Returns one PNG per layer, the background first. This takes long: use a background job (`Prefer: respond-async`, then poll `/api/v1/jobs/{id}`).', options: { layers: 3 } },
  ] as const
  for (const t of tools) {
    if (!caps.has(t.cap)) continue
    const o = t.options && JSON.stringify(t.options)
    const many = t.cap === 'image-layers'
    out.push({
      id: `native-${t.cap}`,
      title: t.title,
      description: t.description,
      code: {
        curl: `curl ${native}/images/${t.path} \\
  ${auth} \\
  -F image=@photo.jpg \\${o ? `\n  -F 'options=${o}' \\` : ''}
${many ? `  | jq -r '.images[].b64_json' | { i=0; while read -r b; do echo "$b" | base64 -d > ${t.file}-$i.png; i=$((i+1)); done; }` : `  | jq -r '.images[0].b64_json' | base64 -d > ${t.file}.png`}`,
        python: `import base64, os, requests

with open("photo.jpg", "rb") as image:
    r = requests.post(
        "${native}/images/${t.path}",
        headers={"Authorization": f"Bearer {os.environ['${KEY_ENV}']}"},
        files={"image": image},${o ? `\n        data={"options": '${o}'},` : ''}
        timeout=1800,
    )
r.raise_for_status()
for i, img in enumerate(r.json()["images"]):
    open(f"${t.file}-{i}.png", "wb").write(base64.b64decode(img["b64_json"]))`,
        javascript: `import fs from 'node:fs'

const form = new FormData()
form.append('image', new Blob([fs.readFileSync('photo.jpg')]), 'photo.jpg')${o ? `\nform.append('options', '${o}')` : ''}
const res = await fetch('${native}/images/${t.path}', {
  method: 'POST',
  headers: { Authorization: \`Bearer \${process.env.${KEY_ENV}}\` },
  body: form,
})
const { images } = await res.json()
images.forEach((img, i) => fs.writeFileSync(\`${t.file}-\${i}.png\`, Buffer.from(img.b64_json, 'base64')))`,
      },
    })
  }

  if (caps.has('stt')) {
    out.push({
      id: 'openai-transcription',
      title: 'Transcription (OpenAI-compatible)',
      description: 'Any format ffmpeg understands (wav, mp3, m4a, ogg, flac, webm). Use `/v1/audio/translations` to translate to English.',
      code: {
        curl: `curl ${v1}/audio/transcriptions \\
  ${auth} \\
  -F model=${m.slug} \\
  -F language=de \\
  -F file=@meeting.m4a`,
        python: `import os
from openai import OpenAI

client = OpenAI(base_url="${v1}", api_key=os.environ["${KEY_ENV}"])
with open("meeting.m4a", "rb") as f:
    t = client.audio.transcriptions.create(model="${m.slug}", file=f, language="de")
print(t.text)`,
        javascript: `import fs from 'node:fs'
import OpenAI from 'openai'

const client = new OpenAI({ baseURL: '${v1}', apiKey: process.env.${KEY_ENV} })
const t = await client.audio.transcriptions.create({ model: '${m.slug}', file: fs.createReadStream('meeting.m4a'), language: 'de' })
console.log(t.text)`,
      },
    })
    out.push({
      id: 'native-transcribe',
      title: 'Transcription (native API)',
      description: 'Every whisper option of the schema can be sent as a form field or as one `options` JSON field. `response_format` selects json, text, srt, vtt or verbose_json.',
      code: {
        curl: `curl ${native}/transcribe \\
  ${auth} \\
  -F response_format=srt \\
  -F language=auto \\
  -F file=@meeting.m4a`,
        python: `import os, requests

with open("meeting.m4a", "rb") as f:
    r = requests.post(
        "${native}/transcribe",
        headers={"Authorization": f"Bearer {os.environ['${KEY_ENV}']}"},
        files={"file": f},
        data={"language": "auto", "response_format": "json"},
        timeout=600,
    )
print(r.json()["text"])`,
        javascript: `import fs from 'node:fs'

const form = new FormData()
form.append('file', new Blob([fs.readFileSync('meeting.m4a')]), 'meeting.m4a')
form.append('language', 'auto')
const res = await fetch('${native}/transcribe', {
  method: 'POST',
  headers: { Authorization: \`Bearer \${process.env.${KEY_ENV}}\` },
  body: form,
})
console.log((await res.json()).text)`,
      },
    })
  }
  return out
}

export type McpClient = 'claude-code' | 'claude-desktop' | 'vscode' | 'generic'

/** MCP client configuration for one model (or the aggregate endpoint when slug is undefined). */
export function mcpConfig(client: McpClient, base: string, slug?: string): { code: string; lang: string; note: string } {
  const url = slug ? `${base}/mcp/${slug}` : `${base}/mcp`
  const name = slug ? `modelbox-${slug}` : 'modelbox'
  switch (client) {
    case 'claude-code':
      return {
        lang: 'shell',
        code: `claude mcp add --transport http ${name} ${url} \\
  --header "Authorization: Bearer $${KEY_ENV}"`,
        note: 'Run in your project (add --scope user to make it available everywhere).',
      }
    case 'claude-desktop':
      return {
        lang: 'json',
        code: JSON.stringify(
          {
            mcpServers: {
              [name]: {
                command: 'npx',
                args: ['-y', 'mcp-remote', url, '--header', 'Authorization:${AUTH_HEADER}'],
                env: { AUTH_HEADER: 'Bearer mbx_your_key_here' },
              },
            },
          },
          null,
          2,
        ),
        note: 'Add to claude_desktop_config.json (Settings → Developer → Edit config). Uses the mcp-remote bridge; requires Node.js. Alternatively add the URL under Settings → Connectors if your plan supports custom connectors with headers.',
      }
    case 'vscode':
      return {
        lang: 'json',
        code: JSON.stringify(
          {
            inputs: [{ type: 'promptString', id: 'modelbox-key', description: 'modelbox API key', password: true }],
            servers: { [name]: { type: 'http', url, headers: { Authorization: 'Bearer ${input:modelbox-key}' } } },
          },
          null,
          2,
        ),
        note: 'Save as .vscode/mcp.json (VS Code / GitHub Copilot agent mode). VS Code asks for the key once and stores it securely.',
      }
    case 'generic':
      return {
        lang: 'json',
        code: JSON.stringify({ mcpServers: { [name]: { type: 'streamable-http', url, headers: { Authorization: 'Bearer mbx_your_key_here' } } } }, null, 2),
        note: 'Streamable HTTP transport. The key needs the "mcp" scope; send it as Authorization: Bearer or x-api-key header.',
      }
  }
}


export type GpuKind = 'none' | 'nvidia' | 'amd' | 'intel'

/** Optional parts of a node (compose profiles). */
export interface NodeExtras {
  images?: boolean
  cutout?: boolean
}

/** Shell commands to set up a node with docker compose and the given enrollment token. */
export function nodeSetupCommands(token: string, grpcEndpoint: string, gpu: GpuKind = 'none', { images, cutout }: NodeExtras = {}, repoRaw = 'https://raw.githubusercontent.com/finn-freitag/modelbox/main/deploy/node'): string {
  const files = ['docker-compose.yml', ...(gpu !== 'none' ? [`docker-compose.${gpu}.yml`] : [])]
  const fArgs = gpu !== 'none' ? ` -f docker-compose.yml -f docker-compose.${gpu}.yml` : ''
  return [
    '# On the new node (Docker with the compose plugin required)',
    'mkdir -p ~/modelbox-node && cd ~/modelbox-node',
    ...files.map((f) => `curl -fsSLO ${repoRaw}/${f}`),
    '',
    "cat > .env <<'ENV'",
    `MODELBOX_NODE_DASHBOARD=${grpcEndpoint}`,
    `MODELBOX_NODE_ENROLL_TOKEN=${token}`,
    '# Address the dashboard uses to reach this node (port 7444), e.g. https://192.168.1.20:7444',
    'MODELBOX_NODE_ADVERTISE_URL=https://<this-node-ip>:7444',
    ...(images || cutout
      ? [
          `# ${[images && 'Image models (stable-diffusion.cpp)', cutout && 'background removal (rembg)'].filter(Boolean).join(', ')}`,
          `COMPOSE_PROFILES=${[images && 'images', cutout && 'cutout'].filter(Boolean).join(',')}`,
          `MODELBOX_NODE_DRIVERS=${['ollama', 'whispercpp', images && 'sdcpp', cutout && 'rembg'].filter(Boolean).join(',')}`,
        ]
      : []),
    'ENV',
    'chmod 600 .env',
    '',
    `docker compose${fArgs} up -d`,
    `docker compose${fArgs} logs -f node   # wait until the node reports it is connected`,
  ].join('\n')
}
