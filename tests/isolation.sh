#!/usr/bin/env bash
# 隔離測試：伺服器容器碰不到不該碰的東西。要用 root 跑，約 30 秒，跑完會自己清乾淨。
# 用法：tests/isolation.sh   （mcnet 要先存在，也就是 mcagent 啟動過；/etc/on4g-mc.env 要有 MC_PUBLIC_IP）
set -u
IMG=itzg/minecraft-server:2026.12.1-java21
NS=on4giso FAKE=198.51.100.2 PRIV=10.231.255.2 fail=0 pids=()
PUB=$(sed -n "s/^MC_PUBLIC_IP=//p" /etc/on4g-mc.env)
[ -n "$PUB" ] || { echo "FAIL  /etc/on4g-mc.env 沒有 MC_PUBLIC_IP"; exit 1; }
for c in ip docker nsenter curl python3; do command -v $c >/dev/null || { echo "FAIL  缺少指令 $c"; exit 1; }; done
work=$(mktemp -d)
clean() {
  docker rm -fv on4giso-a on4giso-b on4giso-m >/dev/null 2>&1
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null; done
  ip netns del $NS 2>/dev/null
  ip link del on4giso0 2>/dev/null
  rm -rf "$work"
}
trap clean EXIT
ok() { if "${@:2}"; then echo "ok    $1"; else echo "FAIL  $1"; fail=1; fi; }
no() { if "${@:2}"; then echo "FAIL  $1"; fail=1; else echo "ok    $1"; fi; }
# 照 mcagent 開容器的限制開
box() { docker run -d --name "$1" --network mcnet --user 9500:9500 --cap-drop ALL --security-opt no-new-privileges \
  --read-only --tmpfs /tmp:rw,exec,nosuid,nodev,size=1g,mode=1777 \
  --dns 1.1.1.1 --dns 8.8.8.8 "${@:2}" >/dev/null || { echo "FAIL  開不了測試容器"; exit 1; }; }
from() { docker exec on4giso-a timeout 4 bash -c "exec 3<>/dev/tcp/$1/$2" 2>/dev/null; }
listen() { "${@:3}" python3 -c '
import socket,sys,time
for p in sys.argv[2].split(","):
    s=socket.socket(socket.AF_INET6 if ":" in sys.argv[1] else socket.AF_INET); s.setsockopt(1,2,1); s.bind((sys.argv[1],int(p))); s.listen(50); globals()["s"+p]=s
time.sleep(600)' "$1" "$2" & pids+=($!); }

box on4giso-a --entrypoint sleep $IMG 600
box on4giso-b --entrypoint sleep $IMG 600
ipof() { docker inspect -f '{{.NetworkSettings.Networks.mcnet.IPAddress}}' "$1"; }
b=$(ipof on4giso-b)
gw=$(docker network inspect -f '{{(index .IPAM.Config 0).Gateway}}' mcnet)
me=$(ip -4 route get 1.1.1.1 | grep -oP 'src \K\S+')

# 一台假的「外面主機」：一個私有位址、一個公開位址，這樣不靠真的內網也測得準。
# 自己家的公開 IP 也暫時指到它（只影響這台主機、約 30 秒），代表「從裡面繞回路由器」
ip netns add $NS
ip link add on4giso0 type veth peer name eth0 netns $NS
ip addr add 198.51.100.1/30 dev on4giso0; ip addr add 10.231.255.1/30 dev on4giso0; ip link set on4giso0 up
ip -n $NS addr add $FAKE/30 dev eth0; ip -n $NS addr add $PRIV/30 dev eth0; ip -n $NS link set eth0 up
ip -n $NS addr add "$PUB/32" dev eth0; ip route add "$PUB/32" dev on4giso0
ip -n $NS route add default via 198.51.100.1

listen 0.0.0.0 443,25,465,587 ip netns exec $NS
listen 0.0.0.0 18999
listen 0.0.0.0 25565 nsenter -t "$(docker inspect -f '{{.State.Pid}}' on4giso-b)" -n
(cd "$work" && echo hi > index.html && exec python3 -m http.server 18998 --bind 127.0.0.1 >/dev/null 2>&1) & pids+=($!)
sleep 1.5

echo "— 該通的"
ok "主機連得到遊戲容器（mc-router 要用）" timeout 4 bash -c "exec 3<>/dev/tcp/$b/25565"
ok "連得到外面的 443" from $FAKE 443
ok "主機連得到公開 IP（對照用）" timeout 4 bash -c "exec 3<>/dev/tcp/$PUB/443"
ok "連得到 Modrinth（含查網址）" docker exec on4giso-a curl -sf -m 15 -o /dev/null https://api.modrinth.com
echo "— 不該通的"
no "連到別台伺服器" from "$b" 25565
no "連到主機（內部位址）" from "$gw" 18999
no "連到主機（對外位址）" from "$me" 18999
no "連到私有網段" from $PRIV 443
no "從公開 IP 繞回自己家" from "$PUB" 443
for p in 25 465 587; do no "寄信 port $p" from $FAKE $p; done
no "有 IPv6 位址" docker exec on4giso-a bash -c "grep -v ' lo$' /proc/net/if_inet6 2>/dev/null | grep -q ."
no "寫到主機硬碟（/data 以外）" docker exec on4giso-a bash -c "touch /var/tmp/x || touch /home/minecraft/x || touch /x" 2>/dev/null
no "讀得到 Docker" docker exec on4giso-a test -e /var/run/docker.sock

echo "— 吃滿記憶體"
box on4giso-m --memory 128m --memory-swap 128m --entrypoint bash $IMG -c 'x=0123456789; while :; do x+=$x; done'
alive=0
for _ in $(seq 20); do
  curl -sf -m 2 -o /dev/null http://127.0.0.1:18998/ && alive=$((alive + 1))
  [ "$(docker inspect -f '{{.State.Running}}' on4giso-m)" = false ] && break
  sleep .5
done
[ "$(docker inspect -f '{{.State.OOMKilled}}' on4giso-m)" = true ]; ok "吃滿記憶體的容器被停掉" [ $? = 0 ]
ok "主機照常回應" [ $alive -ge 1 ]
[ $fail = 0 ] && echo 全部通過
exit $fail
