# NexouyaDuck API (High-Speed Anonymous Gateway for Duck.ai)

An ultra-fast, robust, and zero-logging reverse API gateway built in Go that converts duck.ai into a 100% OpenAI and Anthropic compatible REST API with native support for reasoning models, multimodal vision, 2K image generation, and intelligent image editing.

---

## Key Features

1. Full OpenAI and Anthropic API Compatibility:
   - `/v1/chat/completions` (with live SSE streaming and usage stats)
   - `/v1/messages` (Claude and Anthropic format)
   - `/v1/models`
   - `/v1/images/generations` (Master 2K resolution)
   - `/v1/images/edits` (Surgical precision inpainting with source fidelity)
   - Multimodal vision for images (WebP, PNG, JPEG)

2. Strict Model Locking (Zero Mid-Chat Swapping):
   - Locks strictly to the user-selected model (gpt-6-luna, gpt-5.4-mini, claude-haiku-4-5, mistral-small-2603, tinfoil/gpt-oss-120b, tinfoil/gemma4-31b).
   - If an IP gets throttled, the gateway rotates only the proxy or VQD session; never downgrades your text model.

3. In-Memory VQD Challenge Solver (goja ECMAScript):
   - Solves Duck.ai anti-bot JavaScript challenge (x-vqd-hash-1) in pure Go in ~0.5ms with zero headless browser requirements.
   - Chained session pooling (GlobalSessionPool up to 256 sessions) ensures consecutive turns have sub-millisecond overhead.

4. Chrome uTLS Fingerprinting:
   - Built on tls-client and fhttp with realistic Chrome fingerprinting to evade Cloudflare and bot walls.

5. Flexible Upstream Proxying:
   - Supports external HTTP/SOCKS5 proxies via proxies.txt or PROXY_URL.
   - Built-in rotating sing-box core support for automated multi-transport proxy pools.

---

## Verified Free Models

| Model ID | Provider | Description | Vision / Image |
|---|---|---|---|
| gpt-6-luna | OpenAI | Flagship reasoning and vision model. Primary 2K image generator. | Yes |
| gpt-5.4-mini | OpenAI | Ultra-fast, lightweight everyday model with vision. | Yes |
| claude-haiku-4-5 | Anthropic | Natural, fluent conversational responses. | No |
| mistral-small-2603 | Mistral AI | Concise and high-speed inference. | No |
| tinfoil/gpt-oss-120b | Tinfoil | 120B open-weights reasoning model. | No |
| tinfoil/gemma4-31b | Tinfoil / Google | Gemma 4 model with multimodal capabilities. | Yes |

---

## Quick Start

### Build and Run
```bash
go build -o nexouyaduck .
./nexouyaduck
```

### Docker
```bash
docker build -t nexouyaduck .
docker run -d -p 8080:8080 --name nexouyaduck nexouyaduck
```

### Environment Variables
Configure via .env or system environment:
- SERVER_HOST: Listening address (default 0.0.0.0)
- SERVER_PORT: Port (default 8080)
- Authorization: API bearer token (leave empty for public)
- PROXY_URL: Upstream SOCKS5/HTTP proxy (optional)
- DISABLE_SUBS: 1 to disable automatic subscription fetching

---

## License
Released under the MIT License.
