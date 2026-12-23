# on4g-mc：自助開 Minecraft 模組伺服器

`mc.onlte.com`。用 onlte SSO 登入後，貼模組包連結（Modrinth、CurseForge）或選原版，就能開自己的伺服器，每台有自己的網址 `<名字>.mc.onlte.com`。

每個人的額度看**全部伺服器加起來**的記憶體、CPU、硬碟，不數台數：

- **免申請額度**：能登入的人都有（預設 6 GB、2 核、10 GB），沒超過就能一直開。在 `/#/admin` 改大小或關掉；關掉後每個人都要先申請。
- **申請更多**：超過才申請，管理員核准時給額度，之後點使用者調整。審核中和被退回都照樣能用原本的。實際額度是核准的和免申請的，每一項取大的（`store.Allowed`）。
- 管理員自己沒有額度，只受主機大小限制。

其他功能：

- **誰可以進來**：開服時和「設定」分頁都能選「名單上的人」或「知道網址的人」。開著的時候改會馬上生效，下次開機時容器會照新設定重建（世界在硬碟裡，不受影響）。
- **狀態頁**：`/#/status/<名字>` 不用登入，顯示有沒有開、幾個人在玩、最近 24 小時和 30 天。主人可以關掉。不寫玩家名字、擁有者、原因和紀錄。`mcagent` 每 30 秒像遊戲的多人清單一樣問一次（`internal/mcping`），`mcweb` 每 5 分鐘存一格、留 31 天。
- **連線測試和流量**：每 5 分鐘照玩家的路（經過 `mc-router`、用網址）連一次，隔 5 秒再試一次還是不行才算連不上；關機的時候不測。流量是容器網路的總量。
- **自動休眠**：20 分鐘沒人在線就自動關機、讓出記憶體，頁面和狀態頁標「休眠中」，主人按開機就能再玩。人數問不到或正在打包時不關（`MC_IDLE_MINUTES`，0 是不休眠）。
- **打包下載**：「設定」分頁把整台壓成一個 zip（世界、模組、設定，還有「怎麼開.txt」）。開著也能打包：先停止寫入並存檔，打包完恢復。一次只打包一台，檔案留 24 小時，可以接著下載。不含遠端控制的密碼和 CurseForge 金鑰。
- **檔案**：看資料夾、上傳、刪除（增減模組）。**只有管理員能用，伺服器主人自己也不行**：能放模組就等於能在容器裡跑任何程式。API 都在 `/api/admin/files/` 底下。一個檔案最多 100 MB（Cloudflare 的上限）。

設計和計畫在 on4g-infra 的 `docs/superpowers/`。目前是第一階段；自動備份（第二階段）和腳本排程（第三階段）還沒做。

## 組成

| 程式 | 權限 | 做什麼 |
|---|---|---|
| `mcweb` | 帳號 `onmc`，沒有 Docker 權限 | 網頁和 API（:8013，只收路由器和本機） |
| `mcagent` | root | 唯一能操作 Docker，只在 `/run/on4g-mc/agent.sock` 上聽，只會做固定幾件事 |
| `mc-router` | 臨時帳號，沒有 Docker 權限 | :25570，依玩家輸入的網址分到各台 |
| `mailer.py` | 臨時帳號 | 寄 outbox 裡的信。寄信密碼只有它看得到 |
| `firewall.sh` | root，開機跑一次 | 遊戲容器碰不到主機、內網、別台伺服器，也不能寄信。它失敗時 `mcagent` 不會啟動 |

每台伺服器是一個 `itzg/minecraft-server` 容器：非 root（9500）、沒有任何特權、固定的記憶體／CPU／硬碟（各自的 ext4 映像檔）。除了 `/data` 和 `/tmp`（算進自己的記憶體）都不能寫。失敗時由 `mcagent` 自動再試兩次；主機重開後不會自己開，要使用者按開機。

資料在 `/var/lib/on4g-mc`：`web/`（資料庫）、`agent/data`（各台檔案）、`agent/trash`（刪除後留 7 天）、`backup/`（每次部署前的資料庫）。

## 設定

`/etc/on4g-mc.env` 要有 `MC_POOL_MB=數字`：全部遊戲伺服器加起來最多用多少記憶體，沒設就不會啟動。還要有 `MC_PUBLIC_IP=家裡的固定 IP`：防火牆用它擋住「從容器連自己家的公開 IP、繞回路由器內網那一側」。寄信共用 `/etc/on4g-health.env`。

## 部署

```bash
./deploy.sh
```

會先跑測試再裝到 NUC。遊戲伺服器不會重開，但玩家會斷線一次。

## 測試

| 指令 | 測什麼 | 哪裡跑 |
|---|---|---|
| `go test ./...` | 權限、額度、狀態、API | 都可以 |
| `python3 tests/mailer_test.py` | 寄信 | 都可以 |
| `node tests/ui.js 手機`、`node tests/ui.js 電腦` | 畫面（自己開示範站，不用 Docker） | 有 Playwright 的地方 |
| `go test -tags live ./internal/dock ./internal/disk` | 真的容器和硬碟上限 | 測試機，root |
| `python3 tests/e2e.py` | 從申請到三台同時連線 | 測試機，root |
| `python3 tests/e2e.py packs` | 真的模組包：Modrinth、CurseForge（All the Mods 9），約 9 分鐘、要 11 GB 記憶體。機器要空著，同時跑別的測試會讓它誤報 | 測試機，root |
| `tests/isolation.sh` | 容器碰不到不該碰的 | 測試機和 NUC，root |

Claude 雲端容器要先跑 `tests/cloud-image.sh java8 java17 java21 java25`（只有那裡需要）。

## 改東西的時候

- 改了 `internal/web/static` 裡的字，要重跑 `python3 tools/font.py <Cubic_11.ttf>`，不然標題會缺字（畫面測試會抓到）。
- 錯誤訊息：要給使用者看的用 `spec.Say`；其他錯誤只會寫進紀錄，網頁顯示通用說明。
- 像素字型是 [俐方體11號](https://github.com/ACh-K/Cubic-11)，授權在 `internal/web/static/pixel-font-license.txt`。
