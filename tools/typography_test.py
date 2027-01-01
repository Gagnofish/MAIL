"""Compare synthetic message typography in the sandbox and the local reader."""
from re import search
from shutil import which
from subprocess import check_output
from sys import argv

from playwright.sync_api import sync_playwright

from layout_test import ROOT, page


def examples():
    for style in ("font-size:30px;line-height:1.2", "font:11px sans-serif"):
        yield style, f'<body style="{style}">Before <strong>bold</strong> after</body>'
    yield "tab stops and kerning", (
        '<body style="color:black"><pre style="tab-size:3;width:fit-content">a\tb\tc\td\te</pre>'
        '<span style="font:32px serif;font-kerning:none">AVATAVATAVATA</span></body>'
    )
    # Two otherwise identical boxes must not share a rule if the line counts
    # differ. Include enough siblings to exercise shared styles on reopening.
    text = "This is a long summary. " * 16
    summaries = "".join(
        f'<div style="display:{display};-webkit-box-orient:vertical;-webkit-line-clamp:{limit};'
        f'overflow:hidden;width:220px">{text}</div>'
        for display, limit in (("-webkit-box", 2), ("-webkit-box", 3), ("-webkit-inline-box", 1))
    )
    yield "inline summaries", "<body>" + summaries + "</body>"
    yield "shared summaries", "<body>" + summaries + "<p>Item</p>" * 45 + "</body>"


def check(browser, ref=None):
    source = (check_output(["git", "show", ref+":render.go"], cwd=ROOT, text=True)
              if ref else (ROOT/"render.go").read_text())
    policy = search(r"const framePolicy = `([^`]+)`", source)[1]
    p, errors = page(browser, ref)
    p.set_viewport_size({"width": 1450, "height": 820})
    problems = []

    def render(body):
        p.evaluate("""async html=>{
          resetView();
          showRich({html,ticket:"a".repeat(32)},active.key);
          const v=currentView;
          await new Promise(done=>v.frame.addEventListener("load",done,{once:true}));
          await v.readerReady;
          if (!v.surface) throw Error("missing translatable reader");
        }""", f"<!doctype html><html><head>{policy}</head>{body}</html>")

    for name, body in examples():
        for attempt in range(2 if name == "shared summaries" else 1):
            render(body)
            differences = p.evaluate("""()=>{
              const v=currentView, doc=v.frame.contentDocument, result=[];
              for (const el of doc.querySelectorAll("body,strong,pre,span,div")) {
                const out=v.originals.get(el), a=getComputedStyle(el), b=getComputedStyle(out);
                for (const k of ["fontSize","lineHeight","fontKerning","tabSize","webkitLineClamp"]) {
                  if (a[k]!==b[k]) result.push([el.localName,k,a[k],b[k]]);
                }
                for (const k of ["offsetWidth","offsetHeight"]) {
                  if (Math.abs(el[k]-out[k])>1) result.push([el.localName,k,el[k],out[k]]);
                }
              }
              return result;
            }""")
            if differences:
                problems.append(f"{name}, pass {attempt+1}: {differences}")
            if name == "shared summaries":
                assert p.evaluate("layouts.size===1")

    for scheme in ("light", "dark"):
        p.emulate_media(color_scheme=scheme)
        render("<body>Short note<br>Next line</body>")
        assert p.evaluate("""()=>{
          const v=currentView, s=getComputedStyle(v.originals.get(v.frame.contentDocument.body));
          return v.simple && s.fontSize==="16px" && parseFloat(s.lineHeight)>=24 &&
                 s.color===getComputedStyle(document.body).color;
        }""")
    p.close()
    assert not errors, errors
    assert not problems, "\n"+"\n".join(problems)
    print("Authored sizes, unstyled notes, tabs, kerning and shared line clamps passed")


if __name__ == "__main__":
    with sync_playwright() as pw:
        chromium = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        try:
            check(chromium, argv[1] if len(argv) > 1 else None)
        finally:
            chromium.close()
