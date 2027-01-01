"""Real browser gestures on synthetic lists. No iCloud account or mutations."""
from shutil import which

from playwright.sync_api import sync_playwright

from mailbox_test import mailbox


def drag(p):
    mailbox(p)
    p.evaluate("""()=>{
      boxes.push({name:"Notes",role:""});
      renderFolders();
      window.bag=[];
      document.addEventListener("dragstart",e=>{
        for(const type of e.dataTransfer.types) bag.push([type,e.dataTransfer.getData(type)]);
      });
    }""")
    run = p.evaluate
    moves = lambda: run("calls.filter(q=>q.op==='change')")
    row = lambda uid: p.locator(f'[data-uid="{uid}"] .openRow')
    box = lambda name: p.locator(f'.mailbox[data-name="{name}"]')
    row(1).drag_to(box("INBOX"))
    assert not moves()
    assert run("!mailDrag && !document.querySelector('.dropTarget')")
    row(1).drag_to(box("Archive"))
    assert moves()[-1]["uid"] == 1 and moves()[-1]["destination"] == "Archive"
    assert run("bag.length===2 && bag.every(([type,value])=>type===moveFlavor && /^[0-9a-f-]{36}$/.test(value))")
    assert run("!calls.some(q=>q.op==='read')")
    row(2).click(modifiers=["Control"])
    row(4).click(modifiers=["Shift"])
    row(4).drag_to(box("Notes"))
    assert moves()[-1]["uid"] == 2 and moves()[-1]["uids"] == [3, 4] and moves()[-1]["destination"] == "Notes"
    row(5).drag_to(box("Trash"))
    assert len(moves()) == 3 and moves()[-1]["change"] == "move" and moves()[-1]["destination"] == "Trash"
    assert run("!selecting && !mailDrag && !document.querySelector('.dropTarget')")
    # A stale cross-tab payload has no corresponding gesture.
    run("""()=>{
      const dt=new DataTransfer();
      dt.setData(moveFlavor,bag[0][1]);
      document.querySelector('[data-name=Archive]').dispatchEvent(
        new DragEvent("drop",{dataTransfer:dt,bubbles:true,cancelable:true}));
    }""")
    row(5).drag_to(p.locator("#query"))
    assert len(moves()) == 3 and not p.input_value("#query")
    start, end = row(5).bounding_box(), box("Notes").bounding_box()
    for cancel in (True, False):
        p.mouse.move(start["x"] + 30, start["y"] + 16)
        p.mouse.down()
        p.mouse.move(end["x"] + 30, end["y"] + 15, steps=18)
        p.mouse.move(end["x"] + 33, end["y"] + 17)
        p.wait_for_selector(".mailbox.dropTarget")
        if cancel:
            p.keyboard.press("Escape")
        else:
            run("mutation++")
        p.mouse.up()
        p.wait_for_function("!mailDrag")
        assert len(moves()) == 3 and p.locator(".dropTarget").count() == 0
    print("Drag one and many, private payload, cancelled/stale, custom folder and trash passed")


def search(p):
    mailbox(p)
    run = p.evaluate
    last = lambda: run("calls.filter(q=>q.op==='list').at(-1)")
    assert run("""()=>{
      const today=new Date(2027,0,1,1);
      return dateSuggestion("上周",today).join()==="2026-12-21,2026-12-27" &&
        dateSuggestion("本周",today).join()==="2026-12-28,2027-01-03" &&
        dateSuggestion("上月",today).join()==="2026-12-01,2026-12-31" &&
        dateSuggestion("昨天",today).join()==="2026-12-31,2026-12-31" &&
        dateSuggestion("2024/2").join()==="2024-02-01,2024-02-29" &&
        dateSuggestion("2026").join()==="2026-01-01,2026-12-31" &&
        !dateSuggestion("2026/2/29") && !dateSuggestion("2026-00") &&
        !dateSuggestion("2027-13-01") && !dateSuggestion("9999");
    }""")
    for theme, width in [("light", 1366), ("dark", 390)]:
        p.set_viewport_size({"width": width, "height": 765})
        p.emulate_media(color_scheme=theme)
        count = run("calls.filter(q=>q.op==='list').length")
        p.fill("#query", "Studio <b>research</b>" + "测"*40)
        assert p.is_visible("#suggestions")
        assert run("""()=>{
          const menu=$("suggestions");
          const r=menu.getBoundingClientRect();
          return menu.scrollWidth<=menu.clientWidth && !menu.querySelector("b") &&
            [...menu.children].every(b=>b.querySelector("svg").getBBox().width>0) &&
            r.right<=innerWidth && r.left>=0 && r.bottom<=innerHeight &&
            menu.contains(document.elementFromPoint(r.x+20,r.y+18));
        }""")
        p.keyboard.press("Escape")
        assert not p.is_visible("#suggestions") and p.input_value("#query")
        p.fill("#query", "studio")
        assert run("calls.filter(q=>q.op==='list').length") == count
        p.keyboard.press("ArrowDown")
        p.keyboard.press("ArrowDown")
        assert p.get_attribute("#query","aria-activedescendant") == "searchOption1"
        p.keyboard.press("Enter")
        assert last()["scope"] == "Subject" and last()["search"] == "studio"
        assert not p.is_visible("#suggestions") and p.is_visible("#scope")
        p.select_option("#filter","unreadStarred")
        assert last()["filter"]=="unreadStarred" and last()["scope"]=="Subject"
        assert not p.input_value("#query") and p.locator("#searchTerms button").count() == 1
        p.fill("#query","team")
        p.click("#searchOption0")
        p.fill("#query","agenda")
        p.click("#searchOption4")
        assert last()["terms"] == [{"text":"studio","scope":"Subject"},{"text":"team","scope":"From"}]
        assert last()["search"]=="agenda" and last()["scope"]=="Body" and last()["filter"]=="unreadStarred"
        p.fill("#query","2024-02")
        p.click("#searchOption0")
        assert last()["since"]=="2024-02-01" and last()["through"]=="2024-02-29"
        p.fill("#query","只读 <i>search</i> " + "长"*40)
        p.keyboard.press("Enter")
        terms = last()["terms"]
        assert len(terms)==3 and last()["search"].startswith("只读")
        assert run("""$("query").readOnly && !$("searchTerms").querySelector("i") &&
            $("searchTerms").scrollWidth<=$("searchTerms").clientWidth""")
        p.click("#next")
        assert last()["offset"]==30 and last()["terms"]==terms and last()["filter"]=="unreadStarred"
        if p.is_hidden("#refreshBtn"):
            p.click("#toggleFolders")
        p.click("#refreshBtn")
        if p.is_visible("#closeFolders"):
            p.click("#closeFolders")
        assert last()["terms"]==terms and last()["through"]=="2024-02-29"
        p.focus("#query")
        p.keyboard.press("Backspace")
        assert last()["offset"]==0 and last()["search"]=="agenda" and not run('$("query").readOnly')
        p.locator("#searchTerms button").nth(1).click()
        assert last()["terms"]==[terms[0]] and last()["scope"]=="Body"
        p.click("#searchBtn")
        assert not last().get("terms") and not last()["search"] and p.is_hidden("#searchTerms")
        p.fill("#query","未读")
        p.click("#searchOption0")
        assert last()["filter"]=="unread" and not last()["search"]
        p.click("#searchBtn")
        p.fill("#query","2024-02")
        assert run('$("searchOption0").querySelector("svg").getBBox().height>0')
        p.click("#searchOption0")
        assert last()["since"]=="2024-02-01" and last()["through"]=="2024-02-29"
        p.click("#searchBtn")
        p.fill("#query","regular")
        p.keyboard.press("Enter")
        assert last()["search"]=="regular" and not last()["scope"] and not last()["filter"]
        p.keyboard.press("Backspace")
        assert not last()["search"] and p.is_hidden("#suggestions")
        p.focus("#new")
        p.focus("#query")
        assert p.is_visible("#suggestions") and "regular" in p.inner_text("#searchOption0")
        p.keyboard.press("ArrowDown")
        p.keyboard.press("Enter")
        assert last()["search"]=="regular"
        p.click("#cancelSearch")
        assert not last()["search"] and not last().get("terms")
        run("recentSearches.forEach(t=>t.until=0);expireSearches()")
        p.focus("#query")
        assert not run("recentSearches.length") and p.is_hidden("#suggestions")
    run("clearMail()")
    assert not run("searchTerms.length || recentSearches.length")
    print("Local suggestions, multi-term search, expiry, paging, dates, filters, keyboard and narrow dark UI passed")


def polling(p):
    mailbox(p)
    p.evaluate("""async()=>{
      const original=api;
      window.polls=[];
      api=async (op,q={})=>{
        if(op==="list" && q.background) {
          polls.push(q);
          if (polls.length<3) return {warning:"busy"};
        }
        return original(op,q);
      };
      await refreshList();
    }""")
    p.locator('[data-uid="1"] .openRow').click()
    p.wait_for_function("polls.length===3 && !checking")
    assert p.evaluate("""polls.every(q=>q.validity===7) && active.m.uid===1 &&
        calls.filter(q=>q.op==="list").length===2 && calls.filter(q=>q.op==="read").length===1""")
    p.click("#refreshBtn")
    assert p.evaluate("calls.filter(q=>q.op==='list').at(-1).validity===0")
    print("Automatic recheck retries retained the reading selection, manual refresh used full list")


def badges(p):
    mailbox(p)
    run = p.evaluate
    count = lambda name: p.locator(f'.mailbox[data-name="{name}"] .unseen').all_text_contents()
    # The fixture shows 30 of 31 rows. Never count just this page.
    assert not count("INBOX")
    run("""()=>{
      listCommands({move:true,star:true,flags:true,unseen:{INBOX:2,Archive:0,Trash:3000}});
    }""")
    assert count("INBOX")==["2"] and count("Trash")==["999+"] and not count("Archive")
    p.locator(".openRow").first.click()
    assert count("INBOX")==["1"]
    run("markRow(listRows()[0].mail,false)")
    assert count("INBOX")==["1"]
    run("markRow(listRows()[0].mail,true)")
    assert count("INBOX")==["2"]
    run("""async()=>{
      const fake=api;
      pageTotal=30;
      await change("move","Archive",[listRows()[0].mail]);
      api=fake;
    }""")
    assert count("INBOX")==[] and count("Archive")==["1"]
    run("""()=>{
      setUnread("INBOX",8);
      pageTotal=50;
      updatePage(listRows().map(b=>({...b.mail,unread:b.mail.uid===10})),50);
    }""")
    assert count("INBOX")==["9"]
    run("""()=>{
      const rows=listRows().map(b=>({...b.mail}));
      rows[0]=sample(100);
      updatePage(rows,50);
    }""")
    assert not count("INBOX")
    run("clearMail()")
    assert run("unreadCounts.size===0")
    print("Unread badges use complete folders or exact server totals, no stale page estimates")


def plain_links(p):
    mailbox(p)
    p.locator(".openRow").first.click()
    result=p.evaluate(r"""()=>{
      const text="例子（https://example.org/文档?a=1&b=2），(https://example.org/a_(b)).\n"+
        "<script>oops</script> javascript:alert(1) https://me:pass@example.org/secret "+
        "https://unsafe.example.org/\u202Efile https://example.org\\path";
      showPlain(text);
      const links=[...$("body").querySelectorAll("a")];
      if ($("body").textContent!==text || $("body").querySelector("script") || links.length!==2 ||
          !links.every(a=>a.relList.contains("noreferrer") && a.target==="_blank" && !a.translate) ||
          links[0].textContent!=="https://example.org/文档?a=1&b=2" ||
          links[1].textContent!=="https://example.org/a_(b)") return false;
      const large="word https://example.org/data\n".repeat(700);
      showPlain(large);
      return $("body").textContent===large && $("body").querySelectorAll("a").length===128;
    }""")
    assert result
    print("Plain text web links, punctuation, nested parentheses, original text and safe limits passed")


if __name__ == "__main__":
    with sync_playwright() as pw:
        b = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        try:
            for test in (drag, search, polling, badges, plain_links):
                p = b.new_page(viewport={"width": 1366, "height": 768})
                p.set_default_timeout(4500)
                errors = []
                p.on("pageerror", lambda e: errors.append(str(e)))
                test(p)
                assert not errors, errors
                p.close()
        finally:
            b.close()
