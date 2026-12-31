"use strict";

function openMail(firstRun) {
  const url = chrome.runtime.getURL("index.html");
  return chrome.tabs.create({url:firstRun ? url+"#favorite" : url});
}

// Open once when the user installs the extension. A browser restart or
// update must not automatically open a mailbox tab in the background.
chrome.runtime.onInstalled.addListener(details => {
  if (details.reason === "install") openMail(true);
});
chrome.action.onClicked.addListener(() => openMail(false));

// A manual reload in edge://extensions would invalidate every open tab.
// Wait until the user closes the last MAIL page, including compose windows.
let pending = false;
async function reloadIfIdle() {
  if (!pending || !chrome.runtime.getContexts) return;
  const pages = await chrome.runtime.getContexts({contextTypes:["TAB"]});
  if (pending && !pages.length) {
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
