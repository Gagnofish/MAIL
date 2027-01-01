"""Pixel checks for the mail canvas. Run with an optional git tag for comparison."""
from io import BytesIO
from shutil import which
from sys import argv

from PIL import Image, ImageColor
from playwright.sync_api import sync_playwright

from layout_test import page


DARK, NIGHT, WHITE, ROOT = "#182338", "#302641", "#ffffff", "#b9d2e6"
STYLE = """<style>html{color-scheme:light}body{margin:0;font:18px sans-serif}</style>
<style>
body{padding:18px 0}
.sheet{max-width:540px;width:86%;margin:0 auto;color:white}
table{border-spacing:0}td{padding:0}
strong{display:block;height:164px;text-align:center;line-height:52px}
p{margin:0;color:black;font-weight:bold;text-align:center;line-height:42px}
</style>"""
TITLE = "<strong>Example message</strong>"
SHEET = f'<div class="sheet" style="background:{DARK}">{TITLE}</div>'


def cases():
    # Each case specifies the actual painted content and the intended canvas.
    yield "centered block", SHEET, DARK, DARK
    for tag in ("table", "td"):
        attr = f' bgcolor="{DARK}"'
        html = (f'<table class="sheet"{attr if tag == "table" else ""}><tr>'
                f'<td{attr if tag == "td" else ""}>{TITLE}</td></tr></table>')
        yield tag + " bgcolor", html, DARK, DARK
    yield "nested transparent wrappers", (
        '<table width="100%"><tr><td><div style="width:100%">' + SHEET + '</div></td></tr></table>'
    ), DARK, DARK
    yield "hidden preheader", (
        '<div style="display:none;background:white">Preview</div>'
        '<div style="height:0;overflow:hidden;opacity:0">Hidden</div>' + SHEET
    ), DARK, DARK
    # A one-pixel spacer before or after a newsletter is not a visible
    # header or a footer. Keep it in the layout and inspect the painted edges.
    pixel = ('<img width="1" height="1" alt="" style="display:block" '
             'src="data:image/gif;base64,R0lGODlhAQABAAD/ACwAAAAAAQABAAACADs=">')
    yield "leading spacer", pixel + SHEET, DARK, DARK
    yield "trailing spacer", SHEET + pixel, DARK, DARK
    yield "visible header", '<div style="height:40px">Sender</div>' + SHEET, DARK, WHITE
    yield "transparent margins", '<div style="margin:14px 0">' + SHEET + '</div>', DARK, DARK
    yield "adjacent same-color blocks", (
        SHEET + f'<div class="sheet" style="background:{DARK};height:58px">Second section</div>'
    ), DARK, DARK
    yield "light text on white", (
        f'<div class="sheet" style="color:#888;background:white">{TITLE}</div>'
    ), WHITE, WHITE
    yield "declared root", SHEET, DARK, ROOT
    yield "visible footer", SHEET + '<p>Footer remains readable</p>', DARK, WHITE
    yield "translucent gradient", (
        '<div class="sheet" style="background:linear-gradient(rgba(0,0,0,.2) 0 65%,transparent);'
        f'color:black">{TITLE}</div>'
    ), "#cccccc", WHITE
    yield "black ink", f'<div class="sheet" style="color:black">{TITLE}</div>', WHITE, WHITE


def render(p, html, root=""):
    source = f'<!doctype html><html style="{root}"><head>{STYLE}</head><body>{html}</body></html>'
    p.evaluate("""async html=>{
      resetView();
      showRich({html,ticket:'c'.repeat(32)},active.key);
      const v=currentView;
      await new Promise(done=>v.frame.addEventListener("load",done,{once:true}));
      await v.readerReady;
      if (!v.surface) throw Error("missing translatable view");
    }""", source)


def samples(p, name, content, canvas):
    surface = p.locator(".letterPage")
    # Use the actual reader width. A tightly fitted column need not have
    # any gutters. If they exist, check both sides and the bottom margin.
    left, right, middle, footer = surface.evaluate("""s=>{
      const box=s.getBoundingClientRect(), title=s.querySelector('strong').getBoundingClientRect();
      const footer=s.querySelector("p")?.getBoundingClientRect();
      return [title.left-box.left,title.right-box.left,(title.top+title.bottom)/2-box.top,
              footer ? footer.bottom-box.top-4 : null];
    }""")
    image = Image.open(BytesIO(surface.screenshot(animations="disabled", scale="css"))).convert("RGB")
    w, h = image.size
    x, y = round((left+right)/2), round(middle)
    points = {"content": (x, y, content)}
    if left > 6:
        points["left"] = (3, y, canvas)
    if w - right > 6:
        points["right"] = (w-4, y, canvas)
    if footer is not None:
        points["footer"] = (x, round(footer), WHITE)
    points["bottom"] = (x, h-4, canvas)
    wrong = []
    for label, (px, py, expected) in points.items():
        color = image.getpixel((px, py))
        if max(abs(a-b) for a, b in zip(color, ImageColor.getrgb(expected))) > 1:
            wrong.append(f"{label} #{bytes(color).hex()} expected {expected}")
    if name in ("black ink", "translucent gradient", "visible footer"):
        # Check that glyphs were really painted on the light background.
        start = round(footer) - 36 if footer is not None else y - 82
        ink = image.crop((int(left), max(0, start), int(right), start+40))
        if ink.convert("L").getextrema()[0] > 32:
            wrong.append("missing dark text")
    return wrong


def check(browser, ref=None):
    p, errors = page(browser, ref)
    failures = []
    count = 0

    def verify(name, content, canvas):
        nonlocal count
        count += 1
        wrong = samples(p, name, content, canvas)
        if wrong:
            failures.append(f"{name} ({scheme}, {width}px): " + ", ".join(wrong))

    try:
        width = 1450
        p.set_viewport_size({"width": width, "height": 820})
        for scheme in ("light", "dark"):
            p.emulate_media(color_scheme=scheme)
            for name, html, content, canvas in cases():
                render(p, html, f"background:{ROOT}" if name == "declared root" else "")
                verify(name, content, canvas)

        # Keep one letter open while the sender's responsive rules change.
        render(p, f"""<style>.sheet{{background:{DARK}}}
          @media(prefers-color-scheme:dark){{.sheet{{background:{NIGHT}}}}}
          </style><div class="sheet">{TITLE}</div>""")
        for width, scheme in ((1450, "dark"), (2200, "dark"), (420, "dark"), (420, "light"),
                              (1450, "light"), (2200, "light")):
            p.set_viewport_size({"width": width, "height": 820})
            p.emulate_media(color_scheme=scheme)
            p.wait_for_function("""narrow=>{
              const v=currentView;
              return v.layoutWidth===v.frame.clientWidth && (v.layoutWidth<620)===narrow && !v.themeDirty;
            }""", arg=width < 620)
            color = NIGHT if scheme == "dark" else DARK
            verify("responsive theme", color, color)
        for name, max_width, canvas in (("fixed desktop letter", 500, DARK), ("narrow card", 360, WHITE)):
            render(p, SHEET.replace("background:", f"max-width:{max_width}px;background:"))
            verify(name, DARK, canvas)
    finally:
        p.close()
    assert not errors, errors
    print(ref or "working tree", f"{count-len(failures)}/{count} canvas checks passed")
    failures.extend(str(x) for x in check_rendered(browser, ref))
    assert not failures, "\n" + "\n".join(failures)



def check_rendered(browser, ref=None):
    # Check the actual Go output, including the white nested tables used by
    # announcements with a separate dark-on-white footer. Simulate image
    # decode and translation by changing layout after the first paint.
    from appearance_test import fixtures
    p, errors = page(browser, ref)
    p.set_viewport_size({"width": 1650, "height": 1080})
    p.emulate_media(color_scheme="dark")
    count = 0
    failed = []
    for idx, view in enumerate(fixtures()[-3:]):
        for isolated in (False, True):
            p.evaluate("""async ([view,isolated])=>{
              resetView();
              if (isolated) {
                view.html=view.html.replace('</body>', '<div hidden>'+'<span></span>'.repeat(6001)+'</div></body>');
              }
              showRich(view,active.key);
              const v=currentView;
              await new Promise(done=>v.frame.addEventListener("load",done,{once:true}));
              await v.readerReady;
              if (!!v.surface===isolated) throw Error("wrong reader mode");
            }""", [view, isolated])
            reader = p.locator("#richArea>iframe" if isolated else ".letterPage")
            for stage in ("initial", "image", "translation"):
                if stage == "image":
                    p.evaluate("""async ()=>{
                      const v=currentView, doc=v.frame.contentDocument;
                      const img=doc.createElement("img");
                      img.style.cssText="display:block;width:80px;height:46px";
                      img.src=pendingPixel;
                      doc.querySelector("strong").append(img);
                      if (v.surface) v.surface.querySelector("strong").append(img.cloneNode());
                      await img.decode();
                    }""")
                if stage == "translation":
                    p.evaluate("""()=>{
                      const v=currentView, root=v.surface||v.frame.contentDocument;
                      root.querySelector("strong").prepend("Translated example. ".repeat(72));
                    }""")
                p.wait_for_function("!currentView.animation")
                if isolated and stage=="translation":
                    assert p.evaluate("currentView.frame.contentDocument.documentElement.scrollHeight<=currentView.frame.clientHeight+1")
                img = Image.open(BytesIO(reader.screenshot(scale="css"))).convert("RGB")
                w, h = img.size
                count += 1
                edges = [img.getpixel((x, 55)) for x in (4, w-5)]
                end = img.getpixel((4, h-5))
                expected = (34, 43, 55)
                if edges != [expected, expected] or end != ((255, 255, 255) if idx else expected):
                    failed.append((idx, isolated, stage, edges, end))
    p.close()
    assert not errors, errors
    print(ref or "working tree", f"{count-len(failed)}/{count} nested sheet and footer checks passed")
    return failed


if __name__ == "__main__":
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        try:
            check(browser, argv[1] if len(argv) > 1 else None)
        finally:
            browser.close()
