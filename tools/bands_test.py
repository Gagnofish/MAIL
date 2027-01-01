"""Compare the side pixels of adjacent message sections, with an optional baseline tag."""
from base64 import b64encode
from io import BytesIO
from shutil import which
from sys import argv

from PIL import Image, ImageColor
from playwright.sync_api import sync_playwright

from canvas_test import DARK, NIGHT, STYLE, WHITE, page, render


TEAL, PALE = "#174449", "#e8edf6"
RESET = """<style>body{padding:0;background:white}
  @media(prefers-color-scheme:dark){div.panel:first-of-type{background:#174449!important}}
</style>"""
FOOTER = '<p style="height:64px;background:white">Footer text</p>'


def cases():
    for label, bands in [
        ("two adjacent blocks", [(DARK, 204), (NIGHT, 122)]),
        ("three adjacent blocks", [(DARK, 84), (NIGHT, 146), (DARK, 90)]),
    ]:
        blocks = "".join(f'<div class="sheet panel" style="background:{color}">'
                         f'<strong style="height:{height}px">Section</strong></div>' for color, height in bands)
        colors = [color for color, _ in bands]
        yield label, RESET + blocks, colors, colors, True

    for collapse in ("separate", "collapse"):
        rows = "".join(f'<tr bgcolor="{color}"><td><strong style="height:{height}px">Section</strong></td></tr>'
                       for color, height in ((DARK, 204), (NIGHT, 122)))
        table = (f'<table class="sheet" style="border-collapse:{collapse}" bgcolor="#ffffff">'
                 f'{rows}<tr bgcolor="#ffffff"><td>{FOOTER}</td></tr></table>')
        yield "row colors "+collapse, RESET + table, [DARK, NIGHT], [DARK, NIGHT], False

    yield "white table single dark cell", (
        f'<table class="sheet" bgcolor="#ffffff"><tr><td bgcolor="{DARK}">'
        '<strong>Single cell</strong></td></tr></table>'), [DARK], [DARK], False
    yield "pale card", (f'<div class="sheet" style="background:{PALE};color:black">'
                        '<strong>Example</strong></div>'), [PALE], [WHITE], False

    # A narrow banner followed by ordinary white paper is not a dark page.
    png = BytesIO()
    Image.new("RGB", (8, 2), DARK).save(png, "PNG")
    src = b64encode(png.getvalue()).decode()
    banner = (f'<div class="sheet"><strong style="height:72px"><img src="data:image/png;base64,{src}" '
              'style="display:block;width:100%;height:72px"></strong>'
              '<p style="height:180px">Message text</p></div>')
    yield "ordinary banner image", RESET + banner, [DARK], [WHITE], False


def open_mail(p, content, isolated):
    if not isolated:
        render(p, content, "background:white")
        return
    # Force the existing oversized-message fallback without visible filler.
    html = (f'<!doctype html><html style="background:white"><head>{STYLE}</head><body>{content}'
            '<div style="display:none">' + '<span></span>'*2001 + '</div></body></html>')
    p.evaluate("""async html=>{
      resetView();
      showRich({html}, active.key);
      const v=currentView;
      await new Promise(done=>v.frame.addEventListener("load",done,{once:true}));
      await v.readerReady;
      if (v.surface) throw Error("isolated reader expected");
    }""", html)


def sample(p, isolated, fills, gutters):
    # Take coordinates from semantic elements in each view. The DOM tree,
    # image rounding and scaled column widths can differ between renderers.
    rows = p.evaluate("""()=>{
      const v=currentView, root=v.surface || v.frame.contentDocument;
      const top=v.surface?.getBoundingClientRect().top || 0;
      return Array.from(root.querySelectorAll("strong,p"), el=>{
        const r=el.getBoundingClientRect();
        return [el.localName, r.top-top, r.bottom-top];
      });
    }""")
    reader = p.locator("#richArea>iframe" if isolated else ".letterPage")
    image = Image.open(BytesIO(reader.screenshot(scale="css", animations="disabled"))).convert("RGB")
    w, h = image.size
    issues = []
    section = 0
    for tag, top, bottom in rows:
        if tag == "p":
            fill = side = WHITE
            ink = image.crop((w//4, round(top), 3*w//4, round(top)+42))
            if ink.convert("L").getextrema()[0] > 40:
                issues.append("footer text missing")
        else:
            fill, side = fills[section], gutters[section]
            section += 1
        # Probe just inside each section, so a color extending past the
        # boundary cannot conceal a gap or repaint the next row's footer.
        for y in (round(top)+4, round(bottom)-5):
            assert 0 <= y < h, (tag, rows, w, h)
            for x, color in ((4, side), (w//2, fill), (w-5, side)):
                pixel = image.getpixel((x, y))
                if max(abs(a-b) for a, b in zip(pixel, ImageColor.getrgb(color))) > 1:
                    issues.append(f"({x},{y}) #{bytes(pixel).hex()} expected {color}")
    assert section == len(fills), rows
    return issues


def check(browser, ref=None):
    p, errors = page(browser, ref)
    problems = []
    count = 0
    try:
        for name, html, colors, edges, adaptive in cases():
            for isolated in (False, True):
                p.set_viewport_size({"width": 1450, "height": 840})
                p.emulate_media(color_scheme="light")
                open_mail(p, html, isolated)
                for width, theme in ((1450, "light"), (420, "light"), (420, "dark"), (1450, "dark")):
                    p.set_viewport_size({"width": width, "height": 840})
                    p.emulate_media(color_scheme=theme)
                    fills, gutters = colors.copy(), edges.copy()
                    if adaptive and theme == "dark":
                        fills[0] = gutters[0] = TEAL
                    p.wait_for_function("""narrow=>{
                      const v=currentView;
                      return !v.animation && v.width===v.frame.clientWidth && (v.width<620)===narrow &&
                        (!v.surface || (!v.themeDirty && v.layoutWidth===v.width));
                    }""", arg=width < 620)
                    issues = sample(p, isolated, fills, gutters)
                    count += 1
                    if issues:
                        view = "iframe" if isolated else "reader"
                        problems.append(f"{name} {view} {width}px {theme}: {issues[0]} ({len(issues)} mismatches)")
    finally:
        p.close()
    assert not errors, errors
    print(ref or "working tree", f"{count-len(problems)}/{count} section and footer checks passed")
    assert not problems, "\n"+"\n".join(problems)


if __name__ == "__main__":
    with sync_playwright() as pw:
        chromium = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        try:
            check(chromium, argv[1] if len(argv) > 1 else None)
        finally:
            chromium.close()
