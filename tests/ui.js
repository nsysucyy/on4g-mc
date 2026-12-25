// 畫面測試：node tests/ui.js 手機|電腦 [截圖資料夾]。會自己開 demo 站，兩種尺寸可以同時跑。
const { chromium, devices } = require('playwright');
const { spawn, execSync } = require('child_process');
const fs = require('fs');
const root = __dirname + '/..', only = process.argv[2], shots = process.argv[3];
if (!['手機', '電腦'].includes(only)) { console.log('用法：node tests/ui.js 手機|電腦 [截圖資料夾]'); process.exit(2); }
const addr = '127.0.0.1:' + (only === '手機' ? 18013 : 18014), base = 'http://' + addr;
let failed = 0;
const PACKS = {
  'better-adventures-plus-plus': { title: 'Better Adventures+', project_type: 'modpack', server_side: 'required', game_versions: ['1.19.2', '1.20.1', '1.21.1'], mods: { '1.21.1': 52, '1.20.1': 368, '1.19.2': 120 } },
  'zombie-invade-100-days': { title: 'Zombie Invade 100 Days', project_type: 'modpack', server_side: 'required', game_versions: ['1.20.1'], mods: { '1.20.1': 146 } },
  'all-the-mods-10': { title: 'All the Mods 10 - ATM10', type: 'Modpacks', categories: ['Extra Large', 'Tech'], files: [{ id: 10433859, versions: ['1.21.1', 'NeoForge'] }] },
  rlcraft: { title: 'RLCraft', type: 'Modpacks', categories: [], files: [{ id: 4612979, versions: ['1.12.2'] }] },
};
// 每一版：編號、名字、遊戲版本、載入器、幾號發的。示範站裝的都是 BAPv0100，更新到 BAPv0999 會開不起來
const RELEASES = {
  'better-adventures-plus-plus': [['BAPv0200', '2.0.0', '1.21.1', 'neoforge', 20], ['BAPv0110', '1.1.0', '1.20.1', 'forge', 15], ['BAPv0100', '1.0.0', '1.20.1', 'forge', 10]],
  'zombie-invade-100-days': [['BAPv0999', '4.2', '1.20.1', 'forge', 15], ['BAPv0100', '4.1', '1.20.1', 'forge', 10]],
};
const check = (ok, what) => { console.log((ok ? 'ok    ' : 'FAIL  ') + what); if (!ok) failed++; };

(async () => {
  const bin = `${root}/bin/demo-${addr.slice(-5)}`;
  execSync(`go build -o ${bin} ./tests/demo`, { cwd: root });
  const demo = spawn(bin, [addr], { stdio: 'inherit' });
  process.on('exit', () => demo.kill());
  for (let i = 0; i < 50; i++) { try { await fetch(base + '/healthz'); break; } catch { await new Promise(r => setTimeout(r, 100)); } }
  if (shots) fs.mkdirSync(shots, { recursive: true });
  const browser = await chromium.launch();
  const colorScheme = process.env.DARK ? 'dark' : 'light';

  for (const [size, opt] of [['手機', devices['iPhone 13']], ['電腦', { viewport: { width: 1280, height: 860 }, deviceScaleFactor: 2 }]]) {
    if (size !== only) continue;
    const errors = [], u = size === '手機' ? 'amy' : 'bob', name = 'create-' + u;
    const open = async who => {
      const c = await browser.newContext({ ...opt, colorScheme, permissions: ['clipboard-read', 'clipboard-write'] });
      if (who) await c.addCookies([{ name: 'on4g_sso', value: who, url: base }]);
      const p = await c.newPage();
      p.setDefaultTimeout(8000);
      p.on('console', m => m.type() === 'error' && errors.push(m.text()));
      p.on('pageerror', e => errors.push(String(e)));
      await c.route(/^https:\/\/api\.(modrinth|cfwidget)\.com\//, async r => { // 假裝是那兩個網站，內容照真的
        const at = new URL(r.request().url()), pack = at.pathname.split('/').find(x => PACKS[x]), d = PACKS[pack];
        await new Promise(f => setTimeout(f, 300));
        await r.fulfill({ status: d ? 200 : 404, headers: { 'access-control-allow-origin': '*' }, json: !d ? {} : at.pathname.endsWith('/version') && !at.searchParams.has('game_versions')
          ? (RELEASES[pack] || []).map(([id, version_number, g, l, day]) => ({ id, version_number, version_type: 'release', game_versions: [g], loaders: [l], date_published: `2026-06-${day}T00:00:00Z` }))
          : at.pathname.endsWith('/version')
          ? [{ dependencies: Array(d.mods[JSON.parse(at.searchParams.get('game_versions'))[0]]).fill({ dependency_type: 'embedded' }) }] : d });
      });
      await p.goto(base + '/');
      return p;
    };
    const look = async (p, title) => {
      await p.evaluate(() => document.fonts.ready);
      const r = await p.evaluate(() => ({
        wide: document.documentElement.scrollWidth - innerWidth,
        small: [...document.querySelectorAll('button,a.btn,input:not([type=checkbox]):not([type=radio]):not(.hide),select,summary')]
          .filter(e => e.offsetParent && e.getBoundingClientRect().height < 43.5).map(e => (e.textContent || e.id || e.type).trim().slice(0, 20)),
        // 用像素字的地方，每個字都要在縮小過的字型裡
        missing: [...document.querySelectorAll('h1,h2,h3,.px,.btn')].filter(e => e.offsetParent)
          .flatMap(e => [...e.textContent]).filter(c => c.trim() && !(window.PIXEL || '').includes(c)),
      }));
      check(r.wide <= 0, `${size}｜${title}：沒有橫向捲動（${r.wide}）`);
      check(!r.small.length, `${size}｜${title}：按得到（至少 44px）${r.small}`);
      const faint = await p.evaluate(() => { // 字和底色要分得開
        const rgb = c => c.match(/[\d.]+/g).map(Number), lum = c => { const [r, g, b] = c.slice(0, 3).map(v => (v /= 255) <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4); return .2126 * r + .7152 * g + .0722 * b; };
        return [...document.querySelectorAll('#page *')].filter(e => e.offsetParent && !e.disabled && [...e.childNodes].some(n => n.nodeType === 3 && n.data.trim())).filter(e => {
          let b = e; while (b && (rgb(getComputedStyle(b).backgroundColor)[3] ?? 1) < 1) b = b.parentElement;
          const x = lum(rgb(getComputedStyle(e).color)), y = lum(b ? rgb(getComputedStyle(b).backgroundColor) : [255, 255, 255]);
          return (Math.max(x, y) + .05) / (Math.min(x, y) + .05) < 4;
        }).map(e => e.textContent.trim().slice(0, 14));
      });
      check(!faint.length, `${size}｜${title}：字看得清楚 ${faint}`);
      check(!r.missing.length, `${size}｜${title}：像素字不缺字 ${[...new Set(r.missing)].join('')}`);
      if (shots) await p.screenshot({ path: `${shots}/${size}-${title}.png`, fullPage: true });
    };

    const guest = await open();
    await guest.getByRole('link', { name: '登入' }).first().waitFor();
    check((await guest.getByRole('link', { name: '登入' }).first().getAttribute('href')).startsWith('https://sso.onlte.com/?redirect='), size + '｜登入連到 SSO');
    await look(guest, '1 首頁');

    const p = await open(u);
    await p.getByText('還能再開 記憶體 6 GB、CPU 2 核、硬碟 10 GB').waitFor();
    check(await p.getByRole('link', { name: '開一台' }).count() > 0, size + '｜第一次來不用申請就能開');
    await look(p, '14 第一次來');
    await p.getByRole('link', { name: '申請更多' }).click();
    await p.locator('#mem').fill('6');
    await p.locator('#disk').fill('10');
    await p.getByText('不用申請').waitFor();
    check(await p.getByRole('button', { name: '送出申請' }).isDisabled(), size + '｜本來就有的大小不用申請');
    await p.locator('#mem').fill('8');
    await p.getByLabel('想玩什麼').fill('Create 模組包，蓋工廠');
    await p.getByLabel('大概幾個人').fill('4');
    await look(p, '2 申請');
    await p.getByRole('button', { name: '送出申請' }).click();
    await p.getByText('還在等審核').waitFor();
    check(await p.getByRole('link', { name: '開一台' }).count() > 0, size + '｜等審核時照樣能開');

    const boss = await open('boss');
    await boss.goto(base + '/#/admin');
    const app = boss.locator('.applicant', { hasText: u });
    await app.getByText('Create 模組包，蓋工廠').waitFor();
    await look(boss, '3 審核');
    await app.getByLabel('退回的原因').fill('先說明一下人數');
    await app.getByRole('button', { name: '退回' }).click();
    await p.reload();
    await p.getByText('先說明一下人數').waitFor();
    check(true, size + '｜退回看得到原因');
    await p.getByRole('link', { name: '申請更多' }).click();
    await p.getByLabel('想玩什麼').fill('Create，四個人');
    await p.getByLabel('大概幾個人').fill('4');
    await p.getByRole('button', { name: '送出申請' }).click();
    await p.getByText('還在等審核').waitFor();
    check(await p.getByRole('link', { name: '開一台' }).count() > 0, size + '｜等審核時照樣能開');
    await boss.reload();
    await app.getByLabel('記憶體（GB）').fill('8');
    await app.getByRole('button', { name: '核准' }).click();
    await app.waitFor({ state: 'detached' });

    await p.reload();
    await p.getByRole('link', { name: '開一台' }).first().click();
    await p.getByLabel('名字').fill('A');
    await p.getByText('一起玩的人').waitFor();
    check(await p.locator('#mem').getAttribute('max') === '8192', size + '｜滑桿最多到剩餘額度');
    check(await p.locator('#mem').inputValue() === '6144', size + '｜開服預設 6 GB');
    const link = async t => { await p.locator('#pack').fill(t); }, found = p.locator('.found');
    await link('https://modrinth.com/mod/sodium');
    await p.getByText('這一頁不是模組包').waitFor();
    await link('https://modrinth.com/modpack/typo-typo');
    await p.getByText('找不到這個模組包').waitFor();
    check(await p.getByLabel('遊戲版本').isEditable(), size + '｜查不到就自己填版本');
    await link('https://www.curseforge.com/minecraft/modpacks/rlcraft');
    await p.getByText('只支援 1.17 以上').waitFor();
    await link('https://www.curseforge.com/minecraft/modpacks/all-the-mods-10/files/all?page=1');
    await found.getByText('All the Mods 10').waitFor();
    check(/1\.21\.1/.test(await found.innerText()) && await p.getByLabel('遊戲版本').count() === 0 | !await p.getByLabel('遊戲版本').first().isVisible(), size + '｜只有一個版本就不用選');
    check(await p.locator('#mem').inputValue() === '8192', size + '｜大型模組包自動給 8 GB');
    await link('https://modrinth.com/modpack/better-adventures-plus-plus?x=1');
    await found.getByText('52 個模組').waitFor();
    check(await p.getByLabel('遊戲版本').inputValue() === '1.21.1' && await p.locator('#mem').inputValue() === '4096', size + '｜貼網址就帶出最新版本和建議記憶體');
    await p.getByLabel('遊戲版本').selectOption('1.20.1');
    await found.getByText('Minecraft 1.20.1，368 個模組').waitFor();
    check(await p.locator('#mem').inputValue() === '8192', size + '｜換版本，建議的記憶體跟著變');
    await p.getByLabel('一起玩的人').fill('Amy_1, Bob');
    await p.locator('#mem').fill('4096');
    // 難度和模式：模組包預設照它自己的；原版沒有這個選項
    const level = p.getByRole('group', { name: '難度' }), style = p.getByRole('group', { name: '遊戲模式' }), own = level.getByLabel('照模組包的');
    check(await own.isChecked() && await style.getByLabel('照模組包的').isChecked(), size + '｜模組包的難度和模式預設不動');
    await p.getByLabel('原版').check();
    check(await own.isHidden() && await level.getByLabel('簡單').isChecked() && await style.getByLabel('生存').isChecked(), size + '｜原版預設簡單、生存');
    await level.getByLabel('普通').check();
    await p.getByLabel('貼模組包連結').check();
    check(await level.getByLabel('普通').isChecked() && await style.getByLabel('照模組包的').isChecked(), size + '｜換來換去，選過的還在');
    await p.getByLabel('地圖種子').fill('Glacier');
    await p.getByRole('button', { name: '開伺服器' }).click();
    check(/EULA/.test(await p.getByRole('alert').innerText()), size + '｜沒勾 EULA 會提醒');
    await p.getByLabel(/EULA/).check();
    await p.getByRole('button', { name: '開伺服器' }).click();
    await p.getByRole('alert').getByText('名字要').waitFor();
    await p.getByLabel('名字').fill(name);
    await p.getByText(name + '.mc.onlte.com').waitFor();
    await look(p, '4 新增');
    await p.getByRole('button', { name: '開伺服器' }).click();
    await p.getByText('安裝中').first().waitFor();
    await look(p, '5 安裝中');
    await p.getByText('運作中').first().waitFor({ timeout: 12000 });
    await p.getByRole('button', { name: '複製', exact: true }).click();
    check(await p.evaluate(() => navigator.clipboard.readText()) === name + '.mc.onlte.com', size + '｜複製到的是網址');
    await p.getByLabel('指令', { exact: true }).fill('list');
    await p.getByRole('button', { name: '送出' }).click();
    await p.locator('.console').getByText('執行 list').waitFor();
    const text = await p.locator('.console').innerText();
    check(text.includes('<img src=x onerror=') && await p.locator('.console img').count() === 0 && await p.title() !== 'XSS', size + '｜紀錄裡的 HTML 只當文字');
    check(!text.includes('\x1b'), size + '｜顏色碼有清掉');
    await look(p, '6 運作中');
    await p.getByRole('button', { name: '重開' }).focus();
    const cpu = () => p.locator('.meter').nth(1).innerText(), before = await cpu();
    await p.waitForTimeout(6000);
    check(await cpu() !== before, size + '｜用量會自己更新');
    check(await p.evaluate(() => document.activeElement.textContent) === '重開', size + '｜更新時不搶走焦點');
    check(await p.getByRole('button', { name: '送出' }).evaluate(e => e.getBoundingClientRect().height) < 50, size + '｜按鈕的字不折行');
    // 排程
    await p.getByRole('tab', { name: '排程' }).click();
    const plan = p.locator('.plans'), addPlan = p.getByRole('button', { name: '加入排程' });
    await plan.getByText('每天 05:00').waitFor();
    check(await plan.locator('li').count() === 1 && /重開/.test(await plan.innerText()), size + '｜模組伺服器先排好清晨重開');
    await p.getByRole('button', { name: '拿掉 每天 05:00 的重開' }).click();
    await plan.getByText('還沒有排程').waitFor();
    check(await p.locator('#t-text').isHidden() && await p.locator('#t-at').inputValue() === '05:00', size + '｜預設是每天清晨重開');
    await addPlan.click();
    await plan.getByText('每天 05:00').waitFor();
    check(/重開/.test(await plan.innerText()) && /下次 (今天|明天) 05:00/.test(await plan.innerText()), size + '｜加了排程，看得到下次什麼時候');
    await addPlan.click();
    await p.getByText('已經有一個一樣的排程了').waitFor();
    await p.locator('.pick label', { hasText: '廣播' }).click();
    await addPlan.click();
    await p.getByText('請寫要廣播的話').waitFor();
    check(await p.locator('.deep .alert:visible').count() === 1, size + '｜沒寫字會說');
    await p.locator('#t-text').fill('<b>十二點了</b>，記得睡覺');
    await p.locator('#t-at').fill('00:00');
    for (const d of '一二三四五') await p.getByLabel('星期' + d).uncheck({ force: true });
    await p.waitForTimeout(5500);
    check(await p.locator('#t-text').inputValue() !== '' && !await p.getByLabel('星期三').isChecked(), size + '｜填到一半不會被更新蓋掉');
    check(await p.locator('.deep .alert:visible').count() === 0, size + '｜開始改，錯誤就收起來');
    await look(p, '44 加排程');
    await addPlan.click();
    await plan.getByText('週末 00:00').waitFor();
    check(await plan.locator('b b').count() === 0 && /<b>十二點了/.test(await plan.innerText()), size + '｜廣播的字只當文字');
    for (const d of '日六') await p.getByLabel('星期' + d).uncheck({ force: true });
    await p.locator('#t-text').fill('嗨');
    await addPlan.click();
    await p.getByText('至少選一天').waitFor();
    await p.getByLabel('星期三').check({ force: true });
    await p.locator('.pick label', { hasText: '下指令' }).click();
    await p.locator('#t-text').fill('time set day');
    await p.locator('#t-at').fill('18:30');
    await addPlan.click();
    await plan.getByText('星期三 18:30').waitFor();
    check(/做好了/.test(await plan.innerText()) && /沒開，跳過/.test(await plan.innerText()), size + '｜看得到上次有沒有做成');
    await look(p, '45 排程');
    await p.getByRole('button', { name: '拿掉 週末 00:00 的廣播' }).click();
    await p.getByText('拿掉了').waitFor();
    check(await plan.locator('li').count() === 2, size + '｜拿掉一個，其他還在');
    await p.getByRole('tab', { name: '設定' }).click();
    check(await p.getByLabel('一起玩的人').inputValue() === 'Amy_1, Bob', size + '｜設定看得到名單');
    await look(p, '7 設定');
    // 遊戲設定：難度和模式馬上生效，人數要重開
    const playBox = p.locator('form', { has: p.getByRole('heading', { name: '遊戲設定' }) }), savePlay = playBox.locator('button');
    check(await savePlay.isDisabled() && await playBox.getByLabel('普通').isChecked() && await playBox.getByLabel('生存').isChecked() && await p.locator('#p-max').inputValue() === '20', size + '｜開服時選的難度有用上；沒動就不能按');
    check(/地圖種子 1772835215/.test(await playBox.innerText()), size + '｜設定看得到開服時填的種子');
    await playBox.getByLabel('困難').check();
    await playBox.getByLabel('創造').check();
    check(await savePlay.innerText() === '儲存設定' && /不用重開/.test(await playBox.innerText()), size + '｜難度和模式不用重開');
    await p.waitForTimeout(5500);
    check(await playBox.getByLabel('困難').isChecked(), size + '｜選到一半不會被更新蓋掉');
    await look(p, '43 遊戲設定');
    await savePlay.click();
    await p.getByText('改好了，已經生效').waitFor();
    check(await playBox.getByLabel('創造').isChecked() && await savePlay.isDisabled(), size + '｜存好後留著新的選擇');
    await p.locator('#p-max').fill('8');
    check(await savePlay.innerText() === '儲存並重開' && /斷線/.test(await playBox.innerText()), size + '｜人數要重開，先說清楚');
    await p.locator('#p-max').fill('20');
    check(await savePlay.isDisabled(), size + '｜改回原樣就不用存');
    await playBox.getByRole('group', { name: '互打' }).getByLabel('不行').check();
    check(await savePlay.innerText() === (await p.locator('.facts').innerText().then(t => /1\.21\.(9|1\d)|\b2[6-9]\./.test(t)) ? '儲存設定' : '儲存並重開'), size + '｜互打要不要重開看遊戲版本');
    await savePlay.click();
    await p.getByText(/改好了，(正在重開|已經生效)/).last().waitFor();
    await p.locator('.hero .state', { hasText: '運作中' }).waitFor({ timeout: 12000 });
    check(await playBox.getByRole('group', { name: '互打' }).getByLabel('不行').isChecked(), size + '｜重開後設定還在');
    await p.route('**/play', r => r.fulfill({ json: { difficulty: 'easy', mode: 'survival', pvp: true, max: 20, hardcore: true, pvp_live: false } }));
    await p.reload();
    await p.getByRole('tab', { name: '設定' }).click();
    await p.getByText('這台是極限模式').waitFor();
    check(await playBox.getByLabel('困難').isDisabled() && await savePlay.isDisabled(), size + '｜極限模式不能改難度');
    await p.unroute('**/play');
    await p.reload();
    await p.getByRole('tab', { name: '設定' }).click();
    // 開好以後改記憶體
    const saveSize = p.locator('form', { has: p.getByRole('heading', { name: '記憶體和 CPU' }) }).locator('button');
    check(await saveSize.isDisabled() && await p.locator('#s-mem').getAttribute('max') === '8192', size + '｜改記憶體最多到額度，沒動就不能按');
    await p.locator('#s-mem').fill('6144');
    await p.waitForTimeout(5500);
    check(await p.locator('#s-mem').inputValue() === '6144', size + '｜拉到一半不會被更新蓋掉');
    await look(p, '31 改記憶體');
    await saveSize.click();
    await p.getByText('改好了，正在重開').waitFor();
    await p.locator('.hero .state', { hasText: '運作中' }).waitFor({ timeout: 12000 });
    check(/\/ 6 GB/.test(await p.locator('.hero .meter').first().innerText()), size + '｜重開後就是新的大小');
    check(await p.getByRole('tab', { name: '檔案' }).count() === 0, size + '｜自己開的也看不到檔案');
    const open1 = await open();
    await open1.goto(base + '/#/status/' + name);
    await open1.getByText('2 個人在玩', { exact: true }).waitFor();
    check(!/Amy_1|Bob|127\.0|\b25565\b/.test(await open1.locator('#page').innerText()), size + '｜狀態頁不寫玩家名字和位址');
    const chart = open1.locator('.chart', { hasText: '幾個人在玩' }), cols = chart.locator('.cols').getByRole('button');
    check(await cols.count() === 24 && await cols.last().evaluate(e => e.firstChild.offsetHeight > 10), size + '｜狀態頁有 24 小時的圖');
    await cols.nth(20).click();
    const said = await chart.locator('.read').innerText();
    await open1.keyboard.press('ArrowLeft');
    check(/點|時/.test(said) && await chart.locator('.read').innerText() !== said, size + '｜圖可以點、可以用方向鍵');
    await open1.locator('.tiles b', { hasText: '12 ms' }).first().waitFor();
    check(/GB/.test(await open1.locator('.chart', { hasText: '傳出是' }).locator('.tiles').innerText()), size + '｜狀態頁有流量');
    check(await open1.locator('.strip .warn, .strip .bad').count() > 0, size + '｜連不上的日子看得出來');
    await look(open1, '16 狀態頁');
    // 遊戲時間、天色、倒數
    const say = async t => { await p.getByRole('tab').first().click(); await p.getByLabel('指令', { exact: true }).fill(t); await p.getByRole('button', { name: '送出' }).click(); await p.waitForTimeout(3300); }; // 公開頁最多舊 3 秒
    const clockAt = async () => { const [h, m] = (await open1.locator('.clock [role=timer]').innerText()).split(':').map(Number); return h * 60 + m; };
    const c0 = await clockAt(); await open1.waitForTimeout(3000);
    const ran = (await clockAt() - c0 + 1440) % 1440;
    check(ran >= 2 && ran <= 6, `${size}｜遊戲時間會走，20 分鐘一天（3 秒走了 ${ran} 分）`);
    const sky = () => open1.locator('.world canvas').first().evaluate(c => { const d = c.getContext('2d').getImageData(0, 0, 1, 1).data; return d[0] + d[1] + d[2]; });
    const night = await sky();
    await say('時間 11500'); await open1.reload(); await open1.locator('.clock').waitFor();
    check(await sky() > night + 150, `${size}｜白天的天空比晚上亮（${night} → ${await sky()}）`);
    await look(open1, '24 白天');
    await say('時間 17900'); await open1.reload(); await open1.locator('.clock').waitFor();
    await look(open1, '25 黃昏');
    await say('沒人'); await open1.reload();
    const left = open1.locator('.now [role=timer]');
    await left.waitFor();
    const a = await left.innerText(); await open1.waitForTimeout(2200); const b = await left.innerText();
    check(/^1[12]:\d\d$/.test(a) && b < a, `${size}｜多久會休眠有在倒數（${a} → ${b}）`);
    await look(open1, '26 快休眠');
    await p.getByRole('tab', { name: '設定' }).click();
    await chart.locator('summary').click();
    await chart.locator('.lines').getByText('個人在玩').first().waitFor();
    await p.getByLabel(/公開狀態頁/).uncheck();
    await p.getByText('狀態頁關掉了').waitFor();
    check(await p.getByRole('link', { name: '看公開狀態頁' }).count() === 0, size + '｜沒公開就不給連結');
    await open1.reload();
    await open1.getByText('找不到這個狀態頁').waitFor();
    await look(open1, '17 沒公開');
    await p.getByLabel(/公開狀態頁/).check();
    await p.getByText('狀態頁公開了').waitFor();
    check(await p.getByLabel('出錯時寄信給我').isChecked(), size + '｜預設出錯會寄信');
    await p.getByLabel('出錯時寄信給我').uncheck();
    await p.getByText('出錯時不會寄信').waitFor();
    await p.reload();
    await p.getByRole('tab', { name: '設定' }).click();
    check(!await p.getByLabel('出錯時寄信給我').isChecked(), size + '｜關掉出錯通知會記住');
    await look(p, '39 出錯通知');
    await p.getByLabel('出錯時寄信給我').check();
    await p.getByText('出錯時會寄信').waitFor();
    await p.getByRole('button', { name: '複製狀態頁連結' }).click();
    check(await p.evaluate(() => navigator.clipboard.readText()) === `${base}/#/status/${name}`, size + '｜複製得到狀態頁連結');
    await open1.close();
    // 世界備份：看得到清單、能馬上備份、還原要先確認
    await p.getByRole('tab', { name: '備份' }).click();
    const saves = p.locator('.access .saves li');
    check(await saves.count() === 4 && /^今天 04:20/.test(await saves.first().innerText()), size + '｜看得到每天的備份');
    await look(p, '27 備份');
    await p.getByRole('button', { name: '現在備份' }).click();
    await p.getByText('備份中').waitFor();
    check(await saves.first().getByRole('button', { name: /^還原/ }).isDisabled(), size + '｜備份中不能還原');
    await p.getByText('手動備份').waitFor({ timeout: 12000 });
    const world = p.waitForEvent('download', { timeout: 15000 });
    await p.getByRole('link', { name: '下載 昨天 04:20' }).click();
    check(new RegExp(`^${name}-world-\\d{8}\\.zip$`).test((await world).suggestedFilename()), size + '｜下載世界的檔名');
    await p.getByRole('button', { name: '還原 昨天 04:20' }).click();
    const ask = p.getByRole('dialog');
    await ask.getByText('正在玩的人會斷線').waitFor();
    await look(p, '28 確認還原');
    await ask.getByRole('button', { name: '還原' }).click();
    await p.locator('.state', { hasText: '還原中' }).waitFor();
    check(await p.getByRole('button', { name: '關機', exact: true }).count() === 0, size + '｜還原中不能關機');
    await look(p, '29 還原中');
    await p.getByText('還原前存的').waitFor({ timeout: 12000 });
    await p.locator('.state', { hasText: '運作中' }).waitFor();
    await p.getByRole('button', { name: '打包整台' }).click();
    await p.getByText('打包中').waitFor();
    await look(p, '18 打包中');
    const got = p.waitForEvent('download', { timeout: 15000 });
    await p.getByRole('link', { name: /下載（1.24 GB）/ }).click({ timeout: 12000 });
    check(new RegExp(`^${name}-\\d{8}\\.zip$`).test((await got).suggestedFilename()), size + '｜下載到的檔名');
    await look(p, '19 可以下載');
    // 模組包鎖在裝好的那一版，有新的自己按才換
    const news = p.locator('.hero .found', { hasText: '模組包有新版 1.1.0' }), ver = p.locator('.access', { hasText: '模組包版本' });
    await news.getByText('這台是 1.0.0').waitFor();
    check(await news.getByRole('link', { name: '看改了什麼' }).getAttribute('href') === 'https://modrinth.com/modpack/better-adventures-plus-plus/version/BAPv0110', size + '｜只推同一個遊戲版本的新版');
    await p.getByRole('tab', { name: '設定' }).click();
    check(/鎖定在 1\.0\.0/.test(await ver.innerText()) && /給 Minecraft 1\.21\.1 的 2\.0\.0/.test(await ver.innerText()) && await ver.getByRole('button').count() === 0, size + '｜設定看得到鎖在哪一版');
    await look(p, '33 有新版');
    await news.getByRole('button', { name: '更新' }).click();
    const sureUp = p.getByRole('dialog');
    await sureUp.getByText('朋友的電腦也要換成 1.1.0').waitFor();
    await look(p, '34 確認更新');
    await sureUp.getByRole('button', { name: '更新' }).click();
    await p.locator('.hero .state', { hasText: '換版本中' }).waitFor();
    check(await p.getByRole('button', { name: '關機', exact: true }).count() === 0, size + '｜換版本時不能關機');
    await look(p, '35 換版本中');
    await p.locator('.hero .state', { hasText: '運作中' }).waitFor({ timeout: 20000 });
    check(await news.count() === 0 && /鎖定在 1\.1\.0/.test(await ver.innerText()), size + '｜更新好就鎖在新的那一版');
    await look(p, '36 更新好了');
    const friend = await open();
    await friend.goto(base + '/#/status/' + name);
    await friend.getByRole('link', { name: 'better-adventures-plus-plus，1.1.0' }).waitFor();
    check(await friend.getByText('你的電腦要裝同一版才進得去').isVisible(), size + '｜狀態頁告訴朋友要裝哪一版');
    await look(friend, '37 朋友看的版本');
    await friend.close();
    await p.getByRole('tab', { name: '備份' }).click();
    check(await p.getByText('更新前存的').count() === 1, size + '｜更新前有存一份世界');
    await p.getByRole('tab', { name: '設定' }).click();
    await ver.getByRole('button', { name: '換回 1.0.0' }).click();
    await p.getByRole('dialog').getByText('那之後蓋的東西都會不見').waitFor();
    await p.getByRole('dialog').getByRole('button', { name: '換回' }).click();
    await p.locator('.hero .state', { hasText: '運作中' }).waitFor({ state: 'detached' });
    await p.locator('.hero .state', { hasText: '運作中' }).waitFor({ timeout: 20000 });
    check(/鎖定在 1\.0\.0/.test(await ver.innerText()) && await ver.getByRole('button').count() === 0, size + '｜換得回原本那一版');
    await p.getByRole('tab', { name: '設定' }).click();
    await p.getByLabel('知道網址的人').check();
    await p.getByLabel(/遊戲裡的管理者/).fill('');
    await p.getByRole('button', { name: '儲存', exact: true }).click();
    await p.getByText('已經生效').waitFor();
    await p.reload();
    await p.getByRole('tab', { name: '設定' }).click();
    check(await p.getByLabel('知道網址的人').isChecked(), size + '｜改成不用名單會記住');
    await p.getByLabel('名單上的人').check();
    await p.getByRole('button', { name: '儲存', exact: true }).click();
    await p.getByRole('alert').getByText('Minecraft ID').waitFor();
    await p.goto(base + '/#/');
    await p.locator('.world', { hasText: name }).waitFor();
    check(await p.getByText(/用了 \d/).count() === 0, size + '｜清單不寫用量');
    await look(p, '8 清單');

    await boss.goto(base + '/#/admin'); await boss.reload();
    const row = boss.locator('.person', { hasText: u });
    await row.locator('summary').click();
    await row.getByLabel('停權的原因').fill('測試停權');
    await look(boss, '9 總覽');
    await row.getByRole('button', { name: '停權' }).click();
    await boss.getByText('停權中').first().waitFor();
    await p.reload();
    await p.getByText('測試停權').waitFor();
    check(await p.getByRole('link', { name: '開一台' }).count() === 0, size + '｜停權後不能開新的');
    const row2 = boss.locator('.person', { hasText: u });
    if (!await row2.locator('details').evaluate(e => e.open)) await row2.locator('summary').click();
    await row2.getByRole('button', { name: '恢復' }).click();
    await boss.getByText('停權中').first().waitFor({ state: 'detached' });

    await p.reload();
    await p.locator('.world', { hasText: name }).getByRole('link').first().click();
    await p.getByRole('button', { name: '開機', exact: true }).click();
    await p.getByText('運作中').first().waitFor({ timeout: 12000 });
    await p.getByLabel('指令', { exact: true }).fill('休眠');
    await p.getByRole('button', { name: '送出' }).click();
    await p.getByText('20 分鐘沒人在線').waitFor();
    check(await p.locator('.hero .state').innerText() === '休眠中', size + '｜自動關機的標休眠中');
    await look(p, '22 休眠中');
    const nap = await open();
    await nap.goto(base + '/#/status/' + name);
    await nap.locator('.state', { hasText: '休眠中' }).waitFor();
    await look(nap, '23 狀態頁休眠中');
    check(await p.getByRole('button', { name: '關機', exact: true }).count() === 1, size + '｜休眠時也能真的關機');
    await p.getByRole('button', { name: '開機', exact: true }).click();
    await nap.locator('.state', { hasText: '啟動中' }).waitFor({ timeout: 7000 });
    check(/^0:0\d$|快好了/.test(await nap.locator('.now [role=timer]').innerText()), size + '｜叫醒後倒數多久能玩');
    await nap.close();
    await p.getByText('運作中').first().waitFor({ timeout: 12000 });
    await p.getByRole('button', { name: '關機', exact: true }).click();
    await p.getByText('已關機').first().waitFor();
    await look(p, '10 已關機');
    await p.getByRole('tab', { name: '設定' }).click();
    await p.locator('#s-cpu').fill('1');
    await p.getByRole('button', { name: '儲存大小' }).click();
    await p.getByText('改好了，下次開機生效').waitFor();
    check(await p.locator('.hero .state').innerText() === '已關機', size + '｜關著改大小不會自己開起來');
    await p.getByRole('button', { name: '刪除這台' }).click();
    const del = p.getByRole('dialog');
    check(await del.getByRole('button', { name: '刪除' }).isDisabled(), size + '｜名字沒打對不能刪');
    await del.getByRole('textbox').fill(name);
    await del.getByRole('button', { name: '刪除' }).click();
    await p.getByText('還沒有伺服器').waitFor();
    check(true, size + '｜刪除後回到清單');
    const bin = p.locator('.trash');
    check(/還留 7 天/.test(await bin.innerText()), size + '｜垃圾桶寫還留幾天');
    await look(p, '40 垃圾桶');
    const again = u + '-two', other = await open('boss'); // 名字被別人拿走
    const made = await other.evaluate(async n => (await fetch('/api/servers', { method: 'POST', body: JSON.stringify({ name: n, kind: 'vanilla', version: '1.21.1', pack: '', mem_mb: 1024, disk_gb: 5, cpu: .5, players: [], open: true, eula: true }) })).json(), name);
    await bin.getByRole('button', { name: '還原 ' + name }).click();
    const back = p.getByRole('dialog');
    check(/跟以前一樣/.test(await back.innerText()), size + '｜還原：不改名字網址不變');
    await back.getByRole('button', { name: '還原' }).click();
    await back.getByText('這個名字有人用了').waitFor();
    await back.getByLabel('名字').fill(again);
    check((await back.innerText()).includes(again + '.mc.onlte.com'), size + '｜還原：換名字會寫新網址');
    check(await back.getByRole('alert').isHidden(), size + '｜還原：重打名字後，舊的錯誤訊息收起來');
    await look(p, '41 還原');
    await back.getByRole('button', { name: '還原' }).click();
    await p.getByText('還原好了').waitFor();
    await p.locator('.hero').getByText('已關機').waitFor();
    check((await p.locator('.addr').innerText()).includes(again) && await p.locator('.hero').getByRole('button', { name: '開機' }).count() > 0, size + '｜還原後是新名字、關機，可以開機');
    await other.evaluate(([id, n]) => fetch(`/api/servers/${id}/delete`, { method: 'POST', body: JSON.stringify({ name: n }) }), [made.id, name]);
    await other.goto(base + '/#/admin');
    await other.locator('.trash').waitFor();
    check(/boss/.test(await other.locator('.trash').innerText()), size + '｜管理頁的垃圾桶寫是誰的');
    await look(other, '42 管理頁垃圾桶');
    await other.context().close();
    await p.evaluate(([id, n]) => fetch(`/api/servers/${id}/delete`, { method: 'POST', body: JSON.stringify({ name: n }) }), [p.url().split('/').pop(), again]);
    await p.goto(base + '/#/');
    await p.getByText('還沒有伺服器').waitFor();

    // 免申請額度關掉：新來的人要先申請
    const freeForm = boss.locator('form', { hasText: '不用申請就能開' });
    const setFree = async (on, said) => {
      await boss.goto(base + '/#/admin'); await boss.reload();
      await boss.getByLabel('不用申請就能開').setChecked(on);
      await freeForm.getByRole('button', { name: '儲存' }).click();
      await boss.getByText(said).waitFor();
    };
    await setFree(false, '每個人都要先申請');
    const fresh = await open(u + '-new');
    await fresh.getByRole('heading', { name: '申請開伺服器' }).waitFor();
    await look(fresh, '15 要先申請');
    await setFree(true, '馬上生效');
    await fresh.reload();
    await fresh.getByText('還能再開').waitFor();
    check(true, size + '｜免申請額度開關馬上有用');

    // 管理員：不受額度限制，可以一直開
    for (const i of [1, 2]) {
      await boss.goto(base + '/#/new');
      await boss.getByLabel('原版').check();
      check(await boss.locator('#pack').isHidden(), size + '｜選原版就不用貼連結');
      await boss.getByLabel('遊戲版本').fill('1.21.1');
      await boss.getByLabel('名字').fill(`boss-${u}-${i}`);
      await boss.getByLabel('一起玩的人').fill('Boss_1');
      check(await boss.locator('#mem').getAttribute('max') === '12288', size + '｜管理員的滑桿到主機上限');
      check(await boss.locator('#mem').inputValue() === '4096', size + '｜原版預設 4 GB');
      if (i === 1) await look(boss, '12 管理員開服');
      await boss.locator('#mem').fill('2048');
      await boss.getByLabel(/EULA/).check();
      await boss.getByRole('button', { name: '開伺服器' }).click();
      await boss.getByText('安裝中').first().waitFor();
    }
    check(await boss.locator('.tabs').evaluate(e => e.scrollWidth <= e.clientWidth && document.documentElement.scrollWidth <= innerWidth && [...e.children].every(b => b.offsetHeight < 60)), size + '｜管理員的五個分頁放得下');
    await boss.getByRole('tab', { name: '檔案' }).click();
    await boss.locator('#upload').setInputFiles([{ name: 'journeymap-1.20.1-5.9.18-forge.jar', mimeType: 'application/java-archive', buffer: Buffer.alloc(2400000) }, { name: 'jei.jar', mimeType: 'application/java-archive', buffer: Buffer.alloc(3000) }]);
    await boss.getByText('傳好了 2 個檔案').waitFor();
    await look(boss, '20 檔案');
    await boss.getByRole('button', { name: '刪除 jei.jar' }).click();
    await look(boss, '21 確認刪除檔案');
    await boss.getByRole('dialog').getByRole('button', { name: '刪除' }).click();
    await boss.getByText('刪除了 jei.jar').waitFor();
    check(await boss.locator('.files .lines > div').count() === 1, size + '｜管理員能增減模組');
    await boss.getByRole('button', { name: '最上層' }).click();
    await boss.getByText('server.properties', { exact: true }).waitFor();
    await boss.goto(base + '/#/');
    await boss.locator('.world').nth(1).waitFor();
    check(await boss.getByRole('link', { name: '開一台' }).count() > 0 && await boss.locator('.world').count() >= 2, size + '｜管理員開了兩台還能再開');
    await look(boss, '13 管理員清單');

    // 模組包自動處理過
    await boss.goto(base + '/#/new');
    await boss.locator('#pack').fill('https://modrinth.com/modpack/zombie-invade-100-days');
    await boss.locator('.found').getByText('146 個模組').waitFor();
    await boss.getByLabel('名字').fill('fix-' + u);
    await boss.getByLabel('一起玩的人').fill('Boss_1');
    await boss.locator('#mem').fill('2048');
    await boss.getByLabel(/EULA/).check();
    await boss.getByRole('button', { name: '開伺服器' }).click();
    const fixed = boss.getByText('自動處理了 6 個模組，你不用做什麼');
    await fixed.click();
    check(await boss.getByText('CIT Resewn').isVisible() && await boss.getByText('athena').isVisible() && await boss.getByText('NetherPortalFix').isVisible() && await boss.getByText('Particle Effects').isVisible() && await boss.getByText('Better Combat').isVisible(), size + '｜看得到自動拿掉和補回的模組');
    await boss.waitForTimeout(6000);
    check(await boss.getByText('CIT Resewn').isVisible(), size + '｜打開後不會自己收起來');
    await look(boss, '30 自動處理');
    // 新版開不起來：旁邊就有換回
    await boss.locator('.hero .found', { hasText: '模組包有新版 4.2' }).getByRole('button', { name: '更新' }).click();
    await boss.getByRole('dialog').getByRole('button', { name: '更新' }).click();
    const broke = boss.locator('.hero .found', { hasText: '更新後開不起來' });
    await broke.waitFor({ timeout: 20000 });
    await look(boss, '38 更新後開不起來');
    await broke.getByRole('button', { name: '換回 4.1' }).click();
    await boss.getByRole('dialog').getByRole('button', { name: '換回' }).click();
    await boss.locator('.hero .state', { hasText: '運作中' }).waitFor({ timeout: 20000 });
    check(await broke.count() === 0, size + '｜開不起來時換回就好了');

    // 記憶體不夠：一鍵加大再開
    await p.goto(base + '/#/new');
    await p.getByLabel('原版').check();
    await p.getByLabel('名字').fill('oom-' + u);
    await p.getByLabel('遊戲版本').fill('1.21.1');
    await p.getByLabel('一起玩的人').fill('Amy_1');
    await p.locator('#mem').fill('2048');
    await p.getByLabel(/EULA/).check();
    await p.getByRole('button', { name: '開伺服器' }).click();
    const bigger = p.getByRole('button', { name: '加到 4 GB 再開' });
    await bigger.waitFor({ timeout: 12000 });
    check(await p.getByRole('button', { name: '照樣開機' }).count() === 1, size + '｜也可以照樣開');
    await look(p, '32 記憶體不夠');
    await bigger.click();
    await p.locator('.hero .state', { hasText: '運作中' }).waitFor({ timeout: 15000 });
    check(await bigger.count() === 0, size + '｜按一下加大就開起來');
    await p.evaluate(async name => fetch(`/api/servers/${location.hash.split('/').pop()}/delete`, { method: 'POST', body: JSON.stringify({ name }) }), 'oom-' + u); // 讓出額度

    // 失敗的樣子
    await p.goto(base + '/#/new');
    await p.getByLabel('原版').check();
    await p.getByLabel('名字').fill('bad-' + u);
    await p.getByLabel('遊戲版本').fill('1.20.99');
    await p.getByLabel('一起玩的人').fill('Amy_1');
    await p.getByLabel(/EULA/).check();
    await p.getByRole('button', { name: '開伺服器' }).click();
    await p.getByText('沒有這個遊戲版本').waitFor({ timeout: 12000 });
    await look(p, '11 出錯');
    check(!errors.filter(e => !/status of 4\d\d/.test(e)).length, size + '｜沒有 console 錯誤 ' + errors.filter(e => !/status of 4\d\d/.test(e)));
  }
  await browser.close();
  console.log(failed ? `${failed} 項沒過` : '全部通過');
  process.exit(failed ? 1 : 0);
})().catch(e => { console.log('FAIL  ' + e.message.split('\n').slice(0, 6).join('\n')); process.exit(1); });
