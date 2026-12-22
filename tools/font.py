#!/usr/bin/env python3
"""把像素字型縮小到只剩畫面用得到的字。改了 static/ 裡的文字後要重跑：
    python3 tools/font.py <Cubic_11.ttf>
字型：俐方體11號 https://github.com/ACh-K/Cubic-11（授權見 static/pixel-font-license.txt）
"""
import json, pathlib, subprocess, sys

static = pathlib.Path(__file__).parent.parent / "internal/web/static"
text = "".join((static / f).read_text() for f in ("index.html", "app.js"))
chars = "".join(sorted(set(text) | {chr(c) for c in range(32, 127)} - set("\n\t")))
subprocess.run(["pyftsubset", sys.argv[1], "--text=" + chars, "--flavor=woff2", f"--output-file={static}/pixel.woff2"], check=True)
from fontTools.ttLib import TTFont
have = TTFont(static / "pixel.woff2").getBestCmap()
(static / "glyphs.js").write_text("window.PIXEL = " + json.dumps("".join(c for c in chars if ord(c) in have), ensure_ascii=False) + ";\n")
