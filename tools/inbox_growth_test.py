"""Hold a real pointer or focus on one row during asynchronous inbox expansion."""
from shutil import which

from playwright.sync_api import sync_playwright

from mailbox_test import mailbox


def check(p):
    mailbox(p)
    p.evaluate("""()=>{
      const real=api;
      api=async(op,q={})=>{
        if(op==="expand") return new Promise(resolve=>window.more=resolve);
        if(op==="list"){
          const r=await real(op,q);
          return {validity:7,total:r.total,partial:true,messages:r.messages.slice(0,10)};
        }
        return real(op,q);
      };
      window.expandRows=(extra={})=>more({
        folders:boxes,validity:7,total:31,flags:true,star:true,move:true,
        messages:Array.from({length:30},(_,i)=>sample(i+1)),...extra
      });
      return load(false,false,true);
    }""")
    p.wait_for_function("typeof window.more==='function' && listRows().length===10")
    row = p.locator('.message[data-uid="2"] .openRow')
    pos = row.bounding_box()
    p.mouse.move(pos["x"]+65, pos["y"]+19)
    p.mouse.down()
    p.evaluate("""()=>{
      window.held=listRows()[1].querySelector('.openRow');
      expandRows({messages:Array.from({length:30},(_,i)=>({...sample(i+1),attachment:i<2}))});
    }""")
    p.wait_for_function("listRows().length===30 && !partialPage")
    p.mouse.up()
    assert p.evaluate("""()=>held.isConnected && held===listRows()[1].querySelector('.openRow') &&
      calls.filter(q=>q.op==='read').map(q=>q.uid).join()==='2'"""), "lost click during first paint"
    assert p.evaluate("active.m.uid===2 && held.draggable && held.closest('.message').querySelector('.quick')!==null")
    row.focus()
    p.keyboard.press("Shift+ArrowDown")
    assert p.evaluate("selecting && batchItems().length===2")
    p.evaluate("""()=>{
      const rows=listRows().map(b=>({...b.mail}));
      rows[2].attachment=true;
      rows[2].starred=true;
      rows[2].answered=true;
      rows[2].unread=true;
      window.cursor=document.activeElement;
      updatePage(rows,31);
    }""")
    assert p.evaluate("""()=>{
      const b=listRows()[2];
      return cursor===document.activeElement && b.contains(cursor) &&
        b.querySelector(".pickRow").checked && b.querySelector(".paperclip") &&
        b.querySelector(".star") && b.querySelector(".answered") &&
        cursor.getAttribute("aria-label").includes("未读");
    }""")
    p.keyboard.press("Escape")
    assert p.evaluate("held.isConnected && !selecting && active.m.uid===2")
    p.evaluate("""()=>{
      const rows=listRows().map(b=>({...b.mail}));
      rows.pop();
      rows.unshift(sample(100));
      updatePage(rows,32);
    }""")
    assert p.evaluate("cursor===document.activeElement && listRows()[3].mail.uid===3")
    assert p.evaluate("""async ()=>{
      const first=listRows().find(b=>b.mail.uid===1);
      const last=listRows().find(b=>b.mail.uid===3);
      const before=calls.length;
      $("body").textContent="long line\\n".repeat(1000);
      $("reader").scrollTop=400;
      if (!$("reader").scrollTop || !first.mail.unread || !last.mail.unread) return false;
      await Promise.all([read(first.mail,first),read(last.mail,last)]);
      return calls.slice(before).filter(q=>q.op==="read").map(q=>q.uid).join()==="3" &&
        first.mail.unread && !last.mail.unread && active.m.uid===3 &&
        $("body").innerText==="Message 3" && $("reader").scrollTop===0;
    }"""), "rapid switch marked a skipped item or kept the previous scroll position"
    print("In-flight click, range, focus and icons survive adding 20 rows, folder discovery and new mail")


if __name__ == "__main__":
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        page = browser.new_page(viewport={"width": 1450, "height": 920})
        page.set_default_timeout(5000)
        check(page)
        browser.close()
