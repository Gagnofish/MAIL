"""Check download progress, retries and browser handoff without a mailbox."""
from pathlib import Path
import os
from shutil import which

from playwright.sync_api import sync_playwright

from browser_test import EDGE, ORIGIN, fixture


def check(browser, width, language):
    zh = language == "zh-CN"
    page = browser.new_page(viewport={"width": width, "height": 760}, color_scheme="dark" if zh else "light")
    page.set_default_timeout(5500)
    issues, saves = [], []
    page.on("pageerror", lambda e: issues.append(str(e)))
    page.on("download", lambda d: saves.append(d.suggested_filename))
    account = {"email": "test@icloud.com", "language": language}

    def route(r):
        req = r.request
        if req.url == ORIGIN + "/mail":
            return r.fulfill(path=EDGE / "index.html", content_type="text/html")
        if req.url == ORIGIN + "/start":
            return r.fulfill(json={**account, "session": "c"*64})
        if req.url != ORIGIN + "/api":
            return fixture(r)
        q = req.post_data_json
        if q["op"] == "state":
            return r.fulfill(json=account)
        if q["op"] == "list":
            return r.fulfill(json={"total": 2, "validity": 42, "folders": [{"name": "INBOX", "role": "inbox"}],
                                   "messages": [{"name": "Sam", "subject": "Documents", "uid": 7, "attachment": True},
                                                {"name": "Alex", "subject": "Plans", "uid": 6}]})
        if q["op"] == "read":
            files = [{"part": 1002, "name": "Report 2027.pdf", "approx": 8000000},
                     {"part": 1003, "name": "Example " * 18 + ".zip", "size": 4096}] if q["uid"] == 7 else []
            return r.fulfill(json={"seen": True, "body": "Hello", "mail": {"files": files}})
        return r.fulfill(json={})

    page.route("**/*", route)
    page.goto(ORIGIN + "/mail#local")
    page.locator(".openRow").first.click()
    page.wait_for_selector("#downloads button")
    page.evaluate("""() => {
      window.pendingFiles=[];
      window.hints=[];
      const priorApi=api;
      api=(op,...args)=>{
        if (["hint","ahead"].includes(op)) hints.push(op);
        return priorApi(op,...args);
      };
      window.revoked=[];
      const startTimer=window.setTimeout;
      window.transferTimers={};
      window.setTimeout=(callback,ms,...args)=>{
        if ([8000,60000,120000].includes(ms)) transferTimers[ms]=callback;
        return startTimer(callback,ms,...args);
      };
      const release=URL.revokeObjectURL;
      URL.revokeObjectURL=url=>{revoked.push(url);release.call(URL,url)};
      const real=window.fetch;
      window.fetch=(url,args)=>{
        if(url!=="/api" || JSON.parse(args.body).op!=="download") return real(url,args);
        if(args.headers.Accept!=="application/octet-stream, application/json" ||
           args.headers["X-Mail-Session"]!=="c".repeat(64) || args.cache!=="no-store" ||
           args.credentials!=="omit" || args.method!=="POST") throw Error("wrong transport");
        const body=new ReadableStream({start(controller){
          pendingFiles.push(controller);
          args.signal.addEventListener("abort",()=>{try{controller.error(Error("aborted"))}catch{}});
        }});
        return Promise.resolve(new Response(body,{headers:{
          "Content-Type":"application/octet-stream","X-Mail-Name":encodeURIComponent("Report 2027.pdf"),
          "X-Mail-Bytes":"8000000"}}))
      };
    }""")

    def fits():
        assert page.evaluate("""() => {
            const box=document.querySelector("#transfers")
            return box.clientWidth>=innerWidth-1 && box.offsetHeight>0 &&
              box.scrollWidth<=box.clientWidth+1 && [...box.querySelectorAll("button:not([hidden])")].every(b=>{
                const r=b.getBoundingClientRect()
                return r.x>=0 && r.right<=innerWidth+1 && b.scrollWidth<=b.clientWidth+1
              })
        }"""), page.inner_text("#transfers")

    def shot(name):
        if os.getenv("MAIL_TEST_SHOTS"):
            page.screenshot(path=Path(os.environ["MAIL_TEST_SHOTS"]) / f"{name}-{width}-{language}.png")

    row = page.locator(".transfer")
    buttons = page.locator("#downloads button")
    # Start with 20 KB/s. Then deliver two extra four-second ranges at
    # once, every four seconds. The long-term effective rate is 60 KB/s.
    page.evaluate("window.elapsed=0; performance.now=()=>elapsed")
    buttons.first.click()
    page.wait_for_function("pendingFiles.length===1")
    assert page.is_disabled("#mailLanguage")
    page.evaluate("hints.length=0; nearby(listRows()[1]); prepareMore(0)")
    page.wait_for_timeout(70)
    assert page.evaluate("hints") == [], "speculative transfer stole download bandwidth"
    rates = page.evaluate("""async () => {
        const rates=[];
        for (let second=1; second<=44; second++) {
            elapsed=second*1000;
            const burst=second>16 && second%4===0;
            pendingFiles[0].enqueue(new Uint8Array(burst ? 180000 : 20000));
            await Promise.resolve();
            rates.push(document.querySelector(".transferStatus").textContent.split(" · ").at(-1));
        }
        delete performance.now;
        return rates;
    }""")
    assert rates[:16] == ["20 KB/s"] * 16, rates
    assert rates[19:32:4] == ["30 KB/s", "40 KB/s", "50 KB/s", "60 KB/s"], rates
    assert rates[31:] == ["60 KB/s"] * 13, rates
    assert row.locator("progress").evaluate("el=>el.value") == 25
    assert buttons.first.is_disabled() and "25%" in row.inner_text() and "2 MB" in row.inner_text()
    check_leave = """() => {
        const event = new Event('beforeunload', {cancelable:true})
        window.dispatchEvent(event)
        return event.defaultPrevented
    }"""
    assert page.evaluate(check_leave)
    fits()
    shot("running")
    if width > 760:
        page.locator(".openRow").last.click()
        page.wait_for_function("active?.m.uid===6")
        assert row.is_visible() and "25%" in row.inner_text()
        page.locator(".openRow").first.click()
        page.wait_for_selector("#downloads button")
        assert buttons.first.is_disabled() and "25%" in buttons.first.inner_text()
    buttons.last.click()
    assert row.count() == 2 and len(saves) == 0
    assert page.evaluate("pendingFiles.length") == 1
    fits()
    row.last.get_by_text("取消" if zh else "Cancel").click()
    assert row.count() == 1
    page.evaluate("pendingFiles[0].error(Error('simulated interruption'))")
    row.get_by_text("重试" if zh else "Retry").wait_for()
    assert not saves and buttons.first.is_enabled()
    assert page.is_enabled("#mailLanguage")
    page.wait_for_function("hints.includes('ahead')")
    fits()
    shot("failed")
    row.get_by_text("重试" if zh else "Retry").click()
    page.wait_for_function("pendingFiles.length===2")
    with page.expect_download() as completed:
        page.evaluate("""() => {
            pendingFiles[1].enqueue(new Uint8Array([0,1,2,255]))
            pendingFiles[1].close()
        }""")
    assert completed.value.path().read_bytes() == bytes([0, 1, 2, 255])
    assert "Ctrl+J" in row.inner_text() and "Report 2027.pdf" in row.inner_text()
    assert ("在文件夹中显示" if zh else "Show in folder") in row.inner_text()
    assert not page.evaluate(check_leave)
    assert page.is_enabled("#mailLanguage")
    fits()
    shot("finished")
    with page.expect_download() as second:
        row.get_by_text("再次保存" if zh else "Save Again").click()
    assert second.value.path().read_bytes() == bytes([0, 1, 2, 255])
    assert page.evaluate("pendingFiles.length") == 2
    # Clicking the original attachment again must reuse the completed file,
    # even when reopening the message has rebuilt its attachment buttons.
    if width > 760:
        page.locator(".openRow").last.click()
        page.wait_for_function("active?.m.uid===6")
        page.locator(".openRow").first.click()
        page.wait_for_selector("#downloads button")
    with page.expect_download() as repeated:
        buttons.first.click()
    assert repeated.value.path().read_bytes() == bytes([0, 1, 2, 255])
    assert row.count() == 1 and page.evaluate("pendingFiles.length") == 2
    page.evaluate("transferTimers[120000]()")
    assert page.evaluate("revoked.length") == 1 and "Ctrl+J" in row.inner_text()
    assert row.get_by_text("再次保存" if zh else "Save Again").is_hidden()
    if zh:
        row.locator(".dismiss").click()
        assert page.is_hidden("#transfers") and page.evaluate("revoked.length") == 1
    # Expiry alone (or explicit dismissal) requires a fresh request.
    buttons.first.click()
    page.wait_for_function("pendingFiles.length===3")
    row.get_by_text("取消" if zh else "Cancel").click()
    assert buttons.first.is_enabled() and page.is_hidden("#transfers")
    assert page.is_enabled("#mailLanguage")
    buttons.last.click()
    page.wait_for_function("pendingFiles.length===4")
    page.evaluate("transferTimers[8000]()")
    assert ("等待 iCloud" if zh else "Waiting for iCloud") in row.inner_text()
    fits()
    page.evaluate("transferTimers[60000]()")
    row.get_by_text("重试" if zh else "Retry").wait_for()
    assert "60" in row.inner_text() and not page.evaluate(check_leave)
    fits()
    row.get_by_text("重试" if zh else "Retry").click()
    page.wait_for_function("pendingFiles.length===5")
    page.evaluate("clearMail()")
    assert page.is_hidden("#transfers") and not page.locator(".transfer").count()
    assert not issues, issues
    assert saves == ["Report 2027.pdf"] * 3, saves
    page.close()
    print(width, language, "speed, progress, interruption, retry, save again, queue, cancellation and cleanup passed")


if __name__ == "__main__":
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        for size, lang in [(1366, "en"), (1280, "zh-CN"), (390, "zh-CN"), (320, "en")]:
            check(browser, size, lang)
        browser.close()
