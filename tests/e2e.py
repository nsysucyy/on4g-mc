#!/usr/bin/env python3
"""全程實測：假的 SSO＋真的 mcweb、mcagent、mc-router、Docker。
從網頁 API 申請、核准、同時開三台，再像遊戲一樣用不同網址查狀態。
在測試機用 root 跑（正式主機不要跑），要先跑過 deploy/install.sh。約 3～6 分鐘。
加參數 packs 改測模組包（Modrinth、CurseForge），要下載比較久。
"""
import http.server, json, os, pathlib, re, shlex, signal, socket, struct, subprocess, sys, tempfile, threading, time, urllib.error, urllib.request

BIN, O = pathlib.Path(__file__).parent.parent / "bin", "/opt/on4g-mc"
if subprocess.run(["systemctl", "is-active", "-q", "on4g-mcagent"]).returncode == 0:
    sys.exit("這台有正式服務在跑，不能測")
PACKS = sys.argv[1:] == ["packs"]  # 模組包另外測，下載比較久
SERVERS = [("mid", "vanilla", "1.20.1", ""), ("old", "vanilla", "1.12.2", ""), ("newest", "vanilla", "26.4.1", "")] if not PACKS else [
    ("modrinth", "modrinth", "1.20.1", "https://modrinth.com/modpack/adrenaserver"),
    ("curse", "curseforge", "1.20.1", "https://www.curseforge.com/minecraft/modpacks/all-the-mods-9")]
MEM = {"curse": 6144}
d = pathlib.Path(tempfile.mkdtemp(prefix="mce2e-", dir="/var/tmp"))
d.chmod(0o755)
for x in ("web", "outbox", "routes"):
    (d / x).mkdir()
    subprocess.run(["chown", "onmc:onmc", d / x], check=True)
(d / "routes/routes.json").write_text('{"mappings":{}}')
signal.signal(signal.SIGTERM, lambda *_: sys.exit("被中斷"))  # 也要收乾淨
t0, bad = time.time(), 0


def check(ok, what):
    global bad
    bad += not ok
    print(f"{'ok   ' if ok else 'FAIL '} [{time.time() - t0:4.0f} 秒] {what}", flush=True)


class SSO(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        u = (self.headers.get("Cookie") or "").removeprefix("on4g_sso=")
        b = json.dumps({"authenticated": bool(u), "username": u, "name": u, "email": u + "@onlte.com", "role": "admin" if u == "boss" else "user"}).encode()
        self.send_response(200); self.end_headers(); self.wfile.write(b)

    def log_message(self, *a): pass


threading.Thread(target=http.server.ThreadingHTTPServer(("127.0.0.1", 18188), SSO).serve_forever, daemon=True).start()
procs, ids = [], {}
for port in (25570, 18113):
    with socket.socket() as s:
        if s.connect_ex(("127.0.0.1", port)) == 0:
            sys.exit(f"{port} 有別的程式在用，上次可能沒收乾淨")


def spawn(name, *cmd, **env):
    procs.append(subprocess.Popen(cmd, env=os.environ | {k: str(v) for k, v in env.items()}, stdout=open(d / f"{name}.log", "w"), stderr=subprocess.STDOUT))
    return procs[-1]


def api(who, path, body=None):
    r = urllib.request.Request("http://127.0.0.1:18113" + path, None if body is None else json.dumps(body).encode(),
                               {"Cookie": "on4g_sso=" + who, "Origin": "http://127.0.0.1:18113"})
    try:
        return 200, json.load(urllib.request.urlopen(r, timeout=120))
    except urllib.error.HTTPError as e:
        return e.code, json.load(e)


def varint(n):
    out = b""
    while True:
        out += bytes([n & 127 | (128 if n > 127 else 0)])
        n >>= 7
        if not n:
            return out


def packet(b): return varint(len(b)) + b


def ask(host, state, then):
    """連進分流器，送出握手和下一個封包，回傳收到的那段文字；沒人接就 None"""
    try:
        with socket.create_connection(("127.0.0.1", 25570), 5) as s:
            s.settimeout(5)
            h = host.encode()
            s.sendall(packet(b"\0" + varint(763) + varint(len(h)) + h + struct.pack(">H", 25565) + bytes([state])) + packet(then))
            f = s.makefile("rb")

            def read():
                n = i = 0
                while True:
                    b = f.read(1)[0]
                    n |= (b & 127) << 7 * i
                    i += 1
                    if b < 128:
                        return n
            read(); read()
            return json.loads(f.read(read()))
    except (OSError, IndexError, ValueError):
        return None


def ping(host):
    """跟遊戲的伺服器列表一樣問狀態，回傳 MOTD；沒人接就 None"""
    m = ask(host, 1, b"\0")
    if m is None:
        return None
    m = m["description"]
    return m if isinstance(m, str) else m.get("text") or "".join(x.get("text", "") if isinstance(x, dict) else x for x in m.get("extra", []))


def join(host, player):
    """像玩家按下加入，回傳被擋下來的原因"""
    n = player.encode()
    m = ask(host, 2, b"\0" + varint(len(n)) + n + b"\0" * 16)
    return m if m is None or isinstance(m, str) else m.get("text", "")


def bundle(name, running):
    """整台打包下載：開著也能打包，打包完遊戲要恢復寫入"""
    import io, zipfile
    p, t = f"/api/servers/{ids[name]}", time.time()
    api("amy", p + "/bundle", {})
    while (b := api("amy", p)[1]["bundle"] or {}).get("state") == "packing" and time.time() - t < 90:
        time.sleep(.5)
    check(b.get("state") == "ready", f"{name} 打包好了，{time.time() - t:.0f} 秒 {b}")
    def get(**h):
        with urllib.request.urlopen(urllib.request.Request("http://127.0.0.1:18113" + p + "/bundle", headers={"Cookie": "on4g_sso=amy"} | h)) as r:
            return r.status, r.read()
    code, z = get()
    code2, part = get(Range="bytes=100-199")
    f = zipfile.ZipFile(io.BytesIO(z))
    names = f.namelist()
    check(code == 200 and len(z) == b["size"] and f.testzip() is None and f"{name}/world/level.dat" in names and f"{name}/怎麼開.txt" in names, f"{name} 下載的 zip 完整，{len(names)} 個檔案、{len(z) >> 20} MB")
    check(code2 == 206 and part == z[100:200], "斷線可以接著下載")
    check(not any("rcon-cli" in n for n in names), "不含遠端控制的密碼檔")
    if running:
        r = api("amy", p + "/command", {"line": "save-on"})[1]["output"]
        check("already" in r.lower(), f"{name} 打包完有恢復寫入：{r}")


def backups(names):
    """備份世界、在遊戲裡改掉、再還原：遊戲自己開回來，世界是備份時的樣子"""
    import io, zipfile
    p = {n: f"/api/servers/{ids[n]}" for n in names}
    def get(n): return api("amy", p[n])[1]
    def say(n, line): return api("amy", p[n] + "/command", {"line": line})[1].get("output", "")
    def idle(n, sec=120):
        t = time.time()
        while get(n)["backups"]["job"] and time.time() - t < sec:
            time.sleep(.5)
        return get(n)["backups"]
    for n in names:
        say(n, "worldborder set 1234")
        c, r = api("amy", p[n] + "/backup", {})
        b = idle(n)
        check(c == 200 and [x["kind"] for x in b["list"]] == ["manual"] and not b["error"], f"{n} 備份世界 {b}")
        check("already" in say(n, "save-on").lower(), f"{n} 備份完有恢復寫入")
        at = b["list"][0]["at"]
        with urllib.request.urlopen(urllib.request.Request(f"http://127.0.0.1:18113{p[n]}/backup/{at}", headers={"Cookie": "on4g_sso=amy"})) as r:
            f = zipfile.ZipFile(io.BytesIO(r.read()))
        check(f.testzip() is None and "world/level.dat" in f.namelist() and all(x.startswith("world/") for x in f.namelist()), f"{n} 下載的備份完整，只有世界，{len(f.namelist())} 個檔案")
        say(n, "worldborder set 77")
        check("77" in say(n, "worldborder get"), f"{n} 世界改掉了")
    t = time.time()
    for n in names:  # 一次只做一台，第二台要等
        c, r = api("amy", p[n] + "/restore", {"at": get(n)["backups"]["list"][0]["at"]})
        check(c == 200 and get(n)["state"] == "restoring", f"{n} 開始還原 {r}")
        check(api("amy", p[n] + "/start", {})[0] == 409, f"{n} 還原中不能開機")
        b = idle(n)
        check([x["kind"] for x in b["list"]] == ["before", "manual"] and not b["error"], f"{n} 還原好了，原本的另存一份 {b}")
    for n in names:
        while get(n)["state"] != "running" and time.time() - t < 200:
            time.sleep(1)
        got = say(n, "worldborder get")
        check("1234" in got, f"{n} 自己開回來，世界是備份時的樣子：{got}（{time.time() - t:.0f} 秒）")
    log = "".join(subprocess.run(["docker", "logs", "--since", "10m", "mc-" + ids[n]], capture_output=True, text=True).stdout for n in names)
    bad = [x for x in log.splitlines() if re.search(r"AccessDenied|Permission denied|Failed to (load|save)|corrupt", x)]
    check(not bad, f"遊戲沒有抱怨讀寫不了 {bad[:3]}")


def files(name):
    """管理員增減模組：重開後自己加的還在、從模組包刪掉的不會回來；主人自己不能動"""
    p = f"/api/admin/files/{ids[name]}"
    def mods(): return {f["name"]: f["size"] for f in api("boss", p + "?path=mods")[1]["files"]}
    def put(who):
        r = urllib.request.Request(f"http://127.0.0.1:18113{p}?path=mods/my-own.txt", b"abc", {"Cookie": "on4g_sso=" + who, "Origin": "http://127.0.0.1:18113"})
        try:
            return urllib.request.urlopen(r, timeout=60).status
        except urllib.error.HTTPError as e:
            return e.code
    check(put("amy") == 403 and api("amy", p + "?path=mods")[0] == 403, f"{name} 主人自己不能動資料夾")
    had = mods()
    gone = min((n for n in had if n.endswith(".jar")), key=had.get)
    check(put("boss") == 200 and api("boss", p + "/delete", {"path": "mods/" + gone})[0] == 200, f"{name} 管理員加一個、刪一個（{gone}）")
    api("amy", f"/api/servers/{ids[name]}/restart", {})
    t = time.time()
    time.sleep(5)
    while (state := api("amy", f"/api/servers/{ids[name]}")[1]["state"]) not in ("running", "error") and time.time() - t < 400:
        time.sleep(3)
    now = mods()
    check(gone not in now and "my-own.txt" in now and set(had) - {gone} <= set(now), f"{name} 重開後刪掉的沒回來、加的還在（{state}，{time.time() - t:.0f} 秒，{len(had)} → {len(now)} 個）")


def whitelist():
    """白名單可以關掉、再打開、換人，重開後都還在"""
    def prop(name):
        text = pathlib.Path(f"/proc/{subprocess.check_output(['docker', 'inspect', '-f', '{{.State.Pid}}', 'mc-' + ids[name]], text=True).strip()}/root/data/server.properties").read_text()
        return [x for x in text.splitlines() if x.startswith(("white-list=", "enforce-whitelist="))]

    def restart(names):
        for n in names:
            api("amy", f"/api/servers/{ids[n]}/restart", {})
        t, left = time.time(), set(names)
        time.sleep(4)
        while left and time.time() - t < 200:
            left -= {v["name"] for v in api("amy", "/api/servers")[1]["servers"] if v["state"] == "running"}
            time.sleep(2)
        check(not left, f"重開好了 {left or ''}")
        for n in names:
            if n == "old" and not any(api("amy", f"/api/servers/{ids[n]}/command", {"line": "list"})[0] == 200 or time.sleep(1) for _ in range(5)):
                print("      1.12.2 這次開機沒有開指令通道（遊戲自己的毛病，看 README），再重開一次")
                restart([n])

    def listed(n): return api("amy", f"/api/servers/{ids[n]}/command", {"line": "whitelist list"})[1].get("output", "沒有回應")
    two = ["old", "newest"]
    for n in two:
        c, r = api("amy", f"/api/servers/{ids[n]}/access", {"open": True, "players": []})
        check(c == 200 and r["live"], f"{n} 關掉白名單，馬上生效 {r}")
    restart(two)
    for n in two:
        check("white-list=false" in prop(n) and "enforce-whitelist=true" not in prop(n), f"{n} 重開後還是不用名單 {prop(n)}")
        c, r = api("amy", f"/api/servers/{ids[n]}/access", {"open": False, "players": ["jeb_"]})
        check(c == 200 and r["live"] and "jeb_" in listed(n), f"{n} 改回名單並換人 {listed(n)}")
    restart(two)
    for n in two:
        check("white-list=true" in prop(n) and "jeb_" in listed(n) and "Notch" not in listed(n), f"{n} 重開後名單是新的 {prop(n)} {listed(n)}")


SEED = {"old": "Glacier", "mid": "-4172144997902289642", "newest": " Glacier "}
REAL = {"old": "1772835215", "mid": "-4172144997902289642", "newest": "1772835215"}  # 遊戲裡 /seed 要看到的
FIRST = {"old": {"difficulty": "normal"}, "mid": {"difficulty": "normal", "mode": "adventure"}}  # 開服時就選好的


def game():
    """遊戲設定：難度和模式馬上生效；人數和舊版的互打要重開；重開後都還在"""
    def path(n): return f"/api/servers/{ids[n]}/play"
    def say(n, line):
        for _ in range(8):
            c, r = api("amy", f"/api/servers/{ids[n]}/command", {"line": line})
            if c == 200:
                return r["output"]
            time.sleep(1)
        return "沒有回應"
    def ready():
        t = time.time()
        time.sleep(4)
        while time.time() - t < 200 and any(v["state"] != "running" for v in api("amy", "/api/servers")[1]["servers"]):
            time.sleep(2)
    for n in ids:
        c, r = api("amy", path(n))
        check(c == 200 and (r["difficulty"], r["mode"], r["pvp"], r["max"]) == (FIRST.get(n, {}).get("difficulty", "easy"), FIRST.get(n, {}).get("mode", "survival"), True, 20), f"{n} 現在的遊戲設定 {r}")
        if n != "old":  # 1.12.2 沒有查難度的指令，看設定檔
            check(("Normal" if n in FIRST else "Easy") in say(n, "difficulty"), f"{n} 開服時選的難度，遊戲裡也是 {say(n, 'difficulty')}")
        if n in REAL:
            check(r.get("seed") == REAL[n] and REAL[n] in say(n, "seed"), f"{n} 地圖種子 {r.get('seed')}｜{say(n, 'seed')}")
        f = subprocess.run(["docker", "exec", "mc-" + ids[n], "cat", "/data/server.properties"], capture_output=True, text=True).stdout.splitlines()
        want = {"old": ["difficulty=2", "gamemode=0"], "mid": ["difficulty=normal", "gamemode=adventure", "force-gamemode=true"]}.get(n, ["difficulty=easy", "gamemode=survival"])
        check(all(x in f for x in want), f"{n} 第一次開機的設定檔 {want}")
        c, r = api("amy", path(n), {"difficulty": "hard", "mode": "creative"})
        check(c == 200 and r == {"live": True, "restarted": False}, f"{n} 難度和模式馬上生效 {r}")
        if n != "old":  # 1.12.2 沒有查難度的指令
            check("Hard" in say(n, "difficulty"), f"{n} 遊戲裡真的變困難 {say(n, 'difficulty')}")
    c, r = api("amy", path("newest"), {"pvp": False})
    check(r == {"live": True, "restarted": False} and "false" in say("newest", "gamerule pvp"), f"新版關掉互打不用重開 {r} {say('newest', 'gamerule pvp')}")
    say("newest", "gamerule pvp true")  # 等一下重開要自己改回來
    for n, to in (("old", {"pvp": False}), ("mid", {"pvp": False, "max": 8}), ("newest", {"max": 8})):
        c, r = api("amy", path(n), to)
        check(r == {"live": False, "restarted": True}, f"{n} 要重開的有說 {r}")
    ready()
    for n in ids:
        f = subprocess.run(["docker", "exec", "mc-" + ids[n], "cat", "/data/server.properties"], capture_output=True, text=True).stdout.splitlines()
        want = ["difficulty=3", "gamemode=1", "pvp=false"] if n == "old" else ["difficulty=hard", "gamemode=creative", "max-players=8"] + (["pvp=false"] if n == "mid" else [])
        check(all(x in f for x in want + ["force-gamemode=true"]), f"{n} 重開後還在 {want}")
        if n != "old":
            check("Hard" in say(n, "difficulty") and "8" in say(n, "list"), f"{n} 遊戲裡也是 {say(n, 'difficulty')}｜{say(n, 'list')}")
    time.sleep(6)
    check("false" in say("newest", "gamerule pvp"), f"新版每次開好都會再關一次互打 {say('newest', 'gamerule pvp')}")
    say("newest", "gamerule pvp true")  # 接下來的備份裡是「可以互打」，還原後要自己關掉



def plan():
    """排程：廣播、下指令、重開；重開前會在遊戲裡提醒"""
    def logs(n): return subprocess.run(["docker", "logs", "--since", "200s", "mc-" + ids[n]], capture_output=True, text=True).stdout
    def began(n): return subprocess.run(["docker", "inspect", "-f", "{{.State.StartedAt}}", "mc-" + ids[n]], capture_output=True, text=True).stdout
    if time.time() % 60 > 45:
        time.sleep(20)
    now = int(time.time() // 60 + 8 * 60) % 1440  # 台灣時間的第幾分鐘
    mark = (time.time() // 60 + 1) * 60  # 廣播的時間，再一分鐘是重開
    was = {n: began(n) for n in ids}
    for name, kind, *_ in SERVERS:
        l = api("amy", f"/api/servers/{ids[name]}")[1]["tasks"] if name in ids else None
        check(l is None or [(x["at"], x["do"]) for x in l] == ([] if kind == "vanilla" else [(300, "restart")]), f"{name} 一開始的排程 {l}")
    for n in ids:
        l = [{"at": (now + 1) % 1440, "days": 127, "do": "say", "text": "hello 大家"}, {"at": (now + 1) % 1440, "days": 127, "do": "command", "text": "/time set 6000"}]
        if n != "newest":
            l.append({"at": (now + 2) % 1440, "days": 127, "do": "restart"})
        c, r = api("amy", f"/api/servers/{ids[n]}/tasks", {"tasks": l})
        check(c == 200, f"{n} 加了排程 {r}")
    c, r = api("amy", f"/api/servers/{ids['mid']}/tasks", {"tasks": [{"at": 1, "days": 1, "do": "say", "text": "a\nop x"}]})
    check(c == 400, f"排程也不能夾帶第二行指令 {r}")
    time.sleep(mark + 15 - time.time())
    for n in ids:
        t = logs(n)
        check(t.count("hello 大家") == 1 and "6000" in t, f"{n} 時間到了：廣播一次、指令也做了")
        check((t.count("分鐘後會重開") >= 1) == (n != "newest"), f"{n} 重開前有沒有提醒 {[x[-60:] for x in t.splitlines() if '分鐘後' in x]}")
    time.sleep(mark + 75 - time.time())
    t = time.time()
    while time.time() - t < 200 and any(v["state"] != "running" for v in api("amy", "/api/servers")[1]["servers"]):
        time.sleep(2)
    for n in ids:
        l = api("amy", f"/api/servers/{ids[n]}")[1]["tasks"]
        check((began(n) != was[n]) == (n != "newest") and all(x["result"] == "ok" and x["next"] > time.time() for x in l), f"{n} 該重開的才重開 {[(x['do'], x['result']) for x in l]}")
        api("amy", f"/api/servers/{ids[n]}/tasks", {"tasks": []})


for x in ("mcagent", "mcweb"):  # 每次都重編，不然會測到上次的舊程式
    subprocess.run(["go", "build", "-o", str(BIN / x), "./cmd/" + x], check=True, cwd=pathlib.Path(__file__).parent.parent, env=os.environ | {"CGO_ENABLED": "0"})

try:
    subprocess.run([pathlib.Path(__file__).parent.parent / "deploy/firewall.sh"], check=True, env=os.environ | {"MC_PUBLIC_IP": "203.0.113.9"})
    unit = (pathlib.Path(__file__).parent.parent / "deploy/on4g-mc-router.service").read_text()
    cmd = re.search(r"ExecStart=(.*)", unit)[1].replace("/var/lib/on4g-mc/routes", str(d / "routes"))  # 跟正式的指令一樣
    router = spawn("router", *shlex.split(cmd))
    def agent(**env): return spawn("agent", BIN / "mcagent", MC_ROOT=d / "agent", MC_POOL_MB=11264, MC_ROUTES=d / "routes/routes.json", MC_RELOAD=f"kill -HUP {router.pid}", MC_SOCK=d / "a.sock", MC_WAKER="127.0.0.1:18571", **env)
    old_agent = agent()
    time.sleep(2)
    spawn("web", "setpriv", "--reuid=onmc", "--regid=onmc", "--init-groups", "--no-new-privs", BIN / "mcweb", MC_BIND="127.0.0.1:18113", MC_DOOR="127.0.0.1:18571", MC_DB=d / "web/mc.sqlite",
          MC_OUTBOX=d / "outbox", MC_SOCK=d / "a.sock", MC_ORIGIN="http://127.0.0.1:18113", SSO_ME_URL="http://127.0.0.1:18188/")
    time.sleep(1.5)
    check(api("amy", "/api/apply", {"want": "測試", "people": 3, "ask": {"mem_mb": 11264, "disk_gb": 15, "cpu": 4}})[0] == 200, "申請")
    check(api("boss", "/api/admin/users/amy/approve", {"quota": {"mem_mb": 11264, "disk_gb": 15, "cpu": 4}})[0] == 200, "核准")
    for name, kind, version, pack in SERVERS:
        c, r = api("amy", "/api/servers", {"name": name, "kind": kind, "version": version, "pack": pack, "mem_mb": MEM.get(name, 3072), "disk_gb": 5, "cpu": 2 if name == "curse" else 1, "players": ["Notch"], "public": True, "eula": True, "play": FIRST.get(name, {}), "seed": SEED.get(name, "")})
        check(c == 200 and not r["notice"], f"建立 {name} {r}")
        ids[name] = r.get("id")
    left = set(ids)
    while left and time.time() - t0 < (1500 if PACKS else 480):
        time.sleep(3)
        for v in api("amy", "/api/servers")[1]["servers"]:
            if v["name"] in left and v["state"] in ("running", "error"):
                left.remove(v["name"])
                check(v["state"] == "running", f"{v['name']} 開好了，記憶體 {v['mem_used_mb']} MB {v['reason']}")
    check(not left, f"全部開好 {left or ''}")
    for name in ids:
        got = ping(name + ".mc.onlte.com")
        check(got == name, f"{name}.mc.onlte.com 連到 {got}")
    if not PACKS:
        whitelist()
    for name in ids:  # 公開狀態頁：真的問得到人數上限
        for _ in range(35):
            c, r = api("", "/api/status/" + name)
            if c == 200 and r["state"] == "running" and r["max"] == 20 and r["check"] and r["clock_at"]:
                break
            time.sleep(3)
        check(c == 200 and r["state"] == "running" and (r["online"], r["max"]) == (0, 20) and r["hours"][-1]["up"] and r["check"] == "ok" and r["days"][-1]["rx"] > 1e6 and r["days"][-1]["tests"] >= 1, f"狀態頁 {name} 測試 {r.get('check')} {r.get('check_ms')} ms、收進 {r['days'][-1]['rx'] // 1000000} MB {r.get('state')} {r.get('online')}/{r.get('max')}")
        check(0 <= r["clock"] < 24000 and time.time() - r["clock_at"] < 400, f"{name} 遊戲時間 {r['clock']}（{'在走' if r['clock_runs'] else '停著'}）")
    if PACKS:
        for n in ids:
            files(n)
        bundle("modrinth", True)
    else:
        game()
        plan()
        bundle("mid", True)
        backups(["old", "newest"])
        time.sleep(6)
        c, r = api("amy", f"/api/servers/{ids['newest']}/command", {"line": "gamerule pvp"})
        check("false" in r.get("output", ""), f"還原舊世界後，互打還是關著 {r}")
    idle = [socket.create_connection(("127.0.0.1", 25570)) for _ in range(12)]  # 有人掃 port
    t = time.time()
    check(ping(name + ".mc.onlte.com") == name and time.time() - t < 2, f"旁邊有 12 個閒置連線，照樣馬上連到（{time.time() - t:.1f} 秒）")
    [s.close() for s in idle]
    for name, i in ids.items():
        w = subprocess.run(["docker", "exec", "mc-" + i, "sh", "-c", "touch /var/tmp/x || touch /home/minecraft/x"], capture_output=True)
        check(w.returncode != 0, f"{name} 寫不到主機硬碟")
    check(ping("nobody.mc.onlte.com") is None, "沒有的網址連不到任何一台")
    for name, i in ids.items():
        c, r = api("amy", f"/api/servers/{i}/command", {"line": "list"})
        check(c == 200 and "0" in r.get("output", ""), f"{name} 主控台回應：{r}")
        if len(ids) > 2:  # 舊版遊戲偶爾會在登入指令通道時斷線，要自己重試
            t = [api("amy", f"/api/servers/{i}/command", {"line": "list"})[0] for _ in range(40)]
            check(t == [200] * 40, f"{name} 連續 40 次指令都成功（失敗 {40 - t.count(200)} 次）")
    first, *rest = ids
    api("amy", f"/api/servers/{ids[first]}/stop", {})
    for _ in range(30):
        time.sleep(2)
        if api("amy", f"/api/servers/{ids[first]}")[1]["state"] == "stopped":
            break
    check(api("amy", f"/api/servers/{ids[first]}")[1]["state"] == "stopped" and ping(first + ".mc.onlte.com") is None, "關機後連不到")
    check(ping(rest[0] + ".mc.onlte.com") == rest[0], "別台不受影響")
    old_agent.terminate(); old_agent.wait(200)
    agent(MC_IDLE_MINUTES=1)  # 主機程式重開，遊戲不能斷；一分鐘沒人就要休眠
    time.sleep(5)
    check(all(ping(n + ".mc.onlte.com") == n for n in rest), "主機程式重開時遊戲沒斷")
    t = time.time()
    def state(n): return api("amy", f"/api/servers/{ids[n]}")[1]["state"]
    while any(state(n) != "asleep" for n in rest) and time.time() - t < 200:
        time.sleep(3)
    check(all(state(n) == "asleep" for n in rest) and state(first) == "stopped", f"沒人在線就休眠（{time.time() - t:.0f} 秒），自己關的不算")
    check(time.time() - t > 50, "不會太早休眠")
    check(api("boss", "/api/admin/overview")[1]["host"]["used_mb"] == 0, "記憶體都讓出來了")
    nap, other = rest[0], rest[-1]
    door = nap + ".mc.onlte.com"
    check("休眠中" in (ping(door) or ""), f"伺服器清單看得到：{ping(door)}")
    check("名單" in (join(door, "Stranger") or "") and state(nap) == "asleep", "名單外的人叫不醒")
    friend = api("amy", f"/api/servers/{ids[nap]}")[1]["players"][0]
    said = join(door, friend.upper())
    check("叫醒" in (said or ""), f"朋友按加入：{said}")
    t = time.time()
    c, r = api("", "/api/status/" + nap)
    check(r["state"] == "starting" and 0 < r["ready_at"] - t < 200, f"狀態頁馬上變成啟動中，倒數 {r['ready_at'] - t:.0f} 秒")
    again = join(door, friend)
    check("正在開機" in (again or ""), f"太早再按一次：{again}")
    while state(nap) != "running" and time.time() - t < 200:
        time.sleep(1)
    took = time.time() - t
    for _ in range(8):  # 最多 5 秒換回遊戲
        if ping(door) == nap:
            break
        time.sleep(1)
    check(ping(door) == nap, f"叫醒後連得到遊戲（{took:.0f} 秒開好，又過 {time.time() - t - took:.0f} 秒連得到）")
    check(join(first + ".mc.onlte.com", "Notch") is None and state(first) == "stopped", "主人自己關的叫不醒")
    if other != nap:
        api("amy", f"/api/servers/{ids[other]}/stop", {})
        time.sleep(1)
        check(state(other) == "stopped" and join(other + ".mc.onlte.com", "Notch") is None, "休眠時按關機，就不會再被叫醒")
finally:
    try:
        t = time.time()
        for n, i in ids.items():
            i and api("amy", f"/api/servers/{i}/delete", {"name": n})
        check(not api("amy", "/api/servers")[1].get("servers") and ping(name + ".mc.onlte.com") is None, f"刪除後網址失效（刪除花了 {time.time() - t:.0f} 秒）")
    finally:  # 前面怎麼壞，自己開的程式都要收掉
        for p in reversed(procs):
            p.terminate(); p.wait(200)
        print("紀錄在", d)
print("全部通過" if not bad else f"{bad} 項沒過")
sys.exit(bool(bad))
