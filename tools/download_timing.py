"""Measure explicit attachment clicks against the loopback IMAP simulator."""
import json
import os
import shutil
import statistics
import struct
import subprocess
import sys
from tempfile import TemporaryFile
from time import monotonic
from urllib.parse import urlsplit

from playwright.sync_api import sync_playwright


def verify_ranges(lines, byte_count):
    """Every encoded byte must arrive exactly once, including after a reconnect."""
    ranges, breaks, peak = [], [], None
    for line in lines:
        name, *args = line.split()
        if name == "peak":
            peak, = map(int, args)
            continue
        assert name in ("attachment", "break"), line
        offset, n = map(int, args)
        (ranges if name == "attachment" else breaks).append((offset, n))
    wire = 0
    for offset, n in sorted(ranges):
        assert offset == wire and n > 0, (wire, offset, n)
        wire += n
    encoded = ((byte_count + 2) // 3) * 4
    assert wire == encoded + 2 * ((encoded - 1) // 76), wire
    absolute = int(os.getenv("MAIL_BREAK_WIRE", "0"))
    segment = int(os.getenv("MAIL_BREAK_SEGMENT", "0"))
    if peak is None:  # Older timing binaries only recorded attachment intervals.
        assert not segment
        if absolute:
            assert len(ranges) == 2 and ranges[1][0] == absolute, ranges
        return {"ranges": len(ranges)}
    assert peak > 0
    if absolute or segment:
        (offset, n), = breaks
        assert (offset, n) in ranges and any(start == offset + n for start, _ in ranges)
        if absolute:
            assert offset + n == absolute
        if segment:
            assert offset > 0 and n == segment
    else:
        assert not breaks
    return {"ranges": len(ranges), "peak": peak}


def trial(browser, binary):
    size = int(os.getenv("MAIL_DOWNLOAD_KIB", "8192"))
    switch_to = os.getenv("MAIL_DOWNLOAD_SWITCH")
    env = dict(os.environ, MAIL_TIMING="1", MAIL_CAPS="inline", MAIL_DOWNLOAD_KIB=str(size))
    limited = os.getenv("MAIL_ATTACHMENT_KIB_S") or os.getenv("MAIL_SHARED_KIB_S")
    # Hundreds of range records can fill a small stderr pipe before the client exits.
    trace = TemporaryFile()
    host = subprocess.Popen([binary, "-test.run=^TestTimingTab$"], env=env,
                            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=trace)
    page = browser.new_page()
    page.set_default_timeout(9000)
    errors, calls = [], []
    page.on("pageerror", lambda e: errors.append(str(e)))
    page.on("request", lambda r: calls.append(r.post_data_json["op"]) if urlsplit(r.url).path == "/api" else None)
    if limited or os.getenv("MAIL_DOWNLOAD_REFRESH"):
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
        timeout = 1150000 if limited else 55000
        with page.expect_download(timeout=timeout) as event:
            start = monotonic()
            page.evaluate("""refresh => {
                const button = document.querySelector("#downloads button")
                const status = document.querySelector("#transfers")
                window.measure = {start: performance.now(), progress: []}
                new MutationObserver(() => {
                    const match=button.textContent.match(/(\\d+)%/)
                    const value=status ? status.querySelector("progress")?.value : (match && Number(match[1]))
                    const label=status?.querySelector(".transferStatus")?.textContent || ""
                    if (status?.querySelector(".failed")) {
                        measure.failed=label
                        console.info("failed "+label)
                    }
                    if (!measure.bytes && (value || /[0-9] (?:[KM]?B)/.test(label)))
                        measure.bytes = performance.now()-measure.start
                    if (value && value!==measure.progress.at(-1)) {
                        if (!measure.progress.length) measure.first = performance.now() - measure.start
                        const previous = measure.progress.at(-1) || 0
                        measure.progress.push(value)
                        if (Math.floor(value/10)>Math.floor(previous/10))
                            console.info("progress "+value+"% at "+Math.round((performance.now()-measure.start)/1000)+"s")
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
                      posts=calls.count("download"), KiB_s=round(size * 1000 / elapsed, 1))
        if switch_to in ("1", "folder"):
            result["switch"] = round(switch)
    finally:
        page.close()
        host.stdin.close()
        code = host.wait(timeout=8)
        trace.seek(0)
        log = trace.read().decode().splitlines()
        trace.close()
        assert code == 0, "\n".join(log)
    result.update(verify_ranges(log, len(data)))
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
