'use strict';

// ---- shared helpers ----

async function api(path, method, body) {
  const opts = { method: method || 'GET', headers: {} };
  if (body !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body);
  }
  const res = await fetch(path, opts);
  if (res.status === 204) return null;
  let data = null;
  try { data = await res.json(); } catch (e) { /* no body */ }
  if (!res.ok) {
    const msg = (data && data.error) ? data.error : res.status + ' ' + res.statusText;
    const err = new Error(msg);
    err.status = res.status;
    throw err;
  }
  return data;
}

function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, c => (
    { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]
  ));
}

function fmtTime(ts) {
  if (!ts) return '—';
  const d = new Date(ts);
  if (isNaN(d.getTime())) return ts;
  const p = n => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + p(n.getMonth() + 1) + '-' + p(d.getDate()) +
    ' ' + p(d.getHours()) + ':' + p(d.getMinutes());
}

// Relative time for list/detail rows; the absolute timestamp rides along in
// the title attribute for hover.
function fmtRel(ts) {
  if (!ts) return '—';
  const d = new Date(ts);
  if (isNaN(d.getTime())) return ts;
  const s = (Date.now() - d.getTime()) / 1000;
  if (s < 60) return '刚刚';
  if (s < 3600) return Math.floor(s / 60) + ' 分钟前';
  if (s < 86400) return Math.floor(s / 3600) + ' 小时前';
  if (s < 30 * 86400) return Math.floor(s / 86400) + ' 天前';
  return fmtTime(ts);
}

// Liveness badge for sessions that never sent final: active within 24h,
// stalled beyond (item 24).
function livenessBadge(s) {
  if (s.is_final) return '';
  const d = new Date(s.updated_at);
  if (!isNaN(d.getTime()) && Date.now() - d.getTime() < 24 * 3600 * 1000) {
    return ' <span class="badge live">进行中</span>';
  }
  return ' <span class="badge stalled">停滞</span>';
}

// Local datetime-local value ("YYYY-MM-DDTHH:MM") from an ISO timestamp.
function isoToLocalInput(iso) {
  const d = new Date(iso);
  if (isNaN(d.getTime())) return '';
  const p = n => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) +
    'T' + p(d.getHours()) + ':' + p(d.getMinutes());
}

// Render an FTS snippet (server wraps hits in \x01/\x02) as safe HTML:
// escape EVERYTHING first, then substitute the two control-char markers for
// <mark> tags. Only the fixed literals are introduced, so content can never
// inject markup.
function highlightSnippet(text) {
  return esc(text).replace(/\x01/g, '<mark>').replace(/\x02/g, '</mark>');
}

function initTopbar(me) {
  const el = document.getElementById('topbar');
  if (!el) return;
  el.innerHTML = `
    <div class="brand">recall</div>
    <nav>
      <a href="/">会话</a>
      <a href="/projects">项目</a>
      <a href="/tokens">Token</a>
      ${me.is_admin ? '<a href="/users">用户</a>' : ''}
    </nav>
    <div class="userbox">
      <span class="muted">${esc(me.username)}</span>
      <button id="logout-btn" class="btn ghost small">登出</button>
    </div>`;
  document.getElementById('logout-btn').addEventListener('click', async () => {
    try { await api('/api/auth/logout', 'POST'); } catch (e) { /* ignore */ }
    location.href = '/login';
  });
}

// ---- login page ----

function initLogin() {
  const form = document.getElementById('login-form');
  const err = document.getElementById('login-error');
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    err.hidden = true;
    try {
      await api('/api/auth/login', 'POST', {
        username: form.username.value.trim(),
        password: form.password.value,
      });
      location.href = '/';
    } catch (ex) {
      err.textContent = ex.status === 401 ? '用户名或密码错误' : '登录失败：' + ex.message;
      err.hidden = false;
    }
  });
}

// ---- session list page ----

// Filter keys mirrored into the URL querystring (state survives refresh,
// bookmarks and sharing; offset included so pagination survives too).
const LIST_STATE_KEYS = ['q', 'agent', 'task', 'repo', 'commit', 'sort', 'order'];

function initList() {
  const form = document.getElementById('filter-form');
  const resultEl = document.getElementById('results');
  const pagerEl = document.getElementById('pager');
  const limit = 20;
  let offset = 0;
  let refreshTimer = null;

  // Restore full state from the URL.
  const initial = new URLSearchParams(location.search);
  for (const k of LIST_STATE_KEYS) {
    if (initial.get(k) && form.elements[k]) form.elements[k].value = initial.get(k);
  }
  for (const k of ['from', 'to']) {
    if (initial.get(k) && form.elements[k]) form.elements[k].value = isoToLocalInput(initial.get(k));
  }
  if (initial.get('offset')) offset = Math.max(0, parseInt(initial.get('offset'), 10) || 0);

  function query() {
    const p = new URLSearchParams();
    const val = n => form.elements[n].value.trim();
    for (const k of LIST_STATE_KEYS) {
      if (val(k)) p.set(k, val(k));
    }
    const from = form.elements['from'].value;
    const to = form.elements['to'].value;
    if (from) p.set('from', new Date(from).toISOString());
    if (to) p.set('to', new Date(to).toISOString());
    p.set('limit', limit);
    p.set('offset', offset);
    return p;
  }

  // URL + sessionStorage state sync (item 22): every load replaces the
  // querystring (without the private limit param) and stores the same state
  // for the detail page's "back to list" link.
  function syncState(p) {
    const url = new URLSearchParams();
    for (const [k, v] of p.entries()) {
      if (k !== 'limit') url.set(k, v);
    }
    const qs = url.toString();
    history.replaceState(null, '', qs ? '/?' + qs : '/');
    try { sessionStorage.setItem('recall:listState', qs); } catch (e) { /* private mode */ }
  }

  async function load({ silent } = {}) {
    let data;
    const p = query();
    try {
      data = await api('/api/v1/sessions?' + p.toString());
    } catch (ex) {
      if (!silent) {
        resultEl.innerHTML = '<div class="error">加载失败：' + esc(ex.message) + '</div>';
        pagerEl.innerHTML = '';
      }
      return;
    }
    syncState(p);
    if (!data.sessions.length) {
      resultEl.innerHTML = '<div class="empty">没有匹配的会话</div>';
    } else {
      // Rows are divs (not <a>) so each snippet can be its own deep link
      // to the exact message anchor in the detail page.
      resultEl.innerHTML = data.sessions.map(s => `
        <div class="row">
          <div class="row-main">
            <a class="row-title" href="/session?id=${s.id}">${esc(s.title || '(无标题)')}${s.task ? ` <span class="badge">task: ${esc(s.task)}</span>` : ''}${livenessBadge(s)}</a>
            <div class="row-sub">#${s.id} · ${esc(s.agent)} · ${s.message_count} 条消息${s.repo_url ? ' · ' + esc(s.repo_url) : ''}${s.latest_commit ? ' · <code>' + esc(s.latest_commit.slice(0, 7)) + '</code>' : ''}</div>
            ${(s.snippets || []).map(sn => `
              <a class="snippet" href="/session?id=${s.id}#m${sn.seq}">#${sn.seq} ${highlightSnippet(sn.text)}</a>`).join('')}
          </div>
          <a class="row-time" href="/session?id=${s.id}" title="${esc(fmtTime(s.updated_at))}">${fmtRel(s.updated_at)}</a>
        </div>`).join('');
    }
    const total = data.total || 0;
    const start = total ? offset + 1 : 0;
    const end = Math.min(offset + limit, total);
    pagerEl.innerHTML = `
      <span class="muted">${start}-${end} / ${total}</span>
      <button class="btn small" id="pg-prev" ${offset === 0 ? 'disabled' : ''}>上一页</button>
      <button class="btn small" id="pg-next" ${end >= total ? 'disabled' : ''}>下一页</button>`;
    pagerEl.querySelector('#pg-prev').addEventListener('click', () => {
      offset = Math.max(0, offset - limit);
      load();
    });
    pagerEl.querySelector('#pg-next').addEventListener('click', () => {
      if (end < total) { offset += limit; load(); }
    });

    // Auto-refresh while live sessions are on screen (item 24): silent
    // re-fetch every 60s — only #results/#pager are re-rendered, so an
    // in-progress search input is never disturbed.
    if (refreshTimer) clearInterval(refreshTimer);
    if (data.sessions.some(s => !s.is_final && Date.now() - new Date(s.updated_at).getTime() < 24 * 3600 * 1000)) {
      refreshTimer = setInterval(() => load({ silent: true }), 60000);
    }
  }

  form.addEventListener('submit', (e) => { e.preventDefault(); offset = 0; load(); });
  load();
}

// ---- projects page ----

// Repo-grouped session overview; each project links to its in-project
// timeline (sessions of that repo sorted by started_at ascending).
function initProjects() {
  const el = document.getElementById('projects');
  api('/api/v1/projects').then(d => {
    if (!d.projects.length) {
      el.innerHTML = '<div class="empty">暂无项目（会话关联 repo 后自动出现）</div>';
      return;
    }
    el.innerHTML = d.projects.map(p => {
      const tl = '/?repo=' + encodeURIComponent(p.repo_url) + '&sort=started_at&order=asc';
      return `
        <a class="row" href="${tl}">
          <div class="row-main">
            <div class="row-title">${esc(p.repo_url)}</div>
            <div class="row-sub">${p.session_count} 个会话 · 最近活动 ${fmtTime(p.last_activity)}</div>
          </div>
          <div class="row-time">${fmtTime(p.last_activity)}</div>
        </a>`;
    }).join('');
  }).catch(ex => {
    el.innerHTML = '<div class="error">加载失败：' + esc(ex.message) + '</div>';
  });
}

// ---- session detail page ----

// Detail-page state: fetched messages (ascending, growing via "load
// earlier"), the current keyword filter and the tools-hidden toggle.
const DETAIL_PAGE_SIZE = 500;
let detail = null; // { id, s, msgs, more }

function highlightText(text, kw) {
  // Safe keyword highlight: slice the RAW string at (case-insensitive) hit
  // boundaries, esc() each piece, and only then join with fixed <mark>
  // literals — content can never inject markup.
  const lower = text.toLowerCase();
  const needle = kw.toLowerCase();
  let out = '', i = 0;
  for (;;) {
    const at = lower.indexOf(needle, i);
    if (at < 0) break;
    out += esc(text.slice(i, at)) + '<mark>' + esc(text.slice(at, at + kw.length)) + '</mark>';
    i = at + kw.length;
  }
  return out + esc(text.slice(i));
}

function renderMsg(m, kw) {
  const tool = m.tool_name ? ' ' + m.tool_name : '';
  const time = `<span class="muted" title="${esc(fmtTime(m.created_at))}">${fmtRel(m.created_at)}</span>`;
  const body = kw ? highlightText(m.content, kw) : esc(m.content);
  // id="m<seq>" anchors deep links (search snippets, copyable URLs).
  if (m.role === 'tool_call' || m.role === 'tool_result') {
    return `
      <details class="msg ${m.role}" id="m${m.seq}">
        <summary><span class="role">${esc(m.role + tool)}</span>${time}</summary>
        <pre>${body}</pre>
      </details>`;
  }
  return `
    <div class="msg ${m.role}" id="m${m.seq}">
      <div class="msg-head"><span class="role">${esc(m.role)}</span>${time}</div>
      <div class="msg-body">${body}</div>
    </div>`;
}

// Same format conventions as "recall context" for one session (role
// headers, tool_result trimmed past 2000 runes head-800/tail-400) — the
// copy button and the CLI stay interchangeable (item 23).
function sessionToMarkdown(s, msgs) {
  const lines = [];
  lines.push(`## Session ${s.id} — ${s.title || '(no title)'}`, '');
  let meta = '`' + s.agent + '`';
  if (s.task) meta += ' · task `' + s.task + '`';
  if (s.repo_url) {
    meta += ' · `' + s.repo_url + '`';
    if (s.latest_commit) meta += ' @ `' + s.latest_commit.slice(0, 7) + '`';
  }
  meta += ' · ' + (s.started_at || '') + ' → ' + (s.updated_at || '');
  lines.push(meta, '');
  for (const m of msgs) {
    let header = m.role + (m.tool_name ? ' ' + m.tool_name : '');
    let content = m.content;
    if (m.role === 'tool_result') {
      const r = Array.from(content);
      if (r.length > 2000) {
        content = r.slice(0, 800).join('') +
          `\n[... ${r.length - 800 - 400} chars omitted ...]\n` +
          r.slice(r.length - 400).join('');
      }
    }
    if (!content.includes('\n') && Array.from(content).length <= 120) {
      lines.push(`**[${header}]** ${content}`, '');
    } else {
      lines.push(`**[${header}]**`, content, '');
    }
  }
  return lines.join('\n');
}

function visibleDetailMsgs() {
  if (!detail) return [];
  const kw = (document.getElementById('msg-filter')?.value || '').trim();
  const hideTools = document.getElementById('transcript')?.classList.contains('hide-tools');
  return detail.msgs.filter(m => {
    if (hideTools && (m.role === 'tool_call' || m.role === 'tool_result')) return false;
    if (kw && !m.content.toLowerCase().includes(kw.toLowerCase())) return false;
    return true;
  });
}

function renderTranscript() {
  const trEl = document.getElementById('transcript');
  if (!detail || !trEl) return;
  const kw = (document.getElementById('msg-filter')?.value || '').trim();
  const msgs = visibleDetailMsgs();
  const loadMore = detail.more
    ? `<button class="btn small" id="load-earlier">加载更早（还有 ${detail.s.message_count - detail.msgs.length} 条）</button>`
    : '';
  trEl.innerHTML = loadMore +
    (msgs.map(m => renderMsg(m, kw)).join('') || '<div class="empty">无匹配消息</div>');
  const btn = trEl.querySelector('#load-earlier');
  if (btn) btn.addEventListener('click', loadEarlier);
}

async function loadEarlier() {
  if (!detail || !detail.msgs.length) return;
  const fromSeq = detail.msgs[0].seq;
  try {
    const d = await api(`/api/v1/sessions/${detail.id}?from_seq=${fromSeq}&limit=${DETAIL_PAGE_SIZE}`);
    detail.more = d.messages.length === DETAIL_PAGE_SIZE;
    if (d.messages.length) detail.msgs = d.messages.concat(detail.msgs);
    renderTranscript();
  } catch (ex) { alert('加载失败：' + ex.message); }
}

function renderLinks(id) {
  const el = document.getElementById('links');
  // Only the links are fetched here (item 26): no full-transcript re-pull
  // on add/delete refreshes.
  api(`/api/v1/sessions/${id}/links`).then(d => {
    el.innerHTML = d.git_links.map(l => `
      <div class="link-row" data-id="${l.id}">
        <code>${esc(l.commit_hash)}</code>
        <span>${esc(l.repo_url)}</span>
        <span class="badge">${esc(l.created_by)}</span>
        ${l.note ? `<span class="muted">${esc(l.note)}</span>` : ''}
        <button class="btn danger small del-link">删除</button>
      </div>`).join('') || '<div class="muted">暂无关联</div>';
    el.querySelectorAll('.del-link').forEach(btn => btn.addEventListener('click', async () => {
      if (!confirm('删除该关联？')) return;
      try {
        await api('/api/v1/links/' + btn.closest('.link-row').dataset.id, 'DELETE');
        renderLinks(id);
      } catch (ex) { alert('删除失败：' + ex.message); }
    }));
  }).catch(ex => {
    el.innerHTML = '<div class="error">加载失败：' + esc(ex.message) + '</div>';
  });
}

// GitHub (and GitHub-compatible) commit URLs carry the hash in the path —
// parse it out so users can paste the URL they copied from the browser.
function parseCommitInput(v) {
  const m = /commit\/([0-9a-f]{7,40})/i.exec(v.trim());
  return m ? m[1] : v.trim();
}

// Same-task sessions: other sessions carrying the same task label, listed
// in the detail sidebar (cross-agent continuation of one logical task).
async function renderTaskSiblings(s) {
  const el = document.getElementById('task-siblings');
  if (!el) return;
  if (!s.task) { el.closest('.card').hidden = true; return; }
  let d;
  try {
    d = await api('/api/v1/sessions?task=' + encodeURIComponent(s.task) + '&limit=100');
  } catch (ex) {
    el.innerHTML = '<div class="muted">加载失败</div>';
    return;
  }
  const others = (d.sessions || []).filter(x => x.id !== s.id);
  if (!others.length) { el.closest('.card').hidden = true; return; }
  el.innerHTML = others.map(x => `
    <a class="row" href="/session?id=${x.id}">
      <div class="row-main">
        <div class="row-title">${esc(x.title || '(无标题)')}</div>
        <div class="row-sub">#${x.id} · ${esc(x.agent)} · ${fmtTime(x.updated_at)}</div>
      </div>
    </a>`).join('');
}

async function initDetail() {
  const id = new URLSearchParams(location.search).get('id');
  const headEl = document.getElementById('detail-head');
  const trEl = document.getElementById('transcript');
  if (!id || !/^\d+$/.test(id)) {
    headEl.innerHTML = '<div class="error">缺少会话 id</div>';
    return;
  }
  // Long sessions render in pages (item 34/23): latest DETAIL_PAGE_SIZE
  // messages first, older ones on demand. Keyword filtering applies to
  // what is loaded.
  let d;
  try {
    d = await api(`/api/v1/sessions/${id}?limit=${DETAIL_PAGE_SIZE}`);
  } catch (ex) {
    headEl.innerHTML = '<div class="error">加载失败：' + esc(ex.message) + '</div>';
    return;
  }
  const s = d.session;
  detail = { id, s, msgs: d.messages, more: d.messages.length === DETAIL_PAGE_SIZE };

  // "Back to list" restores the exact list state (filters + page, item 22).
  let backHref = '/';
  try {
    const qs = sessionStorage.getItem('recall:listState');
    if (qs) backHref = '/?' + qs;
  } catch (e) { /* private mode */ }

  headEl.innerHTML = `
    <a class="back" href="${esc(backHref)}">&#8592; 返回列表</a>
    <h2>${esc(s.title || '(无标题)')}</h2>
    <div class="muted">
      #${s.id} · ${esc(s.agent)} · ${s.message_count} 条消息 · 开始于 <span title="${esc(fmtTime(s.started_at))}">${fmtRel(s.started_at)}</span> · 更新于 <span title="${esc(fmtTime(s.updated_at))}">${fmtRel(s.updated_at)}</span>
      ${s.is_final ? ' · <span class="badge">final</span>' : livenessBadge(s)}
      ${s.task ? ' · <span class="badge">task: ' + esc(s.task) + '</span>' : ''}
    </div>
    ${s.cwd ? `<div class="muted">cwd：${esc(s.cwd)}</div>` : ''}
    ${s.repo_url ? `<div class="muted">repo：${esc(s.repo_url)}</div>` : ''}`;
  renderTranscript();
  renderLinks(id);
  renderTaskSiblings(s);

  // Toolbar (item 23): keyword filter, tools toggle, copy-as-markdown.
  const filterInput = document.getElementById('msg-filter');
  if (filterInput) {
    let debounce = null;
    filterInput.addEventListener('input', () => {
      clearTimeout(debounce);
      debounce = setTimeout(renderTranscript, 150);
    });
  }
  const toggleBtn = document.getElementById('toggle-tools');
  if (toggleBtn) {
    toggleBtn.addEventListener('click', () => {
      const hidden = trEl.classList.toggle('hide-tools');
      toggleBtn.textContent = hidden ? '显示工具消息' : '隐藏工具消息';
      renderTranscript();
    });
  }
  const copyBtn = document.getElementById('copy-md');
  if (copyBtn) {
    copyBtn.addEventListener('click', async () => {
      const md = sessionToMarkdown(s, visibleDetailMsgs());
      try {
        await navigator.clipboard.writeText(md);
        copyBtn.textContent = '已复制';
        setTimeout(() => { copyBtn.textContent = '复制为 markdown'; }, 1500);
      } catch (ex) { alert('复制失败：' + ex.message); }
    });
  }

  // Deep link (#m<seq> from search snippets): scroll to the message and
  // flash it; open tool messages so the target is visible. The target must
  // be in the loaded window — for deep links into ancient history, load
  // earlier first.
  if (/^#m\d+$/.test(location.hash)) {
    const seq = parseInt(location.hash.slice(2), 10);
    const ensureVisible = async () => {
      while (detail && detail.more && !detail.msgs.some(m => m.seq === seq)) {
        await loadEarlier();
      }
      const el = document.getElementById(location.hash.slice(1));
      if (el) {
        if (el.tagName === 'DETAILS') el.open = true;
        el.scrollIntoView({ block: 'center' });
        el.classList.add('anchor-flash');
      }
    };
    ensureVisible();
  }

  const form = document.getElementById('link-form');
  if (form) {
    // Prefill the repo with the session's main repo (item 26).
    if (s.repo_url && !form.repo_url.value) form.repo_url.value = s.repo_url;
    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      const f = e.target;
      const note = f.note.value.trim();
      try {
        await api(`/api/v1/sessions/${id}/links`, 'POST', {
          repo_url: f.repo_url.value.trim(),
          commit_hash: parseCommitInput(f.commit_hash.value),
          note: note || null,
        });
        f.reset();
        if (s.repo_url) f.repo_url.value = s.repo_url;
        renderLinks(id);
      } catch (ex) { alert('添加失败：' + ex.message); }
    });
  }
}

// ---- tokens page ----

function initTokens() {
  const listEl = document.getElementById('token-list');

  async function load() {
    let d;
    try {
      d = await api('/api/v1/tokens');
    } catch (ex) {
      listEl.innerHTML = '<div class="error">加载失败：' + esc(ex.message) + '</div>';
      return;
    }
    listEl.innerHTML = d.tokens.map(t => `
      <div class="row" data-id="${t.id}">
        <div class="row-main">
          <div class="row-title">${esc(t.name)}</div>
          <div class="row-sub">#${t.id} · 创建于 ${fmtTime(t.created_at)}
            · ${t.last_used_at ? '最近使用 ' + fmtTime(t.last_used_at) : '未使用'}</div>
        </div>
        <button class="btn danger small del-token">删除</button>
      </div>`).join('') || '<div class="empty">暂无 token</div>';
    listEl.querySelectorAll('.del-token').forEach(btn => btn.addEventListener('click', async () => {
      if (!confirm('删除该 token？使用它的上报将立即失效。')) return;
      try {
        await api('/api/v1/tokens/' + btn.closest('.row').dataset.id, 'DELETE');
        load();
      } catch (ex) { alert('删除失败：' + ex.message); }
    }));
  }

  document.getElementById('token-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = e.target;
    const name = f.name.value.trim() || 'default';
    try {
      const d = await api('/api/v1/tokens', 'POST', { name });
      f.reset();
      const box = document.getElementById('new-token');
      document.getElementById('new-token-value').textContent = d.token;
      box.hidden = false;
      load();
    } catch (ex) { alert('创建失败：' + ex.message); }
  });
  load();
}

// ---- users page (admin) ----

function initUsers() {
  const listEl = document.getElementById('user-list');

  async function load() {
    let d;
    try {
      d = await api('/api/v1/users');
    } catch (ex) {
      listEl.innerHTML = '<div class="error">加载失败：' + esc(ex.message) + '</div>';
      return;
    }
    listEl.innerHTML = d.users.map(u => `
      <div class="row">
        <div class="row-main">
          <div class="row-title">${esc(u.username)} ${u.is_admin ? '<span class="badge">admin</span>' : ''}</div>
          <div class="row-sub">#${u.id} · 创建于 ${fmtTime(u.created_at)}</div>
        </div>
      </div>`).join('');
  }

  document.getElementById('user-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = e.target;
    try {
      await api('/api/v1/users', 'POST', {
        username: f.username.value.trim(),
        password: f.password.value,
        is_admin: f.is_admin.checked,
      });
      f.reset();
      load();
    } catch (ex) {
      alert(ex.status === 409 ? '用户名已存在' : '创建失败：' + ex.message);
    }
  });
  load();
}

// ---- boot ----

document.addEventListener('DOMContentLoaded', async () => {
  if (document.getElementById('login-form')) {
    initLogin();
    return;
  }
  let me;
  try {
    me = await api('/api/auth/me');
  } catch (ex) {
    if (ex.status === 401) { location.href = '/login'; return; }
    console.error(ex);
    return;
  }
  initTopbar(me);
  if (document.getElementById('filter-form')) initList();
  else if (document.getElementById('projects')) initProjects();
  else if (document.getElementById('transcript')) initDetail();
  else if (document.getElementById('token-form')) initTokens();
  else if (document.getElementById('user-form')) initUsers();
});
