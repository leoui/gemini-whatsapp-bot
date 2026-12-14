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
      headers: { ...(opts.headers || {}), Authorization: 'Bearer ' + token },
      credentials: 'omit', cache: 'no-store', redirect: 'error', referrerPolicy: 'no-referrer',
    });
    if (res.status === 401) { logout('Token ditolak.'); throw new Error('unauthorized'); }
    if (res.status === 429) { logout('Terlalu banyak percobaan. Coba lagi 15 menit lagi.'); throw new Error('locked'); }
    if (!res.ok && !opts.raw) throw new Error('HTTP ' + res.status);
    return res;
  }

  async function loadKeys() {
    let keys = [];
    try { keys = await api('/api/v1/keys').then(r => r.json()); } catch { return; }
    const tb = $('keys'); tb.replaceChildren();
    for (const k of keys) {
      const tr = document.createElement('tr');
      const c1 = document.createElement('td'); c1.textContent = k.hint;
      const c2 = document.createElement('td'); c2.textContent = k.source === 'server' ? 'server' : 'dashboard';
      const c3 = document.createElement('td'); c3.textContent = k.usable ? '✅ siap' : '⏸ jeda (kuota/sibuk)';
      const c4 = document.createElement('td');
      if (k.removable) {
        const b = document.createElement('button');
        b.className = 'ghost'; b.textContent = 'Hapus';
        b.onclick = async () => {
          if (!confirm('Hapus key ' + k.hint + '?')) return;
          await api('/api/v1/keys/' + encodeURIComponent(k.id), { method: 'DELETE' }).catch(() => {});
          loadKeys();
        };
        c4.append(b);
      }
      tr.append(c1, c2, c3, c4); tb.append(tr);
    }
  }

  $('keyForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const inp = $('newKey'), msg = $('keyMsg'), btn = e.submitter;
    msg.textContent = 'Mengecek key ke Google…'; btn.disabled = true;
    try {
      const res = await api('/api/v1/keys', { method: 'POST', raw: true,
        headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ key: inp.value.trim() }) });
      const out = await res.json().catch(() => ({}));
      if (res.ok) { msg.textContent = 'Key ' + out.hint + ' ditambahkan dan langsung dipakai.'; inp.value = ''; loadKeys(); }
      else msg.textContent = 'Gagal: ' + (out.error || ('HTTP ' + res.status));
    } catch { msg.textContent = 'Gagal menghubungi bot.'; }
    finally { btn.disabled = false; }
  });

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
      loadKeys();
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

  const lines = (id) => $(id).value.split(/[\n,;]+/).map(s => s.trim()).filter(Boolean);
  const num = (id) => parseInt($(id).value, 10);

  function fillSettings(r) {
    const s = r.settings, h = s.human;
    $('ownersNote').textContent = r.owners + ' nomor owner diatur lewat OWNER_NUMBERS di server (selalu diizinkan).';
    $('s_allowed').value = (s.allowed_numbers || []).join('\n');
    $('s_blocked').value = (s.blocked_numbers || []).join('\n');
    $('s_contacts').value = (s.contacts || []).map(c => '+' + c.number + ' = ' + c.name).join('\n');
    $('s_groups').checked = s.allow_groups; $('s_trigger').value = s.group_trigger || ''; $('s_rate').value = s.rate_per_minute;
    { const pick = $('s_model_pick'), known = [...pick.options].some(o => o.value === s.gemini_model);
      pick.value = known ? s.gemini_model : 'custom'; $('s_model').value = known ? '' : (s.gemini_model || '');
      $('s_model_wrap').hidden = pick.value !== 'custom'; }
    $('h_enabled').checked = h.enabled; $('h_minread').value = h.min_read_ms; $('h_maxread').value = h.max_read_ms;
    $('h_wpm').value = h.typing_wpm; $('h_var').value = h.variance_pct; $('h_pm').value = h.max_per_minute;
    $('h_ph').value = h.max_per_hour; $('h_active').checked = h.active_hours; $('h_start').value = h.active_start; $('h_end').value = h.active_end;
  }

  async function loadSettings() {
    try { fillSettings(await api('/api/v1/settings').then(r => r.json())); $('setMsg').textContent = ''; }
    catch (e) { $('setMsg').textContent = 'Gagal memuat pengaturan.'; }
  }

  $('setForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const body = {
      allowed_numbers: lines('s_allowed'), blocked_numbers: lines('s_blocked'),
      contacts: lines('s_contacts').map(l => { const i = l.indexOf('='); return i < 0 ? { number: l, name: '' } : { number: l.slice(0, i).trim(), name: l.slice(i + 1).trim() }; }),
      allow_groups: $('s_groups').checked, group_trigger: $('s_trigger').value.trim(), rate_per_minute: num('s_rate'),
      gemini_model: $('s_model_pick').value === 'custom' ? $('s_model').value.trim() : $('s_model_pick').value,
      human: { enabled: $('h_enabled').checked, min_read_ms: num('h_minread'), max_read_ms: num('h_maxread'),
        typing_wpm: num('h_wpm'), variance_pct: num('h_var'), max_per_minute: num('h_pm'), max_per_hour: num('h_ph'),
        active_hours: $('h_active').checked, active_start: num('h_start'), active_end: num('h_end') },
    };
    $('setMsg').textContent = 'Menyimpan…';
    try {
      const { url, token } = cfg();
      const res = await fetch(url + '/api/v1/settings', { method: 'PUT', body: JSON.stringify(body),
        headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + token },
        credentials: 'omit', cache: 'no-store', redirect: 'error', referrerPolicy: 'no-referrer' });
      const data = await res.json().catch(() => ({}));
      if (res.status === 401) return logout('Token ditolak.');
      if (!res.ok) { $('setMsg').textContent = 'Ditolak: ' + (data.error || ('HTTP ' + res.status)); return; }
      fillSettings(data); $('setMsg').textContent = '✅ Tersimpan dan langsung berlaku.'; refresh();
    } catch (err) { $('setMsg').textContent = 'Gagal menyimpan: ' + err.message; }
  });

  function setConn(on) { const p = $('conn'); p.textContent = on ? 'terhubung' : 'terputus'; p.className = 'pill ' + (on ? 'on' : 'off'); }

  function show(dash) {
    $('login').hidden = dash; $('dash').hidden = !dash; $('logout').hidden = !dash;
    clearInterval(timer);
    if (dash) { refresh(); loadSettings(); timer = setInterval(refresh, 10000); }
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

document.getElementById('s_model_pick').addEventListener('change', e => {
  document.getElementById('s_model_wrap').hidden = e.target.value !== 'custom';
});
