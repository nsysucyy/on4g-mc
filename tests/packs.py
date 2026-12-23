#!/usr/bin/env python3
"""把 tests/packs.txt 的真實模組包各開一次，看 mcagent 能不能自己處理到開好。
用法：tests/packs.py [同時幾台] [只跑符合的，正規表示式，例如 ^c 是 CurseForge]。在測試機用 root 跑，先 go build -o bin/ ./cmd/mcagent。
每台大約 2～5 分鐘；紀錄留在 /var/tmp/mcpacks/。有一台沒開好就回傳 1。"""
import concurrent.futures as cf, hashlib, http.client, json, os, pathlib, re, shutil, signal, socket, subprocess as sp, sys, tempfile, threading, time

HERE = pathlib.Path(__file__).parent
if sp.run(["systemctl", "is-active", "-q", "on4g-mcagent"], stderr=sp.DEVNULL).returncode == 0:
    sys.exit("這台有正式服務在跑，不能測")
WORK, ONLY = int((sys.argv + ["2"])[1]), (sys.argv + ["", ""])[2]
LIMIT = 1200  # 一台最多等幾秒
out = pathlib.Path("/var/tmp/mcpacks"); out.mkdir(exist_ok=True)
d = pathlib.Path(tempfile.mkdtemp(prefix="mcpacks-", dir="/var/tmp")); d.chmod(0o755)
(d / "agent").mkdir(); (d / "routes.json").write_text('{"mappings":{}}')
signal.signal(signal.SIGTERM, lambda *_: sys.exit("被中斷"))
agent = sp.Popen([HERE.parent / "bin/mcagent"], stdout=open(out / "agent.log", "w"), stderr=sp.STDOUT, env=os.environ | {
    "MC_ROOT": str(d / "agent"), "MC_POOL_MB": str(6656 * WORK), "MC_ROUTES": str(d / "routes.json"), "MC_RELOAD": "true", "MC_SOCK": str(d / "a.sock")})
one, bad = threading.Lock(), []


def api(method, path, body=None):
    c = http.client.HTTPConnection("agent"); c.sock = socket.socket(socket.AF_UNIX); c.sock.settimeout(300); c.sock.connect(str(d / "a.sock"))
    c.request(method, path, body and json.dumps(body), {"Content-Type": "application/json"})
    r = c.getresponse(); text = r.read()
    if r.status != 200:
        raise RuntimeError(f"{r.status} {text[:300]}")
    return json.loads(text)


def run(line):
    site, slug, version, mem = line.split()
    kind, base = {"m": ("modrinth", "https://modrinth.com/modpack/"), "c": ("curseforge", "https://www.curseforge.com/minecraft/modpacks/")}[site]
    sid, t, calm, st = hashlib.sha1((site + slug).encode()).hexdigest()[:12], time.time(), 0, {"state": "沒開"}
    try:
        with one:  # 一次建一台，硬碟映像檔才不會互搶
            api("POST", "/v1/servers", dict(id=sid, name="p-" + sid[:8], owner="x", kind=kind, version=version, mem_mb=int(mem), disk_gb=12, cpu=4, players=[], open=True, pack=base + slug))
        api("POST", f"/v1/servers/{sid}/start")
        while time.time() - t < LIMIT and st["state"] != "running" and calm < 5:
            time.sleep(3)
            st = api("GET", "/v1/servers")[sid]
            calm = calm + 1 if st["state"] in ("error", "stopped") else 0
        with open(out / f"{slug}.log", "wb") as f:
            sp.run(["docker", "logs", "mc-" + sid], stdout=f, stderr=sp.STDOUT)
        ok = st["state"] == "running"
        print(f"{'ok   ' if ok else 'FAIL '}[{time.time() - t:4.0f} 秒] {slug} {version}"
              + "".join(f"｜{k}{'、'.join(v)}" for k, v in (("拿掉 ", st["dropped"]), ("缺東西拿掉 ", st["short"]), ("壞掉拿掉 ", st["broken"]), ("補裝 ", st["added"])) if v)
              + ("" if ok else f"｜{st['state']} {st['reason']}"), flush=True)
        api("DELETE", f"/v1/servers/{sid}")
    except Exception as e:
        ok = False
        print(f"FAIL [{time.time() - t:4.0f} 秒] {slug}：{e}", flush=True)
    if not ok:
        bad.append(slug)
    shutil.rmtree(d / "agent/trash" / sid, ignore_errors=True)


try:
    for _ in range(100):
        try: api("GET", "/v1/host"); break
        except OSError: time.sleep(.1)
    lines = [x for x in (HERE / "packs.txt").read_text().splitlines() if x and x[0] != "#" and re.search(ONLY, x)]
    with cf.ThreadPoolExecutor(WORK) as p:
        list(p.map(run, lines))
finally:
    agent.terminate(); agent.wait()
    sp.run(f"umount {d}/agent/data/* 2>/dev/null; rm -rf {d}", shell=True)
print(f"{len(lines) - len(bad)} / {len(lines)} 個開好了" + (f"，沒開好：{'、'.join(bad)}" if bad else ""))
sys.exit(bool(bad))
