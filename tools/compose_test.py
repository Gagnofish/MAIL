"""Formatting, draft protection and sender confirmations in a synthetic mailbox."""
from shutil import which
from playwright.sync_api import sync_playwright
from mailbox_test import mailbox


def case(p):
    mailbox(p)
    key, run = p.keyboard.press, p.evaluate
    p.click("#new")
    assert p.is_visible("#write") and p.is_hidden("#typeset") and p.is_hidden("#styledText")
    assert run("""()=>{
      const editor=$("text");
      for (const text of ["A".repeat(500000), "邮件".repeat(83333)+"OK", "📬".repeat(125000)]) {
        editor.value=text;
        if (composeText().body!==text || oversizedBody(text) || !oversizedBody(text+"!")) return false;
      }
      editor.value="邮件".repeat(83334);
      try {composeText(); return false;} catch (e) {
        return e.message===messages.large;
      } finally {editor.value="";}
    }""")
    p.fill("#to", "friend@example.org")
    p.fill("#text", "路线图 🌲\n\n明天  见")
    run('$("text").setSelectionRange(0,3)')
    key("Control+b")
    assert p.is_visible("#styledText")
    run('''()=>{
      window.content=()=>composeText();
      window.paste=(plain,html)=>{
        const data=new DataTransfer();
        data.setData("text/plain",plain);
        data.setData("text/html",html);
        return !$("styledText").dispatchEvent(new ClipboardEvent('paste',{bubbles:true,cancelable:true,clipboardData:data}));
      }
    }''')
    assert run('content().body')=="路线图 🌲\n\n明天  见", run('content()')
    assert run("content().runs[0]")==dict(style=1, text="路线图"), run('content()')
    p.click('[data-command=italic]')
    assert run("content().runs[0].style") == 3
    key("Control+u")
    assert run("content().runs[0].style") == 7
    key("Control+z")
    assert run("content().runs[0].style") == 3
    key("Control+y")
    assert run("content().runs[0].style") == 7
    key("Control+End")
    key("Enter")
    p.keyboard.insert_text("日程")
    key("Shift+Enter")
    assert run('paste("第一天\\n第二天",\'<b>hidden</b><img src="https://example.org/tracker">\')')
    content=run('content()')
    assert content["body"]=="路线图 🌲\n\n明天  见\n日程\n第一天\n第二天", (content,run('$("styledText").innerHTML'))
    assert not p.locator("#styledText img").count()
    p.click("#formatText")
    assert p.is_hidden("#typeset") and run("content()")==content
    p.click("#close")
    assert p.is_visible("#closeWrite") and p.is_hidden("#saveWrite")
    key("Escape")
    assert p.is_visible("#write") and run("content()")==content
    p.click("#send")
    assert p.is_visible("#confirmAction")
    p.click("#actionCancel")
    assert not run("calls.some(q=>q.op==='send')")
    p.click("#send")
    p.click("#actionOK")
    p.wait_for_selector("#write",state="hidden")
    assert run("calls.filter(q=>q.op==='send').length") == 1
    assert run("calls.find(q=>q.op==='send').compose") == content
    assert run('!$("styledText").hasChildNodes() && !$("text").value')
    run("""()=>{
      boxes.push({name:"Drafts", role:"drafts"});
      const fake=api;
      window.deny=true;
      api=async(op,q)=>{
        const r=await fake(op,q);
        return op==="draft" && deny ? {error:"draft"} : r;
      };
    }""")
    p.click("#new")
    p.click("#formatText")
    key("Control+z")
    assert not run('content().body')
    p.keyboard.insert_text("草稿内容")
    key("Control+a")
    p.click('[data-command=bold]')
    p.fill("#title","测试草稿")
    p.click("#close")
    p.click("#keepWriting")
    assert not run("calls.some(q=>q.op==='draft')")
    key("Escape")
    p.click("#saveWrite")
    p.wait_for_selector("#status")
    assert p.is_visible("#write") and run("content().runs[0].text")== "草稿内容"
    assert run("calls.filter(q=>q.op==='draft').length")==1
    assert run("calls.find(q=>q.op==='draft').compose.runs[0].style")==1
    run("deny=false")
    p.click("#styledText")
    key("Control+s")
    p.wait_for_selector("#write",state="hidden")
    assert run("calls.filter(q=>q.op==='draft').length")==2
    p.click("#new")
    p.fill("#text","内容")
    key("Control+a")
    key("Control+i")
    p.click('[data-command=removeFormat]')
    assert run("!content().runs && content().body==='内容'")
    key("Control+End")
    p.click('[data-command=removeFormat]')
    assert p.is_visible("#text") and p.input_value("#text")=="内容"
    p.click("#close")
    p.click("#discardWrite")
    assert run("calls.filter(q=>q.op==='draft').length===2 && calls.filter(q=>q.op==='send').length===1")
    print("Styles, whitespace, clipboard, confirmation, undo, save failure, retry and discard passed")

    p.click("#new")
    p.fill("#to", "alfa@example.org；fr")
    assert p.locator("#addressOptions").inner_text()=="friend@example.org"
    key("Escape")
    assert p.is_visible("#write") and p.is_hidden("#addressOptions")
    p.fill("#to", "alfa@example.org；fri")
    key("ArrowDown")
    key("Enter")
    assert p.input_value("#to")=="alfa@example.org；friend@example.org"
    p.click("#expand")
    p.fill("#cc","fr")
    assert p.is_hidden("#addressOptions")
    p.fill("#cc","public@example.org")
    p.fill("#bcc","hidden@example.org")
    p.fill("#title","Test")
    p.click("#send")
    p.wait_for_selector("#write",state="hidden")
    assert run('recentAddresses.has("public@example.org") && !recentAddresses.has("hidden@example.org")')
    p.click("#new")
    p.fill("#to","pu")
    p.click("#addressChoice0")
    assert p.input_value("#to")=="public@example.org"
    p.fill("#to","hi")
    assert p.is_hidden("#addressOptions")
    run('''()=>{
      rememberAddresses('"Alias, spoof@example.org, name" <real@example.org>');
      if (recentAddresses.has("spoof@example.org")) throw Error("display name was suggested");
      for (const item of recentAddresses.values()) item.until=1;
      sweepAddresses();
    }''')
    p.fill("#to","fr")
    assert p.is_hidden("#addressOptions")
    p.click("#close")
    p.click("#discardWrite")
    run('''()=>{
      const orig=api;
      api=async (op,q)=>{
        if(op==="read") return {
          body:"第一行\\n第二行", seen:true,mail:{to:"first@example.org",bcc:"hidden@example.org"},
          view:{html:q.uid===1 ? '<div dir=auto><strong>第一行</strong><br><em><u>第二行</u></em></div>' :
                '<div><strong>Different</strong><a href="https://example.org/">link</a></div>'}
        };
        return orig(op,q);
      };
      folder="Drafts";
      return load();
    }''')
    for uid in [1,2]:
        if p.is_hidden("#list"):
            p.click("#back")
        p.click(f'[data-uid="{uid}"] .openRow')
        p.wait_for_function("currentView?.frame.contentDocument?.body?.querySelector('strong')")
        p.click("#edit")
        assert run("content().body")== "第一行\n第二行"
        if uid==1:
            assert run('content().runs.map(r=>r.style).join()')=="1,0,6",run("content()")
        else:
            assert run("!content().runs && !$('styledText').hasChildNodes()")
        assert run("!recentAddresses.size")
        p.click("#close")
    print("Private recent addresses, candidate acceptance, expiry and safe draft formatting passed")


if __name__ == "__main__":
    with sync_playwright() as pw:
        b = pw.chromium.launch(executable_path=which("chromium"),headless=True)
        for width,theme in ((1440,"light"),(390,"dark")):
            page=b.new_page(viewport={"width":width,"height":844},color_scheme=theme)
            errors=[]
            page.on("pageerror",lambda e: errors.append(e))
            page.set_default_timeout(3800)
            case(page)
            assert not errors,errors
            page.close()
        b.close()
