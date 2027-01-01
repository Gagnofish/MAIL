"""Exercise the MAIL page in Chromium with a synthetic mailbox and no network."""
from pathlib import Path
from shutil import which
from urllib.parse import urlsplit

from playwright.sync_api import sync_playwright

EDGE = Path(__file__).resolve().parents[1] / "edge"
ORIGIN = "http://127.0.0.1:8123"


def fixture(route):
    req = route.request
    name = urlsplit(req.url).path[1:] or "index.html"
    if not req.url.startswith(ORIGIN + "/"):
        return route.abort()
    if name in ("app.js", "style.css", "icon.svg", "index.html"):
        return route.fulfill(path=EDGE / name)
    if name == "api" and req.post_data_json["op"] == "state":
        return route.fulfill(json={})
    return route.abort()


def check(p):
    p.route("**/*", fixture)
    p.goto(ORIGIN + "/#" + "0" * 64)
    p.wait_for_selector("#login")
    p.evaluate("""async () => {
      window.calls = [];
      window.mock = {};
      window.rows = [1,2,3].map(uid=>({uid,unread:true,date:1700000000,
        subject:"Test "+uid,from:"writer@example.org",starred:false}));
      window.listing = () => ({validity:3,move:true,flags:true,total:rows.length,
        messages:structuredClone(rows),folders:[
          {role:"inbox",name:"INBOX"},{role:"sent",name:"Sent"},
          {role:"archive",name:"Archive"},{role:"trash",name:"Trash"}
        ]});
      api = async (op,q={})=>{
        calls.push({op,...q});
        if (mock[op]) return mock[op](q);
        if (op==="list") return listing();
        if (op==="state") return {email};
        if (op==="read") return {seen:true,body:"content "+q.uid,mail:{
          reply:"team@example.org",to:"A@example.org, me@icloud.com, b@example.org",
          cc:"a@example.org, c@example.org",bcc:"private@example.org"}};
        return {};
      };
      email = "me@icloud.com";
      showMail();
    }""")
    wait = p.wait_for_function
    run = p.evaluate
    wait("validity===3")
    p.select_option("#folders", "Sent")
    p.locator(".message").first.click()
    p.click("#reply")
    assert p.input_value("#to") == "A@example.org"
    p.click("#close")
    p.click("#more")
    p.click("#replyAll")
    assert p.input_value("#to") == "A@example.org, b@example.org"
    assert p.input_value("#cc") == "c@example.org" and not p.input_value("#bcc")
    p.click("#close")
    p.select_option("#folders", "INBOX")
    p.locator(".message").first.click()
    p.click("#reply")
    assert p.input_value("#to") == "team@example.org"
    p.fill("#text", "Keep this text")
    run("() => {mock.send=()=>({error:'uncertain'})}")
    p.click("#send")
    run("""() => {
      window.dispatchEvent(new Event("online"));
      window.dispatchEvent(new Event("online"));
    }""")
    assert run("reconnect && !retryTimer")
    p.click("#send")
    wait('document.activeElement.id==="cancelResend"')
    p.keyboard.press("Enter")
    assert p.input_value("#text") == "Keep this text"
    assert run("calls.filter(x=>x.op==='send').length") == 1
    run("() => {mock.send=()=>{throw new Error('offline')}}")
    p.click("#send")
    p.click("#doResend")
    p.click("#send")
    p.keyboard.press("Escape")
    assert run("calls.filter(x=>x.op==='send').length") == 2
    run("delete mock.send")
    p.click("#send")
    p.click("#doResend")
    wait('!$("write").open')
    assert run("new Set(calls.filter(x=>x.op==='send').map(x=>x.sendID)).size") == 3
    print("Sent, Reply-To, Cc/Bcc, duplicate send protection and explicit retry passed")

    run("""() => {
      mock.list=()=>new Promise(resolve=>window.finishList=resolve);
      mock.read=q=>q.uid===2 ? new Promise(resolve=>window.finishBody=resolve)
        : {body:"other",seen:true};
      mock.receipt=()=>new Promise(resolve=>window.finishSeen=resolve);
      refreshList();
      document.querySelector('[data-uid="2"]').click();
    }""")
    wait("!!window.finishBody")
    run("""() => {
      rows.unshift({...rows[0],uid:4});
      finishList(listing());
      delete mock.list;
    }""")
    wait('!checking && $("list").children.length===4')
    assert p.locator(".message.active").get_attribute("data-uid") == "2"
    p.locator('[data-uid="3"]').click()
    run("finishBody({receipt:55,body:'older'})")
    wait("active?.m.uid===3 && !!window.finishSeen")
    assert not p.locator('[data-uid="2"].unread').count()
    run("finishSeen({seen:false})")
    wait("""!!document.querySelector('[data-uid="2"].unread')""")
    assert p.inner_text("#body") == "other" and not p.locator(".active.unread").count()
    run("""() => {
      mock.list=()=>new Promise(resolve=>window.finishList=resolve);
      mock.read=()=>({receipt:56,body:"read"});
      refreshList();
    }""")
    p.locator('[data-uid="2"]').click()
    wait("active?.m.uid===2")
    run("finishList(listing())")
    wait("!checking")
    assert not p.locator(".active.unread").count()
    run("""async () => {
      delete mock.list;
      await change('unread');
      finishSeen({seen:true});
    }""")
    wait("!changing")
    assert p.locator(".active.unread").count()
    print("Refresh during open, stale flags, late receipts and manual unread passed")

    run("""() => {
      delete mock.read;
      mock.change=()=>new Promise(resolve=>window.finishMove=resolve);
      window.other=$("list").lastElementChild;
      calls.length=0;
      change("move","Archive");
    }""")
    p.locator('[data-uid="3"]').click()
    wait("active?.m.uid===3")
    run("finishMove({})")
    wait("!changing")
    assert run("""other===$("list").lastElementChild && active.m.uid===3 &&
                  !calls.some(x=>x.op==="list") && pageTotal===3""")
    run("""async () => {
      mock.change=()=>({error:'action'});
      await change("move","Trash");
    }""")
    assert p.locator(".message").count() == 3 and p.locator(".active").count()
    run("delete mock.change")
    p.click("#more")
    p.click("#trash")
    wait("!changing && pageTotal===2 && !active")
    assert not run("calls.some(x=>x.op==='list')")
    print("Archive, rejected move and trash retained unrelated rows without reloading")

    run("""() => {
      mock.list=()=>({error:"network"});
      search="test";
      folder="Sent";
      load();
    }""")
    wait("reconnect && !validity")
    run("""() => {
      delete mock.list;
      window.dispatchEvent(new Event("online"));
    }""")
    wait("!reconnect && validity===3")
    assert run("calls.at(-1).folder==='Sent' && calls.at(-1).search==='test'")
    run("() => {mock.read=()=>({error:'network'})}")
    p.locator(".message").first.click()
    wait("reconnect && !!failedRead")
    run("delete mock.read")
    wait("active?.m.uid===4 && !reconnect")
    run("""async () => {
      lastCheck=0;
      calls.length=0;
      await resumeInbox(true);
    }""")
    assert run("calls.filter(x=>x.op==='list').length===1")
    run("""async () => {
      mock.list=()=>({error:"auth"});
      await refreshList(false,true);
      calls.length=0;
      window.dispatchEvent(new Event("online"));
    }""")
    assert run("authFailed && !reconnect && calls.length===0")
    print("Folder, search, body and wake recovery passed, no retry after login rejection")

    run("""() => {
      active.d.files=[{name:"report.pdf",part:1,approx:15000000}];
      mock.estimate=()=>({error:"mailSize"});
      compose("forward");
    }""")
    wait('$("fileSize").classList.contains("over")')
    assert not run("overLimit")
    run("files[0].size=15000000; delete files[0].approx; showFiles()")
    assert run("overLimit")
    print("Approximate sizes warn, known oversized attachments stop before download")



def check_reader(p):
    """The fixture also blocks any request outside the local test and two mock images."""
    key = "mailasset-" + "d" * 32 + "-r0"
    logo = "https://www.gstatic.com/images/branding/googlelogo/2x/googlelogo_color_74x24dp.png"
    avatar = "https://avatars.githubusercontent.com/u/123?s=32&v=4"
    images = []
    calls = []
    template = (
        '<div style="margin:auto;max-width:500px;border-radius:20px;background:#f7f9fc;text-align:center">'
        f'<img alt="Logo" src="{key}" width="85" height="28">'
        '<div style="font-size:26px;font-weight:500">Complete setup</div>'
        '<a style="background:#1155cc;color:white;border-radius:28px;padding:16px;display:inline-block" '
        'href="https://example.org/setup">Get started</a></div>'
    )
    comment = (
        f'<p><img alt="@User" src="{key}" width="16" height="16">'
        '<strong>Sample</strong> left a comment</p><p>Thank you for building it!</p>'
        '<a href="https://example.org/">View the project</a>'
    )
    # The application inserts the pending-image placeholder before display.
    def respond(route):
        req = route.request
        if req.url in (logo, avatar):
            images.append((req.url, req.all_headers().get("referer")))
            return route.fulfill(path=EDGE / "icon128.png", content_type="image/png",
                                 headers={"Cross-Origin-Resource-Policy": "cross-origin"})
        if req.url == ORIGIN + "/mail":
            return route.fulfill(path=EDGE / "index.html", content_type="text/html", headers={
                "Cross-Origin-Opener-Policy": "same-origin",
                "Cross-Origin-Embedder-Policy": "credentialless",
                "Referrer-Policy": "no-referrer",
            })
        if req.url == ORIGIN + "/start":
            return route.fulfill(json={"session":"a"*64})
        if req.url != ORIGIN + "/api":
            return fixture(route)
        q = req.post_data_json
        calls.append(q["op"])
        result = {}
        if q["op"] == "state":
            result = {"email":"demo@icloud.com"}
        if q["op"] == "list":
            result = {"total":2, "validity":1, "messages":[
                {"uid":1,"subject":"Setup"}, {"uid":2,"subject":"Comment"}]}
        if q["op"] == "read":
            body = template if q["uid"] == 1 else comment
            result = {"seen":True, "view":{"html":body, "ticket":"test", "remote":[key]}}
        if q["op"] == "pictures":
            pic = logo if q["uid"] == 1 else avatar
            result = {"failures":[{"key":key,"reason":"dns","public":pic}]}
        return route.fulfill(json=result)

    p.route("**/*",respond)
    p.goto(ORIGIN + "/mail#" + "B"*26)
    p.wait_for_selector(".message")
    assert p.url == ORIGIN + "/mail"
    p.reload()
    p.locator(".message").first.click()
    p.wait_for_selector(".letterPage iframe:visible")
    assert p.locator(".letterPage iframe").evaluate(
        "(el)=>el.contentWindow.credentialless && el.contentDocument.images[0].naturalWidth===128")
    assert p.locator(".letterPage a").get_attribute("href") == "https://example.org/setup"
    assert p.locator(".letterPage a").evaluate("(a)=>getComputedStyle(a).borderRadius")=="28px"
    p.emulate_media(color_scheme="dark")
    p.locator(".message").last.click()
    p.wait_for_selector(".letterPage.simple iframe:visible")
    target=p.locator(".letterPage p").last
    assert target.evaluate("(el)=>el.translate && el.ownerDocument===document")
    assert not p.locator("#sidebar").evaluate("(el)=>el.translate")
    target.evaluate("(el)=>el.textContent='感谢你的贡献！'")
    p.set_viewport_size({"width":1050,"height":800})
    p.wait_for_timeout(150)
    assert target.inner_text()=="感谢你的贡献！"
    assert p.locator(".letterPage a").get_attribute("href")=="https://example.org/"
    assert images == [(logo,None),(avatar,None)] and "setup" not in calls

    # Use a square fixture for both small icons and wide illustrations.
    # A percentage must stay relative as the column and viewport resize.
    p.evaluate("""(key) => {
        resetView();
        showRich({html:'<div style="width:80%"><img width="60%" src="'+key+'"><img width="100%" src="'+key+'"><img height="24" src="'+key+'"></div>',
            ticket:"test",remote:[key]}, {uid:1});
    }""", key)
    p.locator(".letterPage iframe").nth(2).wait_for(state="visible")
    for viewport in (1120, 1490, 890):
        p.set_viewport_size({"width":viewport,"height":860})
        p.wait_for_timeout(180)
        boxes=p.locator(".letterPage iframe").evaluate_all("""(frames)=>frames.map(f=>[
             f.offsetWidth, f.offsetHeight, f.parentElement.clientWidth
        ])""")
        assert len(boxes)==3 and all(abs(w-h)<=1 for w,h,_ in boxes),boxes
        assert abs(boxes[0][0]-boxes[0][2]*.6)<2 and abs(boxes[1][0]-boxes[1][2])<2,boxes
        assert boxes[2][:2]==[24,24],boxes
    print("Percentage artwork and fixed-height icons preserve their proportions after resizing")
    print("Local page, translated text, link preservation, responsive cards and isolated images passed")


if __name__ == "__main__":
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        page = browser.new_page()
        errors = []
        page.on("pageerror", lambda exc: errors.append(str(exc)))
        page.set_default_timeout(6000)
        try:
            check(page)
            reader = browser.new_page()
            reader.set_default_timeout(6000)
            reader.on("pageerror", lambda exc: errors.append(str(exc)))
            check_reader(reader)
        finally:
            browser.close()
            assert not errors, errors
