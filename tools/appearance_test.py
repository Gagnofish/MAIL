"""Check the rendered source against MAIL's translatable view using generated mail only."""
import json
import os
from shutil import which
from subprocess import check_output

from playwright.sync_api import sync_playwright

from layout_test import ROOT, page


def fixtures():
    data = check_output(
        ["go", "test", "-tags", "measure", "-run", "^TestAppearanceFixtures$", "-count=1", "-v", "."],
        cwd=ROOT, env=dict(os.environ, MAIL_APPEARANCE="1"), text=True
    )
    return [json.loads(line.split(" ", 1)[1]) for line in data.splitlines() if line.startswith("MAIL_SAMPLE ")]


def check(browser):
    root, card, banner, fade, ink, rule, *_ = fixtures()
    p, errors = page(browser)
    run = p.evaluate
    p.set_viewport_size({"width": 1370, "height": 820})
    p.emulate_media(color_scheme="light")

    def render(sample):
        run("""async view => {
          resetView();
          showRich(view,active.key);
          const v=currentView;
          await new Promise(done=>v.frame.addEventListener("load",done,{once:true}));
          await v.readerReady;
          if (!v.surface) throw Error("missing translatable view");
        }""", sample)

    render(root)
    assert run("""() => {
      const s=currentView.surface, css=el=>getComputedStyle(el);
      return css(s).backgroundColor==='rgb(189, 209, 216)' &&
        css(s.firstElementChild).backgroundColor==='rgb(255, 255, 255)' &&
        s.querySelector("col").span===2 && s.querySelector("ol").reversed &&
        s.querySelector("ol").start===7 && s.querySelector("li").value===4 &&
        css(s.querySelector("p")).display==="none" && css(s.querySelector("td")).whiteSpace==="nowrap";
    }""")
    print("Page background, independent card, table and list attributes passed")
    assert "onerror" not in card["html"] and "unused.example" not in card["html"]
    render(card)
    run("""() => {currentView.surface.querySelector('td p').textContent="翻译结果"}""")
    for width, scheme in ((1370, "light"), (420, "light"), (420, "dark"), (1450, "dark"), (1450, "light")):
        p.set_viewport_size({"width": width, "height": 820})
        p.emulate_media(color_scheme=scheme)
        p.wait_for_function("""([w,dark])=>{
          const v=currentView;
          return v.layoutWidth===v.frame.clientWidth && (v.layoutWidth<620)===(w<620) &&
            getComputedStyle(v.surface).backgroundColor===(dark?"rgb(34, 51, 68)":"rgb(237, 250, 238)");
        }""", arg=[width, scheme == "dark"])
        info = run("""()=>{
          const v=currentView,s=v.surface,doc=v.frame.contentDocument;
          const td=s.querySelector('td'), a=getComputedStyle(td), b=getComputedStyle(doc.querySelector("td"));
          const mismatches=['backgroundImage','backgroundSize','backgroundPosition','boxShadow',
            'paddingLeft','borderRadius','color','textAlign','width'].filter(prop=>a[prop]!==b[prop]);
          const img=s.querySelector('img');
          return [mismatches,a.backgroundImage.includes('blob:') && a.backgroundImage.includes('gradient'),
                  img.offsetWidth,img.offsetHeight,td.id,td.classList.contains('sender'),td.querySelector('p').textContent];
        }""")
        assert info[0] == [] and info[1] and info[2] > 0 and abs(info[2]-2*info[3]) <= 1, (width, scheme, info)
        assert info[4:] == ["", False, "翻译结果"]
    print("Layered background, shadows, responsive width, declared image ratio, themes and translation passed")
    p.emulate_media(color_scheme="dark")
    for sample, color in ((fade, "rgb(0, 0, 0)"), (ink, "rgb(32, 33, 36)"), (rule, "rgb(36, 41, 47)")):
        render(sample)
        assert run("""expected=>{
          const v=currentView, bg=getComputedStyle(v.surface.parentNode);
          return !v.simple && bg.backgroundColor==="rgb(255, 255, 255)" && bg.backgroundClip==="content-box" &&
            getComputedStyle(v.surface.querySelector("p")).color===expected;
        }""", color), color
    print("Translucent backgrounds and sender-specified ink remain legible in dark mode")
    assert len(banner["remote"]) == 1
    run("""() => {
      const old=api;
      window.requested=[];
      api=(op,data,...args)=>{
        if (op!=="pictures") return old(op,data,...args);
        requested.push(data.keys);
        return new Promise(done=>window.deliver=done);
      }
    }""")
    render(banner)
    assert run("requested") == [banner["remote"]]
    assert run("currentView.surface.querySelector('img').offsetHeight") == 150
    run("pic=>deliver({images:[pic]})", dict(banner["images"][0], key=banner["remote"][0]))
    p.wait_for_function("""()=>{
      const v=currentView,s=v.surface;
      return !v.busy && getComputedStyle(s).backgroundImage.includes('blob:') &&
        getComputedStyle(s.querySelector(':scope > div > div')).backgroundImage.includes('blob:') &&
        s.querySelector('img').naturalWidth>0;
    }""")
    assert run("currentView.surface.querySelectorAll('img')[1].offsetHeight") == 16
    assert run("""() => {
      const v=currentView;
      return ['url("https://example.org/remote")','url("blob:untrusted")',
        'image-set(url("https://example.org/image") 2x)','url("data:image/svg+xml;base64,bad")']
        .every(css=>backgroundLayers(v,css)==="none") && !v.failed.size;
    }""")
    run("resetView()")
    assert run(r"""()=>{
      window.rawText="Message\n"+("换行 ١٢٣\n\n".repeat(2400))+"end";
      showPlain(rawText);
      const b=document.getElementById("body");
      return b.textContent===rawText && b.innerText.startsWith("Message") &&
        b.querySelectorAll(".textSlice").length>2 && b.children.length<=64;
    }""")
    p.emulate_media(media="print")
    assert run("""()=>{
      const body=document.getElementById("body");
      return body.innerText===rawText && getComputedStyle(body.lastChild).display==="inline";
    }""")
    p.emulate_media(media="screen")
    p.wait_for_function("""() => {
      const b=document.getElementById("body");
      return [...b.children].every(s=>!s.style.contentVisibility) && b.innerText===rawText;
    }""")
    assert run("""()=>{
      const b=document.getElementById("body");
      const range=new Range();
      range.selectNodeContents(b);
      getSelection().removeAllRanges();
      getSelection().addRange(range);
      const exact=getSelection().toString()===rawText;
      showPlain(rawText);
      showPlain("new");
      return exact;
    }""")
    p.wait_for_timeout(360)
    assert run('document.getElementById("body").innerText==="new"')
    print("Complete long plain text, selection, deferred layout and fast switching passed")
    assert run("""async view=>{
      const old=api;
      let reads=0;
      api=(op,data,...args)=>{
        if (op!=="read") return old(op,data,...args);
        reads++;
        return Promise.resolve({view,seen:true,body:rawText});
      };
      const row=document.querySelector(".message");
      active=null;
      await read(row.mail,row);
      const v=currentView;
      await new Promise(done=>v.frame.addEventListener("load",done,{once:true}));
      await v.readerReady;
      api=old;
      const body=$("body");
      if (active.body!==rawText || !body.hidden || body.firstChild) return false;
      $("switchView").click();
      const first=body.firstChild;
      if (body.hidden || body.textContent!==rawText || !first) return false;
      $("switchView").click();
      if (!body.hidden || currentView!==v) return false;
      $("switchView").click();
      return !body.hidden && first===body.firstChild && body.textContent===rawText && reads===1;
    }""", root)
    print("Long plain-text alternative created once on demand, no additional read")
    run("clearMail()")
    assert run("!currentView && !layouts.size && !document.querySelector('#richArea style')")
    p.close()
    assert not errors, errors
    print("Late background, shared ticket, placeholder, explicit sizes, external URL boundary and logout passed")


if __name__ == "__main__":
    with sync_playwright() as pw:
        chromium = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        try:
            check(chromium)
        finally:
            chromium.close()
