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
    fs.writeFileSync(file,'chrome.runtime.onInstalled.addListener(()=>{});');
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
      assert.equal(await worker.evaluate(()=>chrome.runtime.getManifest().version),"1.10.0");
      fs.writeFileSync(file,workerCode);
      fs.writeFileSync(manifest,installed);
    }
    const p = await context.newPage();
    p.on("pageerror",err=>console.log("Page error",err.name));
    await p.goto(bookmark,{waitUntil:"commit"});
    if (legacy) {
      await new Promise(done=>setTimeout(done,2400));
      console.log("With legacy background",context.pages().map(t=>t.url().split("#")[0]),"workers",context.serviceWorkers().length);
      for (const w of context.serviceWorkers()) {
        console.log("Active version",await w.evaluate(()=>chrome.runtime.getManifest().version));
      }
    }
    await p.locator(".message").first().waitFor();
    if (p.url().startsWith("chrome-extension:")) {
      console.log("Reader fallback",await p.locator("#toast").textContent());
      // Only log the event name, never the one-time launch URL.
      console.log("Second handshake",await p.evaluate(async()=>{
        try {return (await chrome.runtime.sendMessage({op:"openWeb"}))?.event;}
        catch (e) {return e.message;}
      }));
    }
    assert.match(p.url(),/^http:\/\/127\.0\.0\.1:\d+\/mail$/);
    await p.locator(".message").first().click();
    await p.getByText("Translated by test extension",{exact:true}).waitFor();
    await p.reload();
    await p.locator(".message").first().waitFor();
    await p.close();
    console.log("Edge bookmark, native reader, third-party content script and refresh passed.");
  } finally {
    await context.close();
  }
}
check(false).then(()=>check(true)).catch(err=>{console.error(err);process.exitCode=1;});
