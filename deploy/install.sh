#!/usr/bin/env bash
# 在 NUC 上用 root 跑（平常由 ../deploy.sh 呼叫）。可以重複執行。
# 只動 on4g-mc* 的東西；不碰 mc.service、Mailu、其他網站和既有的防火牆規則。
set -euo pipefail
cd "$(dirname "$0")/.."
stop() { echo "停下來：$*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || stop "要用 root 跑"
for f in mcweb mcagent; do [ -x bin/$f ] || stop "少了 bin/$f，先編譯"; done
grep -qE '^MC_POOL_MB=[0-9]+$' /etc/on4g-mc.env 2>/dev/null || stop "/etc/on4g-mc.env 要有一行 MC_POOL_MB=數字（全部遊戲伺服器最多用幾 MB 記憶體）"
grep -qE '^MC_PUBLIC_IP=[0-9.]+$' /etc/on4g-mc.env || stop "/etc/on4g-mc.env 要有一行 MC_PUBLIC_IP=家裡的固定 IP（防火牆要擋）"
[ -r /etc/on4g-health.env ] || stop "找不到 /etc/on4g-health.env（寄信設定）"
owner=$(getent passwd 9500 | cut -d: -f1 || true); [ -z "$owner" ] || stop "編號 9500 已經是帳號 $owner，會跟遊戲容器混在一起"
if ip -4 route | grep -v 'dev br-mc' | grep -q '^10\.231\.0\.'; then stop "網段 10.231.0.0/24 已經有人用"; fi
iptables -S DOCKER-USER >/dev/null 2>&1 || stop "沒有 DOCKER-USER 鏈，Docker 可能改用別的防火牆，firewall.sh 要先改"
for s in on4g-mcweb:8013 on4g-mc-router:25570; do
  systemctl is-active -q ${s%:*} || ! ss -Hltn "sport = :${s#*:}" | grep -q . || stop "port ${s#*:} 已經有人用"
done

O=/opt/on4g-mc V=/var/lib/on4g-mc
id onmc >/dev/null 2>&1 || useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin onmc
install -d -m 755 $O $V $V/routes
install -d -m 700 -o onmc -g onmc $V/web
install -d -m 770 -o onmc -g onmc $V/outbox # 裡面的東西 onmc 都能換掉，root 不要再往下碰
install -d -m 700 $V/backup
[ -e $V/routes/routes.json ] || echo '{"mappings":{}}' > $V/routes/routes.json

if [ -e $V/web/mc.sqlite ]; then
  # 用 onmc 的身分讀：web/ 裡的檔案是它的，root 不直接開
  b=$V/backup/mc-$(date +%Y%m%d-%H%M%S).sqlite
  (cd / && setpriv --reuid=onmc --regid=onmc --clear-groups python3 -I -c 'import sqlite3,sys
m = sqlite3.connect(":memory:"); sqlite3.connect(sys.argv[1]).backup(m); sys.stdout.buffer.write(m.serialize())' $V/web/mc.sqlite) > "$b"
  ls -1t $V/backup/mc-*.sqlite | tail -n +21 | xargs -r rm --
fi

VER=1.58.1 SUM=184fecedcf7390c09621af6189ce50db1b15d87afd2b64a087f361e44d3c289d
if [ "$(cat $O/mc-router.version 2>/dev/null)" != $VER ]; then
  t=$(mktemp -d)
  curl -fsSL -o "$t/r.tgz" https://github.com/itzg/mc-router/releases/download/v$VER/mc-router_${VER}_linux_amd64.tar.gz
  echo "$SUM  $t/r.tgz" | sha256sum -c --quiet
  tar xzf "$t/r.tgz" -C "$t" mc-router
  install -m 755 "$t/mc-router" $O/mc-router.new && mv $O/mc-router.new $O/mc-router
  echo $VER > $O/mc-router.version
  rm -r "$t"
fi
for f in bin/mcweb bin/mcagent deploy/firewall.sh deploy/mailer.py; do
  install -m 755 $f "$O/$(basename $f).new" && mv "$O/$(basename $f).new" "$O/$(basename $f)" # 直接蓋掉執行中的檔會失敗
done
install -m 644 deploy/*.service deploy/*.timer /etc/systemd/system/

for j in java8 java17 java21 java25; do # 先抓好，第一個人開服才不用等
  i=itzg/minecraft-server:2026.12.1-$j
  docker image inspect $i >/dev/null 2>&1 || docker pull -q $i
done

systemctl daemon-reload
systemctl enable -q on4g-mc-firewall on4g-mcagent on4g-mcweb on4g-mc-router on4g-mc-mail.timer
# 一次講完：防火牆重啟會連帶重啟 mcagent，分兩次下會讓它剛開就又被關。遊戲容器不受影響；mc-router 重啟會讓玩家斷線一次
systemctl restart on4g-mc-firewall on4g-mc-router on4g-mcagent on4g-mcweb
systemctl restart on4g-mc-mail.timer
sleep 5
systemctl reload on4g-mc-router # 保險：啟動途中的重讀可能被略過
for s in on4g-mc-firewall on4g-mcagent on4g-mcweb on4g-mc-router on4g-mc-mail.timer; do
  st=$(systemctl is-active $s || true); echo "$s $st"
  [ "$st" = active ] || stop "$s 沒有起來，看 journalctl -u $s"
done
[ -S /run/on4g-mc/agent.sock ] || stop "mcagent 還沒準備好，看 journalctl -u on4g-mcagent"
[ "$(curl -s -m 5 http://192.168.8.200:8013/healthz)" = ok ] || stop "網頁沒有回應，看 journalctl -u on4g-mcweb"
echo 裝好了
