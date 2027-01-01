// Local worker test. There is no real Edge profile or native process here.
"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const path = require("node:path");
function event() {
  const listeners = [];
  return {addListener:fn=>listeners.push(fn), fire:(...args)=>listeners.map(fn=>fn(...args))};
}
const hosts = [], opened = [], navigated = [];
const id = "testmail", url = "chrome-extension://"+id+"/index.html";
let reloads = 0;
const tabs = {onRemoved:event(),onReplaced:event(),create:({url})=>opened.push(url),
  update:async (tab,{url})=>navigated.push([tab,url])};
const runtime = {id,getURL:s=>"chrome-extension://"+id+"/"+s,
  onInstalled:event(),onMessage:event(),onConnect:event(),getContexts:async()=>[],
  reload:()=>reloads++,connectNative:name=>{
    assert.equal(name,"local.icloud.mail");
    const host={onMessage:event(),onDisconnect:event(),closed:false,
      disconnect(){this.closed=true;},postMessage:q=>assert.equal(q.op,"openWeb")};
    hosts.push(host);
    return host;
  }};
const markers=new Set();
const caches={keys:async()=>[...markers], delete:async name=>markers.delete(name)};
const ctx=vm.createContext({caches,chrome:{tabs,runtime,action:{onClicked:event()}},setTimeout,clearTimeout});
vm.runInContext(fs.readFileSync(path.join(__dirname,"../cmd/mail/edge/open.js"),"utf8"),ctx);
function ask(tabId,from=url) {
  let reply;
  runtime.onMessage.fire({op:"openWeb"},{id,frameId:0,url:from,tab:{id:tabId}},r=>reply=r);
  return ()=>reply;
}

(async()=>{
  runtime.onInstalled.fire({reason:"update"});
  assert.equal(opened.length,0);
  runtime.onInstalled.fire({reason:"install"});
  assert.deepEqual(opened,[url+"#favorite"]);
  ask(1,"https://example.org");
  assert.equal(hosts.length,0);
  const a=ask(1), b=ask(2);
  const local="http://127.0.0.1:32101/mail#"+"A".repeat(26);
  hosts[0].onMessage.fire({event:"open",url:local});
  hosts[1].onMessage.fire({event:"open",url:"https://example.org"});
  assert.equal(a().url,local);
  assert.equal(b().event,"unavailable");
  assert.ok(hosts[1].closed);
  const c=ask(2);
  hosts[2].onMessage.fire({event:"open",url:local});
  assert.equal(c().url,local);
  hosts[0].onMessage.fire({event:"updated"});
  tabs.onRemoved.fire(1);
  await vm.runInContext("reloadIfIdle()",ctx);
  assert.ok(hosts[0].closed && !hosts[2].closed);
  assert.equal(reloads,0);
  hosts[2].onMessage.fire({event:"login"});
  assert.deepEqual(navigated,[[2,url+"#login"]]);
  assert.ok(hosts[2].closed);
  await vm.runInContext("reloadIfIdle()",ctx);
  assert.equal(reloads,1);
  const d=ask(3);
  hosts[3].onMessage.fire({event:"signin"});
  assert.ok(hosts[3].closed && d().event==="signin");
  markers.add("mail-reader-resume-"+(Date.now()-60000));
  await vm.runInContext("resumeBookmark()",ctx);
  assert.equal(opened.length,1);
  assert.equal(markers.size,0);
  markers.add("mail-reader-resume-"+Date.now());
  await vm.runInContext("resumeBookmark()",ctx);
  await vm.runInContext("resumeBookmark()",ctx);
  assert.deepEqual(opened,[url+"#favorite",url]);
  markers.add("mail-reader-resume-"+Date.now());
  runtime.getContexts=async()=>[{tabId:3}];
  await vm.runInContext("resumeBookmark()",ctx);
  assert.equal(opened.length,2);
  assert.equal(markers.size,0);
  console.log("Bookmark, sign-in, address check, independent tabs and update handoff passed");
})().catch(e=>{console.error(e);process.exitCode=1;});
