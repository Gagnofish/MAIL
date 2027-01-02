"""Measure new tabs on a loopback-only IMAP fixture. See docs/PERFORMANCE.md."""
import json
import os
import struct
import subprocess
import sys
from shutil import which
from statistics import median
from time import monotonic
from urllib.parse import urlsplit
from playwright.sync_api import sync_playwright


def trial(browser, binary, caps):
    p = browser.new_page()
    slow = bool(os.getenv("MAIL_INBOX_KIB_S"))
    p.set_default_timeout(35000 if slow else 7000)
    first_uid = int(os.getenv("MAIL_FIRST_UID", "65"))
    assert 56 <= first_uid <= 65
    child = subprocess.Popen([binary, "-test.run=^TestTimingTab$"], stdin=subprocess.PIPE,
                             stdout=subprocess.PIPE, env=dict(os.environ, MAIL_TIMING="1", MAIL_CAPS=caps))
    try:
        msg = b'{"op":"openWeb"}'
        start = monotonic()
        child.stdin.write(struct.pack("<I", len(msg)) + msg)
        child.stdin.flush()
        size, = struct.unpack("<I", child.stdout.read(4))
        assert size < 512
        url = json.loads(child.stdout.read(size))["url"]
        assert urlsplit(url).hostname == "127.0.0.1"
        ops = []
        def record(request):
            if urlsplit(request.url).path == "/api":
                ops.append(request.post_data_json["op"])
        p.on("request", record)
        p.add_init_script("""new MutationObserver(() => {
            if (document.querySelectorAll('.message').length===30 && !window.fullPageAt) window.fullPageAt=performance.now()
        }).observe(document, {childList:true, subtree:true})""")
        def wait(condition):
            p.evaluate("""() => new Promise((resolve, reject) => {
                const until = performance.now() + """ + ("34000" if slow else "6000") + """
                function frame() {
                    if (""" + condition + """) resolve()
                    else if (performance.now()>until) reject(new Error("Timed out"))
                    else requestAnimationFrame(frame)
                }
                frame()
            })""")
        p.goto(url)
        wait("document.querySelector('.openRow')?.offsetWidth>0")
        first = monotonic()
        assert ops[:1] in (["state"], ["list"]) and ops.count("list")==1, ops
        if os.getenv("MAIL_FAST_CLAIM") == "1":
            assert "state" not in ops, ops
        first_stamp = p.evaluate("performance.now()")
        def read(uid):
            begin = monotonic()
            p.evaluate(f"""document.querySelector('[data-uid="{uid}"] .openRow').click()""")
            wait(f"active?.m.uid==={uid} && active.body.startsWith('Message')")
            return monotonic()-begin
        opened = read(first_uid)
        wait("document.querySelectorAll('.message').length===30")
        assert p.locator('.message.active').get_attribute('data-uid') == str(first_uid)
        assert p.locator('.message.unread').count()==29
        assert p.locator('.message').last.get_attribute('data-uid')=='36'
        # Version 1.11 displays all 30 in one DOM change.
        full = first + max(0, p.evaluate("window.fullPageAt")-first_stamp)/1000
        if os.getenv("MAIL_MIME") == "1":
            # The combined scenario has both the 19 attachment messages in
            # the older rows and the newest message with an additional PDF.
            expected_clips = 19 + int(os.getenv("MAIL_FILE")=="1")
            wait(f"document.querySelectorAll('.message .paperclip').length==={expected_clips}")
            assert p.locator('[data-uid="65"] .paperclip').count() == int(os.getenv("MAIL_FILE")=="1")
        if os.getenv("MAIL_FIRST") == "1":
            if first_uid == 65 and os.getenv("MAIL_MEDIUM") == "1":
                assert p.evaluate("active.body==='Message '+'z'.repeat(128*1024)")
            if first_uid == 65 and os.getenv("MAIL_FILE") == "1":
                assert p.evaluate("active.body==='Message with attachment' && active.d.files?.[0]?.name==='example.pdf'")
            return [round(1000*x) for x in (first-start, full-start, opened)]
        p.wait_for_timeout(3500)
        later = read(47)
        assert p.locator('.message.unread').count()==28
        return [round(1000*x) for x in (first-start, full-start, opened, later)]
    except Exception:
        print("Page state", p.locator('body').inner_text()[:250])
        raise
    finally:
        p.close()
        child.stdin.close()
        if child.wait(timeout=6):
            raise RuntimeError(child.stdout.read(512))


if __name__ == "__main__":
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        print("ms: first, all, first open" + ("" if os.getenv("MAIL_FIRST") == "1" else ", later open"))
        for caps in (os.environ["MAIL_CAPS"],) if os.getenv("MAIL_CAPS") else ("separate", "inline"):
            results = {b: [] for b in sys.argv[1:]}
            for i in range(int(os.getenv("TRIALS", "5"))):
                for binary, rows in list(results.items())[::1 if i % 2 == 0 else -1]:
                    rows.append(trial(browser, binary, caps))
                    print(caps, binary, rows[-1], flush=True)
            for binary, rows in results.items():
                print("median", caps, binary, list(map(median, zip(*rows))), flush=True)
        browser.close()
