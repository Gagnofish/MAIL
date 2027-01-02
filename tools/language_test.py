"""Exercise both UIs without using an account or storing any mail."""
from shutil import which

from playwright.sync_api import sync_playwright
from browser_test import fixture, ORIGIN


def check(browser, width):
    p=browser.new_page(viewport={"width":width,"height":780},color_scheme="light" if width>800 else "dark")
    p.set_default_timeout(8500)
    errors=[]
    p.on("pageerror",lambda e:errors.append(str(e)))
    calls=[]
    state={}
    def route(r):
        if r.request.url!=ORIGIN+"/api":
            return fixture(r)
        q=r.request.post_data_json
        op=q["op"]
        calls.append(op)
        if op=="language":
            assert set(q)=={"op","language"}
            state["language"]=q["language"]
        if op in ("language","state"):
            return r.fulfill(json=state)
        if op=="list":
            return r.fulfill(json={"total":1,"validity":7,"move":True,"flags":True,"star":True,
                "folders":[{"name":"INBOX","role":"inbox"},{"name":"Drafts","role":"drafts"},
                           {"name":"Archive","role":"archive"},{"name":"Trash","role":"trash"}],
                "messages":[{"uid":1,"from":"demo@example.org","name":"Inbox","subject":"Archive","date":1750000000}]})
        if op=="read":
            return r.fulfill(json={"body":"Save Draft\nInbox · 归档","mail":{"to":"test@example.org"},"seen":True})
        if op in ("updateStatus","updateAuto"):
            return r.fulfill(json={"update":{"current":"1.16.5","auto":True,"managed":True,"state":"limited","retryAt":2100000000}})
        return r.fulfill(json={})
    p.route("**/*",route)
    def fits():
        overflow=p.evaluate("""() => [...document.querySelectorAll(
            'header button,dialog[open],button:not(.openRow),.panel,#batch,#typeset,#sidebar')].filter(
            el=>el.offsetWidth && el.scrollWidth>el.clientWidth+1 && !el.closest('#downloads,#uploads')
          ).map(b=>[b.id || b.className,b.scrollWidth,b.clientWidth])""")
        assert not overflow,(width,overflow)
    p.goto(ORIGIN+"/#"+"0"*64)
    p.wait_for_selector("#login")
    assert p.inner_text("#connect")=="Sign In"
    p.fill("#address","test@icloud.com")
    p.click("#loginLanguage")
    p.wait_for_function('uiLocale==="zh-CN"')
    assert p.input_value("#address")=="test@icloud.com" and p.inner_text("#connect")=="登录"
    p.click("#connect")
    assert p.inner_text("#authTitle")=="App 专用密码"
    fits()
    p.click("#cancelAuth")
    state["email"]="test@icloud.com"
    p.reload()
    for lang in ["zh-CN","en","zh-CN"]:
        zh=lang=="zh-CN"
        p.wait_for_selector(".openRow")
        assert p.inner_text("#boxName")==("收件箱" if zh else "Inbox")
        assert p.inner_text("#count")==("1 封邮件" if zh else "1 message")
        assert p.inner_text("#mailLanguage")==("English" if zh else "简体中文")
        assert p.evaluate('dateSuggestion("last week").join()===dateSuggestion("上周").join()')
        p.click("#selectBtn")
        p.check(".pickRow")
        fits()
        p.click("#selectBtn")
        p.click(".openRow")
        p.wait_for_selector("#body")
        assert p.inner_text("#subject")=="Archive" and p.inner_text("#name")=="Inbox"
        assert p.text_content("#body")=="Save Draft\nInbox · 归档"
        p.click("#more")
        assert p.inner_text("#archive")==("归档邮件" if zh else "Archive Message")
        fits()
        p.keyboard.press("Escape")
        p.click("#reply")
        assert p.inner_text("#send")==("发送" if zh else "Send")
        p.click("#formatText")
        fits()
        p.fill("#styledText","Example")
        p.click("#close")
        fits()
        p.click("#discardWrite")
        p.click("#openUpdates")
        # Sample status and rendered text together. An automatic check
        # can start between two Playwright calls and show progress again.
        expected="GitHub 暂时" if zh else "GitHub’s request"
        p.wait_for_function('''label => !updateJob && updateState?.state==="limited" &&
            document.getElementById("updateMessage").innerText.includes(label)''',arg=expected)
        fits()
        p.click("#finishUpdate")
        if len([op for op in calls if op=="language"])<=2:
            with p.expect_navigation():
                p.click("#mailLanguage")
    assert calls.count("language")==3 and not set(calls).intersection(["send","setup","forget","save","change"])
    assert not errors,errors
    p.close()
    print(width,"English and Simplified Chinese, reload, menus, draft, update and content isolation passed")


if __name__=="__main__":
    with sync_playwright() as pw:
        browser=pw.chromium.launch(executable_path=which("chromium"),headless=True)
        for width in (1366, 875, 390, 320):
            check(browser,width)
        browser.close()
