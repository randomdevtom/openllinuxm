#!/usr/bin/env python3
"""openLLinuxM Android port — server + web UI.

Pure stdlib: nothing to compile, no pip installs. Run it on your Linux box,
open the Tailscale URL on your phone.

    python3 server.py

Two tabs in the UI:
  Chat  a phone chat with the local model (tools run in ./workspace)
  Live  watch the desktop openLLinuxM: its current session (messages, tool
        calls and results, saved after every step) plus what the model is
        doing right now (reading the prompt, or the reply as it's written)

Env overrides:
    OPENLLINUXM_PORT       port to listen on (default 8765)
    OPENLLINUXM_HOST       bind address (default: Tailscale IPv4, else 127.0.0.1)
    OPENLLINUXM_URL        backend LLM server (default: auto-detect Quarry/Ollama)
    OPENLLINUXM_WORKSPACE  folder tools may touch (default: ./workspace)
    OPENLLINUXM_SESSIONS   desktop openLLinuxM sessions folder
                           (default: ~/.local/state/openllinuxm/sessions)
"""
import glob
import json
import os
import re
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
STATIC = os.path.join(HERE, "static")
WORKSPACE = os.path.abspath(os.environ.get("OPENLLINUXM_WORKSPACE", os.path.join(HERE, "workspace")))
SESSIONS = os.path.expanduser(os.environ.get(
    "OPENLLINUXM_SESSIONS",
    os.path.join(os.environ.get("XDG_STATE_HOME", "~/.local/state"), "openllinuxm", "sessions")))
PORT = int(os.environ.get("OPENLLINUXM_PORT", "8765"))
MAX_TOOL_HOPS = 8
MAX_OUTPUT = 4000
COMMAND_TIMEOUT = 120

BACKEND_CANDIDATES = [
    ("Quarry", os.environ.get("OPENLLINUXM_URL", "") or "http://127.0.0.1:8090"),
    ("Ollama", "http://127.0.0.1:11434"),
    ("llama.cpp", "http://127.0.0.1:8080"),
]

SYSTEM_PROMPT = (
    "You are openLLinuxM, a compact AI assistant with file skills, running on the user's Linux "
    "machine and used from their phone. To use a skill, reply with ONLY a fenced block:\n"
    '```tool\n{"tool":"create_file|write_file|append_file|read_file|delete_file|list_files|execute_command",'
    '"path":"...","content":"...","command":"..."}\n```\n'
    "One tool call per reply, then stop and wait for its result. Only say something is done when a "
    "tool result shows it. Answer normally and concisely, in Markdown. Paths are relative to the "
    "workspace folder."
)


def tailscale_ip() -> str:
    """Best-effort Tailscale IPv4, empty string when not available."""
    try:
        out = subprocess.run(["tailscale", "ip", "-4"], capture_output=True, text=True, timeout=5)
        if out.returncode == 0 and out.stdout.strip():
            return out.stdout.strip().splitlines()[0]
    except (OSError, subprocess.SubprocessError):
        pass
    return ""


def detect_backend() -> tuple:
    """Return (name, url, kind) of the first reachable LLM server."""
    for name, url in BACKEND_CANDIDATES:
        url = url.rstrip("/")
        try:
            if name == "Ollama":
                if urllib.request.urlopen(url + "/api/tags", timeout=1.5).status == 200:
                    return name, url, "ollama"
            elif urllib.request.urlopen(url + "/v1/models", timeout=1.5).status == 200:
                return name, url, "openai"
        except (urllib.error.URLError, OSError, TimeoutError):
            continue
    return "", "", ""


def http_json(url: str, payload=None, timeout=30):
    data = json.dumps(payload).encode() if payload is not None else None
    req = urllib.request.Request(url, data=data, headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        return json.loads(resp.read().decode())


class Backend:
    """The LLM server, re-detected when it stops answering (Quarry restarted, model switched)."""
    cur = ("", "", "")
    checked = 0.0

    @classmethod
    def get(cls) -> tuple:
        if not cls.cur[1] or time.time() - cls.checked > 30:
            cls.cur, cls.checked = detect_backend(), time.time()
        return cls.cur

    @classmethod
    def failed(cls):
        cls.checked = 0.0


def get_models(backend: tuple) -> list:
    name, url, kind = backend
    if not url:
        return []
    try:
        if kind == "ollama":
            return [m["name"] for m in http_json(url + "/api/tags", timeout=5).get("models", [])]
        return [m["id"] for m in http_json(url + "/v1/models", timeout=5).get("data", [])]
    except Exception:
        Backend.failed()
        return []


def quarry_stats() -> dict:
    """Quarry's /v1/stats (model, context, prompt progress, the reply being generated), or {}."""
    name, url, kind = Backend.get()
    if kind != "openai":
        return {}
    try:
        return http_json(url + "/v1/stats", timeout=3)
    except Exception:
        return {}


# ---------------------------------------------------------------- tools

def safe_path(rel: str) -> str:
    """Resolve a tool path inside the workspace; refuse escapes."""
    path = os.path.realpath(os.path.join(WORKSPACE, (rel or ".").lstrip("/")))
    if path != WORKSPACE and not path.startswith(WORKSPACE + os.sep):
        raise ValueError("path escapes the workspace")
    return path


def tool_execute(spec: dict) -> str:
    tool = spec.get("tool", "")
    path = spec.get("path", "")
    content = spec.get("content", "")
    if not isinstance(content, str):
        content = json.dumps(content)
    if tool in ("create_file", "write_file", "append_file"):
        if not path:
            return "error: no path given"
        p = safe_path(path)
        os.makedirs(os.path.dirname(p) or ".", exist_ok=True)
        with open(p, "a" if tool == "append_file" else "w", encoding="utf-8") as f:
            f.write(content)
        verb = {"create_file": "Created", "write_file": "Wrote", "append_file": "Appended"}[tool]
        return f"{verb} {len(content)} chars to {path}"
    if tool == "read_file":
        with open(safe_path(path), encoding="utf-8", errors="replace") as f:
            text = f.read(MAX_OUTPUT + 1)
        if len(text) > MAX_OUTPUT:
            text = text[:MAX_OUTPUT] + "\n[... truncated]"
        return text or "(empty file)"
    if tool == "list_files":
        p = safe_path(path or ".")
        entries = [e + ("/" if os.path.isdir(os.path.join(p, e)) else "") for e in sorted(os.listdir(p))[:200]]
        return ", ".join(entries) or "(empty)"
    if tool == "delete_file":
        os.remove(safe_path(path))
        return f"Deleted {path}"
    if tool == "execute_command":
        cmd = spec.get("command") or content
        if not cmd:
            return "error: no command given"
        if not shutil.which("bash"):
            return "error: bash not found"
        try:
            r = subprocess.run(["bash", "-lc", cmd], cwd=WORKSPACE, capture_output=True,
                               text=True, timeout=COMMAND_TIMEOUT)
            out = (r.stdout + r.stderr).strip()
            if len(out) > MAX_OUTPUT:
                out = out[:MAX_OUTPUT] + "\n[... truncated]"
            return f"exit {r.returncode}\n{out}" if out else f"exit {r.returncode} (no output)"
        except subprocess.TimeoutExpired:
            return f"error: command timed out after {COMMAND_TIMEOUT}s"
    return f"error: unknown tool {tool!r}"


TOOL_BLOCK = re.compile(r"```tool\s*\n(.*?)```", re.DOTALL)


def extract_tool(text: str):
    m = TOOL_BLOCK.search(text)
    if not m:
        return None
    try:
        spec = json.loads(m.group(1).strip())
        return spec if isinstance(spec, dict) else None
    except json.JSONDecodeError:
        return {"tool": "invalid", "error": "the tool block is not valid JSON"}


# ---------------------------------------------------------------- chat + streaming

class ClientGone(Exception):
    """The phone closed the connection (Stop button, app closed): stop generating."""


def stream_chat(backend: tuple, model: str, messages: list, think: bool, emit) -> dict:
    """Stream one reply from the backend; forward text and thinking to emit().
    Returns {"content", "reasoning", "tokens", "seconds"}."""
    name, url, _ = backend
    payload = {"model": model, "messages": messages, "stream": True,
               "chat_template_kwargs": {"enable_thinking": think}}
    req = urllib.request.Request(url + "/v1/chat/completions", data=json.dumps(payload).encode(),
                                 headers={"Content-Type": "application/json"})
    text, reasoning, n, t0 = [], [], 0, time.time()
    with urllib.request.urlopen(req, timeout=900) as resp:
        for raw in resp:
            line = raw.decode("utf-8", "replace").strip()
            if not line.startswith("data:"):
                continue
            data = line[5:].strip()
            if data == "[DONE]":
                break
            try:
                chunk = json.loads(data)
            except json.JSONDecodeError:
                continue
            delta = ((chunk.get("choices") or [{}])[0].get("delta") or {})
            r = delta.get("reasoning_content") or delta.get("reasoning") or ""
            c = delta.get("content") or ""
            if r:
                reasoning.append(r)
                n += 1
                emit({"type": "think", "text": r})
            if c:
                text.append(c)
                n += 1
                emit({"type": "delta", "text": c})
    return {"content": "".join(text), "reasoning": "".join(reasoning), "tokens": n, "seconds": time.time() - t0}


def run_agent(backend: tuple, model: str, messages: list, think: bool, emit) -> None:
    """Tool loop: stream a reply, run its ```tool block, feed the result back, repeat.
    Every step is sent to the phone, which keeps it in the chat history."""
    history = list(messages)
    for hop in range(MAX_TOOL_HOPS + 1):
        emit({"type": "step", "hop": hop})
        r = stream_chat(backend, model, history, think, emit)
        emit({"type": "step_done", "tokens": r["tokens"], "seconds": round(r["seconds"], 1)})
        history.append({"role": "assistant", "content": r["content"]})
        emit({"type": "message", "message": {"role": "assistant", "content": r["content"], "reasoning": r["reasoning"]}})
        spec = extract_tool(r["content"])
        if not spec:
            break
        if hop == MAX_TOOL_HOPS:
            emit({"type": "error", "error": f"stopped after {MAX_TOOL_HOPS} tool steps"})
            break
        name = spec.get("tool", "?")
        emit({"type": "tool", "tool": name, "path": spec.get("path") or spec.get("command") or ""})
        try:
            result = spec["error"] if name == "invalid" else tool_execute(spec)
        except Exception as exc:  # noqa: BLE001 - report to the model, not crash
            result = f"error: {exc}"
        emit({"type": "tool_result", "tool": name, "result": result})
        msg = {"role": "user", "content": f"Tool result:\n{result}\nContinue."}
        history.append(msg)
        emit({"type": "message", "message": dict(msg, tool=name)})
    emit({"type": "done"})


# ---------------------------------------------------------------- desktop session (Live tab)

def latest_session():
    files = glob.glob(os.path.join(SESSIONS, "*.json"))
    return max(files, key=os.path.getmtime) if files else None


def clip(s, n):
    s = s or ""
    return s if len(s) <= n else s[:n] + f"\n[... {len(s) - n} more characters]"


def session_view(path: str) -> dict:
    """The session as the phone shows it: images replaced by a note, long texts clipped."""
    with open(path, encoding="utf-8") as f:
        d = json.load(f)
    out = []
    for m in d.get("messages", []):
        role = m.get("role", "")
        if role == "system":
            continue
        v = {"role": role, "content": clip(m.get("content", ""), 12000)}
        if m.get("reasoning_content"):
            v["reasoning"] = clip(m["reasoning_content"], 8000)
        if m.get("tool_calls"):
            v["tool_calls"] = []
            for c in m["tool_calls"]:
                fn = c.get("function") or {}
                v["tool_calls"].append({"name": fn.get("name", "?"), "args": clip(fn.get("arguments", ""), 6000)})
        if m.get("images"):
            v["images"] = len(m["images"])
        out.append(v)
    return {"file": os.path.basename(path), "dir": d.get("dir", ""), "model": d.get("model", ""),
            "effort": d.get("effort", ""), "saved": d.get("saved", ""), "mtime": os.path.getmtime(path),
            "messages": out}


def openllinuxm_running() -> bool:
    try:
        return subprocess.run(["pgrep", "-x", "openllinuxm"], capture_output=True, timeout=3).returncode == 0
    except (OSError, subprocess.SubprocessError):
        return False


# ---------------------------------------------------------------- HTTP

class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):  # only errors
        if args and str(args[1] if len(args) > 1 else "").startswith(("4", "5")):
            sys.stderr.write("%s - %s\n" % (self.address_string(), fmt % args))

    def _send(self, code, body: bytes, ctype, extra=None):
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-cache")
        for k, v in (extra or {}).items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(body)

    def _json(self, code, obj):
        self._send(code, json.dumps(obj).encode(), "application/json")

    def do_GET(self):
        path, _, query = self.path.partition("?")
        q = dict(p.split("=", 1) for p in query.split("&") if "=" in p)
        if path == "/api/status":
            b = Backend.get()
            st = quarry_stats()
            self._json(200, {"backend": b[0] or None, "models": get_models(b), "workspace": WORKSPACE,
                             "quarry_model": st.get("model"), "vision": st.get("vision")})
            return
        if path == "/api/live":
            # what the model is doing now (Quarry) + the desktop session, unless unchanged since ?mtime=
            st = quarry_stats()
            live = {"quarry": {k: st.get(k) for k in ("model", "n_ctx", "ctx_used", "cache_hit", "draft_accept",
                                                      "idle_s", "prompt", "gen", "last")} if st else None,
                    "running": openllinuxm_running()}
            p = latest_session()
            if p:
                mt = os.path.getmtime(p)
                if q.get("mtime") and abs(float(q["mtime"]) - mt) < 1e-6 and q.get("file") == os.path.basename(p):
                    live["session"] = {"unchanged": True}
                else:
                    try:
                        live["session"] = session_view(p)
                    except (OSError, ValueError) as exc:
                        live["session"] = {"error": str(exc)}
            self._json(200, live)
            return
        self._serve_static(path)

    def _serve_static(self, path):
        if path == "/":
            path = "/index.html"
        full = os.path.join(STATIC, os.path.normpath(path.lstrip("/")))
        if not os.path.abspath(full).startswith(STATIC + os.sep) or not os.path.isfile(full):
            self._send(404, b"not found", "text/plain")
            return
        ctype = {".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8",
                 ".css": "text/css; charset=utf-8", ".svg": "image/svg+xml",
                 ".webmanifest": "application/manifest+json", ".png": "image/png"}.get(
            os.path.splitext(full)[1], "application/octet-stream")
        with open(full, "rb") as f:
            self._send(200, f.read(), ctype)

    def do_POST(self):
        if self.path != "/api/chat":
            self._json(404, {"error": "not found"})
            return
        backend = Backend.get()
        if not backend[1]:
            self._json(503, {"error": "no LLM server found. Start Quarry (quarry serve) or Ollama, "
                                      "or set OPENLLINUXM_URL."})
            return
        try:
            body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))) or b"{}")
            messages = [{"role": m["role"], "content": m.get("content", "")} for m in body.get("messages") or []
                        if m.get("role") in ("user", "assistant")]
            model = body.get("model") or ""
            think = bool(body.get("think"))
            if not model:
                models = get_models(backend)
                if not models:
                    self._json(503, {"error": "the LLM server lists no models"})
                    return
                model = models[0]
        except (ValueError, KeyError, TypeError):
            self._json(400, {"error": "bad request"})
            return

        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("X-Accel-Buffering", "no")
        self.send_header("Connection", "close")
        self.end_headers()
        self.close_connection = True

        def emit(event):
            try:
                self.wfile.write(b"data: " + json.dumps(event).encode() + b"\n\n")
                self.wfile.flush()
            except (BrokenPipeError, ConnectionResetError) as exc:
                raise ClientGone() from exc

        try:
            run_agent(backend, model, [{"role": "system", "content": SYSTEM_PROMPT}] + messages, think, emit)
        except ClientGone:
            pass  # leaving stream_chat closes the backend connection: Quarry stops generating
        except urllib.error.URLError as exc:
            Backend.failed()
            try:
                emit({"type": "error", "error": f"LLM server error: {exc}"})
            except ClientGone:
                pass
        except Exception as exc:  # noqa: BLE001
            try:
                emit({"type": "error", "error": str(exc)})
            except ClientGone:
                pass


def main():
    os.makedirs(WORKSPACE, exist_ok=True)
    host = os.environ.get("OPENLLINUXM_HOST") or tailscale_ip() or "127.0.0.1"
    try:
        server = ThreadingHTTPServer((host, PORT), Handler)
    except OSError as exc:
        sys.exit(f"cannot listen on {host}:{PORT}: {exc} (already running? set OPENLLINUXM_PORT)")
    server.daemon_threads = True
    b = Backend.get()
    print("openLLinuxM Android port")
    print(f"  open on phone: http://{host}:{PORT}")
    print(f"  LLM server:    {b[0] or 'none found yet'} {b[1]}")
    print(f"  workspace:     {WORKSPACE}")
    print(f"  live sessions: {SESSIONS}")
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
