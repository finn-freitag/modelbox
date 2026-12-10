# modelbox

Self-hosted local AI models for office tools and assistants: a dashboard
(unified OpenAI-compatible API, native per-model API, MCP endpoint, web UI)
manages nodes that run models through Ollama and whisper.cpp.

Status: under construction. See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Development

```sh
make build          # go build ./...
make test           # go test -race ./...
make lint           # go vet, gofmt, catalog freshness
make proto          # regenerate gRPC code (needs protoc + plugins)
make catalog        # rebuild templates/catalog.json from templates/*.yaml
```

License: MIT
