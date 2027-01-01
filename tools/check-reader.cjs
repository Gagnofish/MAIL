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
    channel:"msedge", headless:true, ignoreDefaultArgs:["--disable-extensions"],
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
    await p.reload();
    await p.locator(".message").first().waitFor();
    await p.close();
    console.log("Edge bookmark, native reader, third-party content script and refresh passed.");
  } finally {
    await context.close();
  }
}
check(false).then(()=>check(true)).catch(err=>{console.error(err);process.exitCode=1;});
