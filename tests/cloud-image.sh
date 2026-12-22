#!/usr/bin/env bash
# 只給 Claude 雲端容器用：網路代理有自己的憑證，Java 不認得，
# 所以在「本機的」同名映像檔裡加上憑證，才能跑 live 測試。正式主機不需要也不要跑這支。
# 用法：tests/cloud-image.sh java17 java21 …
set -euo pipefail
CA=/root/.ccr/ca-bundle.crt
[ -f "$CA" ] || { echo "這裡不是雲端容器，不用跑"; exit 1; }
for tag in "$@"; do
  ref=itzg/minecraft-server:2026.12.1-$tag
  d=$(mktemp -d)
  # 只挑 Anthropic 出口代理的憑證（容器裡走的是它，不是 agent-proxy）
  csplit -s -z -f "$d/c" "$CA" '/BEGIN CERTIFICATE/' '{*}'
  for c in "$d"/c*; do openssl x509 -in "$c" -noout -subject 2>/dev/null | grep -q Anthropic && mv "$c" "$d/agent-$(basename "$c").crt"; done
  rm -f "$d"/c[0-9]*
  docker image inspect "$ref" >/dev/null 2>&1 || docker pull -q "$ref"
  docker build -q -t "$ref" -f - "$d" <<DOCKER
FROM $ref
COPY agent-*.crt /usr/local/share/ca-certificates/
RUN update-ca-certificates; for s in \$(find /opt/java -name cacerts); do for c in /usr/local/share/ca-certificates/agent-*.crt; do keytool -importcert -noprompt -alias \$(basename \$c) -file \$c -keystore \$s -storepass changeit; done; done
DOCKER
  rm -r "$d"
done
