"use strict";

const $ = (id) => document.getElementById(id);

// ============================================================ markdown
function esc(s) {
  return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
}

function inline(s) {
  return s
    .replace(/`([^`\n]+)`/g, "<code>$1</code>")
    .replace(/\*\*([^*\n]+)\*\*/g, "<b>$1</b>")
    .replace(/(^|[\s(])\*([^*\n]+)\*(?=[\s).,!?:;]|$)/g, "$1<i>$2</i>")
    .replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, '<a href="$2" target="_blank" rel="noopener">$1</a>');
}

// Small, safe markdown: everything is escaped first; ```tool blocks are hidden (shown as tool cards).
function renderMarkdown(text, { hideTools = true } = {}) {
  const blocks = [];
  let src = String(text || "");
  src = src.replace(/```(\w*)[^\n]*\n([\s\S]*?)(```|$)/g, (_, lang, code) => {
    if (hideTools && lang === "tool") return "";
    blocks.push({ lang, code: code.replace(/\n$/, "") });
    return `\n\u0000${blocks.length - 1}\u0000\n`;
  });
  const out = [];
  let list = null;
  const closeList = () => { if (list) { out.push(`</${list}>`); list = null; } };
  let para = [];
  const flush = () => { if (para.length) { out.push(`<p>${inline(esc(para.join("\n"))).replace(/\n/g, "<br>")}</p>`); para = []; } };
  for (const line of src.split("\n")) {
    const b = line.match(/^\u0000(\d+)\u0000$/);
    if (b) {
      flush(); closeList();
      const { lang, code } = blocks[+b[1]];
      out.push(`<div class="codewrap">${lang ? `<span class="lang">${esc(lang)}</span>` : ""}<pre>${esc(code)}</pre><button class="copy">copy</button></div>`);
      continue;
    }
    const h = line.match(/^(#{1,3})\s+(.*)/);
    const ul = line.match(/^\s*[-*•]\s+(.*)/);
    const ol = line.match(/^\s*\d+[.)]\s+(.*)/);
    if (h) { flush(); closeList(); out.push(`<h3>${inline(esc(h[2]))}</h3>`); }
    else if (ul || ol) {
      flush();
      const kind = ul ? "ul" : "ol";
      if (list !== kind) { closeList(); out.push(`<${kind}>`); list = kind; }
      out.push(`<li>${inline(esc((ul || ol)[1]))}</li>`);
    } else if (!line.trim()) { flush(); closeList(); }
    else { closeList(); para.push(line); }
  }
  flush(); closeList();
  return out.join("");
}

document.addEventListener("click", (e) => {
  const btn = e.target.closest(".copy");
  if (!btn) return;
  const pre = btn.parentElement.querySelector("pre");
  navigator.clipboard?.writeText(pre.textContent).then(() => {
    btn.textContent = "copied";
    setTimeout(() => (btn.textContent = "copy"), 1200);
  }).catch(() => {});
});

// ============================================================ shared builders
function el(tag, cls, html) {
  const d = document.createElement(tag);
  if (cls) d.className = cls;
  if (html !== undefined) d.innerHTML = html;
  return d;
}

function thinkBlock(text, open = false) {
  const d = el("details", "think");
  d.open = open;
  d.innerHTML = `<summary>Thinking</summary><div class="body"></div>`;
  d.querySelector(".body").textContent = text;
  return d;
}

function toolCard(name, arg, { args = "", result = null, running = false } = {}) {
  const d = el("details", "tool");
  const state = running ? '<span class="tstate run">running…</span>'
    : result === null ? '<span class="tstate">no result</span>'
    : /^(error|exit [1-9])/.test(result) ? '<span class="tstate err">error</span>' : '<span class="tstate ok">done</span>';
  d.innerHTML = `<summary><span class="tname">${esc(name)}</span><span class="targ">${esc(arg || "")}</span>${state}</summary>`;
  if (args) { const p = el("pre", "args"); p.textContent = args; d.appendChild(p); }
  if (result !== null) { const p = el("pre"); p.textContent = result; d.appendChild(p); }
  return d;
}

function toolSummary(name, argsJson) {
  try {
    const a = JSON.parse(argsJson || "{}");
    return a.command || a.path || a.file || a.url || a.pattern || a.query || Object.values(a).find((v) => typeof v === "string") || "";
  } catch { return (argsJson || "").slice(0, 80); }
}

function nearBottom(box) { return box.scrollHeight - box.scrollTop - box.clientHeight < 80; }
function toBottom(box) { box.scrollTop = box.scrollHeight; }

// ============================================================ tabs
const views = { chat: $("view-chat"), live: $("view-live") };
let tab = localStorage.getItem("olm_tab") || "chat";
function showTab(name) {
  tab = name;
  localStorage.setItem("olm_tab", name);
  for (const b of document.querySelectorAll(".tab")) b.classList.toggle("active", b.dataset.tab === name);
  for (const [k, v] of Object.entries(views)) v.classList.toggle("active", k === name);
  if (name === "live") { pollLive(true); toBottom($("live")); }
}
for (const b of document.querySelectorAll(".tab")) b.addEventListener("click", () => showTab(b.dataset.tab));

// ============================================================ chat
const chat = $("chat"), input = $("input"), sendBtn = $("send"), modelSel = $("model"), thinkBox = $("think");
const emptyHTML = $("empty").outerHTML;
let history = JSON.parse(localStorage.getItem("olm_history") || "[]");
let busy = null; // AbortController while a reply runs
thinkBox.checked = localStorage.getItem("olm_think") === "1";
thinkBox.addEventListener("change", () => localStorage.setItem("olm_think", thinkBox.checked ? "1" : "0"));

function saveHistory() {
  // keep the last 80 messages; drop the oldest whole turns if storage is full
  let h = history.slice(-80);
  for (;;) {
    try { localStorage.setItem("olm_history", JSON.stringify(h)); return; }
    catch { if (h.length <= 2) return; h = h.slice(Math.ceil(h.length / 4)); }
  }
}

function renderChatMessage(m, box = chat) {
  if (m.role === "user" && m.tool) {
    const r = m.content.replace(/^Tool result:\n/, "").replace(/\nContinue\.$/, "");
    box.appendChild(toolCard(m.tool, m.arg || "", { result: r }));
    return;
  }
  if (m.reasoning) box.appendChild(thinkBlock(m.reasoning));
  const shown = m.role === "assistant" ? renderMarkdown(m.content) : null;
  if (m.role === "assistant" && !shown) return;
  const d = el("div", `msg ${m.role}`);
  if (m.role === "user") d.textContent = m.content; else d.innerHTML = shown;
  if (m.meta) d.appendChild(el("div", "meta", esc(m.meta)));
  box.appendChild(d);
}

function renderChat() {
  chat.innerHTML = history.length ? "" : emptyHTML;
  for (const m of history) renderChatMessage(m);
  toBottom(chat);
}

function addError(box, text) {
  box.appendChild(el("div", "error")).textContent = text;
  toBottom(box);
}

function setBusy(on) {
  sendBtn.classList.toggle("stop", on);
  sendBtn.title = on ? "Stop" : "Send";
  sendBtn.innerHTML = on
    ? '<svg viewBox="0 0 24 24" width="18" height="18"><rect x="6" y="6" width="12" height="12" rx="2" fill="currentColor"/></svg>'
    : '<svg viewBox="0 0 24 24" width="20" height="20"><path fill="currentColor" d="M3.4 20.4 21 12 3.4 3.6 3.4 10.2 15 12 3.4 13.8z"/></svg>';
  $("runbar").classList.toggle("hidden", !on);
  modelSel.disabled = on;
}

async function send() {
  if (busy) { busy.abort(); return; }
  const text = input.value.trim();
  if (!text) return;
  input.value = "";
  autosize();
  if (!history.length) chat.innerHTML = "";
  const userMsg = { role: "user", content: text };
  history.push(userMsg);
  renderChatMessage(userMsg);
  toBottom(chat);
  saveHistory();

  busy = new AbortController();
  setBusy(true);
  $("runtext").textContent = thinkBox.checked ? "thinking…" : "reading…";

  // live elements for the step being streamed
  let think = null, thinkText = "", bubble = null, acc = "", card = null, cardArg = "", stepStart = 0;
  const follow = () => { if (nearBottom(chat)) toBottom(chat); };

  try {
    const r = await fetch("/api/chat", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ messages: history, model: modelSel.value || undefined, think: thinkBox.checked }),
      signal: busy.signal,
    });
    if (!r.ok) {
      const e = await r.json().catch(() => ({}));
      throw new Error(e.error || `HTTP ${r.status}`);
    }
    const reader = r.body.getReader();
    const dec = new TextDecoder();
    let buf = "";
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      buf += dec.decode(value, { stream: true });
      let idx;
      while ((idx = buf.indexOf("\n\n")) !== -1) {
        const line = buf.slice(0, idx);
        buf = buf.slice(idx + 2);
        if (!line.startsWith("data: ")) continue;
        const ev = JSON.parse(line.slice(6));
        const stick = nearBottom(chat);
        if (ev.type === "step") {
          think = null; thinkText = ""; bubble = null; acc = ""; stepStart = performance.now();
          $("runtext").textContent = thinkBox.checked ? "thinking…" : "reading…";
        } else if (ev.type === "think") {
          if (!think) { think = thinkBlock("", true); chat.appendChild(think); }
          thinkText += ev.text;
          think.querySelector(".body").textContent = thinkText;
          const b = think.querySelector(".body"); b.scrollTop = b.scrollHeight;
          $("runtext").textContent = "thinking…";
        } else if (ev.type === "delta") {
          if (think) think.open = false;
          if (!bubble) { bubble = el("div", "msg assistant streaming"); chat.appendChild(bubble); }
          acc += ev.text;
          bubble.innerHTML = renderMarkdown(acc) || '<span class="meta">calling a tool…</span>';
          $("runtext").textContent = "writing…";
        } else if (ev.type === "step_done") {
          const meta = `${ev.tokens} tokens · ${ev.seconds}s · ${(ev.tokens / Math.max(ev.seconds, 0.1)).toFixed(1)} tok/s`;
          if (bubble) {
            bubble.classList.remove("streaming");
            if (!renderMarkdown(acc)) bubble.remove(); else bubble.appendChild(el("div", "meta", esc(meta)));
          }
          ev.meta = meta;
          stepStart = 0;
          pendingMeta = meta;
        } else if (ev.type === "message") {
          const m = ev.message;
          if (m.role === "assistant") { m.meta = pendingMeta; pendingMeta = ""; }
          if (m.tool) m.arg = cardArg;
          history.push(m);
          saveHistory();
        } else if (ev.type === "tool") {
          cardArg = ev.path || "";
          card = toolCard(ev.tool, cardArg, { running: true });
          chat.appendChild(card);
          $("runtext").textContent = `running ${ev.tool}…`;
        } else if (ev.type === "tool_result") {
          const done = toolCard(ev.tool, cardArg, { result: ev.result });
          if (card) card.replaceWith(done); else chat.appendChild(done);
          card = null;
        } else if (ev.type === "error") {
          addError(chat, ev.error);
        }
        if (stick) toBottom(chat);
      }
    }
  } catch (err) {
    if (err.name === "AbortError") {
      if (bubble) bubble.classList.remove("streaming");
      if (acc) { history.push({ role: "assistant", content: acc + "\n\n*(stopped)*" }); saveHistory(); }
      chat.appendChild(el("div", "sys", "stopped"));
    } else addError(chat, String(err.message || err));
  }
  busy = null;
  setBusy(false);
  follow();
}
let pendingMeta = "";

function autosize() {
  input.style.height = "auto";
  input.style.height = Math.min(input.scrollHeight, 150) + "px";
}
input.addEventListener("input", autosize);
input.addEventListener("keydown", (e) => {
  // Enter sends on a desktop keyboard; on a phone, Enter makes a new line and the button sends
  if (e.key === "Enter" && !e.shiftKey && !matchMedia("(pointer: coarse)").matches) { e.preventDefault(); send(); }
});
sendBtn.addEventListener("click", send);
$("newchat").addEventListener("click", () => {
  if (busy) busy.abort();
  history = [];
  saveHistory();
  renderChat();
});

// ============================================================ status + models
async function refreshStatus() {
  const dot = document.querySelector("#status .dot"), label = document.querySelector("#status .label");
  try {
    const s = await (await fetch("/api/status")).json();
    if (s.backend) {
      dot.className = "dot ok";
      const name = s.quarry_model ? s.quarry_model.replace(/(-0000\d-of-0000\d)?\.gguf$/, "") : `${s.models.length} model(s)`;
      label.textContent = `${s.backend} · ${name}`;
      const cur = modelSel.value || localStorage.getItem("olm_model");
      modelSel.innerHTML = "";
      for (const m of s.models) {
        const o = el("option"); o.value = m; o.textContent = m === "quarry" && s.quarry_model ? name : m;
        modelSel.appendChild(o);
      }
      if (cur && s.models.includes(cur)) modelSel.value = cur;
    } else {
      dot.className = "dot bad";
      label.textContent = "LLM server offline";
    }
  } catch {
    dot.className = "dot bad";
    label.textContent = "can't reach the PC";
  }
}
modelSel.addEventListener("change", () => localStorage.setItem("olm_model", modelSel.value));

// ============================================================ live (desktop openLLinuxM)
const live = $("live");
let liveFile = "", liveMtime = 0, liveTimer = null, nowCollapsed = localStorage.getItem("olm_now_hidden") === "1";

function shortModel(m) { return (m || "").replace(/(-0000\d-of-0000\d)?\.gguf$/, "").replace(/^.*\//, ""); }
function ago(sec) {
  if (sec < 60) return `${Math.round(sec)}s ago`;
  if (sec < 3600) return `${Math.round(sec / 60)} min ago`;
  return `${(sec / 3600).toFixed(1)} h ago`;
}

function renderSession(s) {
  const stick = nearBottom(live) || !liveFile;
  live.innerHTML = "";
  const where = s.dir ? s.dir.replace(/^\/home\/[^/]+/, "~") : "";
  live.appendChild(el("div", "sys", esc(`${s.file}${where ? " · " + where : ""}${s.effort ? " · effort " + s.effort : ""}`)));
  const msgs = s.messages;
  for (let i = 0; i < msgs.length; i++) {
    const m = msgs[i];
    if (m.role === "user") {
      let text = m.content || "";
      const wd = text.match(/^\[working directory: [^\]]*\]\s*/);
      if (wd) text = text.slice(wd[0].length);
      if (/^\[tool_result\]/.test(text)) { live.appendChild(toolCard("tool", "", { result: text.replace(/^\[tool_result\]\s*/, "") })); continue; }
      if (/^\[This session was compacted|^\[Resuming an earlier session/.test(text)) {
        const d = el("details", "think");
        d.innerHTML = "<summary>Summary of the earlier chat</summary><div class='body'></div>";
        d.querySelector(".body").textContent = text;
        live.appendChild(d);
        continue;
      }
      const d = el("div", "msg user");
      d.textContent = text + (m.images ? `\n[${m.images} image${m.images > 1 ? "s" : ""}]` : "");
      live.appendChild(d);
    } else if (m.role === "assistant") {
      if (m.reasoning) live.appendChild(thinkBlock(m.reasoning));
      const html = renderMarkdown(m.content, { hideTools: false });
      if (html) live.appendChild(el("div", "msg assistant", html));
      // tool calls: the results are the "tool" messages that follow, in order
      let j = i + 1;
      for (const c of m.tool_calls || []) {
        let result = null;
        if (j < msgs.length && msgs[j].role === "tool") {
          result = msgs[j].content + (msgs[j].images ? `\n[${msgs[j].images} image attached]` : "");
          j++;
        }
        live.appendChild(toolCard(c.name, toolSummary(c.name, c.args), { args: c.args, result }));
      }
      i = j - 1;
    } else if (m.role === "tool") {
      live.appendChild(toolCard("tool", "", { result: m.content }));
    }
  }
  if (!msgs.length) live.appendChild(el("div", "empty", '<p class="empty-sub">This session has no messages yet.</p>'));
  if (stick) toBottom(live);
}

function renderNow(q, running) {
  const pill = $("live-state"), meta = $("live-meta"), prog = $("live-progress"), now = $("live-now");
  $("live-dot").classList.toggle("on", !!(q && (q.gen || q.prompt)));
  if (!q) {
    pill.className = "pill off"; pill.textContent = "server offline";
    meta.textContent = running ? "openLLinuxM is open" : "openLLinuxM not running";
    prog.classList.add("hidden"); now.classList.add("hidden");
    return;
  }
  const ctx = q.n_ctx ? `${(q.ctx_used / 1000).toFixed(1)}K / ${Math.round(q.n_ctx / 1000)}K ctx` : "";
  const bits = [ctx];
  if (q.prompt) {
    pill.className = "pill read"; pill.textContent = "Reading prompt";
    const p = q.prompt;
    bits.unshift(`${p.done.toLocaleString()} / ${p.total.toLocaleString()} tok · ${p.tok_s} tok/s${p.eta_s >= 0 ? ` · ~${Math.ceil(p.eta_s / 60)} min left` : ""}`);
    prog.classList.remove("hidden");
    prog.querySelector(".bar").style.width = `${Math.min(100, (100 * p.done) / Math.max(p.total, 1))}%`;
  } else prog.classList.add("hidden");
  if (q.gen) {
    pill.className = "pill gen"; pill.textContent = "Generating";
    bits.unshift(`${q.gen.tokens} tok · ${q.gen.tok_s.toFixed(1)} tok/s`);
  } else if (!q.prompt) {
    const busy = q.idle_s !== undefined && q.idle_s < 3;
    pill.className = busy ? "pill gen" : "pill idle";
    pill.textContent = busy ? "Working" : running ? "Waiting" : "Idle";
    if (!busy) bits.unshift(`last active ${ago(q.idle_s || 0)}`);
  }
  if (!running) bits.push("openLLinuxM not running");
  meta.textContent = bits.filter(Boolean).join(" · ");

  const text = q.gen && q.gen.text;
  if (text) {
    now.classList.remove("hidden");
    now.classList.toggle("collapsed", nowCollapsed);
    $("live-now-toggle").textContent = nowCollapsed ? "show" : "hide";
    const box = $("live-now-text");
    const stick = nearBottom(box);
    const cut = text.indexOf("\n</think>\n");
    if (cut >= 0) {
      $("live-now-title").textContent = "Writing the answer";
      box.innerHTML = `<span class="th">${esc(text.slice(0, cut))}</span>\n${esc(text.slice(cut + 10))}`;
    } else {
      $("live-now-title").textContent = "Writing (thinking or answer)";
      box.textContent = text;
    }
    if (stick) toBottom(box);
  } else now.classList.add("hidden");
}

async function pollLive(force = false) {
  clearTimeout(liveTimer);
  try {
    const qs = force ? "" : `?file=${encodeURIComponent(liveFile)}&mtime=${liveMtime}`;
    const d = await (await fetch("/api/live" + qs)).json();
    renderNow(d.quarry, d.running);
    const s = d.session;
    if (!s) {
      live.innerHTML = '<div class="empty"><p class="empty-title">No sessions yet</p><p class="empty-sub">Start openLLinuxM on the PC; its chat shows up here.</p></div>';
    } else if (s.error) {
      // the file was being rewritten; try again next poll
    } else if (!s.unchanged) {
      const changedFile = s.file !== liveFile;
      if (changedFile) liveFile = "";
      renderSession(s);
      liveFile = s.file;
      liveMtime = s.mtime;
    }
  } catch {
    renderNow(null, false);
    $("live-state").textContent = "can't reach the PC";
  }
  const active = !$("live-dot").classList.contains("on") ? 4000 : 1500;
  liveTimer = setTimeout(pollLive, tab === "live" && !document.hidden ? active : 8000);
}

$("live-now-toggle").addEventListener("click", () => {
  nowCollapsed = !nowCollapsed;
  localStorage.setItem("olm_now_hidden", nowCollapsed ? "1" : "0");
  $("live-now").classList.toggle("collapsed", nowCollapsed);
  $("live-now-toggle").textContent = nowCollapsed ? "show" : "hide";
});
live.addEventListener("scroll", () => $("jump").classList.toggle("hidden", nearBottom(live)));
$("jump").addEventListener("click", () => toBottom(live));
document.addEventListener("visibilitychange", () => { if (!document.hidden) { pollLive(); refreshStatus(); } });

// ============================================================ start
renderChat();
refreshStatus();
setInterval(refreshStatus, 20000);
showTab(tab);
if (tab !== "live") pollLive();
