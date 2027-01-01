"use strict";

// Older installers verify the full action manifest when updating. Set the
// localized toolbar title here without invalidating their original favorite.
function actionTitle(language) {
  chrome.action.setTitle?.({title:language==="zh-CN"?"打开 MAIL":"Open MAIL"});
}
actionTitle("en");

function openMail(firstRun) {
  const url = chrome.runtime.getURL("index.html");
  return chrome.tabs.create({url:firstRun ? url+"#favorite" : url});
}

// Only a user opening a bookmark with the old worker can request this
// handoff. An ordinary update or browser restart must not open the inbox.
async function resumeBookmark() {
  const prefix="mail-reader-resume-";
  const markers=(await caches.keys()).filter(name=>name.startsWith(prefix));
  let resume=false;
  for (const name of markers) {
    const age=Date.now()-Number(name.slice(prefix.length));
    if (await caches.delete(name) && age>=0 && age<15000) resume=true;
  }
  if (resume && !(await chrome.runtime.getContexts({contextTypes:["TAB"]})).length) await openMail(false);
}
chrome.runtime.onInstalled.addListener(details => {
  if (details.reason === "install") openMail(true);
  else if (details.reason==="update") resumeBookmark().catch(()=>{});
});
chrome.action.onClicked.addListener(() => openMail(false));

// A manual reload in edge://extensions would invalidate every open tab.
// Wait until the user closes the last MAIL page, including compose windows.
let pending = false;
async function reloadIfIdle() {
  if (!pending || !chrome.runtime.getContexts) return;
  const pages = await chrome.runtime.getContexts({contextTypes:["TAB"]});
  if (pending && !readers.size && !pages.length) {
    pending = false;
    chrome.runtime.reload();
  }
}
chrome.runtime.onConnect.addListener(channel => {
  if (channel.name!=="mail-updated" || channel.sender?.id!==chrome.runtime.id) return;
  pending = true;
  channel.onMessage.addListener(()=>{});
  channel.onDisconnect.addListener(()=>setTimeout(reloadIfIdle,400));
});
chrome.tabs.onRemoved.addListener(()=>{if (pending) setTimeout(reloadIfIdle,400);});

// A web reader cannot call extension APIs. Only our fixed bookmark can
// request a native port. Own the port here across same-tab navigation.
const readers = new Map();
function closeReader(tabId) {
  const host = readers.get(tabId);
  if (!host) return;
  readers.delete(tabId);
  host.disconnect();
  if (pending) setTimeout(reloadIfIdle,400);
}
chrome.tabs.onRemoved.addListener(closeReader);
chrome.tabs.onReplaced.addListener((added,removed)=>closeReader(removed));
chrome.runtime.onMessage.addListener((msg,sender,reply)=>{
  const tabId = sender.tab?.id;
  if (msg?.op!=="openWeb" || sender.id!==chrome.runtime.id || sender.frameId!==0 ||
      !Number.isInteger(tabId) || sender.url?.split("#")[0]!==chrome.runtime.getURL("index.html")) return;
  closeReader(tabId);
  const host = chrome.runtime.connectNative("local.icloud.mail");
  readers.set(tabId,host);
  let opened = false;
  const timeout = setTimeout(()=>{
    if (!opened && readers.get(tabId)===host) {
      closeReader(tabId);
      reply({event:"unavailable",reason:"timeout"});
    }
  },8000);
  host.onMessage.addListener(result=>{
    if (readers.get(tabId)!==host) return;
    clearTimeout(timeout);
    if (!opened) {
      actionTitle(result.language);
      opened = result.event==="open" && /^http:\/\/127\.0\.0\.1:\d{1,5}\/mail#[a-zA-Z0-9_-]{24,80}$/.test(result.url);
      if (!opened) closeReader(tabId);
      reply(opened ? result : {event:result.event==="signin"?"signin":"unavailable",language:result.language,
        reason:result.event==="unavailable"?"listen":"native"});
    } else if (result.event==="updated") {
      pending=true;
    } else if (result.event==="login") {
      chrome.tabs.update(tabId,{url:chrome.runtime.getURL("index.html#login")}).catch(()=>{});
      closeReader(tabId);
    }
  });
  host.onDisconnect.addListener(()=>{
    void chrome.runtime.lastError;
    clearTimeout(timeout);
    if (readers.get(tabId)!==host) return;
    readers.delete(tabId);
    if (!opened) reply({event:"unavailable"});
    if (pending) setTimeout(reloadIfIdle,400);
  });
  host.postMessage({op:"openWeb"});
  return true;
});
