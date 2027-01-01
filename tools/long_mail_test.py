"""First-load table timings and style comparisons with MAIL's real frame policy."""
from shutil import which
from statistics import median
from sys import argv

from playwright.sync_api import sync_playwright

from artwork_test import setup
from layout_test import page


def fixture(browser,ref=None):
    p,errors=page(browser,ref)
    setup(p,ref)
    p.evaluate("""()=>{
      window.tableSample=async(rows,extra="",root="")=>{
        let content="<style>td{color:navy;padding:4px 7px}td.total{text-align:right;width:25%}"+
          ".notice td{font-weight:bold;color:teal}@media(max-width:550px){td{padding:2px}}"+extra+"</style>";
        content+="<table style='width:100%' "+root+">";
        for(let i=1;i<=rows;i++) content+='<tr'+(i%10?'':' class="notice"')+'><td><strong>项目 '+
          i+'</strong></td><td class="total">Item '+i+'</td></tr>';
        clearLayouts();
        const t=performance.now();
        const done=openImages(content+"</table>",0);
        let count=0;
        currentView.frame.addEventListener("load",()=>{
          const w=currentView.frame.contentWindow;
          const css=w.getComputedStyle.bind(w);
          w.getComputedStyle=(el,...args)=>{if(el.localName==="td") count++;return css(el,...args);};
        },{once:true});
        await done;
        const elapsed=performance.now()-t;
        const v=currentView;
        if(v.surface.querySelectorAll("tr").length!==rows ||
          !v.surface.innerText.includes("Item "+rows)) throw Error("missing table");
        return [Math.round(elapsed),count];
      };
      window.tableDiff=()=>{
        const v=currentView,d=v.frame.contentDocument;
        for(const tr of d.querySelectorAll("tr")) {
          for(const cell of tr.cells){
            const dst=v.originals.get(cell), a=d.defaultView.getComputedStyle(cell), b=getComputedStyle(dst);
            for(const key of ["color","backgroundColor","direction","fontWeight","paddingLeft","borderTop","textAlign"]) {
              if(a[key]!==b[key]) return [tr.rowIndex,cell.cellIndex,key,a[key],b[key]];
            }
            if(Math.abs(cell.offsetWidth-dst.offsetWidth)>1 || Math.abs(cell.offsetHeight-dst.offsetHeight)>1)
              return [tr.rowIndex,cell.cellIndex,cell.offsetWidth,dst.offsetWidth,cell.offsetHeight,dst.offsetHeight];
          }
        }
        return [];
      };
    }""")
    return p,errors


def verify(browser):
    p,errors=fixture(browser)
    for extra,root in [
        ("",""),
        ("tr:nth-child(odd)>td{background:red}td+td{font-weight:bold} tr:first-child td{color:orange}",""),
        ("tr.notice~tr td{border-top:1px solid green}",""),
        ("","dir=auto"),
    ]:
        elapsed,count=p.evaluate("x=>tableSample(70,x[0],x[1])",[extra,root])
        assert (count<20 if not extra and not root else count>=140), (extra,count)
        assert not (diff:=p.evaluate("tableDiff()")), diff
    ms,n=p.evaluate("tableSample(1400)")
    assert n < 20, n
    assert not (diff:=p.evaluate("tableDiff()")), diff
    for width in [390,1420]:
        p.set_viewport_size({"width":width,"height":815})
        p.wait_for_function("()=>settled()")
        assert not (diff:=p.evaluate("tableDiff()")), diff
    assert p.evaluate("""async()=>{
      const old=yieldReader;
      let interrupted=0;
      yieldReader=async()=>{
        if (!interrupted++) await openImages("<div>Current</div>",0);
      };
      try {await tableSample(1400);} catch {}
      yieldReader=old;
      return interrupted && currentView.surface.innerText==="Current" &&
        !document.querySelector(".letterPage tr") && document.querySelectorAll(".letterPage").length===1;
    }""")
    p.close()
    assert not errors,errors
    print("Safe table reuse, row selectors, direction, resize, cancellation and 1,400 visible rows passed",ms,n)


def benchmark(browser,ref):
    runs=[(version,*fixture(browser,version),[]) for version in (ref,None)]
    for i in range(8):
        for _,p,_,samples in runs[::1 if i%2==0 else -1]:
            samples.append(p.evaluate("tableSample(200)"))
    for version,p,errors,samples in runs:
        print(version or "current","200 rows, ms to translatable, table style reads",
              samples,"median",list(map(median,zip(*samples))))
        p.close()
        assert not errors,errors


if __name__=="__main__":
    with sync_playwright() as pw:
        browser=pw.chromium.launch(executable_path=which("chromium"),headless=True)
        try:
            verify(browser)
            if len(argv)>1:
                benchmark(browser,argv[1])
        finally:
            browser.close()
