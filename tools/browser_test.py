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


if __name__ == "__main__":
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        page = browser.new_page()
        errors = []
        page.on("pageerror", lambda exc: errors.append(str(exc)))
        page.set_default_timeout(6000)
        try:
            check(page)
        finally:
            browser.close()
            assert not errors, errors
