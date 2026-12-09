'use strict';
// wabot web admin — replaces the Electron desktop app + SSH manager.
// Security: no innerHTML with server data (textContent only), token kept in
// sessionStorage only, HTTPS-only API URL, no third-party scripts (CSP 'self').
(() => {
  const $ = (id) => document.getElementById(id);
  const S = sessionStorage;
  let timer = null, qrUrl = null;

  function cfg() { return { url: S.getItem('wabot.url'), token: S.getItem('wabot.token') }; }

  async function api(path, opts = {}) {
    const { url, token } = cfg();
    const res = await fetch(url + path, {
      ...opts,
      headers: { Authorization: 'Bearer ' + token },
      credentials: 'omit', cache: 'no-store', redirect: 'error', referrerPolicy: 'no-referrer',
    });
    if (res.status === 401) { logout('Token ditolak.'); throw new Error('unauthorized'); }
    if (res.status === 429) { logout('Terlalu banyak percobaan. Coba lagi 15 menit lagi.'); throw new Error('locked'); }
    if (!res.ok) throw new Error('HTTP ' + res.status);
    return res;
  }

  function fill(dl, obj) {
    dl.replaceChildren();
    for (const [k, v] of Object.entries(obj)) {
      const d = document.createElement('div'), dt = document.createElement('dt'), dd = document.createElement('dd');
      dt.textContent = k.replace(/_/g, ' ');
      dd.textContent = typeof v === 'boolean' ? (v ? 'aktif' : 'nonaktif') : String(v);
      d.append(dt, dd); dl.append(d);
    }
  }

  async function refresh() {
    try {
      const [st, info, pair, tasks, groups] = await Promise.all([
        api('/api/v1/status').then(r => r.json()),
        api('/api/v1/info').then(r => r.json()),
        api('/api/v1/pairing').then(r => r.json()),
        api('/api/v1/tasks').then(r => r.json()),
        api('/api/v1/groups').then(r => r.json()),
      ]);
      fill($('status'), st); fill($('info'), info);
      setConn(true);
      $('pairState').textContent = pair.linked ? 'Perangkat sudah terhubung.' :
        pair.has_qr ? 'Pindai QR ini dari WhatsApp → Perangkat tertaut.' : 'Menunggu QR dari server…';
      if (!pair.linked && pair.has_qr) {
        const blob = await api('/api/v1/pairing/qr.png').then(r => r.blob());
        if (qrUrl) URL.revokeObjectURL(qrUrl);
        qrUrl = URL.createObjectURL(blob); $('qr').src = qrUrl; $('qr').hidden = false;
      } else { $('qr').hidden = true; }
      renderTasks(tasks); renderGroups(groups);
    } catch (e) { setConn(false); }
  }

  function renderGroups(groups) {
    const tb = $('groups'); tb.replaceChildren();
    $('noGroups').hidden = groups.length > 0;
    for (const g of groups) {
      const tr = document.createElement('tr');
      for (const v of [g.Name || '(tanpa nama)', g.ID]) {
        const td = document.createElement('td'); td.textContent = v; tr.append(td);
      }
      const td = document.createElement('td'), b = document.createElement('button');
      b.className = 'ghost'; b.textContent = 'Nonaktifkan';
      b.addEventListener('click', async () => {
        if (!/^[0-9-]{5,62}@g\.us$/.test(g.ID)) return;
        if (!confirm('Nonaktifkan bot di grup ini? Owner bisa mengaktifkannya lagi dengan /bot on.')) return;
        await api('/api/v1/groups/' + encodeURIComponent(g.ID), { method: 'DELETE' }).catch(() => {});
        refresh();
      });
      td.append(b); tr.append(td); tb.append(tr);
    }
  }

  function renderTasks(tasks) {
    const tb = $('tasks'); tb.replaceChildren();
    $('noTasks').hidden = tasks.length > 0;
    for (const t of tasks) {
      const tr = document.createElement('tr');
      for (const v of [new Date(t.DueAt).toLocaleString('id-ID'), t.Target, t.Message]) {
        const td = document.createElement('td'); td.textContent = v; tr.append(td);
      }
      const td = document.createElement('td'), b = document.createElement('button');
      b.className = 'ghost'; b.textContent = 'Hapus';
      b.addEventListener('click', async () => {
        if (!confirm('Hapus pengingat ini? Tindakan ini tidak bisa dibatalkan.')) return;
        if (!/^[0-9a-f]{16}$/.test(t.ID)) return;
        await api('/api/v1/tasks/' + t.ID, { method: 'DELETE' }).catch(() => {});
        refresh();
      });
      td.append(b); tr.append(td); tb.append(tr);
    }
  }

  function setConn(on) { const p = $('conn'); p.textContent = on ? 'terhubung' : 'terputus'; p.className = 'pill ' + (on ? 'on' : 'off'); }

  function show(dash) {
    $('login').hidden = dash; $('dash').hidden = !dash; $('logout').hidden = !dash;
    clearInterval(timer);
    if (dash) { refresh(); timer = setInterval(refresh, 10000); }
  }

  function logout(msg) {
    S.removeItem('wabot.token'); $('token').value = ''; setConn(false);
    $('loginErr').textContent = msg || ''; show(false);
  }

  $('loginForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    let u;
    try { u = new URL($('apiUrl').value.trim()); } catch { $('loginErr').textContent = 'URL tidak valid.'; return; }
    if (u.protocol !== 'https:') { $('loginErr').textContent = 'Wajib HTTPS.'; return; }
    S.setItem('wabot.url', u.origin); S.setItem('wabot.token', $('token').value);
    $('loginErr').textContent = '';
    try { await api('/api/v1/status'); show(true); } catch (err) { if (!$('loginErr').textContent) $('loginErr').textContent = 'Tidak bisa terhubung: ' + err.message; }
  });
  $('logout').addEventListener('click', () => logout());

  const c = cfg();
  if (c.url) $('apiUrl').value = c.url;
  if (c.url && c.token) show(true);
})();
