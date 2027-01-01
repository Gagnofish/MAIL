"""Measure switching, paging and search on the local synthetic IMAP fixture."""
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
        return p.evaluate("""async ([checkPoll,checkFolders,checkClear,pageWait]) => {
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
        if (pageWait>=0) {
          await until(()=>!partialPage && row(36)?.offsetWidth && !document.querySelector('#next').disabled)
          await timer(pageWait)
          const t=performance.now()
          document.querySelector('#next').click()
          await until(()=>validity && offset===30 && row(35)?.offsetWidth && row(6)?.offsetWidth)
          const page=Math.round(performance.now()-t)
          if (row(65) || document.querySelectorAll('.message').length!==30) throw Error("wrong second page")
          const open=await click(35)
          if (row(35).closest('.message').mail.unread) throw Error("no seen receipt")
          const start=performance.now()
          document.querySelector('#prev').click()
          await until(()=>validity && !offset && row(65)?.offsetWidth && row(36)?.offsetWidth)
          if (row(35) || document.querySelectorAll('.message.unread').length!==30) throw Error("stale return")
          return {page,open,back:Math.round(performance.now()-start)}
        }
        if (checkFolders) {
          await until(()=>!partialPage && document.querySelector('.mailbox[data-name="Archive"]'))
          await timer(2200)
          const t=performance.now()
          document.querySelector('#query').value="Subject"
          document.querySelector('#find').requestSubmit()
          await until(()=>validity && row(62)?.offsetWidth && document.querySelectorAll('.message').length===4)
          const search=Math.round(performance.now()-t)
          if (checkClear) {
            const start=performance.now()
            document.querySelector('#cancelSearch').click()
            await until(()=>validity && row(36)?.offsetWidth && document.querySelectorAll('.message').length===30)
            if (folder!=="INBOX" || searchTerms.length) throw Error("clear search did not restore inbox")
            return {search,clear:Math.round(performance.now()-start)}
          }
          const start=performance.now()
          document.querySelector('.mailbox[data-name="Archive"]').click()
          await until(()=>validity && folder==="Archive" && row(36)?.offsetWidth)
          if (document.querySelectorAll('.message').length!==30 || document.querySelector('#query').value)
            throw Error("search not cleared on folder switch")
          return {search,archive:Math.round(performance.now()-start)}
        }
        const first=await click(65)
        await until(()=>row(36)?.offsetWidth)
        await timer(360)
        const ready=await click(64)
        if (checkPoll) {
          await timer(3400)
          if (!canSync()) throw Error("not ready for inbox recheck")
          const before=lastCheck, t=performance.now()
          const sync=refreshList().then(()=>Math.round(performance.now()-t))
          await timer(35)
          if (!checking) throw Error("click did not overlap the server check")
          const during=await click(65)
          const refresh=await sync
          if (lastCheck===before || row(65).closest(".message").mail.unread || active.m.uid!==65)
            throw Error("flag refresh or selection failed")
          return {refresh,during}
        }
        await timer(30)
        const hit=await click(65)
        await timer(30)
        row(40).click()
        await timer(50)
        const switchBack=await click(65)
        const again=await click(64)
        return {first,ready,hit,switchBack,again}
        }""", [os.getenv("MAIL_POLL") == "1", os.getenv("MAIL_FOLDERS") == "1" or os.getenv("MAIL_CLEAR") == "1",
               os.getenv("MAIL_CLEAR") == "1", int(os.getenv("MAIL_PAGE_WAIT", "-1"))])
    finally:
        p.close()
        host.stdin.close()
        assert host.wait(timeout=6) == 0


if __name__ == "__main__":
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=shutil.which("chromium"), headless=True)
        results = {b: [] for b in sys.argv[1:]}
        for i in range(int(os.getenv("TRIALS", "5"))):
            for binary, rows in list(results.items())[::1 if i%2 == 0 else -1]:
                rows.append(series(browser, binary))
                print(binary, rows[-1], flush=True)
        for binary, rows in results.items():
            print("median", binary, {k: statistics.median(r[k] for r in rows) for k in rows[0]})
        browser.close()
