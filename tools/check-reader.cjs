// Runs beside the disposable MAIL installation on a hosted Windows runner.
"use strict";
const {chromium} = require("playwright-core");
const {join} = require("node:path");
const fs = require("node:fs");
const assert = require("node:assert/strict");
const base = __dirname;
const extension = join(base,"MAIL-iCloud","extension");
const bookmark = "chrome-extension://agcnhjkkojeofegngaamdoppigaopkae/index.html";

// A second extension should be able to find and modify text in the top
// document. Use a synthetic email and never contact a translation service.
const probe = join(base,"probe");
fs.mkdirSync(probe);
fs.writeFileSync(join(probe,"manifest.json"), JSON.stringify({
  manifest_version:3, name:"MAIL reader test", version:"1",
  content_scripts:[{matches:["http://127.0.0.1/mail"], js:["test.js"]}]
}));
fs.writeFileSync(join(probe,"test.js"), `
  const watch = new MutationObserver(()=>{
    const p = document.querySelector(".letterPage p");
    if (p?.translate && p.textContent === "Sample mail") {
      watch.disconnect();
      p.textContent = "Translated by test extension";
    }
  });
  watch.observe(document.body,{childList:true,subtree:true});
`);

// Exercise the installed reader, including its real Go sanitizer. Sample the
// painted result so a later CSS rule cannot silently bring the gutters back.
async function checkCanvas(p) {
  await p.setViewportSize({width:1650,height:1080});
  for (const scheme of ["light","dark"]) {
    await p.emulateMedia({colorScheme:scheme});
    for (const uid of [2,3,4]) {
      await p.locator('.message[data-uid="'+uid+'"] .openRow').click();
      await p.waitForFunction(id=>active?.m.uid===id && currentView?.surface && !currentView.animation,uid);
      const sheet=p.locator(".letterPage");
      const png=await sheet.screenshot({scale:"css",animations:"disabled"});
      const bandY=uid===2 ? null : await sheet.evaluate(el=>{
        const r=el.querySelector("em").getBoundingClientRect();
        return Math.round((r.top+r.bottom)/2-el.getBoundingClientRect().top);
      });
      const [left,right,bottom,band]=await p.evaluate(async ([data,y])=>{
        const bitmap=await createImageBitmap(new Blob([Uint8Array.from(atob(data), c=>c.charCodeAt(0))],{type:"image/png"}));
        const {width:w,height:h}=bitmap;
        const ctx=new OffscreenCanvas(w,h).getContext("2d",{willReadFrequently:true});
        ctx.drawImage(bitmap,0,0);
        const rgb=(x,y)=>Array.from(ctx.getImageData(x,y,1,1).data.slice(0,3));
        return [rgb(4,55),rgb(w-5,55),rgb(4,h-5),y===null ? null : [rgb(4,y),rgb(w-5,y)]];
      },[png.toString("base64"),bandY]);
      if (uid!==2) assert.deepEqual(band,[[48,38,65],[48,38,65]],scheme+" second row "+uid);
      const ink=[34,43,55];
      assert.deepEqual([left,right,bottom],[ink,ink,uid===2?ink:[255,255,255]],scheme+" sample "+uid);
    }
  }
  console.log("Edge pixel checks passed for light and dark canvas, tables and footer contrast.");
}

async function checkReading(p) {
  await p.locator(".message").first().locator(".openRow").focus();
  await p.keyboard.press("Shift+ArrowDown");
  assert.deepEqual(await p.locator(".pickRow:checked").evaluateAll(boxes=>
    boxes.map(b=>b.closest(".message").dataset.uid)),["1","2"]);
  await p.keyboard.press("Escape");
  assert.equal(await p.locator(".pickRow:checked").count(),0);
  const [image]=await Promise.all([
    p.waitForResponse(r=>r.url().endsWith("/api") && r.headers()["content-type"]==="image/png"),
    p.locator(".message").last().locator(".openRow").click()
  ]);
  assert.equal(image.request().method(),"POST");
  assert.match(image.headers()["cache-control"],/no-store/);
  await p.waitForFunction(()=>{
    const img=currentView?.surface?.querySelector("img");
    return img?.naturalWidth===320 && img.naturalHeight===200 && img.offsetWidth>0;
  });
  const bounds=await p.locator(".letterPage img").boundingBox();
  assert.ok(Math.abs(bounds.width/bounds.height-1.6)<0.02);
  assert.equal(await p.locator("#pictureStatus").isVisible(),false);
  console.log("Keyboard range selection and authenticated inline image transfer passed.");
  const [download,stream]=await Promise.all([
    p.waitForEvent("download"),
    p.waitForResponse(r=>r.url().endsWith("/api") && r.headers()["content-type"]==="application/octet-stream"),
    p.locator("#downloads button").click()
  ]);
  assert.equal(stream.request().method(),"POST");
  assert.match(stream.headers()["cache-control"],/no-store/);
  assert.equal(download.suggestedFilename(),"MAIL-example.txt");
  assert.ok(fs.readFileSync(await download.path()).equals(Buffer.alloc(8<<20,"MAIL_OK\n")));
  assert.match(await p.locator("#transfers").innerText(),/Ctrl\+J/);
  await download.delete();
  console.log("Edge received the complete 8 MiB attachment with the expected filename.");
}

async function check(legacy) {
  const file = join(extension,"open.js");
  const manifest = join(extension,"manifest.json");
  const workerCode = fs.readFileSync(file);
  const installed = fs.readFileSync(manifest);
  if (legacy) {
    fs.writeFileSync(file,'chrome.runtime.onInstalled.addListener(()=>{}); globalThis.legacyVersion=chrome.runtime.getManifest().version;');
    fs.writeFileSync(manifest,JSON.stringify({...JSON.parse(installed),version:"1.10.0"}));
  }
  const context = await chromium.launchPersistentContext(join(base,legacy?"old-profile":"profile"),{
    channel:"msedge", headless:true, acceptDownloads:true, ignoreDefaultArgs:["--disable-extensions"],
    args:["--disable-extensions-except="+extension+","+probe,"--load-extension="+extension+","+probe]
  });
  try {
    console.log("Testing Edge",context.browser().version());
    context.setDefaultTimeout(15000);
    const worker = context.serviceWorkers()[0] || await context.waitForEvent("serviceworker");
    assert.equal(worker.url(), new URL("open.js",bookmark).href);
    if (legacy) {
      // Edge can report the worker before the extension bindings are ready.
      // Do not swap files until the legacy script has actually run.
      let version;
      for (let attempt=0; attempt<100 && !version; ++attempt) {
        version=await worker.evaluate(()=>globalThis.legacyVersion);
        if (!version) await new Promise(done=>setTimeout(done,50));
      }
      assert.equal(version,"1.10.0");
      fs.writeFileSync(file,workerCode);
      fs.writeFileSync(manifest,installed);
    }
    const expected="https://www.gstatic.com/mail-test/sample.png";
    const images=[];
    await context.route("https://**/*",async route=>{
      const req=route.request();
      images.push(req.url()===expected && !req.headers().referer && !req.headers().cookie);
      if (req.url()!==expected) return route.abort();
      return route.fulfill({path:join(extension,"icon128.png"),contentType:"image/png",
        headers:{"Cross-Origin-Resource-Policy":"cross-origin"}});
    });
    const initial = await context.newPage();
    const restored = legacy ? context.waitForEvent("page") : null;
    await initial.goto(bookmark,{waitUntil:"commit"});
    const p = legacy ? await restored : initial;
    p.on("pageerror",err=>console.log("Page error",err.name));
    if (legacy) {
      assert.ok(initial.isClosed());
      console.log("Recovered bookmark from version 1.10.0 worker");
    }
    await p.locator(".message").first().waitFor();
    assert.match(p.url(),/^http:\/\/127\.0\.0\.1:\d+\/mail$/);
    await p.locator(".message").first().click();
    await p.getByText("Translated by test extension",{exact:true}).waitFor();
    const image=p.locator(".letterPage iframe");
    await image.waitFor({state:"visible"});
    const box=await image.boundingBox();
    assert.ok(box.width>60 && Math.abs(box.width-box.height)<2,"Image aspect ratio changed");
    assert.deepEqual(images,[true]);
    assert.equal(await p.locator("#pictureStatus").isVisible(),false);
    console.log("Isolated image recovery, proportional layout and tracking pixel test passed.");
    if (!legacy) {
      await checkCanvas(p);
      await checkReading(p);
    }
    await p.reload();
    await p.locator(".message").first().waitFor();
    await p.close();
    console.log("Edge bookmark, native reader, third-party content script and refresh passed.");
  } finally {
    await context.close();
  }
}
check(false).then(()=>check(true)).catch(err=>{console.error(err);process.exitCode=1;});
