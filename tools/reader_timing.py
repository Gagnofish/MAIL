"""Measure rapid switching on the loopback IMAP fixture in startup_measure_test.go."""
import json
import os
import shutil
import statistics
import struct
import subprocess
import sys
from urllib.parse import urlsplit

from playwright.sync_api import sync_playwright


def series(browser, binary):
    env = dict(os.environ, MAIL_TIMING="1", MAIL_CAPS="inline", MAIL_SLOW_UID="40")
    host = subprocess.Popen([binary, "-test.run=^TestTimingTab$"], env=env,
                            stdin=subprocess.PIPE, stdout=subprocess.PIPE)
    p = browser.new_page()
    p.set_default_timeout(7000)
    try:
        msg = b'{"op":"openWeb"}'
        host.stdin.write(struct.pack("<I", len(msg)) + msg)
        host.stdin.flush()
        size, = struct.unpack("<I", host.stdout.read(4))
        assert 0 < size < 512
        url = json.loads(host.stdout.read(size))["url"]
        assert urlsplit(url).hostname == "127.0.0.1"
        p.goto(url)
        return p.evaluate("""async () => {
        const timer = ms=>new Promise(r=>setTimeout(r,ms))
        const next = ()=>new Promise(r=>requestAnimationFrame(r))
        const row = uid=>document.querySelector('[data-uid="'+uid+'"] .openRow')
        async function until(ok) {
          const t = performance.now()
          while(!ok()) {
            if(performance.now()-t>4000) throw Error('mail timeout')
            await next()
          }
        }
        async function click(uid){
          const t=performance.now()
          row(uid).click()
          await until(()=>active?.m.uid===uid && document.querySelector('#body').innerText.startsWith('Message') && document.querySelector('#body').offsetWidth>0)
          return Math.round(performance.now()-t)
        }
        await until(()=>row(65)?.offsetWidth)
        const first=await click(65)
        await until(()=>row(36)?.offsetWidth)
        await timer(360)
        const ready=await click(64)
        await timer(30)
        const hit=await click(65)
        await timer(30)
        row(40).click()
        await timer(50)
        const switchBack=await click(65)
        const again=await click(64)
        return {first,ready,hit,switchBack,again}
        }""")
    finally:
        p.close()
        host.stdin.close()
        assert host.wait(timeout=6) == 0


if __name__ == "__main__":
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=shutil.which("chromium"), headless=True)
        results = {b: [] for b in sys.argv[1:]}
        for _ in range(int(os.getenv("TRIALS", "5"))):
            for binary, rows in results.items():
                rows.append(series(browser, binary))
                print(binary, rows[-1], flush=True)
        for binary, rows in results.items():
            print("median", binary, {k: statistics.median(r[k] for r in rows) for k in rows[0]})
        browser.close()
