# 自助開 Minecraft 模組伺服器

貼上模組包連結（Modrinth、CurseForge）或選原版，就能開自己的 Minecraft 伺服器，每台有自己的網址。給一台家用主機、一群朋友用的。

線上版：**[mc.onlte.com](https://mc.onlte.com)**（開伺服器要登入）

<img src="docs/img/fixed.webp" width="100%" alt="伺服器頁：運作中，下面列出自動處理了哪些模組">

## 特色

- **模組包裝不起來會自己修**：伺服器在開機途中當掉時，讀紀錄找出是哪個模組，拿掉只能裝在玩家電腦的、補回漏裝的，再開一次，並列出動了哪些。
- **沒人玩就休眠，朋友按加入就叫醒**：20 分鐘沒人在線自動關機，把記憶體讓給別台。
- **每天備份世界**，主人自己就能還原；刪掉的伺服器在垃圾桶留 7 天。
- **模組包鎖在裝好的那一版**，要更新時自己按，更新前先存世界，不行可以換回來。
- **額度看記憶體、CPU、硬碟的總量**，不數台數。超過才需要管理員核准。
- 每天固定重開、廣播、下指令的排程，還有不用登入的狀態頁。

## 安全設計

- 每台伺服器是一個 Docker 容器：不是 root、沒有特權、記憶體／CPU／硬碟都有上限，碰不到主機、內網和別台。
- 網頁程式沒有 Docker 權限，只能請另一支程式 `mcagent` 做固定幾件事。
- 只有管理員能放檔案進伺服器：能放模組就等於能在容器裡跑任何程式。

隔離有測試：`tests/isolation.sh`。

## 在自己電腦上看看

需要 Go 1.27 以上。示範站用假資料，不用 Docker，也不會真的開伺服器：

```bash
go run ./tests/demo 127.0.0.1:8013
```

打開 <http://127.0.0.1:8013>，在瀏覽器主控台打 `document.cookie = "on4g_sso=amy"` 再重新整理，就是登入的樣子。

真的要架，需要一台有 Docker 的 Linux、一個能設定 DNS 的網域，以及你自己的登入系統（伺服器拿訪客的 `on4g_sso` cookie 去問 `SSO_ME_URL`）。`deploy/` 是我自己主機的安裝檔，網域 `mc.onlte.com` 也寫在程式裡，都要改成你的，不是一鍵安裝。

## 測試

```bash
go test ./...
node tests/ui.js 手機      # 畫面，需要 Playwright
node tests/ui.js 電腦
```

其他測試、每個功能的細節和檔案分工：[`docs/development.md`](docs/development.md)

## 授權

[MIT](LICENSE)。像素字型是[俐方體11號](https://github.com/ACh-K/Cubic-11)，授權全文在 `internal/web/static/pixel-font-license.txt`。

這不是 Minecraft 官方產品，跟 Mojang、Microsoft 沒有關係。
