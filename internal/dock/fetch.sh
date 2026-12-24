# 補 CurseForge 不給自動下載的檔案：拿 SHA1 去 Modrinth 找同一個，驗過才放進 .fetched，安裝程式會自己去拿。
# 在遊戲的容器裡跑，工作目錄是 /data。$FETCH 一行一個「SHA1 檔名」。補不到也照樣開機，安裝程式會說缺哪些。
api=https://api.modrinth.com/v2/version_files
get() { curl -fsS --proto =https --connect-timeout 15 --retry 2 -A "minecraft-server-fetch/1.0" "$@"; }
sum() { sha1sum < "$1" | cut -c1-40; }

fetch() {
  local lack=() reply line want name url
  mkdir -p .fetched || return
  while IFS= read -r line; do
    want=${line%% *} name=${line#* }
    if [ -n "$line" ] && ! { [ -f ".fetched/$name" ] && [ "$(sum ".fetched/$name")" = "$want" ]; }; then lack+=("$line"); fi
  done <<< "$FETCH"
  [ ${#lack[@]} -gt 0 ] || return
  echo "[fetch] CurseForge 上有 ${#lack[@]} 個檔案不給自動下載，改到 Modrinth 找"
  if ! reply=$(get --max-time 60 -H 'Content-Type: application/json' \
      -d "$(printf '%s\n' "${lack[@]}" | jq -Rnc '{algorithm: "sha1", hashes: [inputs | .[:40]]}')" "$api") ||
     ! jq -e 'type == "object"' <<< "$reply" > /dev/null 2>&1; then
    echo "[fetch] 連不上 Modrinth"
    return
  fi
  for line in "${lack[@]}"; do
    want=${line%% *} name=${line#* }
    url=$(jq -r --arg s "$want" '[.[$s].files[]? | select(.hashes.sha1 == $s) | .url][0] // ""' <<< "$reply" 2> /dev/null)
    case $url in https://cdn.modrinth.com/*) ;; *) echo "[fetch] Modrinth 沒有 $name"; continue ;; esac
    if get --max-time 600 --max-filesize 1G -o .fetched/.part "$url" && [ "$(sum .fetched/.part)" = "$want" ] && mv -f .fetched/.part ".fetched/$name"; then
      echo "[fetch] 補上 $name"
    else
      rm -f .fetched/.part
      echo "[fetch] 下載失敗 $name"
    fi
  done
}

fetch
unset FETCH
exec "$@"
