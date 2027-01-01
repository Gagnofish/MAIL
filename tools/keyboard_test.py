"""Check trusted Windows key and range-selection events with a fake inbox."""
from shutil import which

from playwright.sync_api import sync_playwright

from mailbox_test import mailbox


def check(p):
    mailbox(p)
    p.evaluate("""()=>{
      boxes.push({name:'Drafts',role:'drafts'},{name:'Junk',role:'junk'});
      const fake=api;
      api=async (op,q)=>{
        const r=await fake(op,q);
        if(op==='list') r.purge=q.folder==='Trash';
        return r;
      };
    }""")
    press = p.keyboard.press
    run = p.evaluate
    row = lambda uid: p.locator(f'[data-uid="{uid}"] .openRow')
    assert run("""()=>{
      const row=listRows()[0];
      return row.querySelector(".fromName").getBoundingClientRect().right<=
        row.querySelector(".paperclip").getBoundingClientRect().left;
    }""")
    row(2).click()
    press("ArrowDown")
    assert run("active.m.uid===3 && !selecting")
    press("Shift+ArrowUp")
    press("Shift+ArrowUp")
    assert run("batchItems().map(m=>m.uid).join()==='1,2,3'")
    assert run("listRows()[0].mail.unread && !calls.some(q=>q.op==='read' && q.uid===1)")
    press("Shift+ArrowDown")
    assert run("batchItems().map(m=>m.uid).join()==='2,3'")
    press("Control+a")
    assert run("checked.size===30")
    press("Escape")
    assert run("!selecting && !checked.size")
    p.click("#selectBtn")
    box = lambda uid: p.locator(f'[data-uid="{uid}"] .pickRow')
    box(5).click()
    box(9).click(modifiers=["Shift"])
    assert run("batchItems().map(m=>m.uid).join()==='5,6,7,8,9'")
    assert all(box(n).is_checked() for n in range(5, 10))
    box(7).click(modifiers=["Shift"])
    assert run("batchItems().map(m=>m.uid).join()==='5,6,7'")
    assert box(7).is_checked() and not box(8).is_checked()
    press("Escape")
    assert run("""document.activeElement.closest(".message").mail.uid===7 &&
      !document.querySelector(".pickRow:checked") && !$("allRows").indeterminate""")
    row(5).click(modifiers=["Control"])
    assert run("batchItems().map(m=>m.uid).join()==='3,5'")
    row(7).click(modifiers=["Shift"])
    assert run("batchItems().map(m=>m.uid).join()==='3,5,6,7'")
    press("Control+Shift+l")
    assert run("!selecting && calls.some(q=>q.change==='star' && q.uid===3 && q.uids.join()==='5,6,7')")
    row(4).click()
    press("Control+Shift+u")
    assert run("listRows()[3].mail.unread && document.activeElement.closest('.message').mail.uid===4")
    press("Control+Shift+r")
    assert p.is_visible("#write")
    press("Escape")
    press("Control+ArrowDown")
    assert run("calls.some(q=>q.uid===4 && q.destination==='Archive')")
    row(8).click()
    press("Control+Shift+j")
    assert run("calls.some(q=>q.uid===8 && q.destination==='Junk')")
    row(9).click()
    press("Backspace")
    assert run("calls.some(q=>q.uid===9 && q.destination==='Trash')")
    p.click('[data-name="Trash"]')
    row(1).click()
    press("Backspace")
    assert p.is_visible("#confirmAction")
    press("Escape")
    assert not run("calls.some(q=>q.change==='purge')")
    changes = run("calls.filter(q=>q.op==='change').length")
    p.fill("#query", "folder")
    press("Control+a")
    press("Backspace")
    assert p.input_value("#query") == "" and not run("selecting")
    row(2).click()
    press("Alt+Shift+n")
    assert p.is_visible("#write")
    p.fill("#text", "demo")
    press("Backspace")
    press("Control+ArrowDown")
    assert p.input_value("#text") == "dem"
    press("Control+s")
    p.wait_for_function("!document.querySelector('#write').open")
    assert run("calls.filter(q=>q.op==='draft').length===1 && !calls.some(q=>q.op==='send')")
    assert changes == run("calls.filter(q=>q.op==='change').length")
    print("Paperclip, keyboard, ranges, focus, editor isolation and permanent delete confirmation passed")


if __name__ == "__main__":
    with sync_playwright() as pw:
        b = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        try:
            p = b.new_page(viewport={"width": 1366, "height": 768})
            p.set_default_timeout(4500)
            errors = []
            p.on("pageerror", lambda e: errors.append(str(e)))
            check(p)
            assert not errors, errors
        finally:
            b.close()
