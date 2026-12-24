// 貼網址帶出版本：node --test tests/pack.test.mjs。加 LIVE=1 會真的去問 Modrinth 和 CurseForge。
import test from 'node:test';
import assert from 'node:assert/strict';
import { parse, look, weigh, mine, link, releases, newer } from '../internal/web/static/pack.js';

const MR = 'https://modrinth.com/modpack/', CF = 'https://www.curseforge.com/minecraft/modpacks/';

test('各種貼法都整理成乾淨的網址', () => {
  for (const [text, kind, slug, file, url] of [
    [MR + 'dwellers-modpack', 'modrinth', 'dwellers-modpack', '', MR + 'dwellers-modpack'],
    ['  ' + MR + 'dwellers-modpack/versions?g=1.20.1#x ', 'modrinth', 'dwellers-modpack', '', MR + 'dwellers-modpack'],
    [MR + 'fom/version/2.57', 'modrinth', 'fom', '2.57', MR + 'fom/version/2.57'],
    [MR + 'fom/version/1.0%2Bmc1.21', 'modrinth', 'fom', '1.0+mc1.21', MR + 'fom/version/1.0+mc1.21'],
    ['快來玩 THE DWELLERS https://modrinth.com/modpack/dwellers-modpack 超恐怖', 'modrinth', 'dwellers-modpack', '', MR + 'dwellers-modpack'],
    ['modrinth.com/modpack/fom', 'modrinth', 'fom', '', MR + 'fom'],
    [CF + 'dawn-craft', 'curseforge', 'dawn-craft', '', CF + 'dawn-craft'],
    [CF + 'dawn-craft/files/all?page=1&pageSize=20', 'curseforge', 'dawn-craft', '', CF + 'dawn-craft'],
    [CF + 'dawn-craft/files/7243862', 'curseforge', 'dawn-craft', '7243862', CF + 'dawn-craft/files/7243862'],
    [CF + 'dawn-craft/download/7243862', 'curseforge', 'dawn-craft', '7243862', CF + 'dawn-craft/files/7243862'],
    ['https://legacy.curseforge.com/minecraft/modpacks/dawn-craft', 'curseforge', 'dawn-craft', '', CF + 'dawn-craft'],
  ]) assert.deepEqual(parse(text), { kind, slug, file, url }, text);
});

test('貼錯的講得出哪裡錯', () => {
  for (const t of ['https://modrinth.com/mod/sodium', 'https://www.curseforge.com/minecraft/mc-mods/jei', 'https://modrinth.com/plugin/x'])
    assert.match(parse(t).error, /不是模組包/, t);
  for (const t of ['', 'dwellers', 'https://example.com/modpack/x', 'https://www.planetminecraft.com/x']) assert.equal(parse(t), null, t);
});

// 假的網站：照真的回應的樣子
const site = pages => async url => {
  for (const [part, r] of Object.entries(pages)) if (url.endsWith(part)) return r;
  throw Object.assign(new Error('沒有 ' + url), { status: 404 });
};
const deps = (n, kind = 'embedded') => Array.from({ length: n }, () => ({ dependency_type: kind }));

test('Modrinth：版本新的在前面，模組數照選的版本算', async () => {
  const get = site({
    '/project/dwellers-modpack': { title: 'THE DWELLERS', project_type: 'modpack', server_side: 'required', game_versions: ['1.9.4', '1.19.2', '1.20.1', '23w13a', '1.21-pre1'] },
    '/project/dwellers-modpack/version?game_versions=%5B%221.20.1%22%5D&limit=1&include_changelog=false': [{ dependencies: [...deps(53), ...deps(2, 'optional')] }],
    '/project/dwellers-modpack/version?game_versions=%5B%221.19.2%22%5D&limit=1&include_changelog=false': [{ dependencies: deps(300) }],
  });
  const p = parse(MR + 'dwellers-modpack'), info = await look(p, get);
  assert.deepEqual(info, { name: 'THE DWELLERS', versions: ['1.20.1', '1.19.2', '1.9.4'], warn: '' });
  assert.deepEqual(await weigh(p, info, '1.20.1', get), { mods: 53, mem: 4096 });
  assert.deepEqual(await weigh(p, info, '1.19.2', get), { mods: 300, mem: 8192 });
  assert.deepEqual(await weigh(p, info, '1.9.4', get), { mods: 0, mem: 6144 }, '問不到就抓中間');
});

test('Modrinth：網址指定了版本，就只有那一個', async () => {
  const get = site({
    '/project/fom': { title: 'FOM', project_type: 'modpack', server_side: 'unsupported', game_versions: ['1.20.1', '1.21.1'] },
    '/project/fom/version/2.0': { game_versions: ['1.20.1'], dependencies: deps(151) },
  });
  const p = parse(MR + 'fom/version/2.0'), info = await look(p, get);
  assert.deepEqual(info.versions, ['1.20.1']);
  assert.match(info.warn, /作者/, '作者說不能開伺服器的要提醒');
  assert.deepEqual(await weigh(p, info, '1.20.1', get), { mods: 151, mem: 6144 });
});

test('CurseForge：裝的是最新的檔案，版本跟著檔案', async () => {
  const files = [{ id: 9, versions: ['1.18.1', '1.18', 'Forge', '1.18.2', '1.18-Snapshot'] }, { id: 5, versions: ['1.16.5', 'Forge'] }];
  const get = site({ '/minecraft/modpacks/dawn-craft': { title: 'DawnCraft', type: 'Modpacks', categories: ['Extra Large'], files },
    '/minecraft/modpacks/tiny': { title: 'Tiny', type: 'Modpacks', categories: ['Small / Light'], files }, '/minecraft/modpacks/new': { title: 'New', type: 'Modpacks', categories: [], files: [] } });
  const at = async t => { const p = parse(CF + t), i = await look(p, get); return [i.name, i.versions, await weigh(p, i, i.versions[0], get)]; };
  assert.deepEqual(await at('dawn-craft'), ['DawnCraft', ['1.18.2'], { mods: 0, mem: 8192 }]);
  assert.deepEqual(await at('dawn-craft/files/5'), ['DawnCraft', ['1.16.5'], { mods: 0, mem: 8192 }]);
  assert.deepEqual(await at('dawn-craft/files/1'), ['DawnCraft', [], { mods: 0, mem: 8192 }], '清單上沒有這個檔案就自己填');
  assert.deepEqual(await at('tiny'), ['Tiny', ['1.18.2'], { mods: 0, mem: 4096 }]);
  assert.deepEqual(await at('new'), ['New', [], { mods: 0, mem: 6144 }]);
});

test('CurseForge 太舊的版本開不了，貼上就要講', async () => {
  const at = async v => (await look(parse(CF + 'x'), site({ '/x': { title: 'X', files: [{ id: 1, versions: [v] }] } }))).warn;
  assert.match(await at('1.12.2'), /1\.17/);
  assert.match(await at('1.16.5'), /1\.17/);
  for (const v of ['1.17.1', '1.21.1', '26.1']) assert.equal(await at(v), '', v);
});

test('沒有這個模組包、不是模組包、網站沒回應，說法不一樣', async () => {
  await assert.rejects(look(parse(MR + 'nope'), site({})), /找不到這個模組包/);
  await assert.rejects(look(parse(MR + 'sodium'), site({ '/project/sodium': { title: 'Sodium', project_type: 'mod' } })), /不是模組包/);
  await assert.rejects(look(parse(MR + 'fom'), async () => { throw new TypeError('Failed to fetch'); }), /自己填/);
  await assert.rejects(look(parse(CF + 'x'), async () => ({ error: 'in_queue' })), /自己填/);
});

// 一版：編號、名字、遊戲版本、載入器、幾號發的
const mr = (id, day, games = ['1.21.1'], loaders = ['neoforge'], type = 'release') => ({ id, version_number: 'v' + day, version_type: type, game_versions: games, loaders, date_published: `2026-06-${day}T00:00:00Z` });
const after = async (list, file, version = '1.21.1', kind = MR) => {
  const all = await releases(parse(kind + 'x'), async () => kind === MR ? list : { title: 'X', files: list });
  const { now, next, other } = newer(all, file, version);
  return [now?.name, next?.id, other?.name];
};

test('有新版：只找同一個遊戲版本、同一種載入器、比現在新的', async () => {
  const list = [mr('new', '20'), mr('mid', '15'), mr('cur', '10'), mr('old', '01')];
  assert.deepEqual(await after(list, 'cur'), ['v10', 'new', undefined]);
  assert.deepEqual(await after(list.toReversed(), 'cur'), ['v10', 'new', undefined], '不靠網站排的順序');
  assert.deepEqual(await after(list, 'new'), ['v20', undefined, undefined]);
  assert.deepEqual(await after([mr('fab', '25', ['1.21.1'], ['fabric']), ...list], 'mid'), ['v15', 'new', undefined], 'Fabric 版不能裝到 NeoForge 的世界');
  assert.deepEqual(await after([mr('next', '25', ['1.21.8']), ...list], 'new'), ['v20', undefined, 'v25'], '別的遊戲版本只告知');
  assert.deepEqual(await after([mr('back', '25', ['1.20.1']), ...list], 'new'), ['v20', undefined, undefined], '舊遊戲版本的補丁不用講');
  assert.deepEqual(await after([mr('b', '25', ['1.21.1'], ['neoforge'], 'beta'), ...list], 'new'), ['v20', undefined, undefined], '用正式版的不推測試版');
  assert.deepEqual(await after([mr('b', '25', ['1.21.1'], ['neoforge'], 'beta'), mr('a', '24', ['1.21.1'], ['neoforge'], 'alpha')], 'a'), ['v24', 'b', undefined], '本來就用測試版的可以');
  assert.deepEqual(await after([], 'cur'), [undefined, undefined, undefined]);
});

test('現在這一版被作者下架了，還是找得到新版；分不出載入器就不要亂推', async () => {
  assert.deepEqual(await after([mr('new', '20'), mr('old', '01')], 'gone'), [undefined, 'new', undefined]);
  assert.deepEqual(await after([mr('new', '20'), mr('fab', '01', ['1.21.1'], ['fabric'])], 'gone'), [undefined, undefined, undefined]);
});

test('CurseForge 的新版也找得到', async () => {
  const f = (id, day, versions, type = 'release') => ({ id, display: `X - ${id}.zip`, type, versions, uploaded_at: `2026-06-${day}T00:00:00Z` });
  const list = [f(9, '25', ['1.21.1', 'NeoForge']), f(8, '20', ['1.18.1', '1.18', 'Forge', '1.18.2', '1.18-Snapshot']), f(7, '10', ['1.18.2'])];
  assert.deepEqual(await after(list, '7', '1.18.2', CF), ['X - 7', '8', 'X - 9'], '沒寫載入器的當作一樣');
  assert.deepEqual(await after([f(8, '20', ['1.18.2', 'Fabric']), f(7, '10', ['1.18.2', 'Forge'])], '7', '1.18.2', CF), ['X - 7', undefined, undefined]);
});

test('給朋友的下載頁指到同一版', () => {
  assert.equal(link(mine({ kind: 'modrinth', pack: MR + 'fom/version/2.0' }), 'HBewlUZs'), MR + 'fom/version/HBewlUZs');
  assert.equal(link(mine({ kind: 'modrinth', pack: 'fom' }), 'HBewlUZs'), MR + 'fom/version/HBewlUZs');
  assert.equal(link(mine({ kind: 'modrinth', pack: MR + 'fom/version/2.0' }), ''), MR + 'fom/version/2.0');
  assert.equal(link(mine({ kind: 'curseforge', pack: CF + 'dawn-craft' }), '7243862'), CF + 'dawn-craft/files/7243862');
});

test('真的去問有沒有新版', { skip: !process.env.LIVE }, async () => {
  const get = async u => { const r = await fetch(u); if (!r.ok) throw Object.assign(new Error(u), { status: r.status }); return r.json(); };
  for (const [t, file, v] of [[MR + 'create-modern', 'oRzfZhN5', '1.21.1'], [CF + 'dawn-craft', '5796417', '1.18.2'], [MR + 'dwellers-modpack', 'xxxxxxxx', '1.20.1']]) {
    const all = await releases(parse(t), get), r = newer(all, file, v);
    console.log(t.split('/').pop(), all.length, r.now?.name, '→', r.next?.name, r.next?.id, '別的遊戲版本：', r.other?.name, r.other?.games);
    assert.ok(all.length && (r.now || file === 'xxxxxxxx'));
  }
});

test('真的去問', { skip: !process.env.LIVE }, async () => {
  const get = async u => { const r = await fetch(u); if (!r.ok) throw Object.assign(new Error(u), { status: r.status }); return r.json(); };
  for (const t of [MR + 'dwellers-modpack', MR + 'prominence-2-fabric', MR + 'dwellers-modpack/version/5.3', CF + 'dawn-craft', CF + 'all-the-mods-10', CF + 'skyfactory-4']) {
    const p = parse(t), i = await look(p, get);
    const w = await weigh(p, i, i.versions[0], get);
    console.log(i.name, i.versions.join('、'), w.mods, w.mem);
    assert.ok(i.name && i.versions.length && (p.kind === 'curseforge' || w.mods > 10));
  }
  await assert.rejects(look(parse(MR + 'no-such-pack-xyz'), get), /找不到/);
  await assert.rejects(look(parse(CF + 'no-such-pack-xyz'), get), /找不到/);
});
