#!/usr/bin/env python3
"""把 outbox 裡的信寄出去。網頁程式只會寫檔，寄信密碼只有這支看得到。
設定跟 on4g-health 共用 /etc/on4g-health.env（HEALTH_SMTP、HEALTH_USER、HEALTH_PASS、HEALTH_FROM）。
"""
import json, os, pathlib, re, smtplib, ssl, sys, time
from email.message import EmailMessage
from email.utils import formatdate, make_msgid

LIMIT = 10          # 一次最多寄幾封
GIVE_UP = 24 * 3600  # 一直寄不出去，過一天就放棄


def load(path, sender):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
    with open(fd, encoding="utf-8") as f:
        m = json.loads(f.read(100_000))
    if not re.fullmatch(r"[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9.-]{1,190}", m["to"]):
        raise ValueError("收件人格式不對")
    msg = EmailMessage()
    msg["Subject"] = m["subject"]  # 有換行會直接報錯
    msg["From"] = f"onlte 開服 <{sender}>"
    msg["To"] = m["to"]
    msg["Date"] = formatdate(localtime=True)
    msg["Message-ID"] = make_msgid(domain="onlte.com")
    msg.set_content(m["body"])
    return msg


def sweep(outbox, sender, send):
    outbox = pathlib.Path(outbox)
    failed = outbox / "failed"
    stuck = 0
    for path in sorted(outbox.glob("*.json"))[:LIMIT]:
        try:
            msg = load(path, sender)
        except Exception as e:
            print(f"{path.name} 內容有問題，移到 failed：{type(e).__name__}")
            failed.mkdir(exist_ok=True)
            path.rename(failed / path.name)
            continue
        try:
            send(msg)
        except Exception as e:
            stuck += 1
            print(f"{path.name} 沒寄出去：{type(e).__name__}: {e}")
            if time.time() - path.stat().st_mtime > GIVE_UP:
                failed.mkdir(exist_ok=True)
                path.rename(failed / path.name)
            continue
        path.unlink()
    return stuck


def smtp_send(msg):
    host, _, port = os.environ.get("HEALTH_SMTP", "192.168.8.200:465").partition(":")
    ctx = ssl.create_default_context()
    ctx.check_hostname = False
    ctx.verify_mode = ssl.CERT_NONE  # 區網內連自己的 Mailu（用 IP 連，憑證名稱對不上）
    with smtplib.SMTP_SSL(host, int(port or 465), timeout=20, context=ctx) as s:
        s.login(os.environ["HEALTH_USER"], os.environ["HEALTH_PASS"])
        s.send_message(msg)


if __name__ == "__main__":
    # 有信沒寄出去就算失敗，每日健康報告才看得到
    sys.exit(1 if sweep(sys.argv[1], os.environ.get("HEALTH_FROM", "health@onlte.com"), smtp_send) else 0)
