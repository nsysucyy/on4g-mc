#!/bin/sh
# Minecraft 容器的防火牆。可以重複執行；只動自己的兩條鏈，跟掛上去的那兩條規則。
# 失敗就回錯誤，mcagent 會因此不啟動（寧可不能開服，也不要沒有保護）。
set -eu
BR=br-mc
# 自己家的公開 IP 也要擋：從裡面連它會繞回路由器的「內網那一側」，開在內網的服務都碰得到
echo "${MC_PUBLIC_IP:-}" | grep -qxE '([0-9]{1,3}\.){3}[0-9]{1,3}' || { echo "/etc/on4g-mc.env 要有 MC_PUBLIC_IP（家裡的固定 IP）" >&2; exit 1; }

iptables-restore -w 10 --noflush <<RULES
*filter
:ON4G-MC - [0:0]
:ON4G-MC-IN - [0:0]
-A ON4G-MC -m conntrack --ctstate ESTABLISHED,RELATED -j RETURN
-A ON4G-MC -d $MC_PUBLIC_IP -j REJECT
-A ON4G-MC -d 0.0.0.0/8 -j REJECT
-A ON4G-MC -d 10.0.0.0/8 -j REJECT
-A ON4G-MC -d 100.64.0.0/10 -j REJECT
-A ON4G-MC -d 127.0.0.0/8 -j REJECT
-A ON4G-MC -d 169.254.0.0/16 -j REJECT
-A ON4G-MC -d 172.16.0.0/12 -j REJECT
-A ON4G-MC -d 192.168.0.0/16 -j REJECT
-A ON4G-MC -d 224.0.0.0/3 -j REJECT
-A ON4G-MC -p tcp -m multiport --dports 25,465,587,2525 -j REJECT
-A ON4G-MC -j RETURN
-A ON4G-MC-IN -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
-A ON4G-MC-IN -j REJECT
COMMIT
RULES

# 一定要排在最前面，不然別的規則會先放行
first() { # 程式 鏈 規則…
  t=$1 c=$2; shift 2
  [ "$($t -w 10 -S "$c" 1)" = "-A $c $*" ] && return 0
  $t -w 10 -I "$c" 1 "$@"
  while n=$($t -w 10 -S "$c" | sed 1d | grep -nxF -- "-A $c $*" | sed -n '2s/:.*//p') && [ -n "$n" ]; do $t -w 10 -D "$c" "$n"; done
}
first iptables DOCKER-USER -i $BR -j ON4G-MC
first iptables INPUT -i $BR -j ON4G-MC-IN
if [ -e /proc/net/if_inet6 ]; then # 容器沒有 IPv6，這是多一層保險
  first ip6tables INPUT -i $BR -j DROP
  first ip6tables FORWARD -i $BR -j DROP
fi
