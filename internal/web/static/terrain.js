// 每台伺服器一片自己的地形：由編號決定，永遠長一樣。
// 天色就是狀態：運作中是白天、關機是晚上、安裝中還沒蓋完、出錯冒岩漿。
const B = 8, SCALE = 3; // 一個方塊 8×8 點，畫面放大 3 倍
const STONE = '#343c42'; // 跟 style.css 的 --stone 一樣，地層才接得起來

function random(seed) {
  let h = 2166136261;
  for (const c of seed) h = Math.imul(h ^ c.charCodeAt(0), 16777619);
  return () => {
    h = Math.imul(h ^ (h >>> 15), 2246822507); h = Math.imul(h ^ (h >>> 13), 3266489909); h ^= h >>> 16;
    return (h >>> 0) / 4294967296;
  };
}

const SKY = {
  day: ['#7db9de', '#9cc9e6', '#bcdcee', '#d8ebf4'], night: ['#141d33', '#1b2742', '#243352', '#2f4163'],
  dawn: ['#6f86b0', '#a99bb5', '#dcae9f', '#f1cd9f'], red: ['#2a1a20', '#3d2023', '#592a22', '#7d3a22'], fog: ['#8d989e', '#9aa4a9', '#a8b1b5', '#b5bdc0'],
};
const LOOK = { running: 'day', stopped: 'night', stopping: 'dawn', installing: 'dawn', starting: 'dawn', error: 'red', suspended: 'fog', unknown: 'fog' };
const T = {
  dirt: ['#7a5537', '#6e4b31', '#86613f'], stone: ['#6f787e', '#656e74', '#7a8389'], deep: [STONE, STONE, '#3b444a'],
  log: ['#5e4528', '#523b21', '#6b5031'], leaf: ['#4a7d2c', '#3f6e25', '#568c35'], plank: ['#b08650', '#a47a46', '#bc925b'],
  roof: ['#8c4530', '#7f3d2a', '#984e37'], water: ['#3d74b8', '#376bac', '#447dc2'], lava: ['#f08a2c', '#e2701f', '#ffb347'],
};

const COLS = 40, ROWS = 11; // 整片世界；畫面只看得到其中一段，所以大小不同的畫面看到的是同一個地方

export function draw(canvas, seed, state, built = 1) {
  const cols = Math.min(COLS, Math.ceil((canvas.clientWidth || 360) / SCALE / B)), rows = Math.min(ROWS, Math.ceil((canvas.clientHeight || 168) / SCALE / B));
  const look = LOOK[state] || 'fog', night = look === 'night' || look === 'red';
  canvas.width = cols * B; canvas.height = rows * B;
  const view = canvas.getContext('2d');
  sky(view, random(seed + '/sky'), look, cols, rows);
  const world = document.createElement('canvas');
  world.width = COLS * B; world.height = ROWS * B;
  const hut = ground(world.getContext('2d'), random(seed), state, look, night, cols, built);
  view.drawImage(world, -left(hut, cols) * B, (rows - ROWS) * B);
  if (night) { view.fillStyle = look === 'red' ? 'rgb(40 8 4 / .3)' : 'rgb(12 20 44 / .42)'; view.fillRect(0, 0, cols * B, (rows - 1) * B); }
}

// 看得到的那一段從哪一格開始：房子放在偏左的地方
const left = (hut, cols) => Math.max(0, Math.min(COLS - cols, hut - Math.round(cols * .3)));

function sky(g, r, look, cols, rows) {
  const px = (x, y, w, h, c) => { g.fillStyle = c; g.fillRect(x, y, w, h); };
  SKY[look].forEach((c, i) => px(0, i * rows * B / 5 | 0, cols * B, rows * B, c));
  const orb = (cols * (.68 + r() * .2) | 0) * B;
  if (look === 'day') px(orb, 5, 11, 11, '#fff3c4');
  if (look === 'night') { px(orb, 5, 9, 9, '#dfe6ee'); px(orb + 2, 7, 2, 2, '#bcc7d3'); px(orb + 5, 10, 2, 2, '#bcc7d3'); }
  if (look === 'red') return;
  for (let i = 0; i < cols; i++) {
    const x = r() * cols * B | 0, y = r() * rows * B * .4 | 0, w = 12 + (r() * 14 | 0);
    if (look === 'night') px(x, y, 1, 1, '#c9d6e4');
    else if (i % 7 === 2) { px(x, y + 3, w, 4, 'rgb(255 255 255 / .55)'); px(x + 4, y, w - 9, 4, 'rgb(255 255 255 / .55)'); }
  }
}

function ground(g, r, state, look, night, cols, built) {
  const px = (x, y, w, h, c) => { g.fillStyle = c; g.fillRect(x, y, w, h); };
  const block = (cx, cy, kind) => {
    const t = T[kind];
    px(cx * B, cy * B, B, B, t[0]);
    for (let i = 0; i < 9; i++) px(cx * B + (r() * 7 | 0), cy * B + (r() * 8 | 0), 1 + (r() * 2 | 0), 1, t[1 + (r() * 2 | 0)]);
  };
  const a = r() * 6, b = r() * 6, sea = ROWS - 3, top = [];
  for (let x = 0; x < COLS; x++) top[x] = Math.max(ROWS - 5, Math.min(ROWS - 2, Math.round(ROWS - 3.2 + Math.sin(x * .33 + a) * 1.1 + Math.sin(x * .13 + b) * .9)));
  const hut = 9 + (r() * 14 | 0);
  for (let x = hut; x < hut + 4; x++) top[x] = Math.min(top[hut], sea);
  const done = left(hut, cols) + Math.ceil(cols * built);
  for (let x = 0; x < COLS; x++) for (let y = Math.min(top[x], sea); y < ROWS; y++) {
    const h = top[x];
    if (x >= done) { // 還沒蓋到的地方只有虛線
      g.fillStyle = 'rgb(255 255 255 / .38)';
      for (let i = 0; i < B; i += 3) { g.fillRect(x * B + i, y * B, 2, 1); g.fillRect(x * B, y * B + i, 1, 2); }
      continue;
    }
    if (y < h) { block(x, y, look === 'red' ? 'lava' : 'water'); continue; }
    block(x, y, y === ROWS - 1 ? 'deep' : y - h < 2 ? 'dirt' : 'stone');
    if (y === h && h <= sea) {
      px(x * B, y * B, B, 2, '#6aa644');
      for (let i = 0; i < B; i++) px(x * B + i, y * B + 2, 1, r() * 3 | 0, '#5b9439');
    } else if (y > h && y < ROWS - 1 && r() < .16) {
      const ore = ['#e8c14a', '#6fd3d8', '#d9774b', '#2d3338'][r() * 4 | 0];
      for (const [i, j] of [[1, 2], [4, 1], [5, 5], [2, 5]]) px(x * B + i, y * B + j, 2, 1, ore);
    }
  }
  const trees = random(a + '/' + b); // 另一組亂數，蓋到一半和蓋完的樹才會在同一個地方
  for (let x = 1; x < COLS - 1; x++) {
    if (trees() < .2 && top[x] <= sea && (x < hut - 2 || x > hut + 5)) {
      if (x < done - 1) {
        block(x, top[x] - 1, 'log');
        for (const [i, j] of [[-1, 2], [0, 2], [1, 2], [0, 3]]) block(x + i, top[x] - j, 'leaf');
      }
      x += 3;
    }
  }
  if (hut + 4 <= done) { // 有人在家，窗戶才會亮
    const floor = top[hut];
    for (let x = 0; x < 3; x++) block(hut + x, floor - 1, 'plank');
    for (let i = 0; i < 4; i++) px(hut * B - 2 + i * 3, floor * B - B - 2 - i * 2, 28 - i * 6, 2, T.roof[i % 3]);
    px(hut * B + 4, floor * B - 6, 4, 6, '#5e4528');
    px(hut * B + 13, floor * B - 6, 6, 4, state === 'running' ? '#ffe08a' : night ? '#20262b' : '#8fa6b3');
  }
  return hut;
}
