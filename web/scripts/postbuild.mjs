// Keep web/dist non-empty in git so `go:embed all:dist` compiles without a UI build.
import { writeFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
writeFileSync(fileURLToPath(new URL('../dist/.gitkeep', import.meta.url)), '')
