const $ = s => document.querySelector(s);
let token = localStorage.getItem('adminToken') || '';
let statsData = { short: {}, long: {} };

function api(path, opts = {}) {
  const h = opts.headers || {};
  if (token) h['X-Admin-Token'] = token;
  return fetch(path, { ...opts, headers: h }).then(async r => {
    if (r.status === 401) { window.location.href = '/login'; throw new Error('unauthorized'); }
    return r.json();
  });
}

function pct(c) {
  if (!c || c.requests === 0) return '—';
  return (100 * c.success / c.requests).toFixed(1) + '%';
}

function stat(name, win = 'short') {
  return (statsData[win] || {})[name] || { requests: 0, success: 0, fail: 0, retry: 0, errors: 0 };
}

async function refresh() {
  try {
    const [st, pool, keys, models, ses, logs, status] = await Promise.all([
      api('/api/stats'), api('/api/pool'), api('/api/keys'),
      api('/api/models').catch(() => []),
      api('/api/stats'), api('/api/logs'), api('/api/status'),
    ]);
    statsData = st;
    renderOverview(status);
    renderKeys(keys);
    renderModels(models);
    renderPool(pool);
    renderSessions(ses);
    renderLogs(logs);
    $('#status').textContent = '运行中 · ' + new Date().toLocaleTimeString();
  } catch (e) {
    $('#status').textContent = '未认证或离线';
  }
}

function renderModels(models) {
  const tb = $('#modeltable tbody');
  tb.innerHTML = '';
  for (const m of models || []) {
    const tr = document.createElement('tr');
    tr.innerHTML = `<td>${esc(m.id)}</td><td class="dim">${esc(m.name || '')}</td><td class="dim">${esc(m.native || '')}</td>`;
    tb.appendChild(tr);
  }
}

function renderOverview(status) {
  const o = stat('key:__total__');
  $('#overview').innerHTML = `
    <tr><td>运行时间</td><td>${status.uptime || '—'}</td></tr>
    <tr><td>API Keys</td><td>${status.keys ?? 0}</td></tr>
    <tr><td>代理总数 / 健康</td><td>${status.proxies ?? 0} / ${status.healthy ?? 0}</td></tr>
    <tr><td>可用免费模型</td><td>${status.models ?? 0}</td></tr>
    <tr><td>近 1h 请求 / 成功 / 失败</td><td>${o.requests} / ${o.success} / ${o.fail}</td></tr>`;
}

function renderKeys(keys) {
  const tb = $('#keytable tbody');
  tb.innerHTML = '';
  for (const k of keys || []) {
    const c = stat('key:' + k.name);
    const tr = document.createElement('tr');
    tr.innerHTML = `
      <td>${esc(k.name)}</td>
      <td class="dim">${esc(k.hint)}</td>
      <td class="dim">${(k.models || []).join(', ') || '全部'}</td>
      <td>${k.enabled ? '<span class="ok">启用</span>' : '<span class="bad">禁用</span>'}</td>
      <td>${pct(c)}</td>
      <td>
        <button onclick="setKey('${escAttr(k.id)}',${!k.enabled})">${k.enabled ? '禁用' : '启用'}</button>
        <button onclick="delKey('${escAttr(k.id)}')">删除</button>
      </td>`;
    tb.appendChild(tr);
  }
}

function setKey(id, enabled) {
  api('/api/keys', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id, enabled }) })
    .then(() => refresh()).catch(() => alert('操作失败'));
}

function delKey(id) {
  if (!confirm('确认删除该 key？')) return;
  api('/api/keys?id=' + encodeURIComponent(id), { method: 'DELETE' })
    .then(() => refresh()).catch(() => alert('删除失败'));
}

function renderPool(pool) {
  $('#poolmeta').textContent = `共 ${pool.length} 个`;
  const tb = $('#pooltable tbody');
  tb.innerHTML = '';
  for (const p of pool) {
    const c = stat('proxy:' + p.url);
    const tr = document.createElement('tr');
    tr.innerHTML = `
      <td>${esc(p.url)}</td>
      <td class="dim">${esc(p.source)}</td>
      <td>${p.disabled ? '<span class="bad">禁用</span>' : (p.healthy ? '<span class="ok">健康</span>' : '<span class="bad">不可用</span>')}</td>
      <td>${p.fails}</td>
      <td class="dim">${p.cooldown || ''}</td>
      <td>${pct(c)}</td>
      <td><button onclick="setProxy('${escAttr(p.url)}',${p.disabled})">${p.disabled ? '启用' : '禁用'}</button></td>`;
    tb.appendChild(tr);
  }
}

function setProxy(url, enabled) {
  api('/api/pool', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ url, enabled }) })
    .then(() => refresh()).catch(() => alert('失败'));
}

function renderSessions(st) {
  const tb = $('#sesstable tbody');
  tb.innerHTML = '';
  const rows = Object.entries(st.short || {}).filter(([k]) => k.startsWith('session:'))
    .sort((a, b) => b[1].requests - a[1].requests).slice(0, 20);
  for (const [k, c] of rows) {
    const tr = document.createElement('tr');
    tr.innerHTML = `<td class="dim">${esc(k.slice('session:'.length))}</td><td>${c.requests}</td><td>${pct(c)}</td><td class="bad">${c.fail}</td>`;
    tb.appendChild(tr);
  }
  if (!rows.length) tb.innerHTML = '<tr><td colspan=4 class="dim">暂无会话</td></tr>';
}

function renderLogs(logs) {
  const tb = $('#logtable tbody');
  tb.innerHTML = '';
  for (const l of (logs || []).slice(-50).reverse()) {
    const tr = document.createElement('tr');
    const f = JSON.stringify(l.fields || {});
    tr.innerHTML = `<td class="dim">${esc(l.time)}</td><td>${esc(l.level)}</td><td>${esc(l.msg)} <span class="dim">${esc(f)}</span></td>`;
    tb.appendChild(tr);
  }
}

function esc(s) { return String(s).replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c])); }
function escAttr(s) { return esc(s).replace(/'/g, '&#39;'); }

function logout() {
  localStorage.removeItem('adminToken');
  window.location.href = '/logout';
}

function autosize(el) {
  el.style.height = 'auto';
  el.style.height = Math.max(38, el.scrollHeight) + 'px';
}
document.querySelectorAll('textarea').forEach(el => {
  el.addEventListener('input', () => autosize(el));
  autosize(el);
});
function resetKeyForm() {
  for (const id of ['#kname', '#ktoken', '#kmodels']) {
    const el = $(id);
    if (!el) continue;
    el.value = '';
    autosize(el);
  }
}

function submitKey(e) {
  if (e && e.preventDefault) e.preventDefault();
  const nameEl = $('#kname');
  const tokenEl = $('#ktoken');
  if (!nameEl || !tokenEl) return;
  const name = nameEl.value.trim();
  const tokenValue = tokenEl.value.trim();
  if (!name) { alert('名称不能为空'); nameEl.focus(); return; }
  if (tokenValue.length < 9) { alert('API Key 至少需要 9 个字符'); tokenEl.focus(); return; }
  const modelsEl = $('#kmodels');
  const models = (modelsEl ? modelsEl.value : '').split(',').map(s => s.trim()).filter(Boolean);
  api('/api/keys', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name, token: tokenValue, models }) })
    .then(() => { refresh(); resetKeyForm(); })
    .catch(() => alert('新增失败'));
}

function connectEvents() {
  if (!window.EventSource) {
    refresh();
    setInterval(refresh, 5000);
    return;
  }
  const source = new EventSource('/api/events');
  source.onmessage = event => {
    try {
      const data = JSON.parse(event.data);
      if (data && data.stats) statsData = data.stats;
      if (data && data.status) {
        renderOverview(data.status);
        renderKeys(data.keys || []);
        renderModels(data.models || []);
        renderPool(data.pool || []);
        renderSessions(data.stats || { short: {} });
        renderLogs(data.logs || []);
        $('#status').textContent = '运行中 · ' + new Date().toLocaleTimeString();
      }
    } catch (err) {
      console.error('event parse failed', err);
    }
  };
  source.onerror = () => {
    if (token && $('#status')) $('#status').textContent = '重连中…';
  };
}

refresh();
connectEvents();
