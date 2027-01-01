"""Compare synthetic mail in the isolated frame and the translatable reader."""
from shutil import which

from playwright.sync_api import sync_playwright

from layout_test import page


STYLE = """<style>html{color-scheme:light}body{margin:0;font:16px/20px sans-serif}</style>
<style>
html{background:#d3e3ed}
body{background:#fafafa}
table{border-spacing:0;margin:auto;width:100%}
td{padding:0;color:#132242}
strong,em{display:block;height:40px}
@media(prefers-color-scheme:dark){td{color:#e1f2f3;background:#132242}}
</style>"""
TABLE = '<table><tr><td><strong>Item</strong></td></tr></table>'
FIXED = TABLE.replace('<table>', '<table style="width:610px">')
GRID = """<table><tr><td>
<div style="display:grid;grid-template-columns:1fr 1fr;gap:12px">
<strong style="grid-column:2;grid-row:1">Second</strong><em>First</em>
</div></td></tr></table>"""


def cases():
    # Expected table inset and top before scaling, and fixed content width if any.
    yield "outer padding", "padding:25px 32px", "padding:10px", TABLE, (42, 35, None)
    yield "outer margin and border", "margin:15px auto;max-width:530px;border:12px solid navy", \
          "padding:10px", TABLE, (22, 37, 510)
    yield "outer border box", "box-sizing:border-box;max-width:530px;margin:auto;padding:20px", \
          "padding:10px", TABLE, (30, 30, 470)
    for prop in ("width", "min-width"):
        style = f"{prop}:100%;padding:20px;border:3px solid navy"
        yield f"body {prop}", "", style, TABLE, (23, 23, None)
        yield f"html {prop}", style, "", TABLE, (23, 23, None)
    yield "two-column grid", "", "padding:16px", GRID, (16, 16, None)
    yield "fixed table in padded body", "", "padding:18px", FIXED, (18, 18, 610)
    yield "fixed table in centered block", "", "", \
          '<div style="margin:18px">' + FIXED + '</div>', (18, 18, 610)


def render(p, root, body, content):
    html = f'<!doctype html><html style="{root}"><head>{STYLE}</head><body style="{body}">{content}</body></html>'
    p.evaluate("""async html=>{
      resetView();
      showRich({html},active.key);
      const v=currentView;
      await new Promise(done=>v.frame.addEventListener("load",done,{once:true}));
      await v.readerReady;
      if (!v.surface) throw Error("missing translatable view");
    }""", html)


def measure(p):
    return p.evaluate("""()=>{
      const v=currentView, doc=v.frame.contentDocument, s=v.surface;
      function read(container, x, y) {
        const box=selector=>{
          const r=container.querySelector(selector).getBoundingClientRect();
          return [r.left-x,r.top-y,r.width,r.height];
        };
        const td=container.querySelector("td");
        return {table:box("table"), item:box("strong"),
                first:container.querySelector("em") && box("em"),
                ink:td.ownerDocument.defaultView.getComputedStyle(td).color};
      }
      const bounds=s.getBoundingClientRect();
      return {width:v.frame.clientWidth,
        source:read(doc,0,0), reader:read(s,bounds.x,bounds.y),
        heights:[doc.documentElement.scrollHeight,bounds.height],
        extra:[doc.documentElement.scrollWidth-v.frame.clientWidth,s.scrollWidth-s.clientWidth]};
    }""")


def verify(info, dimensions, fixed, grid, ink):
    width = info["width"]
    inset, top, column = dimensions
    zoom = min(1, width/(column+2*inset)) if fixed else 1
    size = (column if fixed else min(column or width, width-2*inset))*zoom
    x, y = (width-size)/2, top*zoom
    expected = [x, y, size, 40*zoom]

    def close(label, actual, target):
        # Fractional column widths and scaled borders round differently in Edge.
        assert all(abs(a-t) <= 1.5 for a, t in zip(actual, target)), (label, actual, target)

    assert max(info["extra"]) <= 1, ("horizontal overflow", info)
    close("top and bottom gutters", info["heights"], [2*y + 40*zoom]*2)
    for view in ("source", "reader"):
        result = info[view]
        close(view+" table", result["table"], expected)
        left, _, span, _ = result["table"]
        assert abs(left-(width-left-span)) <= 1.5, ("unequal gutters", view, result)
        assert result["ink"] == ink, (view, result)
        if grid:
            cell = (size-12)/2
            close(view+" first column", result["first"], [x, y, cell, 40])
            close(view+" second column", result["item"], [x+cell+12, y, cell, 40])
        else:
            close(view+" content", result["item"], expected)
    close("source and reader", info["source"]["table"], info["reader"]["table"])


def check(browser):
    p, errors = page(browser)
    failures = []
    for name, root, body, content, dimensions in cases():
        p.set_viewport_size({"width": 1450, "height": 820})
        p.emulate_media(color_scheme="light")
        render(p, root, body, content)
        for width, scheme in ((1450, "light"), (420, "light"), (420, "dark"), (1450, "dark"), (1450, "light")):
            p.set_viewport_size({"width": width, "height": 820})
            p.emulate_media(color_scheme=scheme)
            ink = "rgb(225, 242, 243)" if scheme == "dark" else "rgb(19, 34, 66)"
            p.wait_for_function("""([narrow,ink])=>{
              const v=currentView;
              return v.surface && !v.themeDirty && !v.animation &&
                v.frame.clientWidth===v.layoutWidth && (v.layoutWidth<610)===narrow &&
                getComputedStyle(v.surface.querySelector("td")).color===ink;
            }""", arg=[width < 610, ink])
            try:
                verify(measure(p), dimensions, FIXED in content, content == GRID, ink)
            except AssertionError as exc:
                failures.append(f"{name}, {width}, {scheme}: {exc}")
                break
    p.close()
    assert not errors, errors
    assert not failures, "\n"+"\n".join(failures)
    print("Root and body boxes, responsive table gutters, grid placement and theme changes passed")


if __name__ == "__main__":
    with sync_playwright() as pw:
        chromium = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        try:
            check(chromium)
        finally:
            chromium.close()
