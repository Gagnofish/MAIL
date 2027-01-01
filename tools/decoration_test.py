"""Compare artwork and responsive CSS content inside and outside the sandbox."""
from shutil import which
from sys import argv

from playwright.sync_api import sync_playwright

from artwork_test import setup
from layout_test import page


def check(browser,ref=None):
    p,errors=page(browser,ref)
    setup(p,ref)
    run,wait=p.evaluate,p.wait_for_function
    failures=[]
    run("""()=>{
      window.differences=()=>{
        const v=currentView, doc=v.frame.contentDocument,out=[];
        for(const [tag,pseudo,keys] of [
          ["section",null,"borderImageSource borderImageWidth borderImageSlice borderImageRepeat"],
          ["mark",null,"maskImage maskSize maskOrigin maskPosition maskRepeat"],
          ["li",null,"listStyleImage"],
          ["strong","::before","content display fontWeight color backgroundImage paddingLeft"],
          ["strong","::after","content display width backgroundImage"],
          ["em","::before","content"],
          ["b","::after","content color"]
        ]){
          const src=doc.querySelector(tag), dst=v.originals.get(src);
          const before=doc.defaultView.getComputedStyle(src,pseudo),after=getComputedStyle(dst,pseudo);
          if (pseudo && before.content===after.content && ["none","normal"].includes(before.content)) {
            // No box is generated. Only the remaining element's size matters.
            if (Math.abs(src.offsetHeight-dst.offsetHeight)>1 || Math.abs(src.offsetWidth-dst.offsetWidth)>1)
              out.push([tag,pseudo,"unexpected space"]);
            continue;
          }
          for(const key of keys.split(" ")) {
            if(before[key]!==after[key]) out.push([tag,pseudo,key,before[key],after[key]]);
          }
        }
        return out;
      };
    }""")
    for i in range(2):
        p.set_viewport_size({"width":1470,"height":820})
        p.emulate_media(color_scheme="light")
        keys=run("""()=>openImages(`
          <style>
            section {border:6px solid navy;border-image:url(@0) 6 / 8px repeat}
            mark {display:inline-block;width:72px;height:40px;background:#578;mask:url(@0) center/20px no-repeat}
            ul {list-style-image:url(@1)}
            strong::before {content:"✓ ";display:inline-block;background:url(@0) center/contain no-repeat;
              padding-left:10px;color:teal;font-weight:bold}
            strong:after {content:"";display:inline-block;width:30px;background-image:linear-gradient(red,orange)}
            em::before {content:url(@1)}
            @media (prefers-color-scheme:dark) {b::after {content:" dark"; color:yellow}}
            @media (max-width:520px) {strong::before {content:none} mark {mask:none} ul {list-style-image:none}}
          </style>
          <section><mark>symbol</mark><strong>Confirmed</strong><em>Section</em>
          <b>Text</b><ul><li>First</li></ul></section>`+"<p>test</p>".repeat(52),2)""")
        run("ids=>{deliver(ids[0],20,20);deliver(ids[1],16,16);}",keys)
        wait("!currentView.busy && settled()")
        assert run("currentView.blobs.size===2")
        for w,scheme in [(1470,"light"),(1470,"dark"),(730,"dark"),(386,"light"),(1360,"light")]:
            p.set_viewport_size({"width":w,"height":820})
            p.emulate_media(color_scheme=scheme)
            run("()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(()=>resolve())))")
            wait("settled()")
            diff=run("differences()")
            if diff:
                failures.append((i,w,scheme,diff))
    run("""()=>openImages("<p>New message</p>",0)""")
    assert run("!currentView.generated && !document.querySelector('[class*=mailGenerated]')")
    p.close()
    assert not errors, errors
    assert not failures, failures[:1]
    print("List images, masks, border artwork, responsive generated labels and late updates match")


if __name__=="__main__":
    with sync_playwright() as pw:
        b=pw.chromium.launch(executable_path=which("chromium"),headless=True)
        try:
            check(b,argv[1] if len(argv)>1 else None)
        finally:
            b.close()
