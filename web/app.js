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
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) +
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
  if (!s.is_final) return '';
  const d = new Date(s.updated_at);
  if (!isNaN(d.getTime()) && Date.now() - d.getTime() < 24 * 3600 * 1000) {
    return ' <span class="badge live">进行中</span>';
  }
  return ' <span class="badge stalled">停滞</span>';
}

// Per-agent badge classes; known agents get a fixed color, unknown ones
// keep the default .badge look (class kept for potential styling).
function agentClass(name) {
  return /^[a-z0-9-]+$/i.test(name || '') ? 'agent agent-' + name.toLowerCase() : 'agent';
}

function agentBadge(name) {
  return `<span class="badge ${agentClass(name)}">${esc(name)}</span>`;
}

// Local calendar day key ("Y-M-D" in the viewer's timezone), null when the
// timestamp is unusable.
function dayKey(ts) {
  const d = new Date(ts);
  if (isNaN(d.getTime())) return null;
  return d.getFullYear() + '-' + d.getMonth() + '-' + d.getDate();
}

// Local-day label for list grouping: 今天 / 昨天 / M月d日 (plus the year
// for other years).
function dayLabel(ts) {
  const d = new Date(ts);
  if (isNaN(d.getTime())) return '';
  const midnight = x => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime();
  const days = Math.round((midnight(new Date()) - midnight(d)) / 86400000);
  if (days === 0) return '今天';
  if (days === 1) return '昨天';
  if (d.getFullYear() === new Date().getFullYear()) {
    return (d.getMonth() + 1) + '月' + d.getDate() + '日';
  }
  return d.getFullYear() + '年' + (d.getMonth() + 1) + '月' + d.getDate() + '日';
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

// All projects a session belongs to: the main repo plus git_links-only
// repos (e.g. manual project-only links) — each a link to that project's
// timeline, so list rows show every relation, not just the main field.
function repoLinks(s) {
  const repos = [...new Set([s.repo_url, ...(s.linked_repos || [])].filter(Boolean))];
  return repos.map(r => `<a href="/?repo=${encodeURIComponent(r)}&sort=started_at&order=asc" title="查看该项目时间线">${esc(r)}</a>`).join(' · ');
}

function initList() {
  const form = document.getElementById('filter-form');
  const resultEl = document.getElementById('results');
  const pagerEl = document.getElementById('pager');
  const filtersEl = document.getElementById('active-filters');
  const limit = 20;
  let offset = 0;
  let refreshTimer = null;
  let lastCount = 0; // rows returned by the most recent load (delete fallback)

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

  // Active-filter chips: one chip per set form field ("键名: 值"; from/to as
  // local readable times), × clears that single field, the trailing chip
  // clears everything. Hidden (emptied) when no filter is set.
  function renderFilters() {
    if (!filtersEl) return;
    const val = n => form.elements[n].value.trim();
    let html = '';
    const chip = (key, text) => {
      html += `<span class="badge chip" data-key="${key}" title="点击清除该过滤">${esc(text)}<span class="x">×</span></span>`;
    };
    for (const k of LIST_STATE_KEYS) {
      if (val(k)) chip(k, k + ': ' + val(k));
    }
    for (const k of ['from', 'to']) {
      if (val(k)) chip(k, k + ': ' + val(k).replace('T', ' '));
    }
    if (html) html += '<span class="badge chip" id="clear-filters" title="清空全部过滤">清空全部</span>';
    // Merged-timeline jump while a task filter is active.
    if (val('task')) html += `<a class="badge" href="/task?label=${encodeURIComponent(val('task'))}" title="按时间交错查看该任务组的全部消息">合并时间线</a>`;
    filtersEl.innerHTML = html;
    filtersEl.querySelectorAll('.chip[data-key]').forEach(el => el.addEventListener('click', () => {
      form.elements[el.dataset.key].value = '';
      offset = 0;
      load();
    }));
    const all = filtersEl.querySelector('#clear-filters');
    if (all) all.addEventListener('click', () => {
      form.reset();
      offset = 0;
      load();
    });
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
    lastCount = data.sessions.length;
    renderFilters();
    if (!data.sessions.length) {
      // Empty account (no filters, nothing stored): onboarding with the
      // quick-start command; a filtered no-match keeps the plain message.
      const filtered = ['q', 'agent', 'task', 'repo', 'commit', 'from', 'to'].some(k => p.get(k));
      if (!filtered && !data.total) {
        resultEl.innerHTML = `
          <div class="empty">还没有会话</div>
          <div class="card reveal">
            <p>在开发机上执行以下命令，接入 agent 会话上报：</p>
            <code>${esc(installCmd('rk_xxx'))}</code>
            <p class="muted">先去 <a href="/tokens">Token 页</a>创建 token，再把命令里的 rk_xxx 换成它。</p>
          </div>`;
      } else {
        resultEl.innerHTML = '<div class="empty">没有匹配的会话</div>';
      }
    } else {
      // Rows are divs (not <a>) so each snippet can be its own deep link
      // to the exact message anchor in the detail page. Task badge and
      // repo links jump to the same-task group view (×N shows the group
      // size) and the project timelines; the danger button deletes the
      // session in place (management without opening the detail page).
      // Day-group headers ride along when the list is time-ordered and
      // not a search (search results interleave arbitrarily by relevance
      // of the snippet, date is not the organizing axis).
      const groupable = !p.get('q');
      const sortBy = p.get('sort') === 'started_at' ? 'started_at' : 'updated_at';
      let prevDay = null;
      resultEl.innerHTML = data.sessions.map(s => {
        let head = '';
        if (groupable) {
          const key = dayKey(s[sortBy]);
          if (key && key !== prevDay) {
            prevDay = key;
            head += `<div class="day-group">${esc(dayLabel(s[sortBy]))}</div>`;
          }
        }
        return head + `
        <div class="row">
          <div class="row-main">
            <a class="row-title" href="/session?id=${s.id}">${esc(s.title || '(无标题)')}${livenessBadge(s)}</a>
            <div class="row-sub">#${s.id} · ${agentBadge(s.agent)} · ${s.message_count} 条消息${s.task ? ` · <a class="badge" href="/?task=${encodeURIComponent(s.task)}" title="查看同任务会话">task: ${esc(s.task)}${s.task_count > 1 ? ' ×' + s.task_count : ''}</a><span class="badge chip task-edit" data-task="${esc(s.task)}" title="重命名任务组（留空 = 解散）">✎</span>` : ''}${repoLinks(s) ? ' · ' + repoLinks(s) : ''}${s.latest_commit ? ' · <code>' + esc(s.latest_commit.slice(0, 7)) + '</code>' : ''}</div>
            ${(s.snippets || []).map(sn => `
              <a class="snippet" href="/session?id=${s.id}#m${sn.seq}">#${sn.seq} ${highlightSnippet(sn.text)}</a>`).join('')}
          </div>
          <div class="row-side">
            <a class="row-time" href="/session?id=${s.id}" title="${esc(fmtTime(s.updated_at))}">${fmtRel(s.updated_at)}</a>
            <button class="btn danger small row-del" data-id="${s.id}" data-title="${esc(s.title || '(无标题)')}" data-count="${s.message_count}">删除</button>
          </div>
        </div>`;
      }).join('');
      // Whole-group rename from the list: prompt for the new label (empty
      // dissolves the group), then reload the list.
      resultEl.querySelectorAll('.task-edit').forEach(el => el.addEventListener('click', async () => {
        const from = el.dataset.task;
        const to = prompt(`重命名任务组「${from}」？\n输入新名称；留空 = 解散该组（清除全部成员的任务标签）。`, from);
        if (to === null) return;
        try {
          await api('/api/v1/tasks/rename', 'POST', { from, to: to.trim() });
          load({ silent: true });
        } catch (ex) { alert('重命名失败：' + ex.message); }
      }));
      resultEl.querySelectorAll('.row-del').forEach(btn => btn.addEventListener('click', async () => {
        if (!confirm(`删除会话 #${btn.dataset.id}「${btn.dataset.title}」？\n其 ${btn.dataset.count} 条消息与全部关联将一并删除，不可恢复。`)) return;
        try {
          await api('/api/v1/sessions/' + btn.dataset.id, 'DELETE');
          // Deleting the only row on this page would strand an empty page:
          // step back one page before reloading.
          if (lastCount === 1 && offset > 0) offset = Math.max(0, offset - limit);
          load({ silent: true });
        } catch (ex) { alert('删除失败：' + ex.message); }
      }));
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
// timeline (sessions of that repo sorted by started_at ascending). The
// title is the short owner/repo tail of the normalized host/owner/repo
// form; the full URL rides along as the sub line.
function repoName(url) {
  const parts = String(url || '').split('/').filter(Boolean);
  return parts.length >= 2 ? parts.slice(-2).join('/') : url;
}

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
            <div class="row-title">${esc(repoName(p.repo_url))}</div>
            <div class="row-sub muted">${esc(p.repo_url)} · ${p.session_count} 个会话 · 最近活动 ${fmtTime(p.last_activity)}</div>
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
        ${l.commit_hash ? `<code>${esc(l.commit_hash)}</code>` : '<span class="badge">仅项目关联</span>'}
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
  const wrap = document.getElementById('siblings-wrap');
  if (!el || !wrap) return;
  if (!s.task) { wrap.hidden = true; return; }
  let d;
  try {
    d = await api('/api/v1/sessions?task=' + encodeURIComponent(s.task) + '&limit=100');
  } catch (ex) {
    el.innerHTML = '<div class="muted">加载失败</div>';
    wrap.hidden = false;
    return;
  }
  const others = (d.sessions || []).filter(x => x.id !== s.id);
  if (!others.length) { wrap.hidden = true; return; }
  wrap.hidden = false;
  el.innerHTML = others.map(x => `
    <a class="row" href="/session?id=${x.id}">
      <div class="row-main">
        <div class="row-title">${esc(x.title || '(无标题)')}</div>
        <div class="row-sub">#${x.id} · ${agentBadge(x.agent)} · ${fmtTime(x.updated_at)}</div>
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

  // Head render is a function so task edits re-render it in place. The
  // task badge and repo link jump to the corresponding list views, and the
  // danger button is the session's management entry (delete cascades to
  // messages and git links).
  function renderHead() {
    headEl.innerHTML = `
      <a class="back" href="${esc(backHref)}">&#8592; 返回列表</a>
      <h2>${esc(s.title || '(无标题)')} <button id="edit-title" class="btn small" title="重命名">✎</button></h2>
      <div class="muted">
        #${s.id} · ${agentBadge(s.agent)} · ${s.message_count} 条消息 · 开始于 <span title="${esc(fmtTime(s.started_at))}">${fmtRel(s.started_at)}</span> · 更新于 <span title="${esc(fmtTime(s.updated_at))}">${fmtRel(s.updated_at)}</span>
        ${s.is_final ? ' · <span class="badge">final</span>' : livenessBadge(s)}
        ${s.task ? ' · <a class="badge" href="/?task=' + encodeURIComponent(s.task) + '" title="查看同任务会话">task: ' + esc(s.task) + '</a>' : ''}
      </div>
      ${s.cwd ? `<div class="muted">cwd：${esc(s.cwd)}</div>` : ''}
      ${s.repo_url ? `<div class="muted">repo：<a href="/?repo=${encodeURIComponent(s.repo_url)}&sort=started_at&order=asc" title="查看该项目时间线">${esc(s.repo_url)}</a></div>` : ''}
      <div class="head-actions"><button id="del-session" class="btn danger small">删除会话</button></div>`;
    // Inline title editor: the h2 swaps for input + 保存/取消; Enter saves,
    // Esc cancels, empty title is allowed (list falls back to "(无标题)").
    headEl.querySelector('#edit-title').addEventListener('click', () => {
      const h2 = headEl.querySelector('h2');
      h2.innerHTML = `
        <input id="title-input" value="${esc(s.title)}">
        <button id="title-save" class="btn small">保存</button>
        <button id="title-cancel" class="btn small">取消</button>`;
      const input = h2.querySelector('#title-input');
      input.focus();
      input.select();
      const save = async () => {
        try {
          const r = await api(`/api/v1/sessions/${id}/title`, 'POST', { title: input.value.trim() });
          s.title = r.session.title;
          renderHead();
        } catch (ex) { alert('保存失败：' + ex.message); }
      };
      h2.querySelector('#title-save').addEventListener('click', save);
      h2.querySelector('#title-cancel').addEventListener('click', renderHead);
      input.addEventListener('keydown', (e) => {
        if (e.key === 'Enter') { e.preventDefault(); save(); }
        if (e.key === 'Escape') { e.preventDefault(); renderHead(); }
      });
    });
    headEl.querySelector('#del-session').addEventListener('click', async () => {
      if (!confirm(`删除会话 #${s.id}「${s.title || '(无标题)'}」？\n其 ${s.message_count} 条消息与全部关联将一并删除，不可恢复。`)) return;
      try {
        await api(`/api/v1/sessions/${id}`, 'DELETE');
        location.href = backHref;
      } catch (ex) { alert('删除失败：' + ex.message); }
    });
  }
  renderHead();
  renderTranscript();
  renderLinks(id);
  renderTaskSiblings(s);

  // Task grouping (manual session linking): save this session's label, or
  // pull another session into this group by id. When only one side has a
  // label, the other joins it; when neither does, ask for a label first.
  const taskForm = document.getElementById('task-form');
  taskForm.task.value = s.task;
  taskForm.addEventListener('submit', async (e) => {
    e.preventDefault();
    const task = taskForm.task.value.trim();
    try {
      const r = await api(`/api/v1/sessions/${id}/task`, 'POST', { task });
      s.task = r.session.task;
      taskForm.task.value = s.task;
      syncTaskCard();
      renderHead();
      renderTaskSiblings(s);
    } catch (ex) { alert('保存失败：' + ex.message); }
  });

  // Whole-group rename (only meaningful while this session carries a
  // label): prompt for the new name, empty dissolves the group. The
  // merged-timeline link follows the same visibility rule.
  const renameBtn = document.getElementById('rename-task');
  const timelineLink = document.getElementById('task-timeline');
  const syncTaskCard = () => {
    if (renameBtn) renameBtn.hidden = !s.task;
    if (timelineLink) {
      timelineLink.hidden = !s.task;
      timelineLink.href = '/task?label=' + encodeURIComponent(s.task);
    }
  };
  syncTaskCard();
  if (renameBtn) {
    renameBtn.addEventListener('click', async () => {
      const from = s.task;
      const to = prompt(`重命名任务组「${from}」？\n输入新名称；留空 = 解散该组（清除全部成员的任务标签）。`, from);
      if (to === null) return;
      try {
        await api('/api/v1/tasks/rename', 'POST', { from, to: to.trim() });
        s.task = to.trim();
        taskForm.task.value = s.task;
        syncTaskCard();
        renderHead();
        renderTaskSiblings(s);
      } catch (ex) { alert('重命名失败：' + ex.message); }
    });
  }
  document.getElementById('link-session-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = e.target;
    const peer = f.peer.value.trim();
    if (!/^\d+$/.test(peer)) { alert('请输入数字会话 ID'); return; }
    if (peer === String(s.id)) { alert('不能关联会话自身'); return; }
    try {
      const pd = await api(`/api/v1/sessions/${peer}?limit=1`);
      const peerTask = pd.session.task;
      if (s.task) {
        await api(`/api/v1/sessions/${peer}/task`, 'POST', { task: s.task });
      } else if (peerTask) {
        const r = await api(`/api/v1/sessions/${id}/task`, 'POST', { task: peerTask });
        s.task = r.session.task;
        taskForm.task.value = s.task;
        syncTaskCard();
        renderHead();
      } else {
        alert('两个会话都没有任务标签：请先在上方为当前会话设置任务标签，再执行关联。');
        return;
      }
      f.reset();
      renderTaskSiblings(s);
    } catch (ex) { alert('关联失败：' + ex.message); }
  });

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

// ---- task merged-timeline page ----

// Task-page state: the group's sessions and the merged message timeline
// (most recent TASK_TIMELINE_LIMIT entries, oldest-first).
const TASK_TIMELINE_LIMIT = 2000;
let taskView = null; // { label, sessions, entries }

function visibleTaskEntries() {
  if (!taskView) return [];
  const kw = (document.getElementById('msg-filter')?.value || '').trim();
  const hideTools = document.getElementById('task-transcript')?.classList.contains('hide-tools');
  return taskView.entries.filter(m => {
    if (hideTools && (m.role === 'tool_call' || m.role === 'tool_result')) return false;
    if (kw && !m.content.toLowerCase().includes(kw.toLowerCase())) return false;
    return true;
  });
}

// One merged-timeline entry: renderMsg conventions (role class, tool
// collapse) plus a session tag (agent + #id + title prefix) linking to the
// message anchor in that session's detail page.
function renderTaskEntry(e, kw) {
  const tool = e.tool_name ? ' ' + e.tool_name : '';
  const time = `<span class="muted" title="${esc(fmtTime(e.created_at))}">${fmtRel(e.created_at)}</span>`;
  const title20 = e.session_title ? ' ' + Array.from(e.session_title).slice(0, 20).join('') : '';
  const tag = `<a class="badge ${agentClass(e.agent)}" href="/session?id=${e.session_id}#m${e.seq}" title="${esc(e.session_title || '(无标题)')}">${esc(e.agent)} #${e.session_id}${esc(title20)}</a>`;
  const body = kw ? highlightText(e.content, kw) : esc(e.content);
  if (e.role === 'tool_call' || e.role === 'tool_result') {
    return `
      <details class="msg ${e.role}">
        <summary><span class="role">${esc(e.role + tool)}</span>${tag}${time}</summary>
        <pre>${body}</pre>
      </details>`;
  }
  return `
    <div class="msg ${e.role}">
      <div class="msg-head"><span class="head-left"><span class="role">${esc(e.role)}</span>${tag}</span>${time}</div>
      <div class="msg-body">${body}</div>
    </div>`;
}

function renderTaskTranscript() {
  const trEl = document.getElementById('task-transcript');
  if (!taskView || !trEl) return;
  const kw = (document.getElementById('msg-filter')?.value || '').trim();
  const entries = visibleTaskEntries();
  let html = '';
  let prev = null;
  for (const e of entries) {
    // Session hand-off marker: different source session and a >30 min gap.
    if (prev && prev.session_id !== e.session_id &&
        new Date(e.created_at) - new Date(prev.created_at) > 30 * 60 * 1000) {
      html += `<div class="muted task-switch">—— 切换到 ${esc(e.agent)} 的会话 #${e.session_id} ——</div>`;
    }
    html += renderTaskEntry(e, kw);
    prev = e;
  }
  trEl.innerHTML = html || '<div class="empty">无匹配消息</div>';
}

async function initTask() {
  const label = new URLSearchParams(location.search).get('label');
  const headEl = document.getElementById('task-head');
  const trEl = document.getElementById('task-transcript');
  if (!label) {
    headEl.innerHTML = '<div class="error">缺少任务标签</div>';
    return;
  }
  let d;
  try {
    d = await api('/api/v1/tasks/' + encodeURIComponent(label) + '/transcript?limit=' + TASK_TIMELINE_LIMIT);
  } catch (ex) {
    headEl.innerHTML = '<div class="error">加载失败：' + esc(ex.message) + '</div>';
    return;
  }
  const entries = d.entries || [];
  taskView = { label, sessions: d.sessions || [], entries };

  // "Back to list" restores the list state, like the detail page.
  let backHref = '/';
  try {
    const qs = sessionStorage.getItem('recall:listState');
    if (qs) backHref = '/?' + qs;
  } catch (e) { /* private mode */ }

  headEl.innerHTML = `
    <a class="back" href="${esc(backHref)}">&#8592; 返回列表</a>
    <h2>任务组：${esc(label)}</h2>
    ${entries.length === TASK_TIMELINE_LIMIT ? `<div class="muted">消息较多，仅显示最近 ${TASK_TIMELINE_LIMIT} 条</div>` : ''}
    ${(taskView.sessions || []).map(x => `
      <a class="row" href="/session?id=${x.id}">
        <div class="row-main">
          <div class="row-title">${esc(x.title || '(无标题)')}</div>
          <div class="row-sub">#${x.id} · ${agentBadge(x.agent)} · ${x.message_count} 条消息 · ${fmtTime(x.started_at)} → ${fmtTime(x.updated_at)}</div>
        </div>
      </a>`).join('') || '<div class="empty">该任务组暂无会话</div>'}`;
  renderTaskTranscript();

  // Toolbar: same conventions as the detail page (keyword filter with
  // debounce, tools toggle — hiding is JS-filtered, no CSS needed).
  const filterInput = document.getElementById('msg-filter');
  let debounce = null;
  filterInput.addEventListener('input', () => {
    clearTimeout(debounce);
    debounce = setTimeout(renderTaskTranscript, 150);
  });
  const toggleBtn = document.getElementById('toggle-tools');
  toggleBtn.addEventListener('click', () => {
    const hidden = trEl.classList.toggle('hide-tools');
    toggleBtn.textContent = hidden ? '显示工具消息' : '隐藏工具消息';
    renderTaskTranscript();
  });
}

// ---- tokens page ----

// One-line client install command (served same-origin at /install.sh);
// token defaults to a placeholder until a real one is created.
function installCmd(token) {
  return 'curl -sL ' + location.origin + '/install.sh | sh -s -- --token ' + token;
}

function initTokens() {
  const listEl = document.getElementById('token-list');
  const cmdEl = document.getElementById('install-cmd');
  cmdEl.textContent = installCmd('rk_xxx');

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
      cmdEl.textContent = installCmd(d.token);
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
  else if (document.getElementById('task-transcript')) initTask();
  else if (document.getElementById('transcript')) initDetail();
  else if (document.getElementById('token-form')) initTokens();
  else if (document.getElementById('user-form')) initUsers();
});
