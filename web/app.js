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

function initTopbar(me) {
  const el = document.getElementById('topbar');
  if (!el) return;
  el.innerHTML = `
    <div class="brand">recall</div>
    <nav>
      <a href="/">会话</a>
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

function initList() {
  const form = document.getElementById('filter-form');
  const resultEl = document.getElementById('results');
  const pagerEl = document.getElementById('pager');
  const limit = 20;
  let offset = 0;

  function query() {
    const p = new URLSearchParams();
    const val = n => form.elements[n].value.trim();
    for (const k of ['q', 'agent', 'repo', 'commit']) {
      if (val(k)) p.set(k, val(k));
    }
    const from = form.elements['from'].value;
    const to = form.elements['to'].value;
    if (from) p.set('from', new Date(from).toISOString());
    if (to) p.set('to', new Date(to).toISOString());
    p.set('limit', limit);
    p.set('offset', offset);
    return p.toString();
  }

  async function load() {
    let data;
    try {
      data = await api('/api/v1/sessions?' + query());
    } catch (ex) {
      resultEl.innerHTML = '<div class="error">加载失败：' + esc(ex.message) + '</div>';
      pagerEl.innerHTML = '';
      return;
    }
    if (!data.sessions.length) {
      resultEl.innerHTML = '<div class="empty">没有匹配的会话</div>';
    } else {
      resultEl.innerHTML = data.sessions.map(s => `
        <a class="row" href="/session?id=${s.id}">
          <div class="row-main">
            <div class="row-title">${esc(s.title || '(无标题)')}</div>
            <div class="row-sub">#${s.id} · ${esc(s.agent)}${s.repo_url ? ' · ' + esc(s.repo_url) : ''}</div>
          </div>
          <div class="row-time">${fmtTime(s.updated_at)}</div>
        </a>`).join('');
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
  }

  form.addEventListener('submit', (e) => { e.preventDefault(); offset = 0; load(); });
  load();
}

// ---- session detail page ----

function renderMsg(m) {
  const tool = m.tool_name ? ' ' + m.tool_name : '';
  const time = `<span class="muted">${fmtTime(m.created_at)}</span>`;
  if (m.role === 'tool_call' || m.role === 'tool_result') {
    return `
      <details class="msg ${m.role}">
        <summary><span class="role">${esc(m.role + tool)}</span>${time}</summary>
        <pre>${esc(m.content)}</pre>
      </details>`;
  }
  return `
    <div class="msg ${m.role}">
      <div class="msg-head"><span class="role">${esc(m.role)}</span>${time}</div>
      <div class="msg-body">${esc(m.content)}</div>
    </div>`;
}

function renderLinks(d) {
  const el = document.getElementById('links');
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
      renderLinks(await api('/api/v1/sessions/' + d.session.id));
    } catch (ex) { alert('删除失败：' + ex.message); }
  }));
}

async function initDetail() {
  const id = new URLSearchParams(location.search).get('id');
  const headEl = document.getElementById('detail-head');
  const trEl = document.getElementById('transcript');
  if (!id || !/^\d+$/.test(id)) {
    headEl.innerHTML = '<div class="error">缺少会话 id</div>';
    return;
  }
  let d;
  try {
    d = await api('/api/v1/sessions/' + id);
  } catch (ex) {
    headEl.innerHTML = '<div class="error">加载失败：' + esc(ex.message) + '</div>';
    return;
  }
  const s = d.session;
  headEl.innerHTML = `
    <a class="back" href="/">&#8592; 返回列表</a>
    <h2>${esc(s.title || '(无标题)')}</h2>
    <div class="muted">
      #${s.id} · ${esc(s.agent)} · 开始于 ${fmtTime(s.started_at)} · 更新于 ${fmtTime(s.updated_at)}
      ${s.is_final ? ' · <span class="badge">final</span>' : ''}
    </div>
    ${s.cwd ? `<div class="muted">cwd：${esc(s.cwd)}</div>` : ''}
    ${s.repo_url ? `<div class="muted">repo：${esc(s.repo_url)}</div>` : ''}`;
  trEl.innerHTML = d.messages.map(renderMsg).join('') || '<div class="empty">无消息</div>';
  renderLinks(d);

  document.getElementById('link-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = e.target;
    const note = f.note.value.trim();
    try {
      await api(`/api/v1/sessions/${id}/links`, 'POST', {
        repo_url: f.repo_url.value.trim(),
        commit_hash: f.commit_hash.value.trim(),
        note: note || null,
      });
      f.reset();
      renderLinks(await api('/api/v1/sessions/' + id));
    } catch (ex) { alert('添加失败：' + ex.message); }
  });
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
  else if (document.getElementById('transcript')) initDetail();
  else if (document.getElementById('token-form')) initTokens();
  else if (document.getElementById('user-form')) initUsers();
});
