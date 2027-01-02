"""Exercise delayed picture candidates without a mailbox. Pass a git tag for comparison."""
from re import search
from shutil import which
from sys import argv

from playwright.sync_api import sync_playwright

from layout_test import page, source_file


def setup(p, ref):
    source = source_file(ref, "render.go").decode()
    policy = search(r"const framePolicy = `([^`]+)`", source)[1]
    p.evaluate("""head=>{
      let generation=0;
      const pending=new Map();
      window.requested=key=>pending.has(key);
      const original=api;
      api=(op,q,signal)=>{
        if (op!=="pictures") return original(op,q,signal);
        // Deliberately allow a late reply from a native host after cancellation.
        return new Promise((done,fail)=>pending.set(q.keys[0],{done,fail,signal}));
      };
      window.openImages=async (markup,count)=>{
        const ticket=(++generation).toString(16).padStart(32,"0");
        const keys=Array.from({length:count},(_,i)=>'mailasset-'+ticket+'-r'+i);
        const body=markup.replace(/@([0-9]+)/g,(_,n)=>keys[n]);
        resetView();
        showRich({html:'<!doctype html><head>'+head+'</head><body>'+body+'</body>',ticket,remote:keys},
                 {...active.key,uid:generation});
        const v=currentView;
        await new Promise(done=>v.frame.addEventListener("load",done,{once:true}));
        await v.readerReady;
        if (!v.surface) throw Error("reader unavailable");
        return keys;
      };
      window.deliver=(key,w,h)=>{
        const {done,fail,signal}=pending.get(key);
        pending.delete(key);
        if (w===-1) fail(Error("offline"));
        else if (!w) done({failures:[{key,reason:"network"}]});
        else {
          const c=document.createElement("canvas");
          c.width=w;c.height=h;
          c.getContext("2d").fillRect(0,0,w,h);
          done({images:[{key,type:"image/png",data:c.toDataURL().split(",")[1]}]});
        }
        return !!signal?.aborted;
      };
      window.settled=()=>{
        const v=currentView;
        return !v.animation && !v.artDirty && v.layoutWidth===v.frame.clientWidth;
      };
      window.sizes=()=>[currentView.frame.contentDocument,currentView.surface].map(container=>
        [...container.querySelectorAll("img")].map(img=>[img.offsetWidth,img.offsetHeight]));
      window.showing=(index,key)=>{
        const v=currentView,url=v.blobs.get(key);
        return !!url && settled() && [v.frame.contentDocument,v.surface].every(container=>{
          const img=container.querySelectorAll("img")[index];
          return img.currentSrc===url && img.complete && img.naturalWidth>0 &&
                 img.offsetWidth>0 && img.offsetHeight>0;
        });
      };
    }""", policy)


def check(browser, ref=None):
    p, errors = page(browser, ref)
    setup(p, ref)
    p.set_viewport_size({"width": 1450, "height": 820})
    p.emulate_media(color_scheme="light")
    run, wait = p.evaluate, p.wait_for_function
    failures = []

    # The fallback should be usable while the preferred source is pending.
    keys = run("""()=>openImages(`
      <picture><source srcset="@0 2x"><img src="@1"></picture>
      <img src="@1" srcset="@0 600w" sizes="150px">
      <picture><source media="(min-width: 610px)" srcset="@0">
        <img style="width:100%;height:auto" src="@1"></picture>
      <img src="@2" width="300" height="120" alt="Logo">
      <img src="@1" srcset="@2 2x">
      <img src="@1" srcset="@0 600w" sizes="50vw">
      <picture><source srcset="@0 2x"><img src="@1" width="120"></picture>`,3)""")
    wait("settled()")
    before = run("sizes()")
    for sizes in before:
        if sizes[2][1] > 1:
            failures.append(f"unresolved picture became a square {sizes[2]}")
        assert sizes[3] == [300, 120], before
    run("key=>deliver(key,80,40)", keys[1])
    wait("key=>showing(2,key) && showing(4,key)", arg=keys[1])
    for sizes in run("sizes()"):
        assert abs(sizes[2][0]-2*sizes[2][1]) <= 1, sizes
    run("key=>deliver(key)", keys[2])
    run("key=>deliver(key,600,200)", keys[0])
    wait("""key=>!currentView.busy && showing(0,key) && showing(1,key) &&
          showing(2,key) && showing(5,key) && showing(6,key)""", arg=keys[0])
    wait("key=>showing(4,key)", arg=keys[1])
    assert run("key=>currentView.failed.has(key)", keys[2])

    # A 600px asset is 300 CSS pixels at 2x, or 150px at 600w/sizes=150px.
    # Both selections and the media-dependent fallback must survive a resize.
    for width, selected in ((1450, 0), (420, 1), (1450, 0)):
        p.set_viewport_size({"width": width, "height": 820})
        wait("key=>showing(2,key)", arg=keys[selected])
        source, reader = run("sizes()")
        assert source[:2] == [[300, 100], [150, 50]], source
        if reader[:2] != source[:2]:
            failures.append(f"{width}px srcset densities {source[:2]} became {reader[:2]}")
        assert all(abs(a-b) <= 1 for a, b in zip(source[2], reader[2])), (source, reader)
        assert reader[4] == [80, 40], reader
        if any(abs(a-b) > 1 for a, b in zip(source[5], reader[5])):
            failures.append(f"{width}px responsive sizes {source[5]} became {reader[5]}")
        assert reader[6] == source[6] == [120, 40], (source, reader)
    print("Fallback candidate, failed sibling and responsive source changes passed")

    assert run("!$('pictureStatus').hidden && $('pictureInfo').textContent.startsWith('1 ')")
    # A failed high-DPI alternative must not produce warnings when all actual
    # pictures are visible. A separately referenced background still matters.
    for background in ("", '<div style="background:url(@0)">Banner</div>'):
        keys = run("""bg=>openImages(bg+'<picture><source srcset="@0 2x"><img src="@1"></picture>'+
                     '<img src="@1" srcset="@0 2x">',2)""", background)
        run("key=>deliver(key)", keys[0])
        run("key=>deliver(key,80,40)", keys[1])
        wait("key=>!currentView.busy && showing(0,key) && showing(1,key)", arg=keys[1])
        if run("$('pictureStatus').hidden") == bool(background):
            failures.append("incorrect status for failed alternative with background="+str(bool(background)))
        if background:
            run("$('retryPictures').click()")
            run("key=>deliver(key,80,40)", keys[0])
            wait("key=>!currentView.busy && showing(0,key)", arg=keys[0])
            assert run("$('pictureStatus').hidden")
    print("Checked alternative images, shared background failure and retry")

    # Desktop should fetch only the visible variant and its shared logo.
    # Change viewport during the first request, then switch back and forth.
    keys = run("""()=>openImages('<picture><source media="(max-width:500px)" srcset="@0">'+
                      '<img src="@1"></picture><img src="@2">'+
                      '<style media="(max-width:500px)">body{background-image:url(@2)}</style>',3)""")
    assert run("k=>!requested(k[0]) && requested(k[1]) && requested(k[2])", keys)
    p.set_viewport_size({"width": 390, "height": 830})
    wait("currentView.frame.contentWindow.matchMedia('(max-width:500px)').matches")
    run("k=>{deliver(k[1],90,60);deliver(k[2],40,40)}", keys)
    wait("key=>requested(key)", arg=keys[0])
    run("key=>deliver(key,120,80)", keys[0])
    wait("k=>!currentView.busy && showing(0,k[0]) && showing(1,k[2])", arg=keys)
    for w, chosen in [(1450, 1), (390, 0), (1450, 1)]:
        p.set_viewport_size({"width": w, "height": 820})
        wait("key=>showing(0,key)", arg=keys[chosen])
        assert run("k=>k.every(id=>!requested(id))", keys)
    keys = run("""()=>openImages('<style media="(max-width:500px)">div{background-image:url(@0)}</style>'+
                                '<div>Responsive background</div>',1)""")
    assert run("key=>!requested(key)", keys[0])
    p.set_viewport_size({"width": 390, "height": 820})
    wait("key=>requested(key)", arg=keys[0])
    run("key=>deliver(key)", keys[0])
    wait("!currentView.busy && !$('pictureStatus').hidden")
    p.set_viewport_size({"width": 1450, "height": 820})
    wait("$('pictureStatus').hidden")
    print("Inactive artwork deferred, shared images and in-flight viewport changes passed")

    # Verify actual work, independently of the machine's speed. When the last
    # image arrives it should not require re-styling the first thirty.
    keys = run("""()=>openImages('<img width="12" height="6" src="@0">'.repeat(30)+
                               '<img width="20" height="10" src="@1">',2)""")
    run("key=>deliver(key,12,6)", keys[0])
    wait("key=>showing(29,key) && showing(0,key)", arg=keys[0])
    run("""async ()=>{
      await new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r)));
      window.unrelated=0;
      const last=currentView.frame.contentDocument.images[30];
      const original=setArtwork;
      setArtwork=(v,src,...args)=>{
        if (src.localName==='img' && src!==last) window.unrelated++;
        return original(v,src,...args);
      };
      window.restoreArtwork=()=>{setArtwork=original;};
    }""")
    run("key=>deliver(key,20,10)", keys[1])
    wait("key=>showing(30,key) && !currentView.busy", arg=keys[1])
    count = run("restoreArtwork();unrelated")
    print("Unrelated image style copies when final image arrives:", count)
    if count:
        failures.append(f"{count} redundant style copies")

    # Loss of the transport should also release an explicit placeholder.
    keys = run("""()=>openImages('<img src="@0" width="300" height="120">',1)""")
    assert run("sizes()[1][0]") == [300, 120]
    run("key=>deliver(key,-1)", keys[0])
    wait("!currentView.busy && settled()")
    if run("sizes()") != [[[0, 0]], [[0, 0]]]:
        failures.append("stale reservation after connection failure")
    assert run("!$('pictureStatus').hidden && !$('retryPictures').hidden")
    run("$('retryPictures').click()")
    run("key=>deliver(key,300,120)", keys[0])
    wait("key=>showing(0,key) && !currentView.busy", arg=keys[0])
    assert run("$('pictureStatus').hidden")

    stale = run("""()=>openImages('<img src="@0"><img src="@1">',2)""")
    fresh = run("""()=>openImages('<img src="@0">',1)""")
    assert run("key=>deliver(key,500,400)", stale[0])
    assert run("key=>deliver(key)", stale[1])
    run("key=>deliver(key,120,60)", fresh[0])
    wait("key=>!currentView.busy && showing(0,key)", arg=fresh[0])
    assert run("sizes()") == [[[120, 60]], [[120, 60]]]
    assert run("!currentView.failed.size && currentView.blobs.size===1 && $('pictureStatus').hidden")
    run("resetView()")
    p.close()
    assert not errors, errors
    print("Late success and failure after a fast message switch passed")
    assert not failures, "\n"+"\n".join(failures)
    print("Pending picture height and density-adjusted display sizes passed")


if __name__ == "__main__":
    with sync_playwright() as pw:
        chromium = pw.chromium.launch(executable_path=which("chromium"), headless=True)
        try:
            check(chromium, argv[1] if len(argv)>1 else None)
        finally:
            chromium.close()
