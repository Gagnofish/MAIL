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
