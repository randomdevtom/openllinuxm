# openLLinuxM — Android port

A phone-friendly port of openLLinuxM. Nothing is compiled: it's pure Python
(stdlib only) plus a static web UI. Your Linux box runs the server; your Android
phone reaches it over Tailscale and uses the UI in any browser (or installs it
as a PWA from the browser menu → "Add to Home screen").

```
android/
├── server.py            # stdlib HTTP server: UI + chat API + tools
├── static/              # the UI (index.html, app.js, style.css, PWA bits)
└── workspace/           # folder the AI's file/command tools may touch
```

## Run it

1. Make sure your LLM server is up on the desktop (the app auto-detects):
   - Quarry: `quarry serve -m <model.gguf>` (default `http://127.0.0.1:8090`)
   - or Ollama: `ollama serve` (default `http://127.0.0.1:11434`)
2. Start the port:

   ```sh
   python3 android/server.py   # from the openllinuxm repo
   ```

3. On the server it prints the URL, e.g.:

   ```
   open on phone: http://100.x.y.z:8765
   ```

4. On the phone (Tailscale app on, same tailnet), open that URL — or the
   MagicDNS name: `http://<your-pc-name>:8765`.

## Tailscale notes

- The server binds to your **Tailscale IPv4 by default** (`tailscale ip -4`),
  so only devices in your tailnet can reach it — it is not exposed to the LAN
  or the internet.
- Override the bind address with `OPENLLINUXM_HOST=...` (e.g. `127.0.0.1` to
  keep it local-only, or `0.0.0.0` if you really want LAN access).
- If Tailscale isn't running it falls back to `127.0.0.1`.

## Env overrides

| Variable                | Default                          | Meaning                    |
|-------------------------|----------------------------------|----------------------------|
| `OPENLLINUXM_PORT`      | `8765`                           | listen port                |
| `OPENLLINUXM_HOST`      | Tailscale IPv4, else 127.0.0.1   | bind address               |
| `OPENLLINUXM_URL`       | auto-detect Quarry/Ollama/llama.cpp | backend LLM server    |
| `OPENLLINUXM_WORKSPACE` | `./workspace`                    | tools' sandbox folder      |

## What the UI has

**Live tab**: watch the desktop openLLinuxM from the phone: its current session (your
messages, the model's thinking, every tool call with its arguments and result), plus what the
model is doing right now: reading the prompt (progress bar, time left) or generating (tok/s and
the reply's text as it is written, with Quarry). Sessions are read from
`~/.local/state/openllinuxm/sessions` (`OPENLLINUXM_SESSIONS` to change).

**Chat tab**:

- Streaming chat with your local model, model picker, connection status dot.
- Tool calls (create/write/append/read/delete/list files, run commands) shown
  as collapsible cards with their output — the agent loops up to 5 hops, same
  as the terminal version.
- Chat history kept in the browser (localStorage), "＋" starts a new chat.
- Mobile-first layout, dark theme in the project's gradient palette, PWA
  manifest so it installs like an app.

## Security

- Tools are sandboxed to `workspace/` (path escapes are refused) and commands
  run under `bash` with a 120 s timeout — but they still run **as your user**
  on the desktop. Anyone with your tailnet can drive them; keep Tailscale's
  ACLs tight if your tailnet is shared.