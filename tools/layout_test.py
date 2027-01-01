"""Exercise rich body rendering with generated messages and no live account."""
from base64 import b64encode
from functools import cache
from pathlib import Path
from shutil import which
from statistics import median
from subprocess import check_output
from sys import argv
from urllib.parse import urlsplit

from playwright.sync_api import sync_playwright


REPO = Path(__file__).resolve().parents[1]
ROOT = REPO / "cmd" / "mail"
ORIGIN = "http://127.0.0.1:8123"


@cache
def source_prefix(ref):
    # Releases through 1.15 kept the Go package at the repository root.
    files = check_output(["git", "ls-tree", "--name-only", ref, "cmd/mail/edge/manifest.json"], cwd=REPO)
    return "cmd/mail/" if files else ""


def source_file(ref, name):
    if not ref:
        return (ROOT / name).read_bytes()
    return check_output(["git", "show", f"{ref}:{source_prefix(ref)}{name}"], cwd=REPO)


def page(browser, ref=None):
    p = browser.new_page()
    p.set_default_timeout(6000)
    errors = []
    p.on("pageerror", lambda e: errors.append(str(e)))

    def fixture(route):
        req = route.request
        name = urlsplit(req.url).path[1:]
        if req.url.startswith(ORIGIN + "/"):
            if name == "start":
                return route.fulfill(json={"session": "a"*64})
            if name == "api":
                replies = {"state": {"email": "demo@icloud.com"},
                           "list": {"total": 1, "validity": 1, "messages": [{"uid": 1, "subject": "Sample"}]},
                           "read": {"seen": True, "body": "Sample"}}
                return route.fulfill(json=replies.get(req.post_data_json["op"], {}))
            if name == "mail":
                name = "index.html"
            if name in ("index.html", "app.js", "style.css", "icon.svg"):
                if ref:
                    data = source_file(ref, "edge/" + name)
                    return route.fulfill(body=data, content_type={"js": "text/javascript", "css": "text/css",
                        "svg": "image/svg+xml", "html": "text/html"}[name.split(".")[-1]])
                return route.fulfill(path=ROOT/"edge"/name)
        errors.append(req.url)
        return route.abort()

    p.route("**/*", fixture)
    p.goto(ORIGIN+"/mail#"+"B"*26)
    p.locator(".openRow").first.click()
    p.wait_for_function("!!active")
    p.evaluate("""icons => {
      let ticketNo=0;
      window.letter = ({uid=1, color="navy", icon=0, rows=200}={}) => {
        const ticket=(++ticketNo).toString(16).padStart(32,"0"), slot="mailasset-"+ticket+"-i0";
        const html='<!doctype html><style>body{margin:0}td{padding:3px;color:'+color+'}</style>'+
          '<div style="background-image:url('+slot+')"><img alt="Logo" src="'+slot+'"></div>'+
          '<a href="https://example.org/link">Open link</a><table>'+
          '<tr><td>Sample entry</td><td><b>Item</b></td></tr>'.repeat(rows)+'</table>';
        resetView();
        showRich({html,ticket,images:[{key:slot,type:"image/png",data:icons[icon]}]}, {...active.key,uid});
      };
      window.measure = (options) => new Promise((resolve,reject)=>{
        const start=performance.now();
        let first, fitted;
        letter(options);
        function tick() {
          const v=currentView, elapsed=performance.now()-start;
          if (elapsed>5000) return reject(new Error("Layout not ready"));
          const ready=v.surface?.offsetHeight>0;
          if (first===undefined && (ready || (v.frame.contentDocument?.querySelector("table") &&
              v.frame.clientHeight>100 && getComputedStyle(v.frame).visibility==="visible"))) {
            first=performance.now()-start;
          }
          // A browser-default 150px iframe can be visible before the
          // original body has been measured. Record both milestones,
          // then wait for the translator layout's first width/zoom pass.
          const sized=ready && v.layoutWidth>0;
          if (fitted===undefined && first!==undefined && (sized ||
              (!ready && parseFloat(v.frame.style.height)>100))) fitted=performance.now()-start;
          if (sized) return resolve([first,fitted,performance.now()-start]);
          requestAnimationFrame(tick);
        }
        requestAnimationFrame(tick);
      });
    }""", [b64encode((ROOT/f"edge/icon{n}.png").read_bytes()).decode() for n in (16, 48)])
    return p, errors


def benchmark(browser, ref=None):
    runs = [(version, *page(browser, version), []) for version in ([ref, None] if ref else [None])]
    for _ in range(6):
        for _, p, _, samples in runs:
            samples.append(p.evaluate("measure()"))
    for version, p, errors, samples in runs:
        print(version or "current", "ms to first visible, fitted, translatable",
              "initial", [round(x, 1) for x in samples[0]],
              "5 reopens, median", [round(median(x), 1) for x in zip(*samples[1:])])
        p.close()
        assert not errors, errors


def check(browser):
    p, errors = page(browser)
    run = p.evaluate
    first, fitted, translated = run("measure()")
    assert first <= fitted < translated
    assert run("layouts.size===1 && layoutBytes>0")
    run("""() => {
      window.previousLayout=layouts.values().next().value;
      const cell=document.querySelector(".letterPage td");
      cell.textContent="Injected translation";
      cell.style.color="lime";
      window.oldImage=document.querySelector(".letterPage img").src;
    }""")
    # The original sandbox still paints every cell. The translated view
    # should use complete saved rules without another style read per cell.
    run("""async ()=>{
      window.repeatCells=0;
      const finished=measure({icon:1});
      const v=currentView;
      v.frame.addEventListener("load",()=>{
        const w=v.frame.contentWindow;
        const original=w.getComputedStyle.bind(w);
        w.getComputedStyle=(el,...args)=>{
          if (el.localName==="td") repeatCells++;
          return original(el,...args);
        };
      },{once:true});
      await finished;
    }""")
    assert run("repeatCells") == 0
    assert run("layouts.size===1 && layouts.values().next().value===previousLayout")
    assert run("""() => {
      const cell=document.querySelector(".letterPage td");
      const img=document.querySelector(".letterPage img");
      return cell.textContent==="Sample entry" && getComputedStyle(cell).color==="rgb(0, 0, 128)" &&
        img.src!==oldImage && img.src.startsWith("blob:") && img.naturalWidth===48 &&
        getComputedStyle(img.parentNode).backgroundImage.includes(img.src) &&
        document.querySelector(".letterPage a").href==="https://example.org/link" &&
        !/Sample entry|Injected|example\\.org|blob:|mailasset-|data:image/.test(JSON.stringify([...layouts]));
    }""")
    run('measure({color:"red"})')
    assert run('layouts.size===2 && getComputedStyle(document.querySelector(".letterPage td")).color==="rgb(255, 0, 0)"')
    run("measure({uid:2})")
    assert run("layouts.size===3")
    run("previousLayout.until=0; pruneLayouts()")
    assert run("layouts.size===2")
    run("letter({uid:3}); measure({uid:4,rows:1})")
    assert run('layouts.size===2 && document.querySelectorAll(".letterPage td").length===2')
    for uid in range(5, 10):
        run("uid=>measure({uid,rows:12})", uid)
    assert run("layouts.size===5 && layoutBytes<=layoutLimit")
    run("clearLayouts()")
    assert run("layouts.size===0 && layoutBytes===0")
    run("""async () => {
      letter({uid:10});
      const v=currentView;
      await new Promise(done=>v.frame.addEventListener("load",done,{once:true}));
      v.frame.contentDocument.querySelector("td").style.color="lime";
      await v.readerReady;
    }""")
    assert run("layouts.size===0 && layoutBytes===0")
    p.close()
    assert not errors, errors
    print("Source and ticket changes, fresh artwork, isolated edits, cancellation and expiry passed")


if __name__ == "__main__":
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        try:
            check(browser)
            benchmark(browser, argv[1] if len(argv) > 1 else None)
        finally:
            browser.close()
