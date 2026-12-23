"""寄信程式的測試：python3 tests/mailer_test.py"""
import importlib.util, json, os, pathlib, tempfile, time, unittest

root = pathlib.Path(__file__).parent.parent
spec = importlib.util.spec_from_file_location("mailer", root / "deploy/mailer.py")
mailer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mailer)


class T(unittest.TestCase):
    def setUp(self):
        self.d = pathlib.Path(tempfile.mkdtemp())
        self.sent, self.bad = [], set()

    def put(self, name, age=0, **m):
        p = self.d / name
        p.write_text(json.dumps({"to": "amy@onlte.com", "subject": "可以開了", "body": "你好\n"} | m), "utf-8")
        os.utime(p, (time.time() - age,) * 2)
        return p

    def send(self, msg):
        if msg["To"] in self.bad:
            raise OSError("連不上")
        self.sent.append(msg)

    def run_it(self):
        return mailer.sweep(self.d, "health@onlte.com", self.send)

    def test_send_then_delete(self):
        self.put("1-a.json")
        (self.d / "2-b.tmp").write_text("寫到一半")
        self.assertEqual(self.run_it(), 0)
        self.assertEqual([p.name for p in self.d.iterdir()], ["2-b.tmp"])
        m = self.sent[0]
        self.assertEqual((m["To"], m["Subject"], m["From"]), ("amy@onlte.com", "可以開了", "onlte 開服 <health@onlte.com>"))
        self.assertIn("你好", m.get_content())

    def test_keep_on_failure(self):
        self.bad = {"amy@onlte.com"}
        self.put("1-a.json")
        self.put("2-b.json", to="bob@onlte.com")
        self.assertEqual(self.run_it(), 1, "要回報幾封沒寄出去，服務才會顯示失敗")
        self.assertTrue((self.d / "1-a.json").exists())
        self.assertEqual([m["To"] for m in self.sent], ["bob@onlte.com"], "一封失敗不能擋住別封")

    def test_give_up_after_a_day(self):
        self.bad = {"amy@onlte.com"}
        self.put("1-a.json", age=25 * 3600)
        self.run_it()
        self.assertTrue((self.d / "failed/1-a.json").exists())
        self.assertFalse((self.d / "1-a.json").exists())

    def test_bad_files(self):
        self.put("1-a.json", to="a@onlte.com, b@evil.example")
        self.put("2-b.json", to="a@onlte.com\nBcc: x@evil.example")
        self.put("3-c.json", subject="x\nBcc: y@evil.example")
        (self.d / "4-d.json").write_text("{")
        (self.d / "5-e.json").symlink_to("/etc/hostname")
        self.put("6-f.json")
        self.run_it()
        self.assertEqual(len(self.sent), 1)
        self.assertEqual(len(list((self.d / "failed").iterdir())), 5)

    def test_limit(self):
        for i in range(30):
            self.put(f"{i:02}-x.json")
        self.run_it()
        self.assertEqual(len(self.sent), 10, "一次最多 10 封，網頁出問題也不會變成垃圾信來源")


unittest.main()
