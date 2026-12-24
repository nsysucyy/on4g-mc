// 從貼上來的模組包網址，查它叫什麼、是哪個遊戲版本、大概要多少記憶體。
// 直接從瀏覽器問 Modrinth 和 CurseForge 的公開資料，主機那邊完全不用連外面。
const MODRINTH = 'https://api.modrinth.com/v2/project/';
const CURSE = 'https://api.cfwidget.com/minecraft/modpacks/'; // CurseForge 自己的要金鑰，這是大家用的公開鏡像
const NOT_PACK = '這一頁不是模組包。要貼整個模組包的網址，不是單一個模組的。';
const BLANK = '查不到這個模組包的資料，遊戲版本請自己填，模組包的頁面上有寫。';

// parse 認出網址，順便去掉多貼的部分；認不出來是 null，貼成單一模組是 { error }
export function parse(text) {
  let m = text.match(/(?:^|[\s/.])modrinth\.com\/([a-z]+)\/([\w-]{1,64})(?:\/version\/([\w.+%-]{1,64}))?/i);
  if (m) {
    if (m[1] !== 'modpack') return { error: NOT_PACK };
    let file = m[3] || '';
    try { file = decodeURIComponent(file); } catch { file = ''; }
    return { kind: 'modrinth', slug: m[2], file, url: `https://modrinth.com/modpack/${m[2]}${file && '/version/' + file}` };
  }
  m = text.match(/(?:^|[\s/.])curseforge\.com\/minecraft\/([a-z-]+)\/([\w-]{1,100})(?:\/(?:files|download)\/(\d{1,10}))?/i);
  if (!m) return null;
  if (m[1] !== 'modpacks') return { error: NOT_PACK };
  const file = m[3] || '';
  return { kind: 'curseforge', slug: m[2], file, url: `https://www.curseforge.com/minecraft/modpacks/${m[2]}${file && '/files/' + file}` };
}

// 只留正式版，新的在前面
const games = l => (l || []).filter(v => /^\d+\.\d+(\.\d+)?$/.test(v))
  .sort((a, b) => { const x = a.split('.'), y = b.split('.'); return y[0] - x[0] || y[1] - x[1] || (y[2] || 0) - (x[2] || 0); });

const embedded = v => v?.dependencies?.filter(d => d.dependency_type === 'embedded').length || 0;

// look 查名字和能裝的遊戲版本。get(網址) 要回傳 JSON，失敗時丟出帶 status 的錯誤
export async function look(p, get) {
  try {
    if (p.kind === 'modrinth') {
      const [d, v] = await Promise.all([get(MODRINTH + p.slug), p.file && get(`${MODRINTH}${p.slug}/version/${encodeURIComponent(p.file)}`)]);
      if (!d.title) throw new Error();
      if (d.project_type !== 'modpack') throw Object.assign(new Error(NOT_PACK), { said: true });
      return { name: d.title, versions: games((v || d).game_versions), ...(v && { mods: embedded(v) }),
        warn: d.server_side === 'unsupported' ? '作者說這個模組包只給自己玩用，開成伺服器可能沒什麼內容。' : '' };
    }
    const d = await get(CURSE + p.slug);
    if (!d.title) throw new Error();
    const f = p.file ? d.files?.find(f => String(f.id) === p.file) : d.files?.[0]; // 沒指定檔案，安裝程式會裝最新的
    const versions = games(f?.versions).slice(0, 1), old = /^1\.(\d|1[0-6])(\.|$)/.test(versions[0] || '');
    return { name: d.title, versions, size: d.categories || [], warn: old ? `CurseForge 的模組包目前只支援 1.17 以上，這個是 ${versions[0]}，開不起來。Modrinth 上如果有同一個，可以貼那邊的網址。` : '' };
  } catch (e) {
    if (e.said) throw e;
    throw new Error(e.status === 404 ? '找不到這個模組包，檢查網址有沒有貼對。' : BLANK);
  }
}

// weigh 照模組數量抓記憶體；CurseForge 不公開數量，看作者標的大小。問不到就抓中間
export async function weigh(p, info, version, get) {
  if (p.kind === 'curseforge') return { mods: 0, mem: info.size.includes('Extra Large') ? 8192 : info.size.includes('Small / Light') ? 4096 : 6144 };
  let mods = info.mods || 0;
  if (!p.file) {
    const q = `version?game_versions=${encodeURIComponent(JSON.stringify([version]))}&limit=1&include_changelog=false`;
    mods = embedded((await get(`${MODRINTH}${p.slug}/${q}`).catch(() => []))[0]);
  }
  return { mods, mem: !mods || mods > 80 && mods <= 250 ? 6144 : mods <= 80 ? 4096 : 8192 };
}

// mine 是一台伺服器裝的模組包；很早以前可以只填代號
export const mine = v => parse(v.pack) || { kind: 'modrinth', slug: v.pack, file: '', url: 'https://modrinth.com/modpack/' + v.pack };
// link 是某一版的下載頁，朋友照著裝才會一樣
export const link = (p, file) => file ? `https://${p.kind === 'modrinth' ? `modrinth.com/modpack/${p.slug}/version/` : `www.curseforge.com/minecraft/modpacks/${p.slug}/files/`}${file}` : p.url;

const LOADERS = ['forge', 'neoforge', 'fabric', 'quilt'];

// releases 列出作者發過的每一版，新的在前面
export async function releases(p, get) {
  const l = p.kind === 'modrinth'
    ? (await get(`${MODRINTH}${p.slug}/version?include_changelog=false`)).map(v => ({ id: v.id, name: v.version_number, type: v.version_type, tags: [...v.game_versions, ...v.loaders], at: v.date_published }))
    : ((await get(CURSE + p.slug)).files || []).map(f => ({ id: String(f.id), name: (f.display || f.name || '').replace(/\.zip$/i, ''), type: f.type, tags: f.versions || [], at: f.uploaded_at }));
  return l.map(({ tags, at, ...v }) => ({ ...v, at: Date.parse(at) || 0, games: games(tags), loaders: tags.map(t => t.toLowerCase()).filter(t => LOADERS.includes(t)) })).sort((a, b) => b.at - a.at);
}

// newer 看有沒有比現在新的。now 是現在這一版（下架了就沒有），next 是可以直接更新的，other 是給更新的遊戲版本的。
// 換載入器或遊戲版本，舊的世界通常開不起來，所以只推一樣的。
export function newer(all, file, version) {
  const now = all.find(v => v.id === file), fits = all.filter(v => v.games.includes(version));
  const kin = v => !v.loaders.length || (now ? !now.loaders.length || v.loaders.some(l => now.loaders.includes(l))
    : fits.every(x => String(x.loaders) === String(v.loaders))); // 不知道現在用哪一種，就要只有一種才敢推
  const fresh = all.filter(v => v.id !== file && v.at > (now?.at ?? 0) && (v.type === 'release' || now && now.type !== 'release'));
  const later = v => v.games.length > 0 && !v.games.includes(version) && games([v.games[0], version])[0] !== version;
  return { now, next: fresh.find(v => fits.includes(v) && kin(v)), other: fresh.find(later) };
}
