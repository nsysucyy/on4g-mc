import { draw } from './terrain.js';
import { parse, look, weigh, mine as mineOf, link, releases, newer } from './pack.js';

const $ = s => document.querySelector(s), page = $('#page'), top = $('#top');
let me = {}, leave = [], token = 0; // leave：離開這頁時要收掉的東西

// ---- 小工具。所有內容都用文字節點放進去，不會被當成 HTML
function h(tag, props, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k in e && typeof v !== 'string') e[k] = v;
    else e.setAttribute(k, v);
  }
  e.append(...kids.flat(9).filter(k => k != null && k !== false));
  return e;
}
const gb = mb => +(mb / 1024).toFixed(1) + ' GB';
const when = t => new Date(t * 1000).toLocaleString('zh-TW', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false });

const api = (path, body) => send(path, body === undefined ? undefined : JSON.stringify(body));
async function send(path, body) {
  let r;
  try {
    r = await fetch('/api' + path, body === undefined ? {} : { method: 'POST', body });
  } catch { throw new Error('網路不通，檢查一下連線再試'); }
  const j = await r.json().catch(() => ({})), off = Date.parse(r.headers.get('date')) - Date.now();
  if (Math.abs(off - skew) > 2000) skew = off; // 手機的時鐘不準，倒數也要準
  if (r.ok) return j;
  if (r.status === 401 && path !== '/me') { me = {}; go(); }
  throw Object.assign(new Error(j.error || '出了點問題，請稍後再試'), { status: r.status });
}

let skew = 0;
const nowSec = () => (Date.now() + skew) / 1000;
// timer 是每秒會動的字：f 回傳現在要顯示什麼
function timer(f, attrs = {}) {
  const e = h('span', { role: 'timer', ...attrs }, f());
  e.tick = () => { const s = f(); if (e.textContent !== s) e.textContent = s; };
  e.dataset.tick = '';
  return e;
}
setInterval(() => { if (!document.hidden) document.querySelectorAll('[data-tick]').forEach(e => e.tick?.()); }, 1000);
const mmss = n => `${Math.floor(n / 60)}:${String(Math.floor(n % 60)).padStart(2, '0')}`;
const until = t => Math.max(0, Math.ceil(t - nowSec()));

// 遊戲裡現在幾點（0–24000，0 是早上六點）；不知道是 null。一秒 20 格
const gameTime = v => v.clock_at ? (v.clock + (v.clock_runs ? Math.max(0, nowSec() - v.clock_at) * 20 : 0)) % 24000 : null;
const gameClock = t => { const m = Math.floor(t * 60 / 1000 + 360) % 1440; return `${Math.floor(m / 60)}:${String(m % 60).padStart(2, '0')}`; };
const clock = v => v.state === 'running' && v.clock_at > 0 && h('div', { class: 'clock' }, h('span', {}, v.clock_runs ? '遊戲時間' : '遊戲時間（停著）'), timer(() => gameClock(gameTime(v))));
// 倒數：開機中還要多久、多久沒人就休眠
const countdown = v => v.state === 'starting' && v.ready_at > 0 ? h('p', { class: 'now' }, timer(() => until(v.ready_at) ? mmss(until(v.ready_at)) : '快好了', { class: 'big' }), h('span', { class: 'note' }, '大概還要這麼久'))
  : v.state === 'running' && v.sleep_at > 0 && h('p', { class: 'now' }, timer(() => until(v.sleep_at) ? mmss(until(v.sleep_at)) : '準備休眠', { class: 'big' }), h('span', { class: 'note' }, '內沒人進來就休眠'));

let toastTimer;
function toast(text) {
  $('#toast').textContent = text;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => $('#toast').textContent = '', 4000);
}

// 按下去到做完之前不能再按
async function busy(btn, f) {
  btn.disabled = true;
  try { return await f(); } catch (e) { toast(e.message); } finally { btn.disabled = false; }
}

// 每隔幾秒做一次；頁面切到背景就停
function every(sec, f) {
  const tick = () => { if (!document.hidden) f(); };
  const id = setInterval(tick, sec * 1000);
  document.addEventListener('visibilitychange', tick);
  leave.push(() => { clearInterval(id); document.removeEventListener('visibilitychange', tick); });
}

// ---- 世界
const NAMES = { installing: '安裝中', starting: '啟動中', running: '運作中', stopping: '關機中', restoring: '還原中', updating: '換版本中', stopped: '已關機', asleep: '休眠中', error: '出錯了', suspended: '停權中', unknown: '狀態不明' };
const stateTag = s => h('span', { class: 'state', 'data-s': s }, h('i'), NAMES[s] || s);
const up = v => ['installing', 'starting', 'running'].includes(v.state) || v.started_at > 0;

function land(seed, state, started, v = {}) {
  const c = h('canvas', { 'aria-hidden': 'true' });
  const paint = () => {
    const min = started ? (Date.now() / 1000 - started) / 60 : 0;
    draw(c, seed, state, state === 'installing' ? .3 + .6 * (1 - Math.exp(-min / 4)) : 1, gameTime(v)); // 越裝越完整，但不假裝知道進度
  };
  const o = new ResizeObserver(paint);
  o.observe(c);
  leave.push(() => o.disconnect());
  if (v.clock_runs) { c.tick = () => { if (Math.floor(nowSec()) % 5 === 0) paint(); }; c.dataset.tick = ''; } // 太陽慢慢走
  return c;
}

function meter(label, used, max, text, calm) {
  const n = max > 0 ? Math.min(10, Math.ceil(used / max * 10)) : 0;
  return h('div', { class: 'meter' + (!calm && used / max > .9 ? ' hot' : '') }, h('b', {}, label),
    h('div', { class: 'bar', 'aria-hidden': 'true' }, Array.from({ length: 10 }, (_, i) => h('i', { class: i < n ? 'on' : '' }))),
    h('span', {}, text));
}

function address(v) {
  return h('div', { class: 'addr' }, h('span', {}, v.address),
    h('button', { type: 'button', class: 'quiet', onclick: async () => {
      try { await navigator.clipboard.writeText(v.address); toast('已複製，貼到 Minecraft 的「伺服器位址」'); }
      catch { toast('沒辦法自動複製，長按網址選取'); }
    } }, '複製'));
}

const usage = v => [meter('記憶體', v.mem_used_mb, v.mem_mb, `${+(v.mem_used_mb / 1024).toFixed(1)} / ${gb(v.mem_mb)}`),
  meter('CPU', v.cpu_percent, v.cpu * 100, Math.round(v.cpu_percent / v.cpu) + '%')];

function minutes(v) {
  const m = Math.floor((Date.now() / 1000 - v.started_at) / 60);
  return m < 1 ? '剛開始' : `已經 ${m} 分鐘`;
}
const why = v => v.state === 'error' && h('div', { class: 'why', }, h('p', {}, v.reason),
  v.pack && !v.reason.startsWith('記憶體') && h('p', {}, '可以換這個模組包的別的版本，或換一個模組包。一定要玩這個的話，寫信到 ', h('a', { href: 'mailto:contact@onlte.com' }, 'contact@onlte.com'), ' 請管理員看。'),
  v.last_lines?.length > 0 && h('pre', {}, v.last_lines.join('\n')));
// fixed：很多模組包沒標清楚哪些模組不能裝在伺服器，開不起來時系統會自己處理
const fixed = v => {
  const list = (text, l) => l?.length > 0 && [h('p', {}, text), h('ul', {}, l.map(x => h('li', {}, x)))];
  const n = [v.dropped, v.short, v.broken, v.added, v.fetched].reduce((s, l) => s + (l?.length || 0), 0);
  return n > 0 && h('details', { class: 'fixed' }, h('summary', {}, `自動處理了 ${n} 個模組，你不用做什麼`),
    list('這些在伺服器上開不起來（多半是畫面、音效用的），已經從伺服器拿掉：', v.dropped),
    list('這些要靠別的模組，但模組包沒有附，只好拿掉：', v.short),
    list('這些自己會出錯，一裝就整台開不起來，只好拿掉：', v.broken),
    list('這些伺服器也需要，已經補裝：', v.added),
    list('這些 CurseForge 不給自動下載，已經從 Modrinth 補上同一個檔案：', v.fetched),
    h('p', {}, '你和朋友的電腦照常裝整個模組包。', (v.short?.length || v.broken?.length) > 0 && '如果進不去，把電腦上「只好拿掉」的那幾個也拿掉再試。'));
};

// ---- 各頁
function welcome() {
  const art = land('on4g-mc', 'running');
  page.replaceChildren(h('div', { class: 'land full' }, art,
    h('div', { class: 'pitch' }, h('h1', {}, h('span', {}, '你的模組世界，'), h('span', {}, '開在這裡')),
      h('p', {}, '選一個模組包、取個名字，幾分鐘後朋友就能連進來。'),
      h('a', { class: 'btn', href: me.login_url }, '用 onlte 帳號登入')),
    h('ol', { class: 'layers' },
      h('li', {}, h('h3', {}, '選模組包'), h('p', {}, '貼上 Modrinth 或 CurseForge 的網址，安裝和開機都自動做完。')),
      h('li', {}, h('h3', {}, '貼網址進遊戲'), h('p', {}, '每台都有自己的網址，貼到 Minecraft 的多人遊戲就能連。')),
      h('li', {}, h('h3', {}, '不夠再申請'), h('p', {}, '額度內想開幾台都可以。要更多的話，說一下想玩什麼，管理員會回你。')))));
}

// slide 是一條有名稱和數字的滑桿
function slide(id, label, min, max, step, value, show, hint) {
  const out = h('output', { for: id }, show(value));
  const input = h('input', { id, type: 'range', min: String(min), max: String(max), step: String(step), value: String(value), oninput: () => out.textContent = show(+input.value) });
  return { input, node: h('div', { class: 'field' }, h('div', { class: 'slide' }, h('label', { for: id }, label), out), input, hint && h('p', { class: 'hint' }, hint)) };
}

// accessFields 是「誰可以進來」，開服頁和設定頁共用
function accessFields(v) {
  const label = h('label', { for: 'players' }), hint = h('p', { class: 'hint' });
  const players = h('input', { id: 'players', autocapitalize: 'none', autocomplete: 'off', spellcheck: false, value: v.players.join(', ') });
  const pick = (value, text) => h('label', {}, h('input', { type: 'radio', name: 'open', value, checked: v.open === !!value, onchange: sync }), text);
  const all = pick('1', '知道網址的人'), list = pick('', '名單上的人');
  const open = () => all.firstChild.checked;
  function sync() {
    label.textContent = open() ? '遊戲裡的管理者（可以不填）' : '一起玩的人';
    players.placeholder = open() ? 'Steve_1' : 'Steve_1, Alex_2';
    hint.textContent = open() ? '填 Minecraft ID。這個人可以在遊戲裡下指令。' : '填 Minecraft ID，用逗號隔開。第一個人是管理者，可以在遊戲裡下指令。';
  }
  sync();
  return [[h('fieldset', {}, h('legend', {}, '誰可以進來'), h('div', { class: 'pick' }, list, all)), h('div', { class: 'field' }, label, players, hint)],
    () => ({ open: open(), players: players.value.split(/[\s,，、]+/).filter(Boolean) })];
}

const pending = () => me.status === 'pending';
const amount = (mem, cpu, disk) => `記憶體 ${gb(mem)}、CPU ${cpu} 核、硬碟 ${disk} GB`;
function applyPage() {
  if (pending()) {
    page.replaceChildren(h('div', { class: 'stack narrow' }, h('h1', {}, '等管理員審核'),
      h('p', {}, '申請已經送出。結果會寄到你的 onlte 信箱，回到這一頁也看得到。'),
      me.quota.mem_mb > 0 && h('p', {}, h('a', { href: '#/' }, '回到我的伺服器'))));
    every(20, async () => { const m = await api('/me'); if (m.status !== me.status) go(); });
    return;
  }
  const q = me.quota, any = q.mem_mb > 0;
  const err = h('p', { class: 'alert', role: 'alert', hidden: true });
  const want = h('textarea', { id: 'want', maxLength: 500, placeholder: '例如：Create 模組包，想跟朋友蓋工廠' });
  const people = h('input', { id: 'people', type: 'number', inputmode: 'numeric', min: '1', max: '50' });
  const pass = h('p', { class: 'hint', role: 'status' });
  const ask = [slide('mem', '記憶體', 2, 12, 1, any ? Math.min(12, Math.ceil(q.mem_mb / 1024) + 2) : 6, v => v + ' GB', MEM_HINT),
    slide('cpu', 'CPU', 1, 8, 1, Math.max(2, Math.ceil(q.cpu)), v => v + ' 核', ''),
    slide('disk', '硬碟', 5, 100, 5, Math.max(10, q.disk_gb), v => v + ' GB', '')];
  const size = () => ({ mem_mb: ask[0].input.value * 1024, cpu: +ask[1].input.value, disk_gb: +ask[2].input.value });
  const send = h('button', {}, '送出申請');
  const sync = () => { const a = size(), have = Object.keys(a).every(k => a[k] <= q[k]);
    send.disabled = have; pass.textContent = have ? '你現在就能用這麼多，不用申請。' : ''; };
  for (const a of ask) a.input.addEventListener('input', sync);
  sync();
  page.replaceChildren(h('div', { class: 'stack narrow' }, h('h1', {}, any ? '申請更多' : '申請開伺服器'),
    any && h('p', {}, `你現在全部加起來可以用${amount(q.mem_mb, q.cpu, q.disk_gb)}。等審核的時候照樣能用。`),
    denied(),
    h('form', { noValidate: true, onsubmit: e => {
      e.preventDefault();
      err.hidden = true;
      send.disabled = true;
      api('/apply', { want: want.value, ask: size(), people: Math.round(+people.value) || 0 })
        .then(() => { if (any) { toast('申請送出了'); location.hash = '#/'; } else go(); }, x => { err.textContent = x.message; err.hidden = false; send.disabled = false; });
    } },
    h('div', { class: 'field' }, h('label', { for: 'want' }, '想玩什麼'), want),
    h('div', { class: 'field' }, h('label', { for: 'people' }, '大概幾個人'), people),
    h('p', {}, any ? '全部伺服器加起來想要多少：' : '想要多少：'),
    ask.map(a => a.node), pass, err, h('div', {}, send))));
}
const MEM_HINT = '小型模組包 4 GB，中型 6 GB，大型 8 GB 以上。';
const denied = () => me.status === 'denied' && h('div', { class: 'alert' }, h('p', {}, '上次的申請沒有通過，修改後可以再申請。原因：'), h('p', { class: 'quote' }, me.reason));

const left = () => ({ mem: me.quota.mem_mb - me.used.mem_mb, disk: me.quota.disk_gb - me.used.disk_gb, cpu: Math.round((me.quota.cpu - me.used.cpu) * 2) / 2 });
const canCreate = () => { const l = left(); return me.status !== 'suspended' && (me.admin || l.mem >= 1024 && l.disk >= 5 && l.cpu >= .5); };
// 還能再開多大、不夠去哪申請
function room() {
  if (me.admin || me.status === 'suspended') return;
  const l = left();
  return h('p', { class: 'hint' }, canCreate() ? `還能再開 ${amount(Math.floor(l.mem / 512) * 512, l.cpu, l.disk)}。` : '額度用完了，刪掉一台或申請更多就能再開。',
    pending() ? '申請更多的還在等審核。' : h('a', { href: '#/apply' }, '申請更多'));
}

function listPage() {
  const box = h('div', { class: 'stack' });
  let last = '';
  const load = async () => {
    const mine = token;
    let d;
    try { d = await api('/servers'); } catch (e) { if (!last && mine === token) box.replaceChildren(h('p', { class: 'alert' }, e.message)); return; }
    const now = JSON.stringify(d);
    if (mine !== token || now === last) return;
    last = now;
    const focus = document.activeElement?.getAttribute('href');
    const add = canCreate() && h('a', { class: 'btn', href: '#/new' }, '開一台');
    box.replaceChildren(...[
      me.status === 'suspended' && h('div', { class: 'alert' }, h('p', {}, '你的帳號目前停權，伺服器都關著，資料還在。原因：'), h('p', { class: 'quote' }, me.reason)),
      d.notice && h('p', { class: 'alert' }, d.notice + '。名單還在，等一下會自動再試。'),
      h('div', { class: 'bar-head' }, h('h1', {}, '我的伺服器'), add),
      denied(), room(),
      d.servers.length ? h('div', { class: 'worlds' }, d.servers.map(world))
        : h('div', { class: 'stack' }, h('p', {}, '還沒有伺服器。貼上模組包連結或選原版，幾分鐘後就能連進去。')),
      trash(d.trash),
    ].filter(Boolean));
    if (focus) box.querySelector(`a[href="${focus}"]`)?.focus({ preventScroll: true });
  };
  page.replaceChildren(box);
  load();
  every(5, load);
}

// trash 是刪掉的伺服器，7 天內可以還原。管理頁會多寫是誰的
function trash(list, who) {
  const days = t => { const n = (t - nowSec()) / 86400; return n > 1 ? `還留 ${Math.ceil(n)} 天` : '今天會清掉'; };
  return list?.length > 0 && h('section', { class: 'trash' }, h('h2', {}, '垃圾桶'),
    h('p', { class: 'hint' }, '刪掉的伺服器會留 7 天，世界、模組和備份都還在。'),
    h('div', { class: 'lines' }, list.map(x => h('div', {}, h('span', {}, x.name),
      h('span', { class: 'row' }, h('span', { class: 'hint' }, (who ? x.owner + '，' : '') + days(x.until)),
        h('button', { type: 'button', class: 'quiet', 'aria-label': '還原 ' + x.name, onclick: () => undelete(x) }, '還原'))))));
}

function undelete(x) {
  const name = h('input', { id: 'undelete', maxLength: 20, autocapitalize: 'none', autocomplete: 'off', spellcheck: false, value: x.name, oninput: () => sync() });
  const hint = h('p', { class: 'hint' }), err = h('p', { class: 'alert', role: 'alert', hidden: true }), yes = h('button', {}, '還原');
  const sync = () => { err.hidden = true; hint.textContent = name.value.trim() === x.name ? '名字不改的話，網址跟以前一樣。' : `網址會變成 ${name.value.trim().toLowerCase()}.mc.onlte.com，記得跟朋友說。`; };
  const d = h('dialog', { onclose: () => d.remove() }, h('form', { class: 'stack', noValidate: true, onsubmit: async e => {
    e.preventDefault();
    err.hidden = yes.disabled = true;
    try { await api(`/trash/${x.id}/undelete`, { name: name.value.trim() }); d.close(); toast('還原好了，按「開機」就能玩'); location.hash = '#/s/' + x.id; }
    catch (r) { err.textContent = r.message; err.hidden = yes.disabled = false; }
  } }, h('h2', {}, '還原 ' + x.name), h('p', {}, '世界、模組和備份都會回來。'),
  h('div', { class: 'field' }, h('label', { for: 'undelete' }, '名字'), name, hint), err,
  h('div', { class: 'row' }, yes, h('button', { type: 'button', class: 'quiet', onclick: () => d.close() }, '先不要'))));
  sync();
  document.body.append(d);
  d.showModal();
}

function world(v) {
  return h('article', { class: 'world' }, land(v.id, v.state, v.started_at, v), clock(v), h('div', { class: 'under' },
    h('div', { class: 'title' }, h('h2', {}, h('a', { href: '#/s/' + v.id }, v.name)), stateTag(v.state)),
    countdown(v), v.state === 'running' ? usage(v)[0] : v.state === 'error' ? h('p', { class: 'note' }, v.reason)
      : h('p', { class: 'note' }, v.state === 'installing' ? minutes(v) : `${gb(v.mem_mb)} 記憶體，Minecraft ${v.version}`)));
}

const lookup = async url => {
  const r = await fetch(url, { signal: AbortSignal.timeout(12000) });
  if (!r.ok) throw Object.assign(new Error(r.statusText), { status: r.status });
  return r.json();
};

// 作者發過哪些版本。同一頁會一直更新，問過的記 10 分鐘；問不到就當作不知道
const asked = new Map();
function versionsOf(p) {
  const key = p.kind + p.slug, old = asked.get(key);
  if (old && Date.now() - old.at < 6e5) return old.list;
  const list = releases(p, lookup).catch(() => { asked.delete(key); return []; });
  asked.set(key, { at: Date.now(), list });
  return list;
}

async function newPage() {
  const l = left();
  if (me.admin && me.status !== 'suspended') { // 管理員的上限是主機本身
    const mine = token;
    let d;
    try { d = await api('/servers'); } catch (e) { d = { notice: e.message }; }
    if (mine !== token) return;
    if (d.notice) { page.replaceChildren(h('p', { class: 'alert' }, d.notice + '，等一下再試。')); return; }
    Object.assign(l, { mem: d.pool_mb, disk: Math.min(d.disk_free_gb, 200), cpu: d.max_cpu });
  }
  const maxMem = Math.floor(l.mem / 512) * 512;
  if (!canCreate()) {
    page.replaceChildren(h('div', { class: 'stack narrow' }, h('h1', {}, '額度用完了'),
      h('p', {}, me.status === 'suspended' ? '帳號停權中，不能開新的。' : '刪掉一台，或申請更多，就能再開新的。'), h('p', {}, h('a', { href: '#/' }, '回到我的伺服器'))));
    return;
  }
  const err = h('p', { class: 'alert', role: 'alert', hidden: true }), full = h('p', { class: 'alert', hidden: true });
  const radio = (name, value, text, on) => h('label', {}, h('input', { type: 'radio', name, value, checked: !!on, onchange: sync }), text);
  const name = h('input', { id: 'name', maxLength: 20, autocapitalize: 'none', autocomplete: 'off', spellcheck: false, oninput: sync, placeholder: 'create-amy' });
  const pack = h('input', { id: 'pack', type: 'url', autocomplete: 'off', placeholder: 'https://modrinth.com/modpack/…', oninput: () => { clearTimeout(typing); typing = setTimeout(find, 300); } });
  const version = h('input', { id: 'version', list: 'versions', autocomplete: 'off', placeholder: '1.20.1' });
  const [accessBox, access] = accessFields({ open: false, players: [] });
  const slider = (id, min, max, step, value) => h('input', { id, type: 'range', min: String(min), max: String(max), step: String(step), value: String(value), oninput: e => { if (e.target === mem) picked = true; sync(); } });
  const mem = slider('mem', 2048, maxMem, 512, Math.min(maxMem, 6144)), cpu = slider('cpu', .5, l.cpu, .5, Math.min(l.cpu, 2)), disk = slider('disk', 5, l.disk, 1, Math.min(l.disk, 10));
  const out = { mem: h('output', { for: 'mem' }), cpu: h('output', { for: 'cpu' }), disk: h('output', { for: 'disk' }) };
  const addr = h('p', { class: 'hint' }), eula = h('input', { type: 'checkbox', id: 'eula' });
  const open = h('input', { type: 'checkbox', id: 'public', checked: true });
  const art = h('div', { class: 'world full' });
  const form = h('form', { noValidate: true });
  const vanilla = () => form.elements.mode?.value === 'vanilla';
  const found = h('div', { role: 'status' });
  const packBox = h('div', { class: 'field' }, h('label', { for: 'pack' }, '模組包連結'), pack, h('p', { class: 'hint' }, '到 Modrinth 或 CurseForge 打開模組包的頁面，把網址貼過來。'), found);
  const many = h('select', { id: 'many', hidden: true }), verLabel = h('label', { for: 'version' }, '遊戲版本'), verHint = h('p', { class: 'hint' });
  const verBox = h('div', { class: 'field' }, verLabel, version, many,
    h('datalist', { id: 'versions' }, ['1.21.1', '1.20.1', '1.19.2', '1.18.2', '1.16.5', '1.12.2'].map(v => h('option', { value: v }))), verHint);
  const memHint = h('p', { class: 'hint' });
  const send = h('button', {}, '開伺服器');
  const dawn = h('p', { class: 'hint' }, '模組伺服器開久了會變慢，所以會先幫你排好每天清晨 5 點重開。開好後可以在「排程」拿掉，或換成別的時間。');
  const seed = h('input', { id: 'seed', maxLength: 100, autocapitalize: 'none', autocomplete: 'off', spellcheck: false, placeholder: '-4172144997902289642' });
  const seedBox = h('div', { class: 'field' }, h('label', { for: 'seed' }, '地圖種子（可以不填）'), seed,
    h('p', { class: 'hint' }, '想玩某一張地圖就把它的種子貼過來，遊戲版本也要一樣。不填就是隨機的新地圖。開好以後不能改。'));
  // 沒選過的：模組包照它自己的，原版就是遊戲的預設。這兩種都不用送出去
  const chosen = {}, usual = { difficulty: 'easy', gamemode: 'survival' };
  const level = radios('difficulty', '難度', { '': '照模組包的', ...DIFFICULTY }, '', e => { chosen.difficulty = e.target.value; });
  const style = radios('gamemode', '遊戲模式', { '': '照模組包的', ...MODE }, '', e => { chosen.gamemode = e.target.value; }, false, '開好以後，隨時能在「設定」改難度和模式。');
  const usually = k => vanilla() ? usual[k] : '', want = k => chosen[k] || usually(k);
  const play = () => Object.fromEntries([['difficulty', 'difficulty'], ['mode', 'gamemode']].filter(([, k]) => want(k) !== usually(k)).map(([to, k]) => [to, want(k)]));
  let shown, free = Infinity, picked = false, typing, looking, pasted, info, size; // info：這個模組包叫什麼、能裝哪些版本；size：建議多大
  // find 查貼上來的模組包，查得到就把遊戲版本和記憶體填好
  function find() {
    clearTimeout(typing);
    const text = pack.value.trim();
    if (text === pasted) return looking;
    pasted = text;
    if (info) version.value = ''; // 上一個模組包的版本不算數
    info = size = null;
    const p = parse(text), still = () => pasted === text;
    const tell = (...x) => found.replaceChildren(...x);
    const failed = e => { if (still()) { tell(h('p', { class: 'alert' }, e.message)); sync(); } };
    if (!p || p.error) { tell(); if (text) failed(new Error(p?.error || '認不出這個網址。請貼 Modrinth 或 CurseForge 模組包的頁面網址。')); return looking = sync(); }
    tell(h('p', { class: 'hint' }, '正在查這個模組包…'));
    sync();
    const card = () => tell(h('div', { class: 'found' }, h('b', {}, info.name), h('span', {}, [version.value && 'Minecraft ' + version.value, size?.mods > 0 && size.mods + ' 個模組'].filter(Boolean).join('，'))),
      info.warn && h('p', { class: 'alert' }, info.warn));
    const measure = async () => { // 換了遊戲版本，模組數量也會不一樣
      const v = version.value, s = await weigh(p, info, v, lookup);
      if (!still() || version.value !== v) return;
      size = s;
      card(); sync();
    };
    return looking = look(p, lookup).then(async i => {
      if (!still()) return;
      info = i;
      version.value = i.versions[0] || '';
      many.replaceChildren(...i.versions.map(v => h('option', { value: v }, v)));
      many.onchange = () => { version.value = many.value; measure(); };
      card(); sync();
      if (i.versions.length) await measure();
    }).catch(failed);
  }
  function sync() {
    packBox.hidden = dawn.hidden = vanilla();
    for (const k in usual) for (const x of form.elements[k] || []) { x.checked = x.value === want(k); if (!x.value) x.parentNode.hidden = vanilla(); }
    const known = !vanilla() && info?.versions.length || 0; // 只有一個版本就不用選，名字旁邊會寫
    verBox.hidden = known === 1; many.hidden = known < 2; version.hidden = known > 1;
    verLabel.htmlFor = known > 1 ? 'many' : 'version';
    verHint.textContent = vanilla() ? '跟大家遊戲裡的版本一樣就好。' : known ? '這個模組包每個版本都能裝，選大家要玩的。' : '貼上網址會自動帶出來。';
    memHint.textContent = (vanilla() ? '原版 2 到 4 GB 就夠。' : !size ? MEM_HINT : `這個模組包建議 ${gb(size.mem)}。` + (size.mem <= maxMem ? '' : maxMem < 6144 && size.mem > 4096 ? '你剩下的可能不夠，先申請更多比較保險。' : `先用 ${gb(maxMem)} 通常也開得起來，會卡再申請更多。`))
      + (me.admin ? '' : `你還能用 ${gb(maxMem)}。`) + '不夠的話，開好以後還能再加。開著才會佔用，20 分鐘沒人在線會自動休眠。';
    mem.min = vanilla() ? '1024' : String(Math.min(2048, maxMem));
    if (!picked) mem.value = String(Math.min(maxMem, vanilla() ? 4096 : size?.mem || 6144)); // 自己拉過就不再動它
    out.mem.textContent = gb(+mem.value); out.cpu.textContent = cpu.value + ' 核'; out.disk.textContent = disk.value + ' GB';
    const n = name.value.trim();
    addr.textContent = n ? `網址會是 ${n.toLowerCase()}.mc.onlte.com` : '3 到 20 個字，小寫英文、數字和 -。網址會用到它。';
    full.hidden = +mem.value <= free;
    full.textContent = `主機目前只剩 ${gb(free === Infinity ? 0 : free)} 記憶體。還是可以先建好，等別人關機後再開。`;
    if (shown !== n) { shown = n; art.replaceChildren(land(n || 'new', 'running')); }
  }
  form.append(...[
    h('fieldset', {}, h('legend', {}, '要裝什麼'), h('div', { class: 'pick' }, radio('mode', 'pack', '貼模組包連結', true), radio('mode', 'vanilla', '原版'))),
    packBox,
    verBox,
    h('div', { class: 'field' }, h('label', { for: 'name' }, '名字'), name, addr),
    ...accessBox,
    level, style, seedBox,
    h('div', { class: 'field' }, h('div', { class: 'slide' }, h('label', { for: 'mem' }, '記憶體'), out.mem), mem, memHint),
    h('div', { class: 'field' }, h('div', { class: 'slide' }, h('label', { for: 'cpu' }, 'CPU'), out.cpu), cpu),
    h('div', { class: 'field' }, h('div', { class: 'slide' }, h('label', { for: 'disk' }, '硬碟'), out.disk), disk, h('p', { class: 'hint' }, '原版 5 GB 就夠，模組包 10 GB 比較放心。')),
    full,
    h('div', { class: 'agree' }, open, h('label', { for: 'public' }, '公開狀態頁，朋友不用登入就能看有沒有開、幾個人在玩')),
    h('div', { class: 'agree' }, eula, h('label', { for: 'eula' }, '我同意 ', h('a', { href: 'https://www.minecraft.net/eula', target: '_blank', rel: 'noopener' }, 'Minecraft EULA'))),
    dawn, err, h('div', {}, send)]);
  form.addEventListener('submit', async e => {
    e.preventDefault();
    err.hidden = true;
    send.disabled = true;
    try {
      if (!vanilla()) await find();
      const p = parse(pack.value), url = p?.url || pack.value.trim();
      const r = await api('/servers', { name: name.value.trim(), version: version.value.trim(),
        kind: vanilla() ? 'vanilla' : p?.kind || 'modrinth', pack: vanilla() ? '' : url,
        ...access(), play: play(), seed: seed.value, mem_mb: +mem.value, cpu: +cpu.value, disk_gb: +disk.value, public: open.checked, eula: eula.checked });
      if (r.notice) toast(r.notice);
      location.hash = '#/s/' + r.id;
    } catch (x) { err.textContent = x.message; err.hidden = false; send.disabled = false; }
  });
  page.replaceChildren(h('div', { class: 'stack narrow' }, h('h1', {}, '開一台新的'), art, form));
  sync();
  api('/servers').then(d => { if (!d.notice) { free = d.free_mb; sync(); } }, () => {});
}

const DIFFICULTY = { peaceful: '和平', easy: '簡單', normal: '普通', hard: '困難' }, MODE = { survival: '生存', creative: '創造', adventure: '冒險' };
// radios 是一排單選，開服頁和設定頁共用；四個以上在手機排成兩欄
const radios = (name, title, opts, value, change, off, hint) => h('fieldset', { disabled: !!off }, h('legend', {}, title), h('div', { class: Object.keys(opts).length > 3 ? 'pick even' : 'pick' },
  Object.entries(opts).map(([k, text]) => h('label', {}, h('input', { type: 'radio', name, value: k, checked: k === value, onchange: change }), text))), hint && h('p', { class: 'hint' }, hint));
const KIND = { vanilla: '原版', forge: 'Forge', neoforge: 'NeoForge', fabric: 'Fabric', modrinth: 'Modrinth 模組包', curseforge: 'CurseForge 模組包' };

function serverPage(id) {
  const hero = h('section', { class: 'world hero on-stone' });
  const con = h('div', { class: 'console', role: 'log', 'aria-label': '主控台', tabindex: '0' }), line = h('input', { 'aria-label': '指令', autocapitalize: 'none', autocomplete: 'off', spellcheck: false, placeholder: '例如 list 或 say 哈囉' });
  const sendBtn = h('button', { class: 'quiet' }, '送出');
  const say = h('form', { class: 'say', onsubmit: async e => {
    e.preventDefault();
    const text = line.value.trim();
    if (!text) return;
    print('> ' + text, 'mine');
    line.value = '';
    try { for (const l of (await api(`/servers/${id}/command`, { line: text })).output.split('\n')) if (l.trim()) print(l, 'mine'); }
    catch (x) { print(x.message, 'err'); }
  } }, line, sendBtn);
  const setBox = h('div', { hidden: true }), saveBox = h('div', { hidden: true }), planBox = h('div', { hidden: true }), conBox = h('div', {}, con, say);
  const fileBox = me.admin && h('div', { hidden: true });
  let filesOpen;
  const tabs = [['主控台', conBox], ['備份', saveBox], ['排程', planBox], ['設定', setBox], fileBox && ['檔案', fileBox]].filter(Boolean).map(([text, box], i, all) => h('button', { type: 'button', role: 'tab', 'aria-selected': String(!i), onclick: e => {
    for (const b of e.target.parentNode.children) b.setAttribute('aria-selected', String(b === e.target));
    for (const [, x] of all) x.hidden = x !== box;
    if (box === fileBox && !filesOpen) { filesOpen = true; files(id, fileBox); }
  } }, text));
  page.replaceChildren(h('div', { class: 'full on-stone' }, hero, h('div', { class: 'tabs', role: 'tablist' }, tabs), h('div', { class: 'deep' }, conBox, saveBox, planBox, setBox, fileBox)));

  function print(text, cls) {
    const stick = con.scrollHeight - con.scrollTop - con.clientHeight < 40;
    con.append(h('div', { class: cls || (/\bERROR\b|Exception/.test(text) ? 'err' : /\bWARN/.test(text) ? 'warn' : '') }, text));
    while (con.childNodes.length > 1000) con.firstChild.remove();
    if (stick) con.scrollTop = con.scrollHeight;
  }
  let es, opened = null;
  const close = () => { es?.close(); es = null; };
  leave.push(close);
  function listen(v) { // 每次開機重新接一次；關機後留著最後的內容
    if (v.state === 'suspended' || v.started_at === opened) return;
    opened = v.started_at;
    close();
    es = new EventSource(`/api/servers/${id}/console`);
    es.onopen = () => con.replaceChildren();
    es.onmessage = e => print(JSON.parse(e.data));
    es.addEventListener('end', close);
  }

  // 改大小：開著的會自己重開
  const resize = async to => { const r = await api(`/servers/${id}/size`, to); await load(); return r.restarted; };
  // 記憶體不夠時，一鍵加大再開
  const short = v => v.state === 'error' && v.reason.startsWith('記憶體不夠');
  const bigger = v => Math.min(v.limit.mem_mb, v.mem_mb + 2048);
  const grow = (n, cpu) => h('button', { type: 'button', onclick: e => busy(e.target, async () => {
    if (!await resize({ mem_mb: n, cpu })) await api(`/servers/${id}/start`, {});
    await load();
  }) }, `加到 ${gb(n)} 再開`);
  const act = (name, text, cls) => h('button', { type: 'button', class: cls, onclick: e => busy(e.target, async () => { await api(`/servers/${id}/${name}`, {}); await load(); }) }, text);
  // 每一塊只在內容變了才換，不然每次更新都會搶走鍵盤焦點和選取的文字
  const slot = cls => { const e = h('div', { class: cls }); let key; return [e, (k, make) => { if (k !== key) { key = k; e.replaceChildren(...[make()].flat(9).filter(Boolean)); } }]; };
  const [artBox, setArt] = slot(), [titleBox, setTitle] = slot(), [addrBox, setAddr] = slot(), [info, setInfo] = slot('info'), [fixBox, setFix] = slot(), [acts, setActs] = slot(), [newBox, setNew] = slot('info'), [verBox, setVer] = slot('access'), [backBox, setBack] = slot('access'), [packBox, setPack] = slot('stack'), [sizeBox, setSize] = slot('access');
  saveBox.append(backBox, packBox);
  hero.append(artBox, h('div', { class: 'under' }, titleBox, addrBox, info, fixBox, acts, newBox));
  let built = false;
  const sizeSend = h('button', {}), sizeHint = h('p', { class: 'hint' });
  const sizeNote = v => { sizeSend.textContent = up(v) ? '儲存並重開' : '儲存大小';
    sizeHint.textContent = up(v) ? '要重開才會生效。世界會先存好，正在玩的人會斷線幾分鐘。' : '下次開機就會用新的大小。'; };
  function sizeForm(v) {
    const min = Math.min(v.kind === 'vanilla' ? 1024 : 2048, v.mem_mb), full = v.limit.mem_mb <= v.mem_mb && v.limit.cpu <= v.cpu;
    const mem = slide('s-mem', '記憶體', min, Math.max(v.mem_mb, Math.floor((v.limit.mem_mb - min) / 512) * 512 + min), 512, v.mem_mb, gb), cpu = slide('s-cpu', 'CPU', .5, v.limit.cpu, .5, v.cpu, n => n + ' 核');
    const to = () => ({ mem_mb: +mem.input.value, cpu: +cpu.input.value }), sync = () => { const t = to(); sizeSend.disabled = t.mem_mb === v.mem_mb && t.cpu === v.cpu; };
    for (const x of [mem, cpu]) x.input.addEventListener('input', sync);
    const err = h('p', { class: 'alert', role: 'alert', hidden: true });
    sync();
    return h('form', { onsubmit: async e => {
      e.preventDefault();
      err.hidden = true;
      sizeSend.disabled = true;
      try { toast(await resize(to()) ? '改好了，正在重開' : '改好了，下次開機生效'); } catch (x) { err.textContent = x.message; err.hidden = false; sync(); }
    } }, h('h2', {}, '記憶體和 CPU'), mem.node, cpu.node,
    !me.admin && h('p', { class: 'hint' }, full ? '額度已經用滿了，不能再加大。' : '拉到底是你剩下的額度。', pending() ? '申請更多的還在等審核。' : h('a', { href: '#/apply' }, '申請更多')),
    sizeHint, err, h('div', {}, sizeSend));
  }
  // 遊戲設定：沒改過的照伺服器自己的設定檔，所以要另外問；開關機以後設定檔可能變了，再問一次
  const [playBox, setPlay] = slot('access');
  let game, asked, touched = false;
  const playSend = h('button', {}), playHint = h('p', { class: 'hint' });
  let playNote = () => {};
  async function askPlay(v) {
    if (asked === v.state || touched || ['suspended', 'unknown'].includes(v.state)) return;
    asked = v.state;
    const mine = token;
    try { game = await api(`/servers/${id}/play`); } catch { asked = null; return; } // 5 秒後再問
    if (mine === token && !touched) setPlay(JSON.stringify(game), () => playForm(game));
  }
  function playForm(g) {
    const pick = (name, title, opts, value, off, hint) => radios(name, title, opts, value, () => playNote(last), off, hint);
    const max = slide('p-max', '最多幾個人同時在線', 1, Math.max(50, g.max), 1, g.max, n => n + ' 人');
    max.input.addEventListener('input', () => playNote(last));
    const err = h('p', { class: 'alert', role: 'alert', hidden: true });
    const form = h('form', { onsubmit: async e => {
      e.preventDefault();
      err.hidden = true;
      playSend.disabled = true;
      try {
        const r = await api(`/servers/${id}/play`, diff());
        toast(r.restarted ? '改好了，正在重開' : r.live ? '改好了，已經生效' : '改好了，下次開機生效');
        touched = false;
        asked = null;
        await load();
      } catch (x) { err.textContent = x.message; err.hidden = false; playNote(last); }
    } }, h('h2', {}, '遊戲設定'),
    pick('difficulty', '難度', DIFFICULTY, g.hardcore ? 'hard' : g.difficulty, g.hardcore, g.hardcore && '這台是極限模式，難度固定在困難。'),
    pick('mode', '遊戲模式', MODE, g.mode, false, '改了以後，每個人都會變成這個模式，之後進來的人也一樣。'),
    pick('pvp', '玩家能不能互打', { true: '可以', false: '不行' }, String(g.pvp)),
    max.node, g.seed && h('p', { class: 'hint' }, `地圖種子 ${g.seed}`), playHint, err, h('div', {}, playSend));
    const val = name => form.querySelector(`[name=${name}]:checked`)?.value;
    const diff = () => {
      const now = { difficulty: g.hardcore ? g.difficulty : val('difficulty'), mode: val('mode'), pvp: val('pvp') === 'true', max: +max.input.value };
      return Object.fromEntries(Object.entries(now).filter(([k, x]) => x !== undefined && x !== g[k]));
    };
    let last;
    playNote = v => {
      last = v;
      const d = diff(), again = up(v) && ('max' in d || 'pvp' in d && !g.pvp_live);
      touched = Object.keys(d).length > 0;
      playSend.disabled = !touched;
      playSend.textContent = again ? '儲存並重開' : '儲存設定';
      playHint.textContent = !up(v) ? '下次開機就會用新的設定。' : again ? '這項要重開才會生效。世界會先存好，正在玩的人會斷線幾分鐘。' : '存好馬上生效，不用重開。';
    };
    return form;
  }
  // 排程：每個都是「哪幾天、幾點、做什麼」，改的時候整份一起送
  const [planList, setPlan] = slot('plans');
  let tasks = [];
  const putTasks = (l, said) => api(`/servers/${id}/tasks`, { tasks: l.map(({ at, days, do: what, text }) => ({ at, days, do: what, ...(text && { text }) })) }).then(() => { toast(said); return load(); });
  const plans = v => setPlan(JSON.stringify([v.tasks, twTime(nowSec())]), () => {
    tasks = v.tasks || [];
    return [h('h2', {}, '排程'), tasks.length ? h('ul', { class: 'saves' }, tasks.map(t => { const name = `${daysOf(t.days)} ${clockOf(t.at)}`; return h('li', {},
      h('div', {}, h('b', {}, name), h('span', {}, DO[t.do] + (t.text ? `：${t.text}` : '')),
        h('span', { class: 'hint' }, `下次 ${twTime(t.next)}`), t.last > 0 && h('span', { class: 'hint' }, `上次 ${twTime(t.last)}，${DONE[t.result] || ''}`)),
      h('button', { type: 'button', class: 'quiet', 'aria-label': `拿掉 ${name} 的${DO[t.do]}`, onclick: e => busy(e.target, () => putTasks(tasks.filter(x => x !== t), '拿掉了')) }, '拿掉')); }))
      : h('p', { class: 'note' }, '還沒有排程。模組伺服器開久了會變慢，每天清晨重開一次會順很多。')];
  });
  function planForm() {
    const time = h('input', { type: 'time', id: 't-at', value: '05:00', required: true }), text = h('input', { id: 't-text', maxLength: 200, autocomplete: 'off' });
    const label = h('label', { for: 't-text' }), hint = h('p', { class: 'hint' }), err = h('p', { class: 'alert', role: 'alert', hidden: true });
    const textBox = h('div', { class: 'field' }, label, text), send = h('button', {}, '加入排程');
    const what = () => form.querySelector('[name=do]:checked').value;
    const sync = () => {
      const w = what();
      textBox.hidden = w === 'restart';
      label.textContent = w === 'say' ? '要說什麼' : '要下的指令';
      text.placeholder = w === 'say' ? '例如 十二點了，記得睡覺' : '例如 time set day';
      hint.textContent = w === 'restart' ? '重開前 5 分鐘和 1 分鐘會在遊戲裡提醒，世界會先存好。沒開或休眠時會跳過。'
        : w === 'say' ? '在線上的人都會在聊天看到。沒開或休眠時會跳過。' : '跟在主控台輸入一樣，一次一行。沒開或休眠時會跳過。';
    };
    const form = h('form', { noValidate: true, oninput: () => err.hidden = true, onsubmit: async e => {
      e.preventDefault();
      err.hidden = true;
      send.disabled = true;
      try {
        const [hh, mm] = time.value.split(':').map(Number), w = what();
        if (!time.value) throw new Error('請選時間');
        const days = [...form.querySelectorAll('.week input:checked')].reduce((n, x) => n | 1 << x.value, 0);
        await putTasks([...tasks, { at: hh * 60 + mm, days, do: w, text: w === 'restart' ? '' : text.value.trim() }], '加進排程了');
        text.value = '';
      } catch (x) { err.textContent = x.message; err.hidden = false; }
      send.disabled = false;
    } }, h('h2', {}, '加一個'),
    h('fieldset', {}, h('legend', {}, '做什麼'), h('div', { class: 'pick' }, Object.entries(DO).map(([k, t], i) => h('label', {}, h('input', { type: 'radio', name: 'do', value: k, checked: !i, onchange: sync }), t)))),
    textBox,
    h('div', { class: 'field at' }, h('label', { for: 't-at' }, '幾點（台灣時間）'), time),
    h('fieldset', {}, h('legend', {}, '哪幾天'), h('div', { class: 'week' }, [...WEEK].map((d, i) => h('label', {}, h('input', { type: 'checkbox', value: i, checked: true, 'aria-label': '星期' + d }), h('span', { 'aria-hidden': 'true' }, d))))),
    hint, err, h('div', {}, send));
    sync();
    return form;
  }
  planBox.append(planList, planForm());
  let all; // 模組包出過的每一版；還沒問到是 undefined
  const change = (path, body, said) => api(`/servers/${id}/${path}`, body).then(() => { toast(said); return load(); }, e => toast(e.message));
  // versions 是模組包的版本：鎖在裝好的那一版，有新的由主人決定要不要換
  function versions(v, off) {
    const r = v.release, p = mineOf(v), { now, next, other } = newer(all || [], r.file, v.version);
    const name = x => all?.find(y => y.id === x)?.name || '', page = (x, text) => h('a', { href: link(p, x), target: '_blank', rel: 'noopener' }, text);
    const still = ['suspended', 'unknown', 'updating', 'restoring', 'stopping'].includes(v.state) || !!v.backups.job;
    const later = v.state === 'error' ? '換好會自己開機，要幾分鐘。' : off ? '下次開機時安裝。' : '正在玩的人會斷線，裝好要幾分鐘。';
    const update = () => sure(`更新到 ${next.name}`, `會先存一份現在的世界，再換成新版。${later}你和朋友的電腦也要換成 ${next.name} 才進得來。不滿意可以再換回來。`,
      () => change('update', { file: next.id }, '開始更新，世界會先存好'), '更新', null);
    const back = () => sure(`換回${name(r.was) ? ' ' + name(r.was) : '上一版'}`, (r.was_at ? `世界會回到更新前（${dayTime(r.was_at)}）的樣子，那之後蓋的東西都會不見。現在的世界會先另存一份。` : '') + later + '你和朋友的電腦也要換回這一版。',
      () => change('rollback', {}, '開始換回上一版'), '換回');
    const backBtn = cls => h('button', { type: 'button', class: cls, disabled: still, onclick: back }, `換回 ${name(r.was) || '上一版'}`);
    const failed = v.state === 'error' && r.was;
    setNew(JSON.stringify([v.state, off, r, still, next, now?.name, !!all]), () => [
      r.error && h('p', { class: 'alert', role: 'alert' }, r.error),
      failed && h('div', { class: 'found' }, h('b', {}, '更新後開不起來'), h('span', {}, '可以換回原本那一版，世界也會回到更新前的樣子。'), h('div', { class: 'row' }, backBtn())),
      next && h('div', { class: 'found' }, h('b', {}, `模組包有新版 ${next.name}`), h('span', {}, now ? `這台是 ${now.name}。` : '', '不急的話可以不用更新，不會自己變。'),
        h('div', { class: 'row' }, h('button', { type: 'button', class: failed ? 'quiet' : null, disabled: still, onclick: update }, '更新'), page(next.id, '看改了什麼')))]);
    setVer(JSON.stringify([off, r, still, all?.length, next?.id, other?.id]), () => [h('h2', {}, '模組包版本'),
      h('p', {}, '鎖定在 ', page(r.file, now?.name || '安裝時的那一版'), '，重開也不會自己升級。你和朋友的電腦要裝同一版才進得來。'),
      h('p', { class: 'hint' }, next ? `作者出了新版 ${next.name}，要換的話按上面的「更新」。` : !all ? '正在看有沒有新版…' : all.length ? '目前沒有更新的版本。' : '現在查不到有沒有新版，晚點再來看。',
        other && `另外有給 Minecraft ${other.games[0]} 的 ${other.name}，換遊戲版本會弄壞世界，想玩的話另外開一台。`),
      r.was && h('div', { class: 'row' }, backBtn('quiet'))]);
  }
  const load = async () => {
    const mine = token;
    let v;
    try { v = await api('/servers/' + id); } catch (e) {
      if (mine === token && e.status === 404) { page.replaceChildren(h('div', { class: 'stack' }, h('h1', {}, '找不到這台伺服器'), h('a', { href: '#/' }, '回到我的伺服器'))); leave.forEach(f => f()); leave = []; }
      return;
    }
    if (mine !== token) return;
    const minute = v.state === 'installing' ? Date.now() / 6e4 | 0 : '';
    const off = v.state === 'stopped' || v.state === 'asleep' || v.state === 'error' && !v.started_at;
    setArt(v.state + minute + v.clock_at, () => [land(v.id, v.state, v.started_at, v), clock(v)]);
    setTitle(v.state, () => h('div', { class: 'title' }, h('h1', {}, v.name), stateTag(v.state)));
    setAddr(v.public, () => [address(v), v.public && h('div', { class: 'row share' }, h('a', { href: '#/status/' + v.name }, '看公開狀態頁'),
      h('button', { type: 'button', class: 'quiet', onclick: async () => {
        const url = `${location.origin}/#/status/${v.name}`;
        try { await navigator.clipboard.writeText(url); toast('已複製狀態頁連結，傳給朋友就能看'); } catch { toast(url); }
      } }, '複製狀態頁連結'))]);
    setInfo(JSON.stringify(v) + minute, () => [v.notice && h('p', { class: 'note' }, v.notice + '，等一下會自動再試。'),
      v.state === 'installing' && h('p', { class: 'note' }, `${minutes(v)}。大型模組包第一次安裝可能要 10 分鐘以上。${v.pack ? '碰到不能裝在伺服器的模組會自動處理、重新開機，' : ''}可以先離開這一頁。`),
      v.state === 'suspended' && h('p', { class: 'note' }, '帳號停權期間不能操作，資料還在。'),
      v.state === 'asleep' && h('p', { class: 'note' }, '20 分鐘沒人在線，先休眠把記憶體讓出來，世界已經存好。朋友在遊戲裡按加入就會自動叫醒；不想被叫醒就按關機。'),
      v.state === 'restoring' && h('p', { class: 'note' }, '正在把世界換回備份的樣子，做完就能再開。'),
      v.state === 'updating' && h('p', { class: 'note' }, '先存好世界，再換模組包的版本。可以先離開這一頁，會自己做完。'),
      countdown(v),
      why(v), short(v) && bigger(v) <= v.mem_mb && h('p', { class: 'note' }, me.admin ? '已經是主機能給的最大了。' : ['你的額度已經用滿了，', h('a', { href: '#/apply' }, '申請更多'), '，或刪掉別台再來加。']), up(v) && usage(v)]);
    setFix(JSON.stringify([v.dropped, v.short, v.broken, v.added, v.fetched]), () => fixed(v));
    const n = short(v) && bigger(v) > v.mem_mb ? bigger(v) : 0;
    setActs([v.state, off, n, n && v.cpu].join(), () => v.state !== 'suspended' && !['unknown', 'stopping', 'restoring', 'updating'].includes(v.state) && h('div', { class: 'row' },
        v.state === 'asleep' ? [act('start', '開機'), act('stop', '關機', 'quiet')] : off ? [n > 0 && grow(n, v.cpu), act('start', n ? '照樣開機' : '開機', n ? 'quiet' : null)] : [act('stop', '關機', 'quiet'), act('restart', '重開', 'quiet')]));
    if (v.pack && v.release.file) {
      if (all === undefined) { all = null; versionsOf(mineOf(v)).then(l => { all = l; if (mine === token) load(); }); }
      versions(v, off);
    }
    line.disabled = sendBtn.disabled = v.state !== 'running';
    setSize(JSON.stringify([v.mem_mb, v.cpu, v.limit]), () => sizeForm(v));
    sizeNote(v);
    askPlay(v).then(() => { if (mine === token) playNote(v); });
    plans(v);
    const s = v.backups, still = ['suspended', 'installing', 'unknown'].includes(v.state), wait = still || !!s.job || v.bundle?.state === 'packing';
    const back = b => sure(`換回${dayTime(b.at).replace(/^\d/, ' $&')} 的世界`, (off ? '' : '伺服器會先關機，正在玩的人會斷線，換好再自己開回來。') + '這個時間以後蓋的東西都會不見。現在的世界會先另存一份，後悔了可以再換回來。',
      () => api(`/servers/${id}/restore`, { at: b.at }).then(load, e => toast(e.message)), '還原');
    setBack(JSON.stringify([s, wait, off, new Date().getDate()]), () => [h('h2', {}, '世界備份'),
      h('p', { class: 'hint' }, '每天清晨 4:20 自動存一份，留最近 7 份；那天沒開過就不重複存。這裡只有世界，模組和設定不會動到。'),
      s.error && h('p', { class: 'alert', role: 'alert' }, s.error),
      s.job ? [meter(s.job === 'restore' ? '還原中' : '備份中', s.percent, 100, s.percent + '%', true), h('p', { class: 'note' }, '可以先離開，會自己做完。')]
        : h('div', { class: 'row' }, h('button', { type: 'button', disabled: wait, onclick: e => busy(e.target, async () => { await api(`/servers/${id}/backup`, {}); await load(); }) }, '現在備份')),
      s.list.length ? [h('ul', { class: 'saves' }, s.list.map(b => h('li', {}, h('div', {}, h('b', {}, dayTime(b.at)), h('span', { class: 'hint' }, `${SAVED[b.kind] || ''}，${size(b.size)}`)),
        h('div', { class: 'row' }, h('button', { type: 'button', class: 'quiet', disabled: wait, 'aria-label': `還原 ${dayTime(b.at)}`, onclick: () => back(b) }, '還原'),
          h('a', { class: 'btn quiet', href: `/api/servers/${id}/backup/${b.at}`, download: '', 'aria-label': `下載 ${dayTime(b.at)}` }, '下載'))))),
        h('p', { class: 'hint' }, '備份跟伺服器放在同一台主機。很重要的世界，偶爾下載一份留在自己這邊最保險。')]
        : h('p', { class: 'note' }, '還沒有備份。')]);
    const b = v.bundle, packIt = (text, cls) => h('button', { type: 'button', class: cls, disabled: still || !!s.job, onclick: e => busy(e.target, async () => { await api(`/servers/${id}/bundle`, {}); await load(); }) }, text);
    setPack(JSON.stringify([b, still, s.job]), () => [h('h2', {}, '整台打包'),
      h('p', { class: 'hint' }, '整台伺服器壓成一個 zip，世界、模組、設定都在裡面。開著也能打包，不會中斷遊戲。'),
      !b ? h('div', { class: 'row' }, packIt('打包整台'))
        : b.state === 'packing' ? [meter('打包中', b.percent, 100, b.percent + '%', true), h('p', { class: 'note' }, '可以先離開，好了再回來下載。')]
          : b.state === 'error' ? [h('p', { class: 'alert', role: 'alert' }, b.error), h('div', { class: 'row' }, packIt('再試一次'))]
            : [h('div', { class: 'row' }, h('a', { class: 'btn', href: `/api/servers/${id}/bundle`, download: '' }, `下載（${size(b.size)}）`), packIt('重新打包', 'quiet')),
              h('p', { class: 'hint' }, `${when(b.at)} 打包的，留到 ${when(b.until)}。檔案大，建議用 Wi-Fi 下載。`)]]);
    if (!built) {
      built = true;
      const row = (k, t) => [h('dt', {}, k), h('dd', {}, t)];
      setBox.append(h('dl', { class: 'facts' }, row('類型', KIND[v.kind]), v.pack && row('模組包', v.pack), row('遊戲版本', v.version),
        row('硬碟', v.disk_gb + ' GB'), v.owner !== me.username && row('擁有者', v.owner)),
        h('p', { class: 'note' }, '遊戲版本和硬碟建好以後不能改。要換的話，先刪掉再開一台。'));
      // tick 是按下去就生效的開關，沒存成會自己跳回來
      const tick = (path, key, checked, label, on, off) => { const c = h('input', { type: 'checkbox', id: path, checked, onchange: async () => {
        c.disabled = true;
        try { await api(`/servers/${id}/${path}`, { [key]: c.checked }); await load(); toast(c.checked ? on : off); }
        catch (x) { c.checked = !c.checked; toast(x.message); }
        c.disabled = false;
      } }); return h('div', { class: 'agree' }, c, h('label', { for: path }, label)); };
      const whose = v.owner === me.username ? '我' : '主人';
      setBox.prepend(playBox, sizeBox, verBox, h('div', { class: 'access' }, h('div', {},
        tick('public', 'public', v.public, '公開狀態頁，不用登入就能看', '狀態頁公開了', '狀態頁關掉了'),
        tick('alert', 'on', !v.mute, `出錯時寄信給${whose}`, '出錯時會寄信', '出錯時不會寄信'),
        h('p', { class: 'hint' }, '同一次出錯只寄一封。休眠和自己關機不會寄。'))));
      const [box, value] = accessFields(v), err = h('p', { class: 'alert', role: 'alert', hidden: true });
      setBox.prepend(h('form', { class: 'access', noValidate: true, onsubmit: e => {
        e.preventDefault();
        err.hidden = true;
        busy(e.submitter, async () => {
          try { const r = await api(`/servers/${id}/access`, value()); toast(r.live ? '改好了，已經生效' : '改好了，下次開機生效'); }
          catch (x) { err.textContent = x.message; err.hidden = false; }
        });
      } }, box, err, h('div', {}, h('button', {}, '儲存'))));
      setBox.append(
        h('div', { class: 'bye' }, h('p', { class: 'note' }, '刪除後網址馬上失效，檔案會先留 7 天，後悔的話可以到「我的伺服器」最下面還原。'),
          h('button', { type: 'button', class: 'danger', onclick: () => remove(v) }, '刪除這台')));
    }
    listen(v);
  };
  load();
  every(5, load);
}

// bars 是單色長條圖。點或用方向鍵選一條，上面那行字會說明；下面可以展開看數字。
function bars(title, rows, most, top, say, ends, under) {
  const read = h('p', { class: 'read', 'aria-live': 'polite' });
  const cols = rows.map((r, i) => h('button', { type: 'button', class: 'col' + (r.known ? '' : ' none') + (r.off ? ' off' : '') + (r.mark ? ' ' + r.mark : ''), 'aria-label': say(r), tabindex: i === rows.length - 1 ? '0' : '-1',
    onpointerenter: () => pick(i), onfocus: () => pick(i), onclick: () => pick(i), onkeydown: e => {
      const to = i + ({ ArrowLeft: -1, ArrowRight: 1 }[e.key] || 0);
      if (to !== i && cols[to]) { e.preventDefault(); cols[to].focus(); }
    } }, h('i')));
  cols.forEach((c, i) => c.firstChild.style.height = rows[i].value ? Math.max(4, rows[i].value / most * 100) + '%' : '0');
  const pick = i => { read.textContent = say(rows[i]); cols.forEach((c, k) => { c.classList.toggle('on', k === i); c.tabIndex = k === i ? 0 : -1; }); };
  pick(rows.length - 1);
  return h('section', { class: 'chart' }, h('h2', {}, title), top[0], read, top[1] && h('div', { class: 'top' }, top[1]), h('div', { class: 'cols' + (top[1] ? '' : ' strip'), role: 'group', 'aria-label': title }, cols), h('div', { class: 'ends' }, ends.map(t => h('span', {}, t))), under,
    h('details', {}, h('summary', {}, '看數字'), h('div', { class: 'lines' }, rows.toReversed().map(r => h('div', {}, say(r))))));
}

const SAVED = { auto: '自動備份', manual: '手動備份', before: '還原前存的', update: '更新前存的' };
// dayTime：今天 04:20、昨天 04:20、12/21 04:20
const dayTime = t => { const d = new Date(t * 1000), n = Math.round((new Date().setHours(0, 0, 0, 0) - new Date(t * 1000).setHours(0, 0, 0, 0)) / 864e5); return (n === 0 ? '今天' : n === 1 ? '昨天' : `${d.getMonth() + 1}/${d.getDate()}`) + ` ${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`; };
// 排程的日子一天一個位元，星期日是 1
const DO = { restart: '重開', say: '廣播', command: '下指令' }, DONE = { ok: '做好了', off: '那時候沒開，跳過', fail: '沒做成' }, WEEK = '日一二三四五六';
const daysOf = n => n === 127 ? '每天' : n === 62 ? '平日' : n === 65 ? '週末' : '星期' + [...WEEK].filter((_, i) => n >> i & 1).join('、');
const clockOf = m => `${String(m / 60 | 0).padStart(2, '0')}:${String(m % 60).padStart(2, '0')}`;
// 排程這頁都寫台灣時間，跟設定的鐘點對得起來，人在國外也一樣
const twTime = t => { const m = t / 60 + 480 | 0, n = (m / 1440 | 0) - ((Date.now() / 6e4 + 480) / 1440 | 0), d = new Date(m * 6e4); return ({ '-1': '昨天', 0: '今天', 1: '明天' }[n] || `${d.getUTCMonth() + 1}/${d.getUTCDate()}`) + ' ' + clockOf(m % 1440); };
const size = n => n >= 1e9 ? (n / 1e9).toFixed(n >= 1e10 ? 1 : 2) + ' GB' : n >= 1e6 ? Math.round(n / 1e6) + ' MB' : n ? '不到 1 MB' : '0 MB';
const ago = t => { const m = Math.max(0, Math.floor((Date.now() / 1000 - t) / 60)); return m >= 2880 ? Math.floor(m / 1440) + ' 天' : m >= 60 ? Math.floor(m / 60) + ' 小時' : m ? m + ' 分鐘' : '剛開'; };

// statusPage 是每台伺服器的公開頁，不用登入。
function statusPage(name) {
  const head = h('div', { class: 'stack' }), charts = h('div', { class: 'stack' }), box = h('div', { class: 'stack' }, head, charts), title = document.title;
  let last = '', drawn = '', soon = false, p, file, ver = ''; // ver：模組包那一版叫什麼
  leave.push(() => document.title = title);
  const load = async () => {
    const mine = token;
    let v;
    try { v = await api('/status/' + encodeURIComponent(name)); } catch (e) {
      if (mine === token && (e.status === 404 || !last)) { last = drawn = ''; charts.replaceChildren(); head.replaceChildren(h('h1', {}, e.status === 404 ? '找不到狀態頁' : '暫時看不到'), h('p', {}, e.message)); }
      return;
    }
    if (mine !== token) return;
    document.title = v.name + '｜onlte 開服';
    if (v.pack) p = mineOf(v);
    if (v.file !== file) {
      file = v.file; ver = '';
      if (file) versionsOf(p).then(l => { const x = l.find(x => x.id === v.file); if (x && file === v.file) { ver = x.name; last = ''; load(); } });
    }
    soon = ['asleep', 'starting', 'stopping', 'restoring', 'updating'].includes(v.state) || v.sleep_at > 0 && until(v.sleep_at) < 10;
    const on = v.state === 'running', hour = t => new Date((t + 28800) * 1000).getUTCHours() + ' 點', day = t => new Date(t * 1000).toLocaleDateString('zh-TW', { month: 'numeric', day: 'numeric', timeZone: 'Asia/Taipei' });
    const hours = v.hours.map(x => ({ ...x, value: x.up ? x.online : 0, off: x.known && !x.up })), days = v.days.map(x => ({ ...x, value: x.minutes, off: x.known && !x.minutes }));
    const most = Math.max(4, ...hours.map(x => x.value));
    const span = m => m >= 60 ? +(m / 60).toFixed(1) + ' 小時' : m + ' 分鐘';
    const row = (k, t) => [h('dt', {}, k), h('dd', {}, t)];
    const { hours: _, days: __, ...rest } = v, now = JSON.stringify(rest), past = JSON.stringify([v.hours, v.days, v.checked_at]);
    if (now !== last) head.replaceChildren(
      h('div', { class: 'world full on-stone' }, land(v.name, v.state, v.started_at, v), clock(v), h('div', { class: 'under' },
        h('div', { class: 'title' }, h('h1', {}, v.name), stateTag(v.state)), address(v),
        h('p', { class: 'now' }, on && v.max ? [h('b', {}, v.online ? `${v.online} 個人在玩` : '現在沒有人在玩'), h('span', { class: 'note' }, `上限 ${v.max} 人`)]
          : on ? h('span', { class: 'note' }, '正在問有幾個人在玩') : h('span', { class: 'note' }, { stopped: '主人還沒開機。', asleep: '20 分鐘沒人在線，先休眠了。在遊戲裡按加入就會叫醒它，等開好再加入一次。', unknown: '暫時不知道有沒有開，等一下會自動更新。', error: '伺服器出了問題，主人看得到原因。', restoring: '正在把世界換回備份的樣子，做完就能再開。', updating: '正在換模組包的版本。等開好再加入，你的電腦也要換成下面寫的那一版。' }[v.state] || '正在準備，等一下就能進去。')), countdown(v))),
      h('dl', { class: 'facts' }, on && row('開了多久', ago(v.started_at)), row('遊戲版本', v.version), row('類型', KIND[v.kind]),
        v.pack && row('模組包', [h('a', { href: link(p, v.file), target: '_blank', rel: 'noopener' }, [p.slug, ver].filter(Boolean).join('，')), v.file && h('p', { class: 'hint' }, '你的電腦要裝同一版才進得去。')]),
        row('誰可以進來', v.open ? '知道網址的人都可以' : '名單上的人，想加入要找主人')));
    last = now;
    if (past === drawn || charts.querySelector('details[open]') || charts.contains(document.activeElement)) return; // 有人正在看圖就先不換
    drawn = past;
    const sum = (k, n) => v.days.slice(-n).reduce((a, x) => a + x[k], 0), flow = v.days.map(x => ({ ...x, value: x.rx + x.tx }));
    const tests = sum('tests', 30), rate = (t, f) => t ? (Math.floor((t - f) / t * 10000) / 100) + '%' : '還沒有';
    const tested = v.days.map(x => ({ ...x, known: x.tests > 0, value: 1, mark: !x.fails ? 'good' : x.fails / x.tests < .05 ? 'warn' : 'bad' }));
    const tile = (n, k) => h('div', {}, h('b', {}, n), h('span', {}, k)), top = Math.max(1e6, ...flow.map(x => x.value));
    charts.replaceChildren(
      bars('連線測試', tested, 1, [h('div', { class: 'tiles' }, tile(rate(tests, sum('fails', 30)), '連得上'), tile(v.check ? v.check === 'ok' ? v.check_ms + ' ms' : '連不上' : '沒在測', v.checked_at ? new Date((v.checked_at + 28800) * 1000).toISOString().slice(11, 16) + ' 測的' : '現在'), tile(v.avg_ms ? v.avg_ms + ' ms' : '還沒有', '24 小時平均'))],
        x => `${day(x.at)}：` + (!x.tests ? '沒有測試' : x.fails ? `測了 ${x.tests} 次，${x.fails} 次連不上（連得上 ${rate(x.tests, x.fails)}）` : `測了 ${x.tests} 次，都連得上`), [day(days[0].at), '今天'],
        [h('ul', { class: 'legend' }, [['good', '都連得上'], ['warn', '95% 以上'], ['bad', '不到 95%'], ['none', '沒有測試']].map(([c, t]) => h('li', {}, h('i', { class: c }), t))),
          h('p', { class: 'hint' }, '每 5 分鐘照玩家的方式連一次，連兩次都失敗才算。主人關機的時候不測。時間是在主機上量的，從你家連會再慢一點。')]),
      bars('最近 24 小時幾個人在玩', hours, most, [null, `${most} 人`], x => `${hour(x.at)}：` + (!x.known ? '沒有紀錄' : !x.up ? '沒有開' : x.online ? `最多 ${x.online} 個人在玩` : '開著，沒有人'), [hour(hours[0].at), '現在']),
      bars('流量', flow, top, [h('div', { class: 'tiles' }, tile(size(sum('rx', 1) + sum('tx', 1)), '今天'), tile(size(sum('rx', 7) + sum('tx', 7)), '最近 7 天'), tile(size(sum('rx', 30) + sum('tx', 30)), '最近 30 天')), size(top)],
        x => `${day(x.at)}：` + (!x.known ? '沒有紀錄' : `${size(x.rx + x.tx)}，傳出 ${size(x.tx)}、收進 ${size(x.rx)}`), [day(days[0].at), '今天'],
        h('p', { class: 'hint' }, '傳出是送給玩家的，收進包含第一次安裝時下載的遊戲和模組。')),
      bars('最近 30 天每天開多久', days, 1440, [null, '24 小時'], x => `${day(x.at)}：` + (!x.known ? '沒有紀錄' : x.minutes ? `開了 ${span(x.minutes)}` + (x.online ? `，最多 ${x.online} 個人` : '') : '沒有開'), [day(days[0].at), '今天']));
  };
  page.replaceChildren(box);
  load();
  // 快要變的時候問勤一點，平常 20 秒一次
  let n = 0;
  every(5, () => { if (++n % 4 === 0 || soon) load(); });
}

function remove(v) {
  const input = h('input', { 'aria-label': '伺服器的名字', autocapitalize: 'none', autocomplete: 'off', spellcheck: false, oninput: () => yes.disabled = input.value.trim() !== v.name });
  const yes = h('button', { type: 'button', class: 'danger', disabled: true, onclick: async () => {
    yes.disabled = true;
    yes.textContent = '正在關機並刪除';
    try { await api(`/servers/${v.id}/delete`, { name: v.name }); d.close(); toast('刪除了 ' + v.name); location.hash = '#/'; }
    catch (x) { toast(x.message); yes.textContent = '刪除'; yes.disabled = false; }
  } }, '刪除');
  const d = h('dialog', { onclose: () => d.remove() }, h('div', { class: 'stack' }, h('h2', {}, '刪除 ' + v.name),
    h('p', {}, `輸入 ${v.name} 確認。伺服器會關機，網址馬上失效。7 天內可以還原。`), input,
    h('div', { class: 'row' }, yes, h('button', { type: 'button', class: 'quiet', onclick: () => d.close() }, '先不要'))));
  document.body.append(d);
  d.showModal();
}

// 資料夾：只有管理員看得到
async function files(id, box, dir = 'mods', said = '') {
  let list;
  try { list = (await api(`/admin/files/${id}?path=${encodeURIComponent(dir)}`)).files; }
  catch (e) { if (dir) return files(id, box, '', dir === 'mods' ? '' : e.message); box.replaceChildren(h('p', { class: 'alert' }, e.message)); return; }
  const at = name => dir ? dir + '/' + name : name, open = d => files(id, box, d), parts = dir ? dir.split('/') : [];
  const note = h('p', { class: 'hint', role: 'status' }, said || (dir.startsWith('mods') ? '放好或刪掉模組後，重開伺服器才會生效。' : ''));
  const pick = h('input', { type: 'file', multiple: true, id: 'upload', class: 'hide', onchange: async () => {
    const all = [...pick.files], bad = [];
    pick.disabled = true;
    for (const [i, f] of all.entries()) {
      note.textContent = `正在上傳 ${f.name}（${i + 1} / ${all.length}）`;
      try { await send(`/admin/files/${id}?path=${encodeURIComponent(at(f.name))}`, f); } catch (e) { bad.push(`${f.name}：${e.message}`); }
    }
    files(id, box, dir, bad.length ? '沒傳成功的：' + bad.join('；') : `傳好了 ${all.length} 個檔案。重開伺服器才會生效。`);
  } });
  const row = f => f.dir ? h('div', {}, h('button', { type: 'button', class: 'plain', onclick: () => open(at(f.name)) }, f.name), h('span', { class: 'hint' }, '資料夾'))
    : h('div', {}, h('span', {}, f.name), h('span', { class: 'row' }, h('span', { class: 'hint' }, f.size < 1e6 ? Math.ceil(f.size / 1000) + ' KB' : size(f.size)),
      h('button', { type: 'button', class: 'quiet', 'aria-label': '刪除 ' + f.name, onclick: e => sure(`刪除 ${f.name}`, '刪掉就救不回來，要先留一份的話到「備份」打包整台。', () => busy(e.target, async () => {
        await api(`/admin/files/${id}/delete`, { path: at(f.name) });
        await files(id, box, dir, `刪除了 ${f.name}。重開伺服器才會生效。`);
      })) }, '刪除')));
  box.replaceChildren(h('div', { class: 'files' },
    h('nav', { class: 'path', 'aria-label': '資料夾位置' }, h('button', { type: 'button', class: 'plain', onclick: () => open('') }, '最上層'),
      parts.map((p, i) => [h('span', { 'aria-hidden': 'true' }, '/'), h('button', { type: 'button', class: 'plain', onclick: () => open(parts.slice(0, i + 1).join('/')) }, p)])),
    h('div', { class: 'row' }, h('label', { class: 'btn', for: 'upload' }, '上傳到這裡'), pick), note,
    list.length ? h('div', { class: 'lines' }, list.map(row)) : h('p', {}, '這裡是空的。'),
    h('p', { class: 'hint' }, '只有管理員看得到這一頁。一個檔案最多 100 MB。')));
}
function sure(title, text, yes, label = '刪除', cls = 'danger') {
  const d = h('dialog', { onclose: () => d.remove() }, h('div', { class: 'stack' }, h('h2', { class: 'name' }, title), h('p', {}, text),
    h('div', { class: 'row' }, h('button', { type: 'button', class: cls, onclick: () => { d.close(); yes(); } }, label), h('button', { type: 'button', class: 'quiet', onclick: () => d.close() }, '先不要'))));
  document.body.append(d);
  d.showModal();
}

// ---- 管理
const DID = { wake: '叫醒', upload: '上傳檔案到', unfile: '刪除檔案', bundle: '打包', backup: '備份世界', restore: '還原世界', download: '下載', public: '改狀態頁', alert: '改出錯通知', auto: '自動核准', setauto: '改免申請額度', access: '改誰可以進', apply: '申請', approve: '核准', deny: '退回', suspend: '停權', resume: '恢復', quota: '調整額度', create: '建立', start: '開機', stop: '關機', restart: '重開', resize: '改大小', play: '改遊戲設定', tasks: '改排程', update: '更新模組包', rollback: '換回上一版', delete: '刪除', undelete: '還原', command: '下指令' };
let n = 0;
function quotaForm(q) {
  const f = (label, value, step) => { const id = 'q' + ++n, i = h('input', { id, type: 'number', min: '0', step, inputmode: 'decimal', value: String(value) }); return [i, h('div', { class: 'field' }, h('label', { for: id }, label), i)]; };
  const [b, B] = f('記憶體（GB）', q.mem_mb / 1024, '0.5'), [c, C] = f('CPU（核）', q.cpu, '0.5'), [d, D] = f('硬碟（GB）', q.disk_gb, '1');
  return [h('div', { class: 'quota' }, B, C, D), () => ({ mem_mb: Math.round(b.value * 1024), cpu: +c.value, disk_gb: Math.round(+d.value) })];
}
function reasonField(label) {
  const id = 'r' + ++n, i = h('input', { id, maxLength: 200, placeholder: '對方會看到' });
  return [i, h('div', { class: 'field' }, h('label', { for: id }, label), i)];
}

async function adminPage() {
  const mine = token;
  let d;
  try { d = await api('/admin/overview'); } catch (e) { if (mine === token) page.replaceChildren(h('p', { class: 'alert' }, e.message)); return; }
  if (mine !== token) return;
  const decide = (u, action, text, cls, body) => h('button', { type: 'button', class: cls, onclick: e => busy(e.target, async () => {
    await api(`/admin/users/${encodeURIComponent(u.username)}/${action}`, body());
    toast(`${text}了 ${u.username}`);
    const y = scrollY;
    await adminPage();
    scrollTo(0, y);
  }) }, text);
  const [autoGrid, autoQuota] = quotaForm(d.auto.quota), autoOn = h('input', { type: 'checkbox', id: 'auto', checked: d.auto.on });
  const autoBox = h('section', {}, h('h2', {}, '免申請額度'), h('form', { class: 'applicant', noValidate: true, onsubmit: e => {
    e.preventDefault();
    busy(e.submitter, async () => { await api('/admin/auto', { on: autoOn.checked, quota: autoQuota() }); toast(autoOn.checked ? '存好了，馬上生效' : '關掉了，每個人都要先申請'); });
  } }, h('div', { class: 'agree' }, autoOn, h('label', { for: 'auto' }, '不用申請就能開')), autoGrid,
    h('p', { class: 'hint' }, '每個人全部伺服器加起來，沒超過就能一直開；超過才要申請。能登入的人都算，已經開的不受影響。'), h('div', {}, h('button', {}, '儲存'))));
  const wait = d.users.filter(u => u.status === 'pending'), rest = d.users.filter(u => u.status !== 'pending');
  page.replaceChildren(h('div', { class: 'stack' }, h('h1', {}, '管理'),
    d.notice && h('p', { class: 'alert' }, d.notice),
    h('div', { class: 'host' }, meter('記憶體', d.host.used_mb, d.host.pool_mb, `${+(d.host.used_mb / 1024).toFixed(1)} / ${gb(d.host.pool_mb)}`), h('p', { class: 'note' }, `硬碟還能分出 ${d.host.disk_free_gb} GB`)),
    autoBox,
    h('section', {}, h('h2', {}, wait.length ? `等你審核（${wait.length}）` : '沒有待審的申請'), wait.map(u => {
      const [grid, quota] = quotaForm(u.ask.mem_mb ? u.ask : d.default_quota), [r, rBox] = reasonField('退回的原因');
      return h('article', { class: 'applicant' }, h('div', { class: 'slide' }, h('b', {}, u.username), h('span', { class: 'hint' }, when(u.applied_at))),
        h('p', { class: 'quote' }, u.want), h('p', { class: 'hint' }, `${u.people} 個人。下面是全部伺服器加起來想要的大小，可以改完再核准。`),
        grid, rBox, h('div', { class: 'row' }, decide(u, 'approve', '核准', '', () => ({ quota: quota() })), decide(u, 'deny', '退回', 'quiet', () => ({ reason: r.value }))));
    })),
    h('section', {}, h('h2', {}, '全部伺服器'), d.servers.length ? h('div', { class: 'lines' }, d.servers.map(v =>
      h('div', {}, h('a', { href: '#/s/' + v.id }, v.name), h('span', { class: 'row' }, h('span', { class: 'hint' }, `${v.owner}，${gb(v.mem_mb)}`), stateTag(v.state))))) : h('p', { class: 'hint' }, '還沒有人開。')),
    trash(d.trash, true),
    h('section', {}, h('h2', {}, '使用者'), rest.map(u => {
      const [grid, quota] = quotaForm(u.quota.mem_mb ? u.quota : d.default_quota), [r, rBox] = reasonField('停權的原因');
      return h('div', { class: 'person' }, h('details', {}, h('summary', {}, h('b', {}, u.username),
        h('span', { class: 'hint' }, u.status === 'suspended' ? '停權中' : u.username === me.username ? '管理員，不受額度限制' : `開了 ${gb(d.servers.filter(v => v.owner === u.username).reduce((a, v) => a + v.mem_mb, 0))}，${u.quota.mem_mb ? '額度 ' + gb(u.quota.mem_mb) : '免申請額度'}`)),
      h('div', {}, u.reason && h('p', { class: 'quote' }, '原因：' + u.reason),
        u.status !== 'suspended' && [u.username !== me.username && [grid, d.auto.on && h('p', { class: 'hint' }, '比免申請額度小的項目，會照免申請額度算。'), h('div', {}, decide(u, 'quota', '調整額度', '', () => ({ quota: quota() })))], rBox, h('div', {}, decide(u, 'suspend', '停權', 'danger', () => ({ reason: r.value })))],
        u.status === 'suspended' && h('div', {}, decide(u, 'resume', '恢復', '', () => ({})))) ));
    })),
    h('section', {}, h('h2', {}, '最近的操作'), h('div', { class: 'lines' }, d.audit.slice(0, 30).map(a =>
      h('div', {}, h('span', {}, `${a.actor} ${DID[a.action] || a.action}${a.actor === a.target || !a.target ? '' : ' ' + a.target}${a.detail ? '：' + a.detail : ''}`), h('span', { class: 'hint' }, when(a.at))))))));
}

// ---- 換頁
async function go() {
  const mine = ++token;
  leave.forEach(f => f());
  leave = [];
  document.querySelector('dialog')?.close();
  const at = location.hash.slice(1) || '/';
  const pub = at.match(/^\/status\/([a-z0-9-]{1,40})$/); // 公開頁：查不到身分也要能看
  try { const m = await api('/me'); if (mine !== token) return; me = m; } catch (e) {
    if (mine !== token) return;
    if (pub) { top.replaceChildren(h('a', { class: 'home', href: '#/' }, 'onlte 開服')); return statusPage(pub[1]); }
    page.replaceChildren(h('p', { class: 'alert' }, e.message));
    return;
  }
  const link = (href, text) => h('a', { href: '#' + href, 'aria-current': at === href ? 'page' : null }, text);
  top.replaceChildren(h('a', { class: 'home', href: '#/' }, 'onlte 開服'), h('nav', { 'aria-label': '主要' },
    me.username ? [me.admin && [link('/', '我的伺服器'), link('/admin', '管理')]] : h('a', { href: me.login_url }, '登入')));
  const s = at.match(/^\/s\/([0-9a-f]{12})$/);
  scrollTo(0, 0);
  if (pub) statusPage(pub[1]);
  else if (!me.username) welcome();
  else if (at === '/admin' && me.admin) await adminPage();
  else if (s) serverPage(s[1]);
  else if (me.status !== 'suspended' && !me.admin && (at === '/apply' || !me.quota.mem_mb && !me.used.mem_mb)) applyPage();
  else if (at === '/new') await newPage();
  else listPage();
}
addEventListener('hashchange', () => { go(); page.focus({ preventScroll: true }); });
go();
