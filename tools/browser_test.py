"""Exercise the MAIL page in Chromium with a synthetic mailbox and no network."""
from pathlib import Path
from shutil import which
from urllib.parse import urlsplit

from playwright.sync_api import sync_playwright

EDGE = Path(__file__).resolve().parents[1] / "cmd" / "mail" / "edge"
ORIGIN = "http://127.0.0.1:8123"


def fixture(route):
    req = route.request
    name = urlsplit(req.url).path[1:] or "index.html"
    if not req.url.startswith(ORIGIN + "/"):
        return route.abort()
    if name == "bookmark":
        return route.fulfill(path=EDGE / "index.html", content_type="text/html")
    if name == "app.js" and urlsplit(req.frame.url).path == "/bookmark":
        # Use the actual page and script, with only the extension-specific
        # environment supplied by the fixture. No profile or native host.
        script = (EDGE / "app.js").read_text()
        return route.fulfill(content_type="text/javascript", body="""
            const reason = new URL(location.href).searchParams.get("failure");
            window.startupCalls = [];
            window.promptShown = false;
            new MutationObserver(() => {
              if (document.querySelector("#toast:not([hidden]),dialog[open],:popover-open")) {
                window.promptShown = true;
              }
            }).observe(document.body, {attributes:true,subtree:true,attributeFilter:["hidden","open"]});
            const runtime = {
              async sendMessage({op}) {
                startupCalls.push(op);
                if (reason==="worker") throw new Error("Worker unavailable");
                if (reason) return {event:"unavailable",reason};
                return {event:"open",url:location.origin+"/mail#"+"B".repeat(26)};
              },
              getManifest:()=>(""" + (EDGE / "manifest.json").read_text() + """),
              connect:()=>{throw new Error("Worker unavailable")},
              connectNative() {
                let respond;
                return {onMessage:{addListener(fn){respond=fn}},onDisconnect:{addListener(){}},
                  postMessage({op,call}) {
                    startupCalls.push(op);
                    const result=op==="state" ? {email:"demo@icloud.com"} :
                      op==="list" ? {total:1,validity:1,messages:[{uid:1,subject:"Test"}]} : {};
                    respond({call,result});
                  }};
              }
            };
            ((location, chrome) => {
        """ + script + """
            })({protocol:"chrome-extension:",hash:"",replace:url=>window.location.replace(url)}, {runtime});
        """)
    if name in ("app.js", "style.css", "icon.svg", "index.html"):
        return route.fulfill(path=EDGE / name)
    if name == "api" and req.post_data_json["op"] == "state":
        return route.fulfill(json={"language":"zh-CN"})
    return route.abort()


def check_fallback(p):
    p.route("**/*", fixture)
    prompts = []
    p.on("dialog", lambda d: (prompts.append(d.type), d.dismiss()))
    p.on("popup", lambda tab: prompts.append(tab.url))
    for reason in ("listen", "timeout", "worker"):
        p.goto(ORIGIN + "/bookmark?failure=" + reason)
        p.wait_for_selector(".message")
        calls = p.evaluate("window.startupCalls")
        assert calls[0] == "openWeb" and calls.count("state") == calls.count("list") == 1
        assert not p.locator("#toast:visible, dialog[open], :popover-open, #onboard:visible").count()
        assert not prompts and not p.evaluate("window.promptShown")
    p.close()
    print("Silent fallback to extension inbox after local launch or worker failure passed")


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
    p.click('[data-name="Sent"]')
    p.locator(".message").first.click()
    p.click("#reply")
    assert p.input_value("#to") == "A@example.org"
    p.click("#close")
    p.click("#more")
    p.click("#menuReplyAll")
    assert p.input_value("#to") == "A@example.org, b@example.org"
    assert p.input_value("#cc") == "c@example.org" and not p.input_value("#bcc")
    p.click("#close")
    p.click('[data-name="INBOX"]')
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
    assert not p.locator(".message .answered").count()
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
    assert run("""calls.filter(c=>c.op==='send').every(c=>
        c.folder==='INBOX' && c.uid===1 && c.validity===3 && c.change==='answered')""")
    assert p.locator(".message.active .answered").count()==1
    p.click("#forward")
    p.fill("#to","friend@example.org")
    p.click("#send")
    wait('!$("write").open')
    assert run("calls.filter(c=>c.op==='send').at(-1).change==='forwarded'")
    assert p.locator(".message.active .forwarded").count()==1
    p.click("#new")
    assert run("composeSource===null")
    p.click("#close")
    print("Sent, Reply-To, Cc/Bcc, status icons, duplicate send protection and explicit retry passed")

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
    wait("active?.m.uid===3 && active.body==='other'")
    before = run("calls.filter(x=>x.op==='read').length")
    p.locator('[data-uid="3"]').click()
    assert run("calls.filter(x=>x.op==='read').length") == before
    assert run("calls.filter(x=>x.op==='read').slice(-2).every((x,i,a)=>x.pick>0 && (!i || x.pick>a[0].pick))")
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

    # Exercise the real controls against a synthetic account. Never contact IMAP.
    run("""async () => {
      $("write").close();
      mock={};
      folder="INBOX";
      offset=0;
      resetSearch();
      listing=()=>({validity:7,move:true,flags:true,star:true,separator:"/",
        purge:folder==="Trash",total:65,
        messages:Array.from({length:Math.min(30,65-offset)},(_,i)=>({
          uid:65-offset-i,unread:true,date:1700000000,subject:"Project "+(65-offset-i),
          from:"writer@example.org",starred:false})),
        folders:[{role:"inbox",name:"INBOX"},{role:"trash",name:"Trash"},
          {role:"archive",name:"Archive"},{role:"junk",name:"Junk"},{role:"",name:"Work"}]});
      mock.headers=()=>({body:"From: <script>hidden()</script>"});
      mock.folder=q=>q.change==="preview"?{total:65,next:"one-use-ticket"}:{};
      calls=[];
      await load();
    }""")
    wait('calls.some(c=>c.op==="pageHint" && c.offset===30 && c.validity===7)')
    assert not run('calls.some(c=>["read","pictures","change"].includes(c.op))')
    p.click("#next")
    wait("offset===30 && validity===7")
    assert run('calls.some(c=>c.op==="list" && c.offset===30 && c.validity===7 && c.page)')
    p.click("#prev")
    wait("offset===0 && validity===7")
    p.click("#searchBtn")
    p.click("#advanced summary")
    p.select_option("#scope","Body")
    p.fill("#since","2027-01-01")
    p.fill("#through","2027-01-02")
    p.fill("#query","meeting")
    p.click('#find button[type="submit"]')
    assert run('calls.some(c=>c.scope==="Body" && c.since==="2027-01-01" && c.through==="2027-01-02")')
    p.click("#searchBtn")
    p.locator(".message").first.click(modifiers=["Control"])
    assert run('selecting && checked.has(65)')
    p.click("#selectBtn")
    p.locator(".message").first.hover()
    p.locator(".quick").first.click()
    p.click("#quickMenu button.danger")
    assert run('calls.some(c=>c.op==="change" && c.destination==="Trash" && c.uid===65)')
    assert not run('calls.some(c=>c.op==="read")')
    p.click("#selectBtn")
    p.locator(".pickRow").first.check()
    p.locator(".pickRow").nth(2).check()
    p.click("#batchMore")
    p.click("#batchStar")
    assert run('calls.some(c=>c.change==="star" && c.uid===65 && c.uids.join()==="63")')
    assert p.locator(".message .star").count()==2
    p.click("#selectBtn")
    p.check("#allRows")
    p.click("#batchMove")
    p.select_option("#dest","Archive")
    p.click("#doMove")
    assert run('calls.some(c=>c.destination==="Archive" && c.uids.length===29)')
    wait("!changing && !checking")
    p.locator(".openRow").first.click()
    assert p.is_visible("#trash") and not p.is_visible("#archive")
    assert p.locator(".tools>button:visible").evaluate_all("els=>els.map(e=>e.id)")==[
        "reply","replyAll","forward","move","trash","more"]
    assert p.get_attribute("#trash","title")=="删除邮件"
    p.click("#folderBtn")
    p.click("#archiveOption")
    assert p.get_attribute("#trash","title")=="归档邮件"
    p.click("#folderBtn")
    p.click("#archiveOption")
    p.click("#more")
    assert p.locator("#actions button:visible").evaluate_all("els=>els.map(e=>e.id)") == [
        "menuReply", "menuReplyAll", "menuForward", "flag", "seen", "menuMove",
        "archive", "junk", "headers", "print", "downloadMail", "menuDelete"]
    run(r"""() => {
      mock.download=q=>({
        file:{name:"MAIL-"+q.uid+".eml",data:btoa(q.offset?"body":"Subject: Test\r\n\r\n")},
        next:q.offset?"":"next-block"
      });
    }""")
    with p.expect_download() as download:
        p.click("#downloadMail")
    assert download.value.suggested_filename == "MAIL-65.eml"
    assert download.value.path().read_bytes() == b"Subject: Test\r\n\r\nbody"
    assert run("""() => {
      const chunks=calls.filter(c=>c.op==="download");
      return chunks.length===2 && chunks.every(c=>c.chunked && c.part===0 && c.uid===65) &&
        chunks[1].ticket==="next-block" && chunks[1].offset===17;
    }""")
    print("Reader menu order and explicit chunked .eml download passed")
    p.click("#more")
    p.click("#headers")
    assert '<script>' in p.inner_text("#allHeaders") and not p.locator("#allHeaders script").count()
    p.click("#more")
    p.click("#junk")
    assert run('calls.some(c=>c.destination==="Junk")')
    p.click('[data-name="Junk"]')
    p.locator(".openRow").first.click()
    p.click("#more")
    assert p.inner_text("#restore")=="报告非垃圾邮件"
    p.click("#restore")
    assert run('calls.some(c=>c.destination==="INBOX")')
    p.click('[data-name="Trash"]')
    p.locator(".openRow").first.click()
    p.click("#trash")
    p.click("#actionCancel")
    assert not run('calls.some(c=>c.change==="purge")')
    p.click("#trash")
    p.click("#actionOK")
    assert run('calls.some(c=>c.change==="purge" && c.folder==="Trash")')
    p.click("#folderBtn")
    p.click("#emptyTrash")
    assert "65" in p.inner_text("#actionInfo")
    p.click("#actionOK")
    assert run('calls.some(c=>c.change==="empty" && c.ticket==="one-use-ticket")')
    p.click('[data-name="Work"]')
    p.click("#editFolder")
    p.click("#renameFolder")
    p.fill("#folderInput","Other")
    p.click("#folderForm button.primary")
    assert run('calls.some(c=>c.change==="rename" && c.destination==="Other")')
    print("Pagination hints, quick actions, multi-select, headers, junk, restore, confirmed purge and folders passed")

    p.set_viewport_size({"width":390,"height":820})
    p.wait_for_selector("#mailboxes", state="hidden")
    for close in ("#closeFolders", "Escape", "header .brand", '[data-name="INBOX"]'):
        p.click("#toggleFolders")
        assert p.is_visible("#mailboxes") and p.get_attribute("#toggleFolders", "aria-expanded") == "true"
        if close == "Escape":
            p.keyboard.press("Escape")
        else:
            p.click(close)
        assert p.is_hidden("#mailboxes") and p.get_attribute("#toggleFolders", "aria-expanded") == "false"
    assert p.inner_text("#boxName") == "收件箱"
    p.locator(".openRow").first.click()
    assert p.is_hidden("#sidebar") and p.is_visible("#trash svg")
    p.click("#back")
    assert p.is_visible("#sidebar") and p.is_hidden("#reader")
    p.set_viewport_size({"width":1280,"height":820})
    p.wait_for_selector("#mailboxes")
    print("Compact sidebar, mailbox selection, reader back and desktop resize passed")


def check_reader(p):
    """The fixture also blocks any request outside the local test and two mock images."""
    key = "mailasset-" + "d" * 32 + "-r0"
    logo = "https://www.gstatic.com/images/branding/googlelogo/2x/googlelogo_color_74x24dp.png"
    avatar = "https://avatars.githubusercontent.com/u/123?s=32&v=4"
    images = []
    calls = []
    launches = []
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
            launches.append(req.all_headers().get("x-mail-launch"))
            return route.fulfill(json={"session":"a"*64})
        if req.url != ORIGIN + "/api":
            return fixture(route)
        q = req.post_data_json
        calls.append(q["op"])
        result = {}
        if q["op"] == "state":
            result = {"email":"demo@icloud.com","language":"zh-CN"}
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
    p.goto(ORIGIN + "/bookmark")
    p.wait_for_selector(".message")
    assert p.url == ORIGIN + "/mail"
    p.reload()
    p.locator(".message").first.click()
    assert launches == ["B"*26]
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
            fallback = browser.new_page()
            fallback.set_default_timeout(6000)
            fallback.on("pageerror", lambda exc: errors.append(str(exc)))
            check_fallback(fallback)
            check(page)
            reader = browser.new_page()
            reader.set_default_timeout(6000)
            reader.on("pageerror", lambda exc: errors.append(str(exc)))
            check_reader(reader)
        finally:
            browser.close()
            assert not errors, errors
