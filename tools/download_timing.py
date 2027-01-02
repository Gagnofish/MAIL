"""Measure explicit attachment clicks against the loopback IMAP simulator."""
import json
import os
import shutil
import statistics
import struct
import subprocess
import sys
from time import monotonic
from urllib.parse import urlsplit

from playwright.sync_api import sync_playwright


def trial(browser, binary):
    size = int(os.getenv("MAIL_DOWNLOAD_KIB", "8192"))
    switch_to = os.getenv("MAIL_DOWNLOAD_SWITCH")
    env = dict(os.environ, MAIL_TIMING="1", MAIL_CAPS="inline", MAIL_DOWNLOAD_KIB=str(size))
    host = subprocess.Popen([binary, "-test.run=^TestTimingTab$"], env=env,
                            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    page = browser.new_page()
    page.set_default_timeout(9000)
    errors, calls = [], []
    page.on("pageerror", lambda e: errors.append(str(e)))
    page.on("request", lambda r: calls.append(r.post_data_json["op"]) if urlsplit(r.url).path == "/api" else None)
    if os.getenv("MAIL_ATTACHMENT_KIB_S") or os.getenv("MAIL_DOWNLOAD_REFRESH"):
        page.on("console", lambda m: print(m.text, flush=True) if m.text.startswith(("progress ", "failed ")) else None)
    try:
        msg = b'{"op":"openWeb"}'
        host.stdin.write(struct.pack("<I", len(msg)) + msg)
        host.stdin.flush()
        count, = struct.unpack("<I", host.stdout.read(4))
        assert 0 < count < 512
        url = json.loads(host.stdout.read(count))["url"]
        assert urlsplit(url).hostname == "127.0.0.1"
        page.goto(url)
        page.locator('[data-uid="65"] .openRow').click()
        page.wait_for_selector("#downloads button")
        if switch_to == "folder":
            page.wait_for_selector('.mailbox[data-name="Archive"]', state="attached")
        page.wait_for_timeout(int(os.getenv("MAIL_DOWNLOAD_WAIT", "1800")))
        assert "download" not in calls
        timeout = 1150000 if os.getenv("MAIL_ATTACHMENT_KIB_S") else 55000
        with page.expect_download(timeout=timeout) as event:
            start = monotonic()
            page.evaluate("""refresh => {
                const button = document.querySelector("#downloads button")
                const status = document.querySelector("#transfers")
                window.measure = {start: performance.now(), progress: []}
                new MutationObserver(() => {
                    const match=button.textContent.match(/(\\d+)%/)
                    const value=status?.querySelector("progress")?.value || (match && Number(match[1]))
                    const label=status?.querySelector(".transferStatus")?.textContent || ""
                    if (status?.querySelector(".failed")) {
                        measure.failed=label
                        console.info("failed "+label)
                    }
                    if (!measure.bytes && (value || /[0-9] (?:[KM]?B)/.test(label)))
                        measure.bytes = performance.now()-measure.start
                    if (value && value!==measure.progress.at(-1)) {
                        if (!measure.progress.length) measure.first = performance.now() - measure.start
                        measure.progress.push(value)
                        if (value%10===0) console.info("progress "+value+"% at "+Math.round((performance.now()-measure.start)/1000)+"s")
                        if (refresh && value>=65) {
                            refresh=false
                            measure.refreshed=true
                            refreshList()
                        }
                    }
                }).observe(status || button, {childList:true,subtree:true,attributes:true,attributeFilter:["value"]})
                button.click()
            }""", bool(os.getenv("MAIL_DOWNLOAD_REFRESH")))
            if switch_to in ("1", "folder"):
                page.wait_for_timeout(60)
                page.evaluate("""target => {
                    measure.clicked = performance.now()
                    document.querySelector(target).click()
                }""", '.mailbox[data-name="Archive"]' if switch_to == "folder" else '[data-uid="64"] .openRow')
                switch = page.evaluate("""archive => new Promise((resolve,reject)=>{
                    function frame() {
                        if (archive ? folder==='Archive' && validity===42 && document.querySelectorAll('.openRow').length===30
                                    : active?.m.uid===64 && active.body.startsWith('Message') && document.querySelector('#body').offsetWidth)
                            resolve(performance.now()-measure.clicked)
                        else if(performance.now()-measure.clicked>9000) reject(Error("Switch timed out"))
                        else requestAnimationFrame(frame)
                    }
                    frame()
                })""", switch_to == "folder")
            failure = page.evaluate("""timeout => new Promise((resolve, reject) => {
                function check() {
                    if (measure.failed || measure.progress.at(-1)===100) return resolve(measure.failed)
                    if (performance.now()-measure.start>timeout) return reject(Error("No transfer result"))
                    setTimeout(check, 16)
                }
                check()
            })""", timeout)
            assert not failure, failure
        download = event.value
        assert download.suggested_filename == "example.pdf"
        data = download.path().read_bytes()
        elapsed = round(1000 * (monotonic() - start))
        assert data == bytes(range(256)) * (4 * size), len(data)
        progress = page.evaluate("window.measure")
        assert not errors, errors
        if os.getenv("MAIL_DOWNLOAD_REFRESH"):
            assert progress.get("refreshed") and calls.count("list") > 1, calls
        assert progress["progress"] and progress["progress"] == sorted(progress["progress"]) and progress["progress"][-1] == 100
        result = dict(bytes=round(progress["bytes"]), first=round(progress["first"]), saved=elapsed,
                      posts=calls.count("download"))
        if switch_to in ("1", "folder"):
            result["switch"] = round(switch)
    finally:
        page.close()
        host.stdin.close()
        assert host.wait(timeout=8) == 0
        log = host.stderr.read().decode().splitlines()
    wire = 0
    for line in log:
        name, offset, n = line.split()
        assert name == "attachment" and int(offset) == wire, line
        wire += int(n)
    encoded = ((len(data) + 2) // 3) * 4
    assert wire == encoded + 2 * ((encoded - 1) // 76)
    result["ranges"] = len(log)
    if os.getenv("MAIL_BREAK_WIRE"):
        assert len(log) == 2 and int(log[1].split()[1]) == int(os.environ["MAIL_BREAK_WIRE"]), log
    return result


if __name__ == "__main__":
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=shutil.which("chromium"), headless=True)
        results = {b: [] for b in sys.argv[1:]}
        for i in range(int(os.getenv("TRIALS", "5"))):
            for binary, rows in list(results.items())[::1 if i % 2 == 0 else -1]:
                rows.append(trial(browser, binary))
                print(binary, rows[-1], flush=True)
        for binary, rows in results.items():
            print("median", binary, {k: statistics.median(r[k] for r in rows) for k in rows[0]})
        browser.close()
