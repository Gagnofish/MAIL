"""Test MAIL's mailbox and reader controls in Chromium with a synthetic inbox."""
from shutil import which

from playwright.sync_api import sync_playwright

from browser_test import ORIGIN, fixture


def mailbox(p):
    p.route("**/*", fixture)
    p.goto(ORIGIN + "/#" + "0"*64)
    p.wait_for_selector("#login")
    p.evaluate("""()=>{
      window.calls=[];
      window.delayed=[];
      window.finish=async (request,previews)=>{
        request.resolve({previews});
        await new Promise(requestAnimationFrame);
      };
      window.boxes=[
        {name:"INBOX",role:"inbox"},{name:"Sent",role:"sent"},
        {name:"Archive",role:"archive"},{name:"Trash",role:"trash"}
      ];
      window.sample=(uid,sent)=>({
        uid,name:"Grace Hopper",from:sent?email:"writer@example.org",
        subject:"Subject "+uid, date:1700000000,unread:!sent && uid===1,
        answered:uid===1,forwarded:uid===1,attachment:uid===1,starred:uid===1
      });
      api=async(op,q={})=>{
        calls.push({op,...q});
        if(op==="state") return {email};
        if(op==="hint" || op==="ahead") return new Promise(resolve=>delayed.push({op,q,resolve}));
        if(op==="list"){
          const sent=q.folder==="Sent";
          const ids=sent?[1]:q.offset?[31]:Array.from({length:30},(_,i)=>i+1);
          return {validity:7,total:sent?1:31,folders:boxes,flags:true,star:true,move:true,
            messages:ids.map(uid=>sample(uid,sent))};
        }
        if(op==="read") return {seen:true,body:"Message "+q.uid,mail:q.uid===2 ?
          {to:email,reply:"WRITER@example.org"} :
          {to:email+", alpha@example.org, beta@example.org",cc:"copy@example.org, other@example.org",
            reply:"support@example.org",bcc:"private@example.org, second-private@example.org"}};
        return {};
      };
      email="me@icloud.com";
      showMail();
    }""")
    p.wait_for_function("validity===7 && listRows().length===30")


def toolbar(p, ids):
    """Every action must have a rendered icon and an unobstructed hit target."""
    for key in ids.split():
        assert p.evaluate("""key=>{
          const el=document.getElementById(key), r=el.getBoundingClientRect();
          const icon=el.querySelector("svg");
          return !el.disabled && r.left>=0 && r.right<=innerWidth && r.top>=0 && r.bottom<=innerHeight &&
            r.width>0 && r.height>0 && icon && icon.getBoundingClientRect().width>0 &&
            icon.getBBox().width>0 && el.contains(document.elementFromPoint(r.x+r.width/2,r.y+r.height/2));
        }""", key), key


def controls(p, narrow):
    toolbar(p, "toggleFolders new selectBtn searchBtn")
    if narrow:
        assert p.is_hidden("#mailboxes")
        p.click("#toggleFolders")
    toolbar(p, "refreshBtn folderBtn")
    assert p.evaluate("""()=>{
      const b=$("refreshBtn");
      return b.closest("#mailboxes .navTitle") && !document.querySelector("#sidebar #refreshBtn") &&
        b.getBoundingClientRect().bottom<=$("folders").getBoundingClientRect().top;
    }""")
    count = p.evaluate("calls.filter(q=>q.op==='list').length")
    p.click("#refreshBtn")
    p.wait_for_function("""n=>!checking && calls.filter(q=>q.op==='list').length===n+1""", arg=count)
    assert p.evaluate("calls.filter(q=>q.op==='list').at(-1).background===false")
    if narrow:
        p.click("#closeFolders")
    assert p.evaluate("""()=>{
      const row=listRows()[0], label=row.querySelector(".openRow").getAttribute("aria-label");
      const icons=[["answered","replyIcon","已回复"],["forwarded","forwardIcon","已转发"],
                   ["star","flagIcon","旗标"],["paperclip","paperclip","有附件"]];
      return icons.every(([name,id,text])=>{
        const svg=row.querySelector("."+name);
        return svg.getBBox().width>0 && svg.getBoundingClientRect().width>0 &&
          svg.querySelector("use").getAttribute("href")==="#"+id && label.includes(text);
      });
    }""")
    orange = p.evaluate("""()=>{
      const style=getComputedStyle(listRows()[0].querySelector(".star"));
      return [style.color,style.fill,style.stroke].some(value=>{
        const [r,g,b]=(value.match(/[0-9]+/g)||[]).map(Number);
        return r>=190 && r>g+25 && g>b+30 && g>=65 && b<115;
      });
    }""")
    assert orange, "Flag should be orange"
    assert p.evaluate("""()=>{
      const [unread,read]=listRows();
      const dot=row=>getComputedStyle(row,"::before");
      const s=dot(unread);
      return unread.classList.contains("unread") && s.content!=="none" && parseFloat(s.width)>=4 &&
        s.width===s.height && s.borderRadius!=="0px" && s.backgroundColor!=="rgba(0, 0, 0, 0)" &&
        dot(read).content==="none";
    }""")


def previews(p):
    run, wait = p.evaluate, p.wait_for_function
    wait("delayed.some(x=>x.op==='hint')")
    boxes = "()=>listRows().slice(0,5).map(row=>[row.offsetTop,row.offsetHeight])"
    before = run(boxes)
    run("""()=>finish(delayed.find(x=>x.op==="hint"),{
      1:"A very long preview ".repeat(5),2:"<b>Untrusted</b> next row"
    })""")
    assert run(boxes) == before, "Late previews changed row geometry"
    assert p.locator('[data-uid="1"] .previewLine').inner_text().startswith("A very long")
    other = p.locator('[data-uid="2"] .previewLine')
    assert other.inner_text() == "<b>Untrusted</b> next row" and not other.locator("b").count()
    assert run("listRows()[0].classList.contains('unread') && !calls.some(q=>q.op==='read')")
    wait("delayed.some(x=>x.op==='ahead' && x.q.offset===0)")
    p.click("#next")
    wait("offset===30 && listRows()[0]?.mail.uid===31")
    wait("delayed.some(x=>x.op==='hint' && x.q.offset===30)")
    run("""()=>finish(delayed.find(x=>x.q.offset===30),{31:"Page two"})""")
    # Include an overlapping UID to ensure the page revision, not just
    # the UID lookup, rejects a stale result after pagination.
    run("""()=>finish(delayed.find(x=>x.op==="ahead" && x.q.offset===0),{31:"Outdated"})""")
    assert p.locator("#list .previewLine").inner_text() == "Page two"
    p.click("#prev")
    wait("offset===0 && listRows()[0]?.mail.uid===1")
    print("Delayed preview layout, plain text and page isolation passed")


def recipients(p, narrow):
    p.click('[data-uid="1"] .openRow')
    p.wait_for_function("active?.m.uid===1")
    assert p.evaluate("""()=>!listRows()[0].classList.contains("unread") &&
      getComputedStyle(listRows()[0],"::before").content==="none" """)
    toolbar(p, "reply replyAll forward move trash more")
    assert p.inner_text("#initial") == "GH"
    lines = p.locator("#recipients>div")
    assert lines.count() == 3 and "private@example.org" not in p.text_content("#recipients")
    assert lines.nth(2).inner_text().replace(" ", "") == "回复给：support@example.org"
    for i, count, address in [(0, 2, "beta@example.org"), (1, 1, "other@example.org")]:
        line = lines.nth(i)
        toggle = line.locator(".addresses")
        assert toggle.inner_text() == f"另 {count} 位" and address not in line.inner_text()
        toggle.click()
        assert address in line.inner_text() and toggle.get_attribute("aria-expanded") == "true"
        toggle.click()
        assert address not in line.inner_text() and toggle.get_attribute("aria-expanded") == "false"
    p.click("#replyAll")
    assert p.input_value("#to") == "support@example.org"
    assert "private@example.org" not in p.input_value("#cc") and not p.input_value("#bcc")
    p.click("#close")
    if narrow:
        p.click("#back")
    p.click('[data-uid="2"] .openRow')
    p.wait_for_function("active?.m.uid===2")
    assert lines.count() == 1 and not lines.locator(".addresses").count()
    assert p.inner_text("#recipients").replace(" ", "") == "收件人：me@icloud.com"
    if narrow:
        p.click("#back")
        p.click("#toggleFolders")
    p.click('[data-name="Sent"]')
    p.click('[data-uid="1"] .openRow')
    p.wait_for_function("active?.key.folder==='Sent'")
    assert "密送" in p.inner_text("#recipients") and "private@example.org" in p.inner_text("#recipients")
    p.click("#replyAll")
    for key in ("to", "cc", "bcc", "text"):
        assert "private@example.org" not in p.input_value("#"+key), key
    p.click("#close")
    assert not p.evaluate("calls.some(q=>q.op==='send')")


def folder_refresh(p):
    # Hold the actual DOM nodes across an equivalent server directory, then
    # change a role without changing the name or size of the directory.
    p.evaluate("""async ()=>{
      boxes.push({name:"Box 10",role:""},{name:"Box 2",role:""});
      folder="Box 2";
      await load();
      window.chosen=document.querySelector('[data-name="Box 2"]');
      chosen.focus();
      window.edit=$("editFolder");
      setUnread(folder,2);
      boxes=boxes.map(f=>({...f})).reverse();
      $("list").scrollTop=350;
      await load(false,true);
      listCommands({unseen:{"Box 2":5}});
    }""")
    assert p.evaluate("""()=>chosen===document.activeElement && chosen.isConnected &&
      chosen===document.querySelector("#customFolders .mailbox") &&
      chosen.matches('[aria-current="true"]') && edit===$("editFolder") &&
      chosen.querySelector(".unseen").textContent==="5" && $("list").scrollTop===0""")
    p.click('[data-name="Box 10"]')
    p.wait_for_function("validity===7 && folder==='Box 10'")
    assert p.evaluate("""()=>chosen.isConnected && !chosen.hasAttribute("aria-current") &&
      !edit.isConnected && $("editFolder").previousElementSibling.dataset.name==="Box 10" """)
    p.evaluate("""async ()=>{
      boxes.find(f=>f.name==="Box 10").role="junk";
      await load();
    }""")
    assert p.evaluate("""()=>!$("editFolder") &&
      document.querySelector('#folders [aria-current="true"]').dataset.name==="Box 10" """)
    p.evaluate("clearMail()")
    assert p.evaluate("""()=>document.querySelectorAll(".mailbox").length===1 &&
      !document.querySelector(".unseen") && !chosen.isConnected""")


def check(browser):
    for width, theme in ((1450, "light"), (390, "dark")):
        p = browser.new_page(viewport={"width": width, "height": 850}, color_scheme=theme)
        p.set_default_timeout(5000)
        errors = []
        p.on("pageerror", lambda err: errors.append(str(err)))
        try:
            mailbox(p)
            controls(p, width < 800)
            previews(p)
            recipients(p, width < 800)
            if width > 800:
                folder_refresh(p)
            assert not errors, errors
            print(f"{width}px {theme} mailbox, status icons, recipient details and reply privacy passed")
        finally:
            p.close()


if __name__ == "__main__":
    with sync_playwright() as pw:
        chromium = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        try:
            check(chromium)
        finally:
            chromium.close()
