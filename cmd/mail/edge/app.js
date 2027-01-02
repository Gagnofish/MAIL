"use strict";
const $ = id => document.getElementById(id);

// UI labels come from MAIL's own template. Capture them once, before
// loading any user data. Never walk or translate an email or an address.
let uiLocale="en";
const staticLabels=[];
function tr(text) {
  return uiLocale==="zh-CN" && Object.hasOwn(chinese,text) ? chinese[text] : text;
}
function translatedLabels(fields) {
  const labels=Object.create(null);
  for (const [key,label] of Object.entries(fields)) {
    Object.defineProperty(labels,key,{enumerable:true,get:()=>tr(label)});
  }
  return labels;
}
function messageCount(n) {
  return n+(uiLocale==="en" && n===1?" message":tr(" messages"));
}
function setInterfaceLanguage(value) {
  const next=value==="zh-CN"?"zh-CN":"en";
  if (document.documentElement.dataset.ui===next) return;
  uiLocale=next;
  dates.clear();
  document.documentElement.dataset.ui=next;
  for (const set of staticLabels) set();
  for (const b of [$("loginLanguage"),$("mailLanguage")]) {
    b.lang=next==="en"?"zh-CN":"en";
    b.textContent=next==="en"?"简体中文":"English";
    b.title=next==="en"?"Switch to Simplified Chinese":tr("Switch to English");
  }
}
function initializeLanguage() {
  const nodes=document.createTreeWalker(document.body,NodeFilter.SHOW_TEXT);
  while (nodes.nextNode()) {
    const node=nodes.currentNode, value=node.data, label=value.trim();
    if (Object.hasOwn(chinese,label)) staticLabels.push(()=>{node.data=value.replace(label,tr(label));});
  }
  for (const el of document.querySelectorAll("[title],[aria-label],[placeholder],[aria-placeholder],[lang]")) {
    for (const attr of ["title","aria-label","placeholder","aria-placeholder"]) {
      const label=el.getAttribute(attr);
      if (label && Object.hasOwn(chinese,label)) staticLabels.push(()=>el.setAttribute(attr,tr(label)));
    }
    if (el.hasAttribute("lang") && !el.classList.contains("language")) staticLabels.push(()=>{el.lang=uiLocale;});
  }
  let selected;
  try {selected=sessionStorage.getItem("mail-language");} catch {}
  setInterfaceLanguage(selected);
  $("loginLanguage").onclick=$("mailLanguage").onclick=async e=>{
    const b=e.currentTarget, language=b.lang;
    if (busy || changing || sending || $("write").open) return;
    b.disabled=true;
    try {
      const state=await api("language",{language});
      if (state.language!==language) throw Error("language");
      try {sessionStorage.setItem("mail-language",language);} catch {}
      if (!$("inbox").hidden) {
        // Restart only this tab after a deliberate change. The native web
        // session remains valid. Never interrupt a newly opened editor.
        if (!$("write").open && !changing && !sending && !downloading()) location.reload();
        return;
      }
      setInterfaceLanguage(language);
      loginStatus("");
      if (updateState) renderUpdate();
    } catch {
      toast(tr("Unable to save your language. Try again."));
    } finally {b.disabled=downloading();}
  };
}

const extension = location.protocol === "chrome-extension:";
let favoriteTip = extension && location.hash === "#favorite";
const privatePage = extension && location.hash === "#private";
const signInOnly = extension && location.hash === "#login";
const local = location.hostname==="127.0.0.1" && location.protocol==="http:";
const webReader = local && location.pathname==="/mail";
const launchKey = local ? location.hash.slice(1) : "";
if (favoriteTip || signInOnly || launchKey) history.replaceState(null,"",location.pathname);
let token = "";
async function claimSession() {
  if (!local) return;
  let state;
  if (launchKey && !token) {
    let key = launchKey;
    if (webReader) {
      const res = await fetch("/start",{method:"POST",credentials:"omit",cache:"no-store",
        redirect:"error",headers:{"X-Mail-Launch":launchKey}});
      if (!res.ok) throw new Error("offline");
      const claim = await res.json();
      key = claim.session;
      if (typeof claim.email==="string") {
        state={email:claim.email,language:claim.language,error:claim.error};
      }
    }
    if (!/^[a-f0-9]{64}$/.test(key)) throw new Error("offline");
    token=key;
    try {sessionStorage.setItem("window",token);} catch {}
  }
  if (!token) token=sessionStorage.getItem("window") || "";
  return state;
}

let port, callNumber = 0;
const pending = new Map();
function nativeMessage(data) {
  if (!port) {
    port = chrome.runtime.connectNative("local.icloud.mail");
    let chunks = [];
    const receive = reply => {
      const task = pending.get(reply.call);
      pending.delete(reply.call);
      task?.resolve(reply.result);
    };
    port.onMessage.addListener(reply => {
      if (!reply.chunk) return receive(reply);
      chunks.push(decode(reply.chunk));
      if (!reply.end) return;
      const data = new Blob(chunks);
      chunks = [];
      data.text().then(JSON.parse).then(receive).catch(() => port?.disconnect());
    });
    port.onDisconnect.addListener(() => {
      void chrome.runtime.lastError;
      port = null;
      for (const task of pending.values()) task.reject(new Error("offline"));
      pending.clear();
    });
  }
  return new Promise((resolve,reject) => {
    const call = ++callNumber;
    pending.set(call,{resolve,reject});
    try {port.postMessage({...data,call});}
    catch (err) {pending.delete(call); reject(err);}
  });
}

async function api(op, data = {}, signal, fileProgress) {
  const req = {op, ...data};
  if (extension) return nativeMessage(req);
  if (!token) throw new Error("offline");
  const picture=webReader && op==="pictures" && data.keys?.length===1;
  const binary=webReader && op==="download" && fileProgress && !data.ticket;
  const headers={"Content-Type":"application/json","X-Mail-Session":token};
  if (picture) headers.Accept="image/*, application/json";
  if (binary) headers.Accept="application/octet-stream, application/json";
  const resp = await fetch("/api", {
    method:"POST", credentials:"omit", cache:"no-store", redirect:"error",
    headers,
    signal, keepalive:op==="leave", body:JSON.stringify(req)
  });
  if (!resp.ok) throw new Error("offline");
  if (binary && resp.headers.get("Content-Type")==="application/octet-stream") {
    return {complete:await readFileStream(resp,fileProgress,signal)};
  }
  if (picture) {
    const type=resp.headers.get("Content-Type");
    if (/^image\/(?:png|gif|jpeg|webp|avif|bmp|x-icon)$/.test(type)) {
      return {images:[{key:data.keys[0],type,data:await resp.arrayBuffer()}]};
    }
  }
  return resp.json();
}

const messages = translatedLabels({
  changed:"The account on this PC changed. Reopen MAIL.",
  address:"Enter your primary @icloud.com, @me.com, or @mac.com email address.",
  input:"Check your entries and try again.",
  formatting:"The formatting is too complex. Deselect the text and use Clear Formatting.",
  auth:"Apple declined the sign-in. Check your primary email address and app-specific password.",
  format:"Paste all four groups of the app-specific password with the hyphens. Never use your main password.",
  network:"Can’t reach iCloud Mail. Check your connection, system clock, and IMAP access.",
  cancel:"Verification canceled. Your settings are unchanged.",
  unseen:"Message opened. iCloud hasn’t confirmed the read status. Try again in More Actions.",
  vault:"Can’t access Windows Credential Manager. Check your account permissions and system services.",
  missing:"The message may have moved. Refresh and try again.",
  large:"Too much data to process at once. Shorten the message or check for updates.",
  mailSize:"The encoded message exceeds iCloud’s 20 MB limit. Remove attachments, shorten the message, or split it up.",
  serverSize:"The server’s message size limit was exceeded. Try smaller attachments.",
  attachment:"Attachment transfer interrupted. Retry or choose the file again.",
  incomplete:"The message is incomplete. The attachment can’t be downloaded.",
  recipient:"Check the recipient addresses. Separate multiple addresses with commas.",
  smtp:"Can’t reach the outgoing server. Check your connection and access to port 587.",
  tls:"A secure connection couldn’t be established. Sending stopped.",
  smtpAuth:"iCloud rejected the outgoing sign-in. Check your app-specific password.",
  rejected:"iCloud rejected this message. Check its size and your sending permissions.",
  uncertain:"Delivery couldn’t be confirmed. Check Sent before trying again.",
  draft:"Draft save unconfirmed. Check Drafts before trying again.",
  readonly:"This folder doesn’t support that action.",
  notEmpty:"Move messages and subfolders out of this folder first.",
  folderName:"That name is invalid or already in use. Choose another name.",
  copyUnknown:"iCloud didn’t confirm the copy. MAIL kept the originals. Check the destination folder before retrying.",
  action:"Action unconfirmed. Refresh and check the folder.",
  decode:"This message couldn’t be decoded."
});
const describe = key => messages[key] || tr("Something went wrong. Try again.");
let email = "", filter = "", search = "", offset = 0, validity = 0;
const folderName = translatedLabels({inbox:"Inbox", sent:"Sent", trash:"Trash", drafts:"Drafts", archive:"Archive", junk:"Junk"});
let folder = "INBOX", folders = [], active, allowMove, allowFlags;
let fields={};
let searchTerms=[], recentSearches=[], searchSweep;
let allowStar=false, allowPurge=false, separator="", selecting=false;
const checked=new Set();
let revision = 0, selection = 0, busy = false;

function clearMail() {
  for (const job of transfers.values()) dismissTransfer(job,false);
  resetPage();
  resetView();
  clearLayouts();
  clearSecret();
  revision++;
  selection++;
  $("list").replaceChildren();
  resetSearch();
  recentSearches=[];
  clearTimeout(searchSweep);
  active = null;
  $("downloads").replaceChildren();
  folders=[{name:"INBOX",role:"inbox"}];
  unreadCounts.clear();
  folderButtons.clear();
  recentAddresses.clear();
  clearTimeout(addressSweep);
  folder="INBOX";
  renderFolders();
  resetWrite();
  $("count").textContent = "";
  $("toast").hidden = true;
  $("inbox").classList.remove("reading");
  document.querySelector("article").hidden = true;
  $("empty").hidden = false;
  for (const id of ["name","subject","body","from","time","email","recipients","initial"]) $(id).textContent = "";
}
function showForm(reason = "") {
  clearMail();
  $("saveFavorite").hidden = true;
  if (webReader) {
    // Password entry always stays on the protected extension origin.
    showUnavailable(reason || tr("Reopen MAIL from your Edge favorites."));
    if (token) api("webLogin").catch(()=>{});
    return;
  }
  $("bookmarkHint").hidden = !extension || signInOnly || !favoriteTip;
  $("onboard").hidden = false;
  $("inbox").hidden = true;
  $("login").hidden = false;
  $("unavailable").hidden = true;
  $("backToInbox").hidden = !email;
  $("address").value = email;
  loginStatus(reason);
}
function offline(message) {
  if ($("write").open || sending) return;
  for (const d of document.querySelectorAll("dialog[open]")) d.close();
  email = "";
  clearMail();
  showUnavailable(message);
}
function showUnavailable(message) {
  $("onboard").hidden = false;
  $("inbox").hidden = $("saveFavorite").hidden = true;
  $("login").hidden = true;
  $("unavailable").hidden = false;
  $("reason").textContent = message || (extension ?
    tr("Can’t connect to the Windows app. Close MAIL tabs, run the latest MAIL download from GitHub, then reopen your favorite.") :
    webReader ? tr("This reading session ended. Reopen MAIL from your Edge favorites.") :
    tr("This page is temporary. Run MAIL with --portable again or double-click the download to set up your favorite."));
}
function loginStatus(value, pending = false) {
  $("loginInfo").hidden = !value;
  $("loginInfo").textContent = value;
  $("loginInfo").classList.toggle("pending", pending);
}
function showMail() {
  clearMail();
  $("inbox").hidden = false;
  $("onboard").hidden = true;
  $("email").textContent = email;
  filter = search = "";
  offset = 0;
  load(false,false,true);
}
// Updates have a separate request path. A slow GitHub connection must not
// delay the first inbox, change the selected message, or interrupt a draft.
let updateState, updateJob="", updateTimer, reloadPort;
const updateTabs = extension ? new BroadcastChannel("mail-version") : null;
if (updateTabs) updateTabs.onmessage = () => {
  if (!updateJob && updateState?.state!=="ready") updateMail("updateStatus");
};
function reloadWhenIdle() {
  if (!extension || reloadPort) return;
  const channel = chrome.runtime.connect({name:"mail-updated"});
  reloadPort = channel;
  const keepAlive = setInterval(() => channel.postMessage("pending"), 20000);
  channel.onDisconnect.addListener(() => {
    clearInterval(keepAlive);
    reloadPort = null;
    void chrome.runtime.lastError;
  });
}
function renderUpdate() {
  const s = updateState || {};
  const state = s.state;
  const available = state === "available", ready = state === "ready";
  const retry=s.retryAt && s.retryAt*1000>Date.now() ?
    new Date(Math.ceil(s.retryAt/60)*60000).toLocaleString(uiLocale,{month:"numeric",day:"numeric",hour:"2-digit",minute:"2-digit",hour12:false}) : "";
  const errors = {
    disk:tr("Can’t write update files. Check disk space and folder permissions."),
    repair:tr("Installation incomplete. Run the latest MAIL download from GitHub to repair it."),
    invalid:tr("Update stopped because the version or file verification failed."),
    network:tr("Can’t reach GitHub for updates. Try again later."),
    limited:tr("GitHub’s request limit was reached. ")+(retry?tr("Retry after ")+retry+tr(". "):tr("Try again later. "))+tr("You can also download from GitHub Releases below."),
    offline:tr("Can’t connect to the Windows app. Reopen MAIL.")
  };
  const status = {
    idle:s.managed ? (s.auto ? tr("MAIL checks once a day while open.") : tr("Automatic updates are off. You can still check manually.")) : tr("For automatic updates, run the downloaded MAIL app to set up your Edge favorite."),
    current:tr("MAIL is up to date."),
    busy:tr("Another MAIL window is updating. Check again soon."),
    available:tr("New version available · ")+s.latest+(uiLocale==="en"?".":"。")+(s.managed ? "" : tr(" Download it from GitHub.")),
    ready:tr("Updated to ")+s.latest+tr(". Close every MAIL tab, then reopen your favorite.")
  };
  const progress = {
    updateStatus:tr("Reading version…"),updateAuto:tr("Checking for and installing updates…"),
    updateCheck:tr("Checking GitHub for updates…"),updateInstall:tr("Downloading, verifying, and installing…"),
    updateOff:tr("Saving settings…"),updateOn:tr("Saving settings…")
  };
  $("updateVersion").textContent = s.current ? "MAIL  "+s.current : "MAIL";
  $("autoRow").hidden = !s.managed;
  $("autoUpdates").checked = !!s.auto;
  $("autoUpdates").disabled = !!updateJob || ready || state==="busy" || state==="repair";
  $("updateMessage").textContent = progress[updateJob] || errors[state] || status[state] || tr("Reading version…");
  $("updateMessage").classList.toggle("issue",!!errors[state] && !updateJob);
  $("lastCheck").textContent = s.checked ? tr("Last checked ")+new Date(s.checked*1000).toLocaleString(uiLocale,{month:"numeric",day:"numeric",hour:"2-digit",minute:"2-digit",hour12:false}) : "";
  $("openUpdates").classList.toggle("notice",!!available || ready || state==="invalid" || state==="disk" || state==="repair");
  $("openUpdates").title = ready ? tr("Updated to ")+s.latest : available ? tr("Update available") : tr("Check for Updates");
  $("checkNow").hidden = ready || (available && s.managed);
  $("installNow").hidden = !available || !s.managed;
  $("checkNow").disabled = $("installNow").disabled = !!updateJob;
}
async function updateMail(op) {
  if (updateJob) return;
  updateJob = op;
  renderUpdate();
  try {
    const {update} = await api(op);
    if (!update) throw new Error();
    updateState = update;
    if (update.state==="ready" && (op==="updateAuto" || op==="updateInstall")) updateTabs?.postMessage("installed");
    if (extension && (update.state==="ready" || update.current!==chrome.runtime.getManifest().version)) reloadWhenIdle();
  } catch {
    updateState = {...updateState,state:"offline"};
  } finally {
    updateJob = "";
    renderUpdate();
  }
  if (updateState.state==="busy") {
    clearTimeout(updateTimer);
    updateTimer = setTimeout(()=>updateMail("updateStatus"),5000);
  }
}
$("openUpdates").onclick = $("loginUpdates").onclick = () => {
  $("updates").showModal();
  if (!updateState || (updateState.managed && updateState.state!=="ready")) updateMail("updateStatus");
};
$("finishUpdate").onclick = () => $("updates").close();
$("checkNow").onclick = () => updateMail("updateCheck");
$("installNow").onclick = () => updateMail("updateInstall");
$("autoUpdates").onchange = async () => {
  const enabled = $("autoUpdates").checked;
  await updateMail(enabled ? "updateOn" : "updateOff");
  if (enabled && updateState.auto) updateMail("updateAuto");
};
function backgroundUpdate() {
  if (!document.hidden && !updateJob && updateState?.state!=="ready") updateMail("updateAuto");
}
setInterval(backgroundUpdate,60*60*1000);

async function startupState() {
  // Only retry the read-only probe if Edge loses its first native port.
  for (const pause of extension ? [0, 400, 1200] : [0]) {
    if (pause) await new Promise(resolve => setTimeout(resolve, pause));
    try {
      const state=await api("state");
      if (state.language) setInterfaceLanguage(state.language);
      return state;
    } catch { /* try a new port */ }
  }
  throw new Error("offline");
}
// Edge may load the new page from disk before replacing a pre-reader
// background worker. That worker cannot own any web tabs yet. Only restart
// this single, unopened bookmark, never another MAIL page or a draft.
async function refreshLegacyWorker() {
  const runtime=chrome.runtime;
  const [major,minor,patch]=runtime.getManifest().version.split(".").map(Number);
  if (major!==1 || minor>10 || (minor===10 && patch>=1) || !runtime.getContexts) return false;
  const tab=await chrome.tabs.getCurrent();
  const pages=await runtime.getContexts({contextTypes:["TAB"]});
  if (!tab || pages.length!==1 || pages[0].tabId!==tab.id ||
      $("write").open || sending || !$("inbox").hidden) return false;
  // A damaged or read-only installation must never loop on reload.
  if (Number(localStorage.getItem("lastReaderRepair")) > Date.now()-60000) return false;
  localStorage.setItem("lastReaderRepair",String(Date.now()));
  // Reloading an unpacked extension closes its tabs. Leave only a
  // short-lived timestamp (no account data, session key or reader URL).
  await caches.open("mail-reader-resume-"+Date.now());
  runtime.reload();
  return true;
}

async function enterMail() {
  if (extension && !privatePage) {
    let failure="worker";
    for (const pause of [0,350,1000]) {
      if (pause) await new Promise(resolve=>setTimeout(resolve,pause));
      try {
        const r=await chrome.runtime.sendMessage({op:"openWeb"});
        if (r?.event==="open" && /^http:\/\/127\.0\.0\.1:\d{1,5}\/mail#[a-zA-Z0-9_-]{24,80}$/.test(r.url)) {
          location.replace(r.url);
          return;
        }
        if (r?.event==="signin") {
          if (r.language) setInterfaceLanguage(r.language);
          email="";showForm();return;
        }
        if (r) {
          failure=r.reason || "native";
          if (failure==="timeout" || failure==="listen") break;
        }
      } catch { /* Retry only the startup handshake, never mailbox operations. */ }
      if (!pause && failure==="worker") {
        try { if (await refreshLegacyWorker()) return; } catch { /* preserve private access */ }
      }
    }
    if (!email) {
      const state=await startupState();
      if (state.error) return offline(describe(state.error));
      email=state.email || "";
    }
    if (!email) return showForm();
    showMail();
    if (failure==="worker") {
      try { reloadWhenIdle(); } catch { /* The native inbox is already usable. */ }
    }
    setTimeout(backgroundUpdate,1500);
    return;
  }
  showMail();
}
$("enterMail").onclick=()=>{
  favoriteTip=false;
  enterMail().catch(()=>offline());
};
async function start() {
  if ($("write").open || sending) return;
  try {
    if (extension && !privatePage && !favoriteTip && !signInOnly) return await enterMail();
    const initial = await claimSession();
    const state = initial || await startupState();
    if (initial?.language) setInterfaceLanguage(initial.language);
    if ($("write").open || sending) return;
    if (state.error) return offline(describe(state.error));
    email = state.email || "";
    if (extension && favoriteTip && email) {
      $("onboard").hidden = $("saveFavorite").hidden = false;
      $("unavailable").hidden = $("login").hidden = true;
      return;
    }
    if (email && !signInOnly) showMail();
    else {
      showForm();
      if (signInOnly) $("address").value=email;
    }
    setTimeout(backgroundUpdate,1500);
  } catch { offline(); }
}
$("retry").onclick = start;
$("backToInbox").onclick = ()=>enterMail().catch(()=>offline());
$("login").onsubmit = async e => {
  e.preventDefault();
  if (webReader) return;
  if (busy) return;
  const addr = $("address").value.trim().toLowerCase();
  if (!/^[a-z0-9][a-z0-9._+-]{0,63}@(icloud|me|mac)\.com$/.test(addr)) return loginStatus(messages.address);
  loginStatus("");
  clearSecret();
  $("authEmail").textContent = addr;
  $("authInfo").hidden = true;
  $("auth").showModal();
  $("secret").focus();
};

function clearSecret() {
  $("secret").value = "";
  $("secret").type = "password";
  $("reveal").setAttribute("aria-pressed","false");
  $("reveal").title = tr("Show password");
  $("reveal").setAttribute("aria-label",tr("Show password"));
}
$("reveal").onclick = () => {
  const visible = $("secret").type === "password";
  $("secret").type = visible ? "text" : "password";
  $("reveal").setAttribute("aria-pressed",visible);
  $("reveal").title = visible ? tr("Hide password") : tr("Show password");
  $("reveal").setAttribute("aria-label",$("reveal").title);
  $("secret").focus();
};
$("cancelAuth").onclick = () => $("auth").close();
$("auth").oncancel = e => { if (busy) e.preventDefault(); };
$("auth").onclose = () => {
  clearSecret();
  $("authEmail").textContent = $("authInfo").textContent = "";
};
function authInfo(value,pending=false) {
  $("authInfo").hidden = !value;
  $("authInfo").textContent = value;
  $("authInfo").classList.toggle("pending",pending);
}
$("verify").onsubmit = async e => {
  e.preventDefault();
  if (webReader || busy || !$("auth").open) return;
  if (!/^[a-z0-9]{4}(-[a-z0-9]{4}){3}$/i.test($("secret").value.trim())) {
    authInfo(messages.format);
    $("secret").select();
    return;
  }
  busy = true;
  const controls = $("verify").querySelectorAll("input,button");
  controls.forEach(c => c.disabled = true);
  authInfo(tr("Verifying…"),true);
  try {
    // The secret is submitted only once to the local host. No URL, storage
    // or DOM copy of it is kept by the app after the request starts.
    const promise = api("setup",{email:$("authEmail").textContent,appPassword:$("secret").value.trim()});
    clearSecret();
    const r = await promise;
    if (r.error) return authInfo(describe(r.error));
    $("auth").close();
    email = r.email;
    await enterMail();
  } catch { offline(); }
  finally {
    busy = false;
    controls.forEach(c => c.disabled = false);
    if ($("auth").open) $("secret").focus();
  }
};

function element(tag, value, cls) {
  const el = document.createElement(tag);
  el.textContent = value;
  if (cls) el.className = cls;
  return el;
}
function notice(value, action, handler) {
  const div = element("div", value, "notice");
  if (action) {
    const button = element("button", action, "link");
    button.onclick = handler;
    div.append(button);
  }
  $("list").replaceChildren(div);
}
// Reuse the locale formatters when a whole page arrives or flags change.
const dates=new Map();
function dateOf(m,full=false) {
  const d=new Date(m.date*1000), today=new Date();
  if (isNaN(d) || d.getFullYear()<1900) return "";
  const kind=full?"full":d.toDateString()===today.toDateString()?"time":d.getFullYear()===today.getFullYear()?"day":"year";
  if (!full && kind!=="time") {
    today.setDate(today.getDate()-1);
    if (d.toDateString()===today.toDateString()) return tr("Yesterday");
  }
  if (!dates.has(kind)) {
    const options=full?{dateStyle:"medium",timeStyle:"short"}:kind==="time"?{hour:"2-digit",minute:"2-digit"}:
      {month:"short",day:"numeric",year:kind==="year"?"numeric":undefined};
    dates.set(kind,new Intl.DateTimeFormat(uiLocale,options));
  }
  return dates.get(kind).format(d);
}
let hintTimer, pageTimer, scrollTimer, recheckTimer, expandTimer, aheadTimer;
let partialPage=false;
function fillInbox(delay=0,attempt=0) {
  clearTimeout(expandTimer);
  const version=revision;
  expandTimer=setTimeout(async()=>{
    if (!partialPage || version!==revision || document.hidden || !validity) return;
    if (!canCheck()) {
      fillInbox(180,attempt);
      return;
    }
    const before=mutation;
    try {
      const background=listRows().length>=Math.min(pageTotal,30);
      const r=await api("expand",{email,folder,validity,offset,background,waitRows:true});
      if (version!==revision || !partialPage) return;
      if (r.error==="changed") return start();
      if (r.warning==="busy" && attempt<90) {
        fillInbox(attempt<12?120:400,attempt+1);
        return;
      }
      if (r.error || r.warning || r.validity!==validity || !r.messages?.length ||
          changing || before!==mutation || checking) {
        refreshQueued=true;
        flushRefresh();
        return;
      }
      partialPage=!!r.partial;
      if (r.folders?.length) {
        folders=r.folders;
        renderFolders();
      }
      listCommands(r,seenEdits.size>0);
      updatePage(r.messages,r.total || 0,0,!!r.unseen);
      if (partialPage) {
        if (attempt<90) fillInbox(background?(attempt<12?100:400):0,attempt+1);
        else scheduleRetry();
        return;
      }
      planNext();
      visibleHint();
      prepareMore();
    } catch {
      if (version===revision && partialPage) scheduleRetry();
    }
  },delay);
}
// Only the visible tab prepares more bodies, in bounded groups.
// Pace later groups using the duration of the previous IMAP transfer.
function prepareMore(delay=offset+30<pageTotal?265:210,attempt=0) {
  clearTimeout(aheadTimer);
  if (partialPage || !validity || filter || search || fields.since || fields.through ||
      !["inbox","sent","archive"].includes(role()) || navigator.connection?.saveData || attempt>=32) return;
  const version=revision;
  aheadTimer=setTimeout(async()=>{
    if (version!==revision || document.hidden || !navigator.onLine || downloading()) return;
    if (!canCheck() || (selectedUID && !active) || selecting) {
      prepareMore(380,attempt+1);
      return;
    }
    try {
      const r=await api("ahead",{email,folder,validity,offset,background:true});
      if (version!==revision || r.error) return;
      updatePreviews(r);
      if (r.warning==="busy" || r.warning==="more") prepareMore(r.retryMS || 180,attempt+1);
    } catch {}
  },delay);
}
// Request the next list after the initial visible rows, ahead of the
// background sweep. Retry quickly when a short PEEK is finishing so the
// next-page request doesn't keep colliding with each new sweep.
function planNext(delay=220,attempt=0,warm=false) {
  clearTimeout(pageTimer);
  if (navigator.connection?.saveData || partialPage || filter || search || fields.since || fields.through || !validity || offset+30>=pageTotal) return;
  const version=revision, stamp=mutation;
  pageTimer=setTimeout(async()=>{
    if (warm && downloading()) return;
    if (version!==revision || stamp!==mutation || document.hidden || !navigator.onLine) return;
    if (!canCheck() || (selectedUID && !active) || selecting) {
      if (attempt<5) planNext(450,attempt+1,warm);
      return;
    }
    try {
      const r=await api("pageHint",{email,folder,validity,offset:offset+30,background:warm});
      if (version!==revision || stamp!==mutation || r.error) return;
      if (r.warning==="busy") {
        if (attempt<6) planNext(Math.min(520,60+attempt*80),attempt+1,warm);
      } else if (!warm) planNext(850,0,true);
    } catch {}
  },delay);
}
let retryHint, hintCycle=0;
async function hintRows(rows,attempt=0) {
  const cycle=++hintCycle;
  clearTimeout(retryHint);
  if (downloading() || !validity || !canCheck() || !rows.length || !navigator.onLine || navigator.connection?.saveData ||
      selecting || filter || search || fields.since || fields.through || !["inbox","sent","archive"].includes(role())) return;
  const [uid,...uids]=rows.slice(0,5).map(b=>b.mail.uid);
  const version=revision;
  try {
    const r=await api("hint",{email,folder,validity,offset,uid,uids,background:true});
    if (version===revision && !r.error) updatePreviews(r);
    if (r.warning==="busy" && attempt<4 && version===revision && cycle===hintCycle) {
      retryHint=setTimeout(()=>{
        if (version===revision && rows[0].isConnected) hintRows(rows,attempt+1);
      },Math.min(260,65*(attempt+1)));
    }
  } catch {}
}
function nearby(button) {
  const rows=listRows(), i=rows.indexOf(button);
  if (i>=0) hintRows([button,rows[i+1],rows[i+2],rows[i-1]].filter(Boolean));
}
function visibleHint(scroll=false) {
  clearTimeout(scrollTimer);
  const version=revision;
  scrollTimer=setTimeout(()=>{
    if (version!==revision || selecting || document.hidden || !canCheck()) return;
    const area=$("list").getBoundingClientRect();
    if (!area.height) return;
    const visible=[];
    for (const b of listRows()) {
      const pos=b.getBoundingClientRect();
      if (pos.top>=area.bottom) break;
      if (pos.bottom>area.top) visible.push(b);
      if (!scroll && visible.length===5) break;
    }
    hintRows(scroll?visible.slice(-5):visible);
  },scroll?95:45);
}
$("list").addEventListener("scroll",visibleHint,{passive:true});
$("next").onpointerenter=$("next").onfocus=()=>{if (!$("next").disabled) planNext(25,0,true);};

function hintMessage(m,button) {
  clearTimeout(hintTimer);
  const page = revision;
  if (button.classList.contains("active") || !["inbox","sent","archive"].includes(role())) return;
  hintTimer = setTimeout(() => {
    if (page !== revision || document.hidden || !button.isConnected || button.classList.contains("active")) return;
    if (!selecting) nearby(button);
  },28);
}
// Already-prepared text travels with existing background responses. Reserve
// one line so late previews cannot move a row out from under the pointer.
function setPreview(row,text) {
  if (!row || !text || row.mail.preview===text) return;
  row.mail.preview=text;
  row.querySelector(".previewLine").textContent=text;
}
function updatePreviews(r) {
  if (r.previews && !filter && !search && !fields.since && !fields.through) {
    for (const row of listRows()) setPreview(row,r.previews[row.mail.uid]);
  }
}
// Keep the clickable node alive while the second batch of rows, icons
// and folder permissions arrives. Replacing it between pointerdown and
// pointerup can discard the very first click in a newly opened inbox.
function updateRow(button) {
  const m=button.mail, open=button.querySelector(".openRow");
  const commands=quickCommands();
  if (commands!==button.commands) {
    button.commands=commands;
    if (commands) addRowMenu(button,m);
    else button.querySelector(".quick")?.remove();
  }
  if (open.draggable!==allowMove) open.draggable=allowMove;
  const time=dateOf(m);
  const flags=(m.answered?1:0)|(m.forwarded?2:0)|(m.starred?4:0)|(m.attachment?8:0)|(m.unread?16:0);
  if (button.icons===flags && button.time===time) return;
  button.icons=flags;
  button.time=time;
  button.classList.toggle("unread",!!m.unread);
  const top = element("div", "", "row");
  const statuses=[];
  for (const [shown,icon,cls,label] of [
    [m.answered,"reply","answered",tr("Replied")],[m.forwarded,"forward","forwarded",tr("Forwarded")],
    [m.starred,"flag","star",tr("Flag")],[m.attachment,"paperclip","paperclip",tr("Has attachments")]
  ]) {
    if (!shown) continue;
    const mark=symbol(icon);
    mark.classList.add(cls);
    mark.setAttribute("aria-hidden","true");
    top.append(mark);
    statuses.push(label);
  }
  const who = (["drafts","sent"].includes(role()) && m.to) || m.name || m.from || tr("Unknown Sender");
  const title = m.subject || tr("(No Subject)");
  open.setAttribute("aria-label", [m.unread?tr("Unread"):"",...statuses,who,title].filter(Boolean).join(" "));
  const sender=element("bdi",who,"fromName");
  top.insertBefore(sender,top.querySelector(".paperclip"));
  top.append(element("time",time));
  if (open.firstElementChild) open.firstElementChild.replaceWith(top);
  else open.append(top);
}
function item(m) {
  const button=element("div","","message");
  button.dataset.uid=m.uid;
  button.mail=m;
  const open=element("button","","openRow");
  button.append(open);
  const title=m.subject || tr("(No Subject)");
  addRowCheckbox(button,m,title);
  updateRow(button);
  const preview=element("div",m.preview || "","previewLine");
  preview.dir="auto";
  open.append(element("div",title,"titleLine"),preview);
  button.onpointerenter = e => { if (e.pointerType === "mouse") hintMessage(m,button); };
  open.onfocus = () => { if (open.matches(":focus-visible")) hintMessage(m,button); };
  button.onpointerleave = open.onblur = () => clearTimeout(hintTimer);
  button.onclick = e => {
    clearTimeout(hintTimer);
    if (e.shiftKey && !$("selectBtn").disabled && selectThrough(button)) return;
    if ((e.ctrlKey || e.metaKey) && !selecting && !$("selectBtn").disabled) {
      selectMode(true);
      if (selectedUID && selectedUID!==m.uid) checked.add(selectedUID);
    }
    if (selecting) toggleRow(m,!checked.has(m.uid));
    else read(m,button); };
  return button;
}
let toastTimer;
function toast(value, duration = 5500) {
  clearTimeout(toastTimer);
  $("toast").textContent = value;
  $("toast").hidden = false;
  toastTimer = setTimeout(() => { $("toast").hidden = true; },duration);
}
function role() { return folders.find(f => f.name === folder)?.role; }
function special(key) { return folders.find(f => f.role === key)?.name; }
function folderOption(f) { return new Option(folderName[f.role] || f.name, f.name); }
// Keep one backoff timer for the visible page. Never queue a send,
// a draft save, or a mailbox mutation for replay on reconnection.
const retryDelays = [1500,4000,10000,20000,60000,120000];
let retryTimer, retryStep = 0, failedRead = null, reconnect = false, authFailed = false;
function cancelRetry(resetDelay=true) {
  clearTimeout(retryTimer);
  retryTimer = null;
  if (resetDelay) retryStep = 0;
  reconnect = false;
}
function resetPage(retry=false) {
  endMailDrag();
  partialPage=false;
  clearTimeout(expandTimer);
  clearTimeout(retryHint);
  clearTimeout(aheadTimer);
  clearTimeout(pageTimer);
  clearTimeout(scrollTimer);
  clearTimeout(recheckTimer);
  clearTimeout(hintTimer);
  resetHeaders();
  selectMode(false);
  $("createFolder").disabled=$("folderBtn").disabled=$("selectBtn").disabled=true;
  for (const menu of document.querySelectorAll(".menu:popover-open")) menu.hidePopover();
  cancelRetry(!retry);
  failedRead = null;
  selectedUID = 0;
  authFailed = refreshQueued = false;
  seenEdits.clear();
}
function scheduleRetry() {
  if (authFailed || !email) return;
  reconnect = true;
  if (retryTimer || document.hidden || !navigator.onLine || document.querySelector("dialog[open]")) return;
  retryTimer = setTimeout(()=>{
    retryTimer = null;
    recoverPage();
  },retryDelays[Math.min(retryStep++,retryDelays.length-1)]);
}
function retryRead(pick,m,button) {
  $("body").textContent = tr("Connection lost. MAIL will retry when you’re back online.");
  failedRead = {pick,m,button};
  scheduleRetry();
}
function recoverPage(force=false) {
  if (authFailed || !email || $("inbox").hidden || !navigator.onLine) return;
  if (!reconnect && !force) return;
  if (!canCheck()) { scheduleRetry(); return; }
  clearTimeout(retryTimer);
  retryTimer = null;
  if (validity) refreshList(false,true);
  else if (reconnect) load(true);
}
function listFailure() {
  notice(tr("Waiting for a connection…"),tr("Retry Now"),()=>load());
  scheduleRetry();
}
async function load(retry=false,page=false,quick=false) {
  // Dispatch first: tearing down the old reader can include a large
  // iframe. Reset scroll on the outgoing list, not the new page of rows.
  const continued=page || search || filter || fields.since || fields.through;
  const pendingList=api("list",{email,folder,filter,search,...fields,offset,page,quick,reset:true,validity:continued?validity:0});
  if (validity) $("list").scrollTop=0;
  resetPage(retry);
  resetView();
  if (!page) clearLayouts();
  const version = ++revision;
  selection++;
  active = null;
  validity = 0;
  $("inbox").classList.remove("reading");
  document.querySelector("article").hidden = true;
  $("empty").hidden = false;
  $("body").textContent = $("count").textContent = "";
  $("prev").hidden = $("next").hidden = true;
  $("refreshBtn").disabled = $("prev").disabled = $("next").disabled = true;
  if (!retry) notice(tr("Checking for mail…"));
  try {
    const r = await pendingList;
    if (version !== revision) return;
    if (r.error === "changed") return start();
    if (r.error === "auth") {
      authFailed = true;
      return notice(describe(r.error),tr("Sign In Again"), () => showForm());
    }
    if (r.error === "network") return listFailure();
    if (r.error) return notice(describe(r.error),tr("Retry"),() => load());
    if (r.folders?.length) {
      folders = r.folders;
      renderFolders();
    }
    listCommands(r);
    $("createFolder").disabled=$("folderBtn").disabled=false;
    validity = r.validity;
    cancelRetry();
    lastCheck = Date.now();
    const rows = r.messages || [], total = r.total || 0;
    if (!rows.length && offset) {offset = 0; return load();}
    if (!rows.length) notice(filter || search || fields.since || fields.through ? tr("No matching messages") : tr("No messages"));
    else $("list").replaceChildren(...rows.map(item));
    partialPage=!!r.partial;
    pageCounts(total,rows.length);
    if (partialPage) { fillInbox(); visibleHint(); }
    else {
      planNext();
      visibleHint();
      prepareMore();
    }
    if (r.cached) recheckTimer=setTimeout(()=>{
      if (version===revision && !selecting && canCheck()) refreshList(false,true);
    },6000);
  } catch {
    if (version===revision) listFailure();
  }
  finally { if (version === revision) $("refreshBtn").disabled = false; }
}
function resetSearch() {
  hideSuggestions();
  $("find").hidden = true;
  $("searchBtn").setAttribute("aria-expanded","false");
  fields={};
  $("advanced").open=false;
  $("since").value=$("through").value=$("scope").value="";
  filter = search = $("filter").value = $("query").value = "";
  searchTerms=[];
  renderTerms();
}
const narrowNav=matchMedia("(max-width:1099px)");
function setNav(open) {
  $("mailboxes").hidden=!open;
  $("toggleFolders").setAttribute("aria-expanded",String(open));
}
setNav(!narrowNav.matches);
narrowNav.onchange=()=>setNav(!narrowNav.matches);
$("toggleFolders").onclick=()=>setNav($("mailboxes").hidden);
$("closeFolders").onclick=()=>setNav(false);
document.addEventListener("pointerdown",e=>{
  if (narrowNav.matches && !e.target.closest("#mailboxes,#toggleFolders,dialog,:popover-open")) setNav(false);
});
document.addEventListener("keydown",e=>{
  if (narrowNav.matches && e.key==="Escape" && !document.querySelector("dialog[open],:popover-open")) setNav(false);
});
function symbol(icon) {
  const svg=document.createElementNS("http://www.w3.org/2000/svg","svg");
  const use=document.createElementNS(svg.namespaceURI,"use");
  use.setAttribute("href","#"+icon+(icon==="paperclip"?"":"Icon"));
  svg.setAttribute("aria-hidden","true");
  svg.append(use);
  return svg;
}
const folderIcons={inbox:"inbox",drafts:"draft",sent:"send",archive:"box",trash:"bin",junk:"junk"};
const unreadCounts=new Map(), folderButtons=new Map();
let folderLocale, currentFolderButton;
function badge(b) {
  const n=unreadCounts.get(b.dataset.name);
  const current=b.querySelector(".unseen");
  if (!n) {current?.remove();return;}
  if (current && current.title===n+tr(" unread")) return;
  const count=current || element("span","","unseen");
  count.textContent=n>999?"999+":String(n);
  count.title=n+tr(" unread");
  count.setAttribute("aria-label",count.title);
  if (!current) b.append(count);
}
function setUnread(name,count) {
  if (Number.isInteger(count) && count>=0) unreadCounts.set(name,count);
  else unreadCounts.delete(name);
  const b=folderButtons.get(name);
  if (b) badge(b);
}
function adjustUnread(name,delta) {
  if (delta && unreadCounts.has(name)) setUnread(name,unreadCounts.get(name)+delta);
}
function selectFolderButton() {
  $("boxName").textContent=folderName[role()] || folder;
  const b=folderButtons.get(folder);
  if (currentFolderButton===b) return;
  currentFolderButton?.removeAttribute("aria-current");
  $("editFolder")?.remove();
  currentFolderButton=b;
  if (!b) return;
  b.setAttribute("aria-current","true");
  if (!b.folderRole) {
    const edit=element("button","");
    edit.id="editFolder";
    edit.title=tr("Manage Folder");
    edit.setAttribute("aria-label",edit.title);
    edit.setAttribute("popovertarget","customMenu");
    edit.append(symbol("more"));
    b.parentElement.append(edit);
  }
}
function renderFolders() {
  // Page, expansion and refresh responses can repeat the entire directory.
  // Preserve controls and focus if only the order or unread counts changed.
  if (folderLocale===uiLocale && folders.length===folderButtons.size &&
      folders.every(f=>folderButtons.has(f.name) && folderButtons.get(f.name).folderRole===f.role)) {
    return selectFolderButton();
  }
  folderLocale=uiLocale;
  folderButtons.clear();
  currentFolderButton=null;
  $("folders").replaceChildren();
  $("customFolders").replaceChildren();
  const order=Object.keys(folderIcons);
  const rank=f=>f.role==="system" && f.name.toLowerCase()==="vip"?0.5:
    order.includes(f.role)?order.indexOf(f.role):order.length;
  const byName=new Intl.Collator(uiLocale,{numeric:true});
  const sorted=[...folders].sort((a,b)=>rank(a)-rank(b)||byName.compare(a.name,b.name));
  for (const f of sorted) {
    const row=element("div","","navRow");
    const b=element("button","","mailbox");
    const label=folderName[f.role]||f.name;
    folderButtons.set(f.name,b);
    b.folderRole=f.role;
    b.dataset.name=f.name;
    b.title=label;
    b.append(symbol(folderIcons[f.role]||"move"),element("bdi",label));
    badge(b);
    b.onclick=()=>{
      if (narrowNav.matches) setNav(false);
      if (folder===f.name && validity) return;
      folder=f.name;
      offset=0;
      resetSearch();
      selectFolderButton();
      load();
    };
    row.append(b);
    $(f.role?"folders":"customFolders").append(row);
  }
  selectFolderButton();
}
// Only a random nonce crosses the drag clipboard, no UID or message data.
// Accept a trusted gesture from this tab and the original generation only.
const moveFlavor="application/x-mail-folder-move";
let mailDrag;
function endMailDrag() {
  if (!mailDrag) return;
  const {reveal,target}=mailDrag;
  mailDrag=null;
  target?.classList.remove("dropTarget");
  if (reveal) setNav(false);
}
$("list").addEventListener("dragstart",e=>{
  const row=e.target.closest(".openRow")?.closest(".message");
  if (!row || !e.isTrusted || !e.dataTransfer || !allowMove || !validity || changing || busy) {
    e.preventDefault();
    return;
  }
  endMailDrag();
  clearTimeout(hintTimer);
  const items=selecting && checked.has(row.mail.uid)?batchItems():[row.mail];
  const token=crypto.randomUUID();
  e.dataTransfer.clearData();
  e.dataTransfer.setData(moveFlavor,token);
  e.dataTransfer.effectAllowed="move";
  const state={token,revision,mutation,validity,folder,items,reveal:$("mailboxes").hidden};
  mailDrag=state;
  if (state.reveal) requestAnimationFrame(()=>{if (state===mailDrag) setNav(true);});
});
function mailDropTarget(e) {
  const d=mailDrag;
  if (!d || !e.isTrusted || !e.dataTransfer?.types.includes(moveFlavor) || changing || busy ||
      !allowMove || revision!==d.revision || validity!==d.validity || mutation!==d.mutation || folder!==d.folder) return;
  const b=e.target.closest("#mailboxes .mailbox");
  if (b && b.dataset.name!==folder && folders.some(f=>f.name===b.dataset.name)) return b;
}
document.addEventListener("dragover",e=>{
  if (!mailDrag) return;
  const target=mailDropTarget(e);
  if (mailDrag.target!==target) {
    mailDrag.target?.classList.remove("dropTarget");
    target?.classList.add("dropTarget");
    mailDrag.target=target;
  }
  if (target) {
    e.preventDefault();
    e.dataTransfer.dropEffect="move";
  }
});
document.addEventListener("drop",e=>{
  const d=mailDrag;
  if (!d) return;
  const target=mailDropTarget(e);
  endMailDrag();
  e.preventDefault();
  if (!target || e.dataTransfer.getData(moveFlavor)!==d.token) return;
  const available=new Set(listRows().map(b=>b.mail.uid));
  if (d.items.every(m=>available.has(m.uid))) change("move",target.dataset.name,d.items);
});
document.addEventListener("dragend",endMailDrag);
window.addEventListener("pagehide",endMailDrag);

// Interpret simple calendar terms locally. Build inclusive calendar dates
// without converting local midnight to UTC (or assuming 24-hour days).
function dateSuggestion(text,now=new Date()) {
  text=text.toLowerCase();
  const term=["Today","Yesterday","This week","Last week","This month","Last month","This year","Last year"]
    .find(k=>k.toLowerCase()===text || chinese[k]===text);
  if (term) text=term;
  const y=now.getFullYear(),m=now.getMonth(),d=now.getDate();
  const iso=t=>[t.getFullYear(),String(t.getMonth()+1).padStart(2,"0"),String(t.getDate()).padStart(2,"0")].join("-");
  const date=(day,month=m,year=y)=>new Date(year,month,day,12);
  const week=d-(now.getDay()+6)%7, monday=week-(text==="Last week"?7:0);
  const month=m-(text==="Last month"?1:0), year=y-(text==="Last year"?1:0);
  let from,to;
  if (text==="Today" || text==="Yesterday") from=to=date(d-(text==="Yesterday"?1:0));
  else if (text==="This week" || text==="Last week") { from=date(monday); to=date(monday+6); }
  else if (text==="This month" || text==="Last month") { from=date(1,month); to=date(0,month+1); }
  else if (text==="This year" || text==="Last year") { from=date(1,0,year); to=date(31,11,year); }
  else {
    const parts=/^([1-9]\d{3})(?:[-/](\d{1,2})(?:[-/](\d{1,2}))?)?$/.exec(text);
    if (!parts || +parts[1]>9998) return;
    const a=+parts[1], b=+(parts[2]||1)-1, c=+(parts[3]||1);
    from=date(c,b,a);
    if (from.getMonth()!==b || from.getDate()!==c) return;
    to=parts[3]?from:parts[2]?date(0,b+1,a):date(31,11,a);
  }
  return [iso(from),iso(to)];
}
function hideSuggestions() {
  $("query").setAttribute("aria-expanded","false");
  $("query").removeAttribute("aria-activedescendant");
  $("suggestions").hidden=true;
  $("suggestions").replaceChildren();
}
function showFilter(advanced=false) {
  $("find").hidden=false;
  $("searchBtn").setAttribute("aria-expanded","true");
  if (advanced) $("advanced").open=true;
}
const scopeLabel=translatedLabels({From:"From",Subject:"Subject",To:"To",Cc:"Cc",Body:"Body"});
function renderTerms() {
  const group=$("searchTerms"), query=$("query");
  group.hidden=$("cancelSearch").hidden=!searchTerms.length;
  query.readOnly=searchTerms.length>=4;
  query.placeholder=query.readOnly?tr("Up to 4 search terms"):searchTerms.length?tr("Add another term"):tr("Search");
  group.replaceChildren();
  for (const term of searchTerms) {
    const b=element("button","");
    b.title=(scopeLabel[term.scope]?scopeLabel[term.scope]+" · ":"")+term.text;
    b.setAttribute("aria-label",tr("Remove search term · ")+b.title);
    b.append(element("bdi",b.title),"×");
    b.onclick=()=>removeTerm(term);
    group.append(b);
  }
}
function removeTerm(term) {
  searchTerms=searchTerms.filter(t=>t!==term);
  $("query").focus();
  runSearch();
}
function cancelSearch() {
  const reload=search || filter || fields.since || fields.through;
  resetSearch();
  if (reload) {offset=0; load(false,true);}
}
function expireSearches() {
  clearTimeout(searchSweep);
  const now=Date.now();
  recentSearches=recentSearches.filter(t=>t.until>now);
  if (!$("query").value) hideSuggestions();
  if (recentSearches.length) searchSweep=setTimeout(expireSearches,recentSearches.at(-1).until-now);
}
function suggestSearch() {
  hideSuggestions();
  const menu=$("suggestions"),text=$("query").value.trim();
  if (document.activeElement!==$("query") || $("query").readOnly || $("scope").value) return;
  function offer(icon,label,detail,select) {
    const option=element("div","");
    option.id="searchOption"+menu.childElementCount;
    option.setAttribute("role","option");
    option.setAttribute("aria-selected","false");
    option.append(symbol(icon),label,element("bdi",detail));
    option.onmousedown=e=>e.preventDefault();
    option.onclick=()=>{select();$("find").requestSubmit();};
    menu.append(option);
  }
  if (!text) {
    if (searchTerms.length || !$("find").hidden) return;
    expireSearches();
    for (const term of recentSearches) {
      offer("search",scopeLabel[term.scope] || tr("Recent"),term.text,()=>{
        $("query").value=term.text;
        $("scope").value=term.scope;
      });
    }
    if (!menu.childElementCount) return;
    menu.hidden=false;
    $("query").setAttribute("aria-expanded","true");
    return;
  }
  const flag=["Unread","Read","Flagged","Flag"].find(k=>k.toLowerCase()===text.toLowerCase() || chinese[k]===text);
  const key=flag==="Flag"?"Flagged":flag;
  if (key) offer(key==="Flagged"?"flag":"mail",uiLocale==="en"?key+" Mail":tr("Mail")+tr(key),"",()=>{
    $("query").value="";
    $("filter").value=key==="Flagged"?"starred":key.toLowerCase();
    showFilter();
  });
  const range=dateSuggestion(text);
  if (range) offer("calendar",text,range[0]===range[1]?range[0]:range.join(" – "),()=>{
    $("query").value="";
    [$("since").value,$("through").value]=range;
    showFilter(true);
  });
  for (const [scope,name] of Object.entries(scopeLabel)) {
    offer("search",name+tr(" contains"),text,()=>{$("scope").value=scope;showFilter(true);});
  }
  menu.hidden=false;
  $("query").setAttribute("aria-expanded","true");
}
function chooseOption(e,menu,hide) {
  if (e.isComposing || e.keyCode===229) return;
  if (menu.hidden || !menu.childElementCount) return;
  const options=[...menu.children];
  const selected=options.findIndex(b=>b.getAttribute("aria-selected")==="true");
  if (e.key==="Escape") {e.preventDefault();hide();}
  if (e.key==="Enter" && selected>=0) {e.preventDefault();options[selected].click();}
  if (e.key==="ArrowDown" || e.key==="ArrowUp") {
    e.preventDefault();
    if (selected>=0) options[selected].setAttribute("aria-selected","false");
    const down=e.key==="ArrowDown";
    const index=selected<0?(down?0:options.length-1):(selected+(down?1:-1)+options.length)%options.length;
    const item=options[index];
    item.setAttribute("aria-selected","true");
    e.currentTarget.setAttribute("aria-activedescendant",item.id);
    item.scrollIntoView({block:"nearest"});
  }
}
$("query").onkeydown=e=>{
  if (e.isComposing || e.keyCode===229) return;
  if (!$("query").value && searchTerms.length && e.key==="Backspace") {
    e.preventDefault();
    if (!e.repeat) removeTerm(searchTerms.at(-1));
  } else if (e.key==="Escape" && $("suggestions").hidden && searchTerms.length && !$("query").value) {
    e.preventDefault();
    cancelSearch();
  } else chooseOption(e,$("suggestions"),hideSuggestions);
};
$("query").onfocus=suggestSearch;
$("query").onblur=hideSuggestions;
$("query").oncompositionend=suggestSearch;
$("cancelSearch").onclick=cancelSearch;
function runSearch(commit=false) {
  hideSuggestions();
  const wasFiltered=!!(search || filter || fields.since || fields.through);
  const since=$("since").value, through=$("through").value;
  if (since && through && since>through) return toast(tr("The start date must be on or before the end date."));
  const text=$("query").value.trim(), scope=$("scope").value;
  if (commit && text && searchTerms.length<4) {
    const other=t=>t.text!==text || t.scope!==scope;
    if (searchTerms.every(other)) searchTerms.push({text,scope});
    recentSearches=[{text,scope,until:Date.now()+300000},...recentSearches.filter(other).slice(0,4)];
    $("query").value=$("scope").value="";
    expireSearches();
  }
  renderTerms();
  const last=searchTerms.at(-1);
  fields={scope:last?.scope || "",since,through};
  if (searchTerms.length>1) fields.terms=searchTerms.slice(0,-1);
  search=last?.text || "";
  filter = $("filter").value;
  offset = 0;
  load(false,wasFiltered && !(search || filter || since || through));
}
$("find").onsubmit = e => {
  e.preventDefault();
  runSearch(true);
};
$("query").oninput = e => {
  if (e.isComposing) return hideSuggestions();
  if ($("query").value) suggestSearch();
  else hideSuggestions();
};
$("filter").onchange = () => $("find").requestSubmit();
$("searchBtn").onclick = () => {
  if (!$("find").hidden) return cancelSearch();
  showFilter();
  $("filter").focus();
};
$("prev").onclick = () => {offset = Math.max(0,offset-30); load(false,true);};
$("next").onclick = () => {offset += 30; load(false,true);};
$("refreshBtn").onclick = () => refreshList(true);
$("back").onclick = () => $("inbox").classList.remove("reading");

// The only HTML sink is a scriptless frame. Its document has a separate CSP,
// and sees neither the login form nor the application's styles.
let currentView;
// A layout contains only display properties generated from the allowlist
// below. Never cache the reading DOM, message text, links, or image bindings.
const layouts = new Map(), layoutLimit = 3*1024*1024;
let layoutBytes=0, layoutTimer, layoutEpoch=0;
function clearLayouts() {
  clearTimeout(layoutTimer);
  layouts.clear();
  layoutBytes=0;
  layoutEpoch++;
}
function pruneLayouts() {
  clearTimeout(layoutTimer);
  const now=Date.now();
  for (const [key,entry] of layouts) {
    if (entry.until>now && layouts.size<=5 && layoutBytes<=layoutLimit) break;
    layouts.delete(key);
    layoutBytes-=entry.bytes;
  }
  if (layouts.size) layoutTimer=setTimeout(pruneLayouts,Math.max(1,layouts.values().next().value.until-now));
}
async function layoutID(v,html,width) {
  const {email,folder,uid,validity}=v.key;
  if (!email || !folder || !uid || !validity || !width || !crypto.subtle ||
      html.length>1024*1024 || !/^[0-9a-f]{32}$/.test(v.ticket)) return;
  // Opaque picture tickets are fresh on every open. Compare the original
  // document including each resource slot, never the translator's output.
  const source=html.split("mailasset-"+v.ticket+"-");
  const spec=[email,folder,uid,validity,width,devicePixelRatio,
    matchMedia("(prefers-color-scheme: dark)").matches,matchMedia("(forced-colors: active)").matches,source];
  const bytes=new TextEncoder().encode(JSON.stringify(spec));
  const hash=await crypto.subtle.digest("SHA-256",bytes);
  return Array.from(new Uint8Array(hash)).join(".");
}
function resetView() {
  const v = currentView;
  currentView = null;
  if (v) {
    v.abort.abort();
    // Native messaging doesn't propagate AbortSignal to the host.
    if (extension && v.busy) api("cancelPictures",{...v.key,ticket:v.ticket}).catch(()=>{});
    v.observer.disconnect();
    v.styles?.remove();
    v.generated?.remove();
    v.sourceWatch?.disconnect();
    v.textWatch?.disconnect();
    cancelAnimationFrame(v.animation);
    for (const url of v.blobs.values()) URL.revokeObjectURL(url);
  }
  if ($("picturePanel").matches(":popover-open")) $("picturePanel").hidePopover();
  $("richArea").replaceChildren();
  $("richArea").hidden = $("switchView").hidden = $("pictureStatus").hidden = true;
  $("body").hidden = false;
}
function fitLetter(v) {
  if (v!==currentView || v.animation) return;
  v.animation=requestAnimationFrame(()=>{
    v.animation=0;
    fitNow(v);
  });
}
// Keep the gutters of fixed-width tables when measuring overflow. scrollWidth
// alone can end at the table's right edge, before the last padding or margin.
function fitWidth(el,width) {
  if (el.style.zoom!=="1") el.style.setProperty("zoom","1","important");
  const natural=el.scrollWidth;
  if (natural<=width+1) return;
  const old=el.style.minWidth, priority=el.style.getPropertyPriority("min-width");
  el.style.setProperty("min-width","min-content","important");
  const intrinsic=el.scrollWidth;
  el.style.setProperty("min-width",old,priority);
  // Don't let a long, otherwise wrappable word shrink the whole message.
  const full=intrinsic>natural && intrinsic-natural<=Math.min(160,natural*.25) ? intrinsic : natural;
  el.style.setProperty("zoom",String(Math.max(.4,width/full)),"important");
}

// A 100% content box plus its own padding is wider than the viewport at
// *every* zoom. Correct just these outer boxes, including after media changes.
function fitPageBoxes(v,doc) {
  for (const restore of v.restoreBoxes || []) restore();
  v.restoreBoxes=[];
  for (const el of [doc.documentElement,doc.body]) {
    if (!el.computedStyleMap) continue;
    const map=el.computedStyleMap(), css=doc.defaultView.getComputedStyle(el);
    if (css.boxSizing!=="content-box" ||
        !["width","min-width"].some(k=>map.get(k)?.toString()==="100%") ||
        ![css.paddingLeft,css.paddingRight,css.borderLeftWidth,css.borderRightWidth].some(parseFloat)) continue;
    const old=el.style.boxSizing, priority=el.style.getPropertyPriority("box-sizing");
    el.style.setProperty("box-sizing","border-box","important");
    v.restoreBoxes.push(()=>el.style.setProperty("box-sizing",old,priority));
  }
}

// Find an outer sheet, not a logo, individual card, or nested call to action.
// Stop at the first painted level. Never read message text or image pixels to
// pick a colour. Keep this walk bounded even for very large table layouts.
function paperPlan(doc,width) {
  const css=el=>doc.defaultView.getComputedStyle(el);
  const root=css(doc.documentElement), white="rgb(255, 255, 255)";
  if (!blankPaint(root) && (root.backgroundImage!=="none" || root.backgroundColor!==white)) return;
  let budget=64, explicit=!blankPaint(root), footer=false;
  const panels=[];
  function walk(el) {
    if (--budget<0) return false;
    const s=css(el);
    if (s.display==="none" || s.opacity==="0") return true;
    const r=el.getBoundingClientRect();
    if (r.height<1 && s.overflowY==="hidden") return true;
    // A tiny spacer beside the main sheet isn't a separate section. Keep
    // its layout and loading rules intact. A pending large image can also
    // measure zero, so require actual dimensions or explicit pixel sizes.
    if (el.localName==="img" && r.width<=2 && r.height<=2 &&
        ((r.width>0 && r.height>0) || (el.getAttribute("width")==="1" && el.getAttribute("height")==="1"))) return true;
    if (s.visibility!=="visible" || s.opacity!=="1" || s.backgroundImage!=="none" ||
        s.boxShadow!=="none" || s.borderRadius!=="0px" ||
        [s.borderTopWidth,s.borderBottomWidth,s.borderLeftWidth,s.borderRightWidth].some(parseFloat)) return false;
    if (!blankPaint(s)) {
      const color=s.backgroundColor;
      if (color===white) explicit=true;
      else {
        const rgb=/^rgb\((\d+), (\d+), (\d+)\)$/.exec(color);
        // Leave pale cards and tinted stationery on their original canvas.
        if (!rgb || (Number(rgb[1])+2*Number(rgb[2])+Number(rgb[3]))/4>160 ||
            r.width<Math.min(width*.55,480) || r.height<24 || Math.abs(r.left+r.right-width)>4 ||
            !["block","flow-root","flex","grid","table","table-cell","table-row","table-row-group"].includes(s.display)) return false;
        panels.push({el,color,r});
        return true;
      }
    }
    if (["img","hr","svg","input"].includes(el.localName)) return false;
    for (const n of el.childNodes) {
      if (n.nodeType===3 && /\S/.test(n.data)) return false;
      if (n.nodeType!==1) continue;
      // Continue through adjacent painted sections before classifying a
      // separate white row with text or links as a footer.
      const count=panels.length;
      if (!walk(n)) {
        if (budget<0 || !explicit || !count || panels.length!==count ||
            panels[0].r.top>4 || panels.at(-1).r.bottom-panels[0].r.top<180 ||
            n.getBoundingClientRect().top<panels.at(-1).r.bottom-1) return false;
        footer=true;
      }
      if (footer) return true;
    }
    return true;
  }
  if (!walk(doc.body) || !panels.length) return;
  const first=panels[0], last=panels.at(-1);
  // A full-height, 480–560 px newsletter can occupy less than half of a
  // wide reading pane. Short banners and narrow cards keep their margins.
  if (last.r.bottom-first.r.top<160 && panels.some(p=>p.r.width<width*.55)) return;
  if (panels.some((p,i)=>i && Math.abs(p.r.top-panels[i-1].r.bottom)>2)) return;
  // Translated text can extend below a fixed-height block. Count visible
  // overflow as part of the sheet instead of dropping its backdrop.
  const overflow=css(last.el).overflowY==="visible" ? Math.max(0,last.el.scrollHeight-last.el.clientHeight) : 0;
  const extra=overflow*last.r.height/Math.max(1,last.el.offsetHeight);
  if (!footer && last.r.bottom-first.r.top+extra<doc.documentElement.scrollHeight*.55) return;
  if (!explicit && panels.every(p=>p.color===first.color)) return {color:first.color};
  const bands=panels.map(paperBand);
  if (bands.every(Boolean)) return {bands,footer};
}

function paperBand(panel) {
  let target=panel.el;
  // A collapsed cell has no separate border painting area. Prefer its table
  // when the two occupy the same vertical extent.
  if (["td","th","tr","tbody"].includes(target.localName)) {
    const table=target.closest("table");
    if (table && Math.abs(table.getBoundingClientRect().height-panel.r.height)<1) target=table;
    else if (target.localName==="tr" && target.cells.length===1) target=target.cells[0];
  }
  const css=el=>el.ownerDocument.defaultView.getComputedStyle(el);
  const tc=css(target);
  if (target!==panel.el && tc.display==="table-cell" && ((!blankPaint(tc) && tc.backgroundColor!==panel.color) ||
      tc.borderRadius!=="0px" || tc.boxShadow!=="none" ||
      [tc.borderTopWidth,tc.borderBottomWidth,tc.borderLeftWidth,tc.borderRightWidth].some(parseFloat))) return;
  if (tc.borderImageSource!=="none" || tc.backgroundImage!=="none" ||
      !["block","flow-root","flex","grid","table","table-cell"].includes(tc.display)) return;
  let collapsed;
  if (tc.display==="table-cell" && tc.borderCollapse==="collapse") {
    // Collapsed cells suppress border images in Chromium. Only separate
    // a single-column, borderless table with zero extra spacing.
    collapsed=target.closest("table");
    if (!collapsed || collapsed.rows.length>24) return;
    for (const row of collapsed.rows) {
      if (row.cells.length!==1) return;
      for (const item of [row,row.cells[0]]) {
        const s=css(item);
        if ([s.borderTopWidth,s.borderBottomWidth,s.borderLeftWidth,s.borderRightWidth].some(parseFloat)) return;
      }
    }
  }
  return {color:panel.color,target,collapsed};
}

function paintPaper(v,doc) {
  if (matchMedia("(forced-colors: active)").matches || v.simple) return;
  const plan=paperPlan(doc,v.frame.clientWidth);
  if (!plan) return;
  const changes=[];
  function paint(el,key,value) {
    const old=el.style.getPropertyValue(key), priority=el.style.getPropertyPriority(key);
    el.style.setProperty(key,value,"important");
    changes.push(()=>el.style.setProperty(key,old,priority));
  }
  v.restorePaper=()=>changes.forEach(restore=>restore());
  if (!plan.bands) {
    // Chromium gives a light document in a dark iframe an opaque white
    // canvas. Set the backdrop inside that document, not behind the frame.
    paint(v.surface || doc.documentElement,"background-color",plan.color);
    return;
  }
  const dest=el=>v.surface ? v.originals.get(el) : el;
  const tables=new Set();
  for (const band of plan.bands) {
    if (!dest(band.target)) return;
    if (band.collapsed) tables.add(dest(band.collapsed));
  }
  if (tables.has(undefined)) return;
  for (const table of tables) {
    paint(table,"border-spacing","0");
    paint(table,"border-collapse","separate");
  }
  // Only the outermost edges can extend vertically. Each background follows
  // its own element even when translation changes the height of a row.
  for (const [index,{target,color}] of plan.bands.entries()) {
    const above=index===0 && !plan.footer ? "100vmax" : "0";
    const below=index===plan.bands.length-1 && !plan.footer ? "100vmax" : "0";
    paint(dest(target),"border-image","linear-gradient("+color+","+color+") 0 fill / 0 / "+above+" 100vw "+below);
  }
}

function fitNow(v) {
  if (v.animation) {cancelAnimationFrame(v.animation);v.animation=0;}
  if (v !== currentView || $("richArea").hidden) return;
  const f = v.frame, doc = f.contentDocument;
  // Inline pictures may still be decoding after the body is interactive.
  // Fit that body without waiting for load, never the initial about:blank.
  // The load listener handles slower frames and updates final dimensions.
  if (!doc?.body || doc.URL==="about:blank" || doc.readyState==="loading") {
    if (++v.probes<8) fitLetter(v);
    return;
  }
  if (!f.clientWidth) return;
  if (!v.busy && v.failed.size) showPictureStatus(v);
  const changed=v.boxWidth!==f.clientWidth || v.themeDirty;
  const repaint=changed || v.artDirty || !v.paperReady || !v.surface;
  if (repaint) {
    v.restorePaper?.();
    v.restorePaper=null;
  }
  if (changed) {
    v.boxWidth=f.clientWidth;
    fitPageBoxes(v,doc);
  }
  v.width=f.clientWidth;
  if (v.surface) {
    const resized=v.layoutWidth!==f.clientWidth || v.themeDirty;
    v.themeDirty=false;
    v.layoutWidth=f.clientWidth;
    try {
      if (resized) fitWidth(doc.documentElement,f.clientWidth);
      if (resized || v.artDirty) v.syncStyles(!resized);
      v.artDirty=false;
    } catch {
      v.styles?.remove();
      v.generated?.remove();
      v.surface.remove();
      v.surface=null;
      v.frame.classList.remove("letterSource");
      v.frame.removeAttribute("aria-hidden");
      v.frame.inert=false;
      fitLetter(v);
      return;
    }
    fitWidth(v.surface,f.clientWidth);
    if (repaint) {
      paintPaper(v,doc);
      v.paperReady=true;
    }
    return;
  }
  const root = doc.documentElement;
  f.style.height="1px";
  fitWidth(root,f.clientWidth);
  f.style.height=Math.min(100000,Math.max(1,root.scrollHeight))+"px";
  paintPaper(v,doc);
  f.style.visibility="";
}
for (const query of ["(prefers-color-scheme: dark)","(forced-colors: active)"]) {
  matchMedia(query).addEventListener("change",()=>{
    if (!currentView) return;
    currentView.themeDirty=true;
    fitLetter(currentView);
  });
}
// Keep the body in the same frame when images arrive. A one-pixel opaque
// fallback with a percentage width can otherwise expand to a huge square.
const pendingPixel = "data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7#";
const assetTag = /mailasset-[0-9a-f]{32}-[ri]\d+/g;
const pictureLimit = 32*1024*1024;

function addPicture(v,pic) {
  if (!pic.data || !pic.type?.startsWith("image/")) return "format";
  if (v.blobs.has(pic.key)) return "";
  const blob = new Blob([pic.data instanceof ArrayBuffer ? pic.data : decode(pic.data)],{type:pic.type});
  if (v.bytes + blob.size > pictureLimit) return "size";
  v.blobs.set(pic.key,URL.createObjectURL(blob));
  v.bytes += blob.size;
  return "";
}
function resolvePictures(v,template) {
  return template.replace(assetTag,key => v.blobs.get(key) || pendingPixel+key);
}
// A fixed HTML height otherwise survives max-width and leaves a large
// gap on phones. Use only explicit pixel pairs. The zero-specificity rule
// in the frame lets responsive styles and deliberate crops take precedence.
function sizeArtwork(doc) {
  for (const img of doc.querySelectorAll("img[width][height]")) {
    const [w,h]=["width","height"].map(attr=>img.getAttribute(attr).trim());
    if (!/^[1-9]\d{0,4}$/.test(w) || !/^[1-9]\d{0,4}$/.test(h) ||
        +w>12000 || +h>12000 || +h>+w*8) continue;
    img.setAttribute("data-mail-scale","");
    img.style.setProperty("--mail-ratio",w+" / "+h);
  }
}
// A fallback pixel can be selected even inside <picture>, or while
// srcset contains an as yet unavailable higher-density candidate.
function pictureReady(img) {
  if (img.localName!=="img" || !img.getAttribute("src")?.startsWith(pendingPixel)) return;
  img.toggleAttribute("data-mail-ready",!!img.naturalWidth && !!img.currentSrc && !img.currentSrc.startsWith(pendingPixel));
}
function pictureElement(node) {
  if (node.localName==="source" && node.parentElement?.localName==="picture") {
    return node.parentElement.querySelector("img") || node;
  }
  return node;
}
function dirtyPicture(v,node,attr) {
  v.artDirty=true;
  if (node.localName==="style" || (attr==="style" && /--|list-style/i.test(node.getAttribute("style")))) {
    v.allPictures=true;
  } else {
    v.dirtyPictures.add(pictureElement(node));
  }
}
function bindPictures(v) {
  const doc = v.frame.contentDocument;
  v.bindings = new Map();
  const initial=new Set();
  v.nodes = new Map();
  v.backgroundKeys=new Set();
  v.pictureMedia=new Map();
  v.deferredPictures=new Set();
  const queries=new Map();
  const bind = (node,attr,text) => {
    if (!text?.includes(pendingPixel)) return;
    // Media queries must use the message viewport, not the Edge window.
    if ((node.localName==="source" || node.localName==="style") && node.media) {
      if (!queries.has(node.media) && queries.size<64) {
        const query=doc.defaultView.matchMedia(node.media);
        query.addEventListener("change",()=>resumePictures(v),{signal:v.abort.signal});
        queries.set(node.media,query);
      }
      if (queries.has(node.media)) v.pictureMedia.set(node,queries.get(node.media));
    }
    const template = text.replaceAll(pendingPixel,"");
    const apply=()=>{
      let value = resolvePictures(v,template);
      if (attr === "srcset") {
        // CSS and HTML images should still use the src fallback when a
        // preferred high-density source has not arrived or has failed.
        value = template.split(", ")
          .filter(item => !item.startsWith("mailasset-") || v.blobs.has(item.split(" ")[0]))
          .map(item => resolvePictures(v,item)).join(", ");
      }
      if (attr) {
        if (value !== node.getAttribute(attr)) node.setAttribute(attr,value);
      } else if (node.textContent !== value) node.textContent = value;
      if (attr==="src" && node.localName==="img") {
        node.toggleAttribute("data-mail-failed",v.failed.has(template));
      }
      dirtyPicture(v,node,attr);
    };
    initial.add(apply);
    for (const id of template.match(assetTag)||[]) {
      if (!v.nodes.has(id)) {
        v.nodes.set(id,new Set());
        v.bindings.set(id,new Set());
      }
      if (attr!=="src" && attr!=="srcset") v.backgroundKeys.add(id);
      v.nodes.get(id).add(node);
      v.bindings.get(id).add(apply);
    }
  };
  for (const node of doc.querySelectorAll("style,[style],[src],[srcset],[background]")) {
    if (node.localName === "style") bind(node,null,node.textContent);
    for (const attr of ["style","src","srcset","background"]) bind(node,attr,node.getAttribute(attr));
  }
  updatePictures(v,initial);
  for (const img of doc.images) pictureReady(img);
}
function updatePictures(v,bindings) {
  if (v !== currentView) return;
  for (const apply of bindings || []) apply();
  v.artDirty=true;
  fitLetter(v);
}
// Keep all message HTML, CSS rules and media queries inside the scriptless
// frame. Reconstruct ordinary reading content in the top-level document for
// translators that only walk the active page. Never import markup, IDs,
// class names, event attributes, style text or form controls from the mail.
const readingTags = new Set(("div span p br hr wbr h1 h2 h3 h4 h5 h6 blockquote pre code samp kbd var sub sup "+
  "ins del big small b i strong em u s strike a img figure figcaption table caption thead tfoot tbody "+
  "col colgroup tr td th bdi bdo cite abbr dfn mark q time ul ol li dl dt dd ruby rt rp").split(" "));
// Keep percentages, intrinsic sizes and auto margins. Resolved pixels
// on these properties would freeze columns when translated text grows.
const relativeStyle = ("width min-width max-width height min-height max-height "+
  "margin-top margin-bottom margin-left margin-right padding-top padding-bottom padding-left padding-right "+
  "flex-basis line-height vertical-align grid-template-columns grid-template-rows").split(" ");
const paintStyle = ("background-color background-position-x background-position-y background-repeat "+
  "background-size background-origin background-clip background-blend-mode").split(" ");
const readingStyle = ("display box-sizing aspect-ratio box-shadow text-shadow "+
  "font-family font-weight font-size font-style font-variant-caps font-kerning tab-size letter-spacing word-spacing color "+
  "text-align text-transform text-indent text-decoration-line text-decoration-style text-decoration-color "+
  "white-space overflow-wrap word-break direction unicode-bidi visibility opacity empty-cells "+
  "text-decoration-thickness text-underline-offset text-align-last text-overflow hyphens writing-mode "+
  "grid-column-start grid-column-end grid-row-start grid-row-end grid-template-areas grid-auto-flow grid-auto-columns grid-auto-rows justify-items justify-self align-content order "+
  "overflow-x overflow-y "+
  "border-collapse border-spacing table-layout caption-side list-style-type list-style-position object-fit object-position "+
  "float clear flex-direction flex-wrap flex-grow flex-shrink justify-content align-items align-self "+
  "row-gap column-gap border-top-left-radius border-top-right-radius border-bottom-left-radius border-bottom-right-radius").split(" ").concat(paintStyle);
function localImage(v,url) {
  return url && (v.localURLs.has(url) || /^data:image\/(png|gif|jpeg|jpg|webp|avif|bmp|x-icon);base64,[a-z0-9+/=\s]+$/i.test(url));
}
// Accept only complete browser-serialized layers. A gradient may cover
// a local picture. Never forward a remote URL, image-set or arbitrary CSS
// from the isolated message to the top document, even as a fallback.
function backgroundLayers(v,bg) {
  if (!bg || bg==="none" || bg.length>2*1024*1024) return "none";
  const layers=[];
  let start=0, depth=0;
  for (let i=0;i<=bg.length;i++) {
    const ch=bg[i];
    if (ch==="(") depth++;
    else if (ch===")") depth--;
    if (depth<0 || depth>24) return "none";
    if (i===bg.length || (ch==="," && !depth)) {
      const layer=bg.slice(start,i).trim();
      const url=/^url\("([^"]+)"\)$/.exec(layer);
      const gradient=/^(?:repeating-)?(?:linear|radial|conic)-gradient\([a-z0-9 .,()%+\/-]+\)$/i.test(layer) &&
        !/url|image|paint|var\(|attr\(|cross-fade|\/\*/i.test(layer);
      layers.push(gradient || (url && localImage(v,url[1])) ? layer : "none");
      if (layers.length>32) return "none";
      start=i+1;
    }
  }
  return depth===0 ? layers.join(", ") : "none";
}
function blankPaint(css) {
  return css.backgroundImage==="none" && css.backgroundColor==="rgba(0, 0, 0, 0)";
}
// Some newsletters use a mask for a colored symbol, a picture as a list
// marker or a sliced image for a border. Never forward a URL straight from
// the stylesheet. Keep this extra work off the normal text/table path.
const decorationGroups=[
  ["mask-image","mask-size","mask-position","mask-repeat","mask-origin","mask-clip","mask-mode","mask-composite"],
  ["border-image-source","border-image-slice","border-image-width","border-image-outset","border-image-repeat"],
  ["list-style-image"]
];
function decorations(v,style,css) {
  let painted=false;
  for (const [prop,...rest] of v.decorations) {
    const image=css.getPropertyValue(prop);
    if (!image || image==="none") {
      if (style.getPropertyValue(prop)) {
        style.removeProperty(prop);
        for (const k of rest) style.removeProperty(k);
      }
      continue;
    }
    painted=true;
    style.setProperty(prop,backgroundLayers(v,image));
    for (const k of rest) style.setProperty(k,css.getPropertyValue(k));
  }
  return painted;
}
// Copy generated labels and ornaments through CSSOM using our own selectors.
// Keep only a single computed quoted string or an approved local picture.
// The generated rules are per-view and never enter the layout cache.
function generatedContent(v,doc,pairs) {
  const css=[...doc.querySelectorAll("style")].map(n=>n.textContent).join("\n");
  if (!/\bcontent\s*:/i.test(css)) return;
  const names=["before","after"].filter(name=>new RegExp(":"+name+"\\b","i").test(css));
  if (!names.length) return;
  v.generated=document.createElement("style");
  v.frame.after(v.generated);
  const sheet=v.generated.sheet;
  let previous=[];
  return imagesOnly=>{
    const nodes=imagesOnly?previous:pairs.keys();
    if (!imagesOnly) previous=[];
    while (sheet.cssRules.length) sheet.deleteRule(sheet.cssRules.length-1);
    for (const i of nodes) {
      const [src,dst]=pairs[i];
      let label;
      for (const name of names) {
        if (sheet.cssRules.length>=256) return;
        const c=doc.defaultView.getComputedStyle(src,"::"+name);
        let value=c.content;
        if (!value || value==="none" || value==="normal" || c.display==="none" ||
            c.position!=="static") continue;
        if (!label) {
          if (!imagesOnly) previous.push(i);
          label="mailGenerated"+i;
          dst.classList.add(label);
        }
        if (/^url\("[^"]+"\)$/.test(value)) {
          value=backgroundLayers(v,value);
          if (value==="none") continue;
        } else if (value.length>4096 || !/^"(?:[^"\\\n\r\f]|\\.)*"$/.test(value)) continue;
        const index=sheet.insertRule(".letterPage .letterNode."+label+"::"+name+"{}",sheet.cssRules.length);
        const style=sheet.cssRules[index].style;
        style.content=value;
        for (const k of relativeStyle) style.setProperty(k,c.getPropertyValue(k));
        for (const k of readingStyle) style.setProperty(k,c.getPropertyValue(k));
        for (const side of ["Top","Right","Bottom","Left"]) style["border"+side]=c["border"+side];
        style.backgroundImage=backgroundLayers(v,c.backgroundImage);
        if (v.decorations.length) decorations(v,style,c);
      }
    }
  };
}
// Browsers propagate the body's paint to the entire canvas if the root
// is transparent. A nested div normally stops at the body margin instead.
function paintCanvas(v,doc,surface,body) {
  const html=doc.documentElement;
  const root=doc.defaultView.getComputedStyle(html);
  // The page canvas covers the viewport, whereas HTML's own padding, border,
  // width constraint or flex/grid layout belongs *inside* that canvas.
  const sized=html.computedStyleMap();
  const needsBox=root.display!=="block" || root.maxWidth!=="none" ||
    sized.get("width")?.toString()!=="auto" ||
    ["Top","Right","Bottom","Left"].some(side=>parseFloat(root["margin"+side]) ||
      parseFloat(root["padding"+side]) || parseFloat(root["border"+side+"Width"]));
  if (needsBox || v.rootBox) {
    if (!v.rootBox) {
      v.rootBox=element("div","","letterNode");
      surface.append(v.rootBox);
      v.rootBox.append(body);
    }
    const box=v.rootBox;
    styleWriter({})(html,box,root);
    box.style.backgroundColor="transparent";
    if (root.display==="block") box.style.display="flow-root";
    box.style.overflow="visible";
  }
  const page=doc.defaultView.getComputedStyle(doc.body);
  const propagate=blankPaint(root) && !blankPaint(page);
  const source=propagate ? page : root;
  const painted=!blankPaint(source);
  for (const prop of paintStyle) surface.style.setProperty(prop,painted?source.getPropertyValue(prop):"");
  surface.style.backgroundImage=painted?backgroundLayers(v,source.backgroundImage):"";
  body.style.backgroundColor=propagate?"transparent":page.backgroundColor;
  body.style.backgroundImage=propagate?"none":backgroundLayers(v,page.backgroundImage);
}
function setArtwork(v,src,dst,style) {
  dst.style.backgroundImage=backgroundLayers(v,style.backgroundImage);
  if (src.localName!=="img") return;
  const source = src.getAttribute("src") || "";
  const key = source.startsWith(pendingPixel) ? source.slice(pendingPixel.length) : "";
  const current = [src.currentSrc,src.src].find(url=>localImage(v,url));
  const remote = v.browserImages.get(src);
  dst.style.visibility=style.visibility;
  if (remote && current) remote.frame.style.display="none";
  if (remote && !current) {
    // Never put the fallback URL in the top document's image cache.
    const {frame,img}=remote;
    frame.style.cssText=dst.style.cssText;
    frame.style.display=style.display==="none" ? "inline-block" : style.display;
    frame.style.pointerEvents="none";
    frame.style.border="0";
    // Keep percentages, calc() and relative units in CSS. Treating "60%"
    // as 60 pixels flattened the artwork as the reading pane grew.
    frame.style.aspectRatio=img.naturalWidth+" / "+img.naturalHeight;
    if (frame.style.width==="auto" && frame.style.height==="auto") {
      frame.style.width=img.naturalWidth+"px";
    }
    img.style.objectFit=style.objectFit==="fill" ? "contain" : style.objectFit;
    img.style.objectPosition=style.objectPosition;
    dst.style.display="none";
    return;
  }
  if (current) {
    if (dst.getAttribute("src")!==current) dst.src=current;
    // The local view receives only the selected, approved URL. A single
    // src loses the browser's 2x / sizes density correction. Use the
    // source's CSS-pixel intrinsic width only for auto-sized pictures.
    if (src.hasAttribute("srcset") || src.parentElement?.localName==="picture") {
      const sizes=src.computedStyleMap();
      if (sizes.get("width")?.toString()==="auto" && sizes.get("height")?.toString()==="auto") {
        dst.style.width=src.currentSrc===current && src.naturalWidth ? src.naturalWidth+"px" : "auto";
      }
    }
    dst.style.display=style.display;
  } else if (key && !v.failed.has(key) && src.hasAttribute("data-mail-scale")) {
    // Keep a replaced image box. Without a src, Edge lays out the alt
    // text as an ordinary inline box and drops the reserved height.
    if (dst.getAttribute("src")!==pendingPixel) dst.src=pendingPixel;
    dst.style.display=style.display;
    dst.style.visibility="hidden";
  } else {
    dst.removeAttribute("src");
    dst.style.display=dst.alt && v.failed.has(key) ? "inline-block":"none";
  }
}
// A long table commonly repeats the very same row structure. If all sender
// selectors depend only on the element and its ancestors, equal attribute
// paths have equal style inputs. Skip this shortcut for sibling/positional
// selectors, dynamic states, automatic writing direction and complex rules.
// The two built-in image selectors cannot affect a non-image element.
function repeatedStyles(doc) {
  const simple=rules=>[...rules].every(rule=>{
    if (rule.type===CSSRule.MEDIA_RULE) return simple(rule.cssRules);
    if (rule.type!==CSSRule.STYLE_RULE || rule.cssRules?.length) return false;
    const selector=rule.selectorText;
    return /^[a-z0-9_#.,\s*>-]+$/i.test(selector) ||
      selector===":where(img[data-mail-scale])" ||
      selector==='img[src*="#mailasset-"]:is(:not([data-mail-scale]), [data-mail-failed]):not([data-mail-ready])';
  });
  if (doc.querySelector('bdi,[dir="auto" i]') || ![...doc.styleSheets].every(s=>simple(s.cssRules))) return;
  const parents=new WeakMap(), byPath=new Map();
  parents.set(doc.documentElement,0);
  return src=>{
    if (src.localName==="img" || src.localName==="source") return;
    const parent=parents.get(src.parentElement);
    if (parent===undefined) return;
    const key=[parent,src.localName];
    for (const attr of src.attributes) {
      if (attr.value.length>2048) return;
      key.push(attr.name,attr.value);
    }
    const path=JSON.stringify(key);
    let record=byPath.get(path);
    if (!record) {
      record={id:byPath.size+1};
      byPath.set(path,record);
    }
    parents.set(src,record.id);
    return record;
  };
}
// For long newsletters, create one local CSS rule per distinct safe
// appearance, rather than serializing a full declaration on every cell.
// Only trusted property names and browser-computed values enter the rules.
function styleWriter(v) {
  const sheet=v.styles?.sheet, pool=new Map();
  // Keep generous leading for unstyled notes. A sender's typography also
  // applies to bare text directly inside the body, not only its children.
  const roomy=v.simple && !v.frame.contentDocument.querySelector(
    '[style*="font-size" i],[style*="font:" i],[style*="line-height" i],[style*="line-clamp" i],font[size]');
  if (sheet) while (sheet.cssRules.length) sheet.deleteRule(sheet.cssRules.length-1);
  const write=(src,dst,css,saved,record)=>{
    const shared=sheet && src.localName!=="img";
    let values, key, clamp;
    if (!saved) {
      const map=src.computedStyleMap();
      values=relativeStyle.map(prop=>map.get(prop)?.toString() ?? "");
      for (const prop of readingStyle) values.push(css.getPropertyValue(prop));
      for (const side of ["Top","Right","Bottom","Left"]) {
        const prop="border"+side;
        values.push(css[prop+"Style"]==="none" ? "none" : css[prop]);
      }
      // Chromium reports legacy vertical boxes as flow-root/inline-block.
      // Preserve the clamp in the shared rule identity as well as its CSS.
      if ((css.display==="flow-root" || css.display==="inline-block") &&
          css.webkitBoxOrient==="vertical" && css.webkitLineClamp!=="none") {
        clamp=css.webkitLineClamp;
        values.push(clamp);
      }
      if (shared) key=(v.simple ? src.localName+!!src.closest("a[href]") : "")+values.join("\x00");
    } else key=saved;
    if (shared && pool.has(key)) {
      const rule=pool.get(key);
      dst.classList.add(rule.name);
      if (record) record(rule.text);
      return rule;
    }
    let style=dst.style, name;
    if (shared) {
      name="mailRule"+pool.size;
      const idx=sheet.insertRule(".letterPage .letterNode."+name+"{}",sheet.cssRules.length);
      style=sheet.cssRules[idx].style;
      dst.classList.add(name);
    }
    if (saved) style.cssText=saved;
    else {
      let i=0;
      for (const prop of relativeStyle) style.setProperty(prop,values[i++]);
      for (const prop of readingStyle) style.setProperty(prop,values[i++]);
      for (const side of ["Top","Right","Bottom","Left"]) style["border"+side]=values[i++];
      if (clamp) {
        style.display=css.display==="inline-block" ? "-webkit-inline-box" : "-webkit-box";
        style.webkitBoxOrient="vertical";
        style.webkitLineClamp=clamp;
      }
      if (v.simple) {
        const color=css.color;
        if (src.closest("a[href]")) style.color="var(--accent)";
        else if (color==="rgb(0, 0, 0)") style.color="var(--text)";
        else if (/^rgb\((\d+), \1, \1\)$/.test(color)) style.color="var(--muted)";
        if (roomy && css.lineHeight==="normal") style.lineHeight="1.55";
      }
    }
    const text=record?style.cssText:null;
    if (record) record(text);
    if (shared) {
      const rule={name,text};
      pool.set(key,rule);
      return rule;
    }
  };
  if (sheet) write.match=repeatedStyles(v.frame.contentDocument);
  return write;
}
function copyAppearance(v,src,dst,write,record) {
  const group=write?.match?.(src);
  if (group?.rule) {
    dst.classList.add(group.rule.name);
    if (record) record(group.rule.text);
    return false;
  }
  const css=src.ownerDocument.defaultView.getComputedStyle(src);
  const rule=write?.(src,dst,css,null,record);
  const painted=v.decorations.length && decorations(v,dst.style,css);
  if (src.localName==="img" || css.backgroundImage!=="none" || dst.style.backgroundImage) {
    setArtwork(v,src,dst,css);
    return true;
  }
  if (group && !painted) group.rule=rule;
  return !!painted;
}
function basicLetter(doc) {
  return !doc.querySelector('table,style:not(:first-of-type),body style,[background],[bgcolor],[color],body[text],[style*="color" i],[style*="background" i],[style*="position:" i]') &&
    blankPaint(doc.defaultView.getComputedStyle(doc.documentElement)) &&
    blankPaint(doc.defaultView.getComputedStyle(doc.body));
}
function yieldReader() {
  return globalThis.scheduler?.yield ? scheduler.yield() : new Promise(resolve=>setTimeout(resolve,0));
}
async function buildReader(v,doc,html) {
  if (!webReader || !doc.body.computedStyleMap) return;
  const count=doc.body.getElementsByTagName("*").length;
  if (count>6000) return;
  const width=v.frame.clientWidth, epoch=layoutEpoch;
  const token=count>40 ? layoutID(v,html,width).catch(()=>null) : null;
  // Short messages need no second paint. For longer ones, let Chromium
  // paint the fitted original frame before walking the computed styles.
  if (count>40) {
    // A content script can also edit the source frame during a yield.
    // If it changes (even for a picture update), don't save that pass.
    v.sourceWatch=new MutationObserver(()=>{v.sourceChanged=true;});
    for (const root of [doc.head,doc.body]) {
      if (root) v.sourceWatch.observe(root,{attributes:true,childList:true,characterData:true,subtree:true});
    }
    await new Promise(resolve=>requestAnimationFrame(()=>setTimeout(resolve,0)));
    if (v!==currentView) return;
  }
  const id=token && !v.sourceChanged ? await token : null;
  if (v!==currentView) return;
  const pairs = [], art = [];
  const surface = document.createElement("div");
  surface.className="letterPage";
  surface.translate=true;
  v.originals=new WeakMap();
  v.outputImages = new Map();
  v.decorations=decorationGroups.filter(([prop])=>prop==="border-image-source" ?
    /\bborder-image(?:-source)?\s*:/i.test(html) : prop==="mask-image" ?
      /\bmask(?:-image)?\s*:/i.test(html) : /\blist-style(?:-image)?\s*:/i.test(html));
  v.simple=basicLetter(doc);
  if (count>40) {
    v.styles=document.createElement("style");
    v.frame.after(v.styles);
  }
  function copy(src) {
    if (src.nodeType===3) return document.createTextNode(src.data);
    if (src.nodeType!==1 || src.namespaceURI!=="http://www.w3.org/1999/xhtml" ||
        ["style","source","link","script","template","meta"].includes(src.localName)) return null;
    const kind = src.localName;
    const dst = document.createElement(readingTags.has(kind) ? kind : "div");
    // Keep the reset in a trusted rule. Serializing inline "all" expands
    // hundreds of unused properties for every element in Chromium.
    dst.className="letterNode";
    if (src.lang) dst.lang=src.lang;
    else if (kind==="body" && doc.documentElement.lang) dst.lang=doc.documentElement.lang;
    if (kind==="col" || kind==="colgroup") dst.span=src.span;
    if ((kind==="ol" || kind==="ul" || kind==="li") && /^(?:1|a|A|i|I|circle|disc|square)$/.test(src.type)) dst.type=src.type;
    if (kind==="ol") {
      if (src.hasAttribute("start")) dst.start=src.start;
      dst.reversed=src.reversed;
    }
    if (kind==="li" && src.hasAttribute("value")) dst.value=src.value;
    if (kind==="td" || kind==="th") {
      dst.rowSpan=src.rowSpan;
      dst.colSpan=src.colSpan;
    }
    if (kind==="a" && src.hasAttribute("href")) {
      const url = new URL(src.getAttribute("href"));
      if (["https:","http:"].includes(url.protocol) && !url.username && !url.password) {
        dst.href=url.href;
        dst.target="_blank";
        dst.rel="noopener noreferrer nofollow";
      }
    }
    if (kind==="img") {
      v.outputImages.set(src,dst);
      dst.alt=src.alt;
      dst.referrerPolicy="no-referrer";
    }
    v.originals.set(src,dst);
    pairs.push([src,dst]);
    return dst;
  }
  surface.classList.toggle("simple",v.simple);
  const body=copy(doc.body);
  // Build off-screen in bounded slices. A click can supersede the whole
  // document even during a large tree walk, before any styles are copied.
  const stack=[{next:doc.body.firstChild,parent:body}];
  let stamp=performance.now(), nodes=0;
  while (stack.length) {
    const state=stack.at(-1), child=state.next;
    if (!child) {stack.pop();continue;}
    state.next=child.nextSibling;
    const dst=copy(child);
    if (!dst) continue;
    state.parent.append(dst);
    if (child.firstChild) {
      if (stack.length>=110) throw new Error("layout");
      stack.push({next:child.firstChild,parent:dst});
    }
    if (++nodes>16000) throw new Error("layout");
    if (count>400 && nodes%64===0 && performance.now()-stamp>7) {
      await yieldReader();
      if (v!==currentView) return;
      stamp=performance.now();
    }
  }
  surface.append(body);
  v.localURLs=new Set(v.blobs.values());
  const entry=id && !v.sourceChanged && epoch===layoutEpoch && v.frame.clientWidth===width && layouts.get(id);
  const shape=id && pairs.map(([src])=>src.localName).join(" ");
  const cached=entry && entry.until>Date.now() && entry.shape===shape ? entry.styles : null;
  const styles=[], unique=new Map();
  let bytes=pairs.length*32, start=performance.now();
  const record=text=>{
    if (text.length>8192 || /url\(|https?:|blob:|data:|mailasset-/i.test(text)) {
      styles.push(null);
      return;
    }
    if (!unique.has(text)) {
      bytes+=text.length*2+64;
      unique.set(text,text);
    }
    styles.push(unique.get(text));
  };
  const write=styleWriter(v);
  v.artDirty=false;
  v.dirtyPictures.clear();
  v.allPictures=false;
  for (let i=0;i<pairs.length;i++) {
    const [src,dst]=pairs[i];
    // Image presentation can depend on a newly-resolved source or srcset.
    const image=src.localName==="img";
    const save=id && !cached && bytes<=layoutLimit;
    if (image && save) styles.push(null);
    // A saved rule is complete for this message, width and theme. Avoid
    // a computed-style query per cell on re-open. Elements with artwork
    // always need fresh bindings, including CSS backgrounds and gradients.
    if (cached?.[i]) write(src,dst,null,cached[i]);
    else if (copyAppearance(v,src,dst,write,!image && save ? record : null)) {
      art.push(pairs[i]);
      if (save) styles[i]=null;
    }
    if (count>40 && i%16===15 && performance.now()-start>8) {
      await yieldReader();
      if (v!==currentView) return;
      start=performance.now();
    }
  }
  if (id && !cached && !v.sourceChanged && !v.themeDirty && bytes<=layoutLimit && epoch===layoutEpoch && v.frame.clientWidth===width) {
    if (entry && layouts.get(id)===entry) {
      layoutBytes-=entry.bytes;
      layouts.delete(id);
    }
    layouts.set(id,{styles,shape,bytes,until:Date.now()+120000});
    layoutBytes+=bytes;
    pruneLayouts();
  }
  v.restorePaper?.();
  v.restorePaper=null;
  const generated=generatedContent(v,doc,pairs);
  generated?.(false);
  v.surface=surface;
  v.layoutWidth=width;
  v.syncStyles = imagesOnly=>{
    v.localURLs=new Set(v.blobs.values());
    if (imagesOnly) {
      // Several loads can complete in one frame. Only resync affected
      // elements unless a stylesheet or inherited CSS variable changed.
      if (v.allPictures) {
        for (const [src,dst] of art) copyAppearance(v,src,dst);
      } else {
        for (const src of v.dirtyPictures) {
          const dst=v.originals.get(src);
          if (dst) copyAppearance(v,src,dst);
        }
      }
    } else {
      v.simple=basicLetter(doc);
      surface.classList.toggle("simple",v.simple);
      const write=styleWriter(v);
      art.length=0;
      for (const pair of pairs) {
        const [src,dst]=pair;
        for (const cl of dst.classList) if (/^mailRule\d+$/.test(cl)) dst.classList.remove(cl);
        if (copyAppearance(v,src,dst,write)) art.push(pair);
      }
    }
    if (!imagesOnly || v.allPictures) generated?.(imagesOnly);
    v.dirtyPictures.clear();
    v.allPictures=false;
    paintCanvas(v,doc,surface,body);
  };
  paintCanvas(v,doc,surface,body);
  v.frame.inert=true;
  v.frame.tabIndex=-1;
  v.frame.setAttribute("aria-hidden","true");
  v.frame.classList.add("letterSource");
  v.frame.style.height="";
  v.frame.parentNode.append(surface);
  fitNow(v);
}

// Only the native renderer can nominate a public static asset. No arbitrary
// mail URL, private address, proxy exception or credential is passed through.
async function browserArtwork(v,id,problem) {
  if (!v.surface && problem?.public) await v.readerReady;
  if (v!==currentView) return false;
  if (!v.surface || !problem?.public || !window.crossOriginIsolated ||
      !("credentialless" in HTMLIFrameElement.prototype) || !["dns","tunnel","timeout","network"].includes(problem.reason)) return false;
  const sources=[...(v.nodes.get(id)||[])].filter(n=>n.localName==="img" && !v.browserImages.has(n) &&
    n.getAttribute("src")===pendingPixel+id && v.outputImages.has(n));
  if (!sources.length || sources.length>8 || v.browserImages.size+sources.length>24) return false;
  const url = new URL(problem.public);
  if (url.protocol!=="https:" || url.username || url.password || url.port ||
      !["www.gstatic.com","ssl.gstatic.com","www.google.com","services.google.com","avatars.githubusercontent.com"].includes(url.hostname)) return false;
  const tasks=sources.map(src=>new Promise(resolve=>{
    const dst=v.outputImages.get(src);
    const frame=document.createElement("iframe");
    frame.credentialless=true;
    frame.referrerPolicy="no-referrer";
    frame.tabIndex=-1;
    frame.setAttribute("sandbox","allow-same-origin");
    frame.title=src.alt || tr("Message image");
    frame.style.display="none";
    let finished=false;
    const cancel=()=>finish(null);
    const timer=setTimeout(cancel,8000);
    function finish(img) {
      if (finished) return;
      finished=true;
      clearTimeout(timer);
      v.abort.signal.removeEventListener("abort",cancel);
      if (img && v===currentView && img.naturalWidth && img.naturalWidth*img.naturalHeight<=12000000) {
        v.browserImages.set(src,{frame,img});
        resolve(true);
      } else {
        frame.remove();
        resolve(false);
      }
    }
    v.abort.signal.addEventListener("abort",cancel,{once:true});
    frame.onload=()=>{
      const doc=frame.contentDocument;
      if (finished || !doc?.body || !doc.defaultView.credentialless) return cancel();
      const img=doc.createElement("img");
      img.referrerPolicy="no-referrer";
      img.style.cssText="display:block;width:100%;height:100%;object-fit:contain";
      doc.body.append(img);
      img.src=url.href;
      img.decode().then(()=>finish(img),cancel);
    };
    frame.srcdoc='<!doctype html><meta name="referrer" content="no-referrer"><body style="margin:0;overflow:hidden;height:100vh">';
    dst.after(frame);
  }));
  const ok=(await Promise.all(tasks)).every(Boolean) && !v.backgroundKeys.has(id);
  if (ok) v.failed.delete(id);
  return ok;
}

function showRich(view,key) {
  const frame = document.createElement("iframe");
  frame.title = tr("Message body");
  frame.translate=true;
  frame.referrerPolicy = "no-referrer";
  frame.style.height="1px";
  frame.style.visibility="hidden";
  // allow-same-origin lets the parent measure height. Scripts, form submission,
  // top navigation, frames and automatic downloads remain disabled.
  frame.setAttribute("sandbox","allow-same-origin allow-popups allow-popups-to-escape-sandbox");
  const v = {frame,blobs:new Map(),bytes:0,abort:new AbortController(),width:0,probes:0,
             key,ticket:view.ticket,failed:new Map(),browserImages:new Map(),dirtyPictures:new Set(),busy:false};
  currentView = v;
  frame.onload = () => {
    if (v !== currentView || !frame.contentDocument?.body) return;
    frame.contentDocument.addEventListener("load",e => {
      if (v!==currentView || e.target.localName!=="img") return;
      pictureReady(e.target);
      dirtyPicture(v,e.target);
      fitLetter(v);
    },true);
    sizeArtwork(frame.contentDocument);
    if (view.remote?.length) {
      bindPictures(v);
      // All small image sets fit in the first wave. Start them before
      // measuring the message and building the translation surface.
      if (!v.started && view.remote.length<=pictureWorkers) {
        v.started=true;
        loadPictures(v,view.remote);
      }
    }
    fitNow(v);
    v.readerReady=buildReader(v,frame.contentDocument,view.html).catch(()=>{
      v.styles?.remove();
      v.generated?.remove();
      // Unusual/oversized layouts keep the original isolated reader.
    }).finally(()=>{
      v.sourceWatch?.disconnect();
      if (v!==currentView) return;
      // A translator can change line lengths long after the initial fit.
      // Observe content, never our own style or zoom adjustments.
      v.textWatch=new MutationObserver(()=>fitLetter(v));
      v.textWatch.observe(v.surface || frame.contentDocument.body,
        {subtree:true,childList:true,characterData:true});
    });
    if (!v.started && view.remote?.length) {
      v.started=true;
      loadPictures(v,view.remote);
    }
  };
  v.observer = new ResizeObserver(entries => {
    const width = entries[0].contentRect.width;
    if (width !== v.width) {v.width=width; fitLetter(v);}
  });
  $("body").hidden = true;
  $("richArea").hidden = $("switchView").hidden = false;
  $("switchView").textContent = tr("Show Plain Text");
  for (const pic of view.images || []) addPicture(v,pic);
  frame.srcdoc = resolvePictures(v,view.html);
  $("richArea").replaceChildren(frame);
  v.observer.observe($("richArea"));
  fitLetter(v);
}
const canRetryImage = reason => ["network","timeout","http","format","dns","tunnel","redirect","proxy"].includes(reason);
const imageReasons = translatedLabels({
  network:"Can’t reach the image server. Check your connection or system proxy",
  timeout:"Image server timed out",
  http:"No image returned by the server",
  format:"Unsupported or damaged image",
  size:"Image too large",
  dns:"No public address was found for this image. Check DNS or system proxy settings",
  tunnel:"The image address has no matching TUN route. Check the virtual adapter or system proxy",
  redirect:"Too many redirects from the image server",
  proxy:"Check the system proxy address",
  blocked:"Connection blocked to a restricted address",
  missing:"Reopen the message"
});
// A mobile-only or dark-mode alternative can be large. Wait until it
// applies, unless the same asset is used elsewhere in the visible design.
function pictureApplies(v,id) {
  if (!v.pictureMedia?.size) return true;
  const nodes=v.nodes.get(id);
  if (!nodes?.size) return true;
  for (const node of nodes) if (v.pictureMedia.get(node)?.matches!==false) return true;
  return false;
}
function resumePictures(v) {
  if (v!==currentView || v.busy) return;
  const ready=[...v.deferredPictures].filter(id=>pictureApplies(v,id));
  if (ready.length) loadPictures(v,ready);
  else showPictureStatus(v);
}
// A failed candidate is not a missing picture if every use has a decoded
// alternative. Keep failures for other uses (including CSS) and later resizes.
function missingPictures(v) {
  return [...v.failed.keys()].filter(id=>{
    if (!pictureApplies(v,id)) return false;
    const nodes=v.nodes?.get(id);
    if (!nodes?.size || v.backgroundKeys.has(id)) return true;
    for (const node of nodes) {
      if (v.pictureMedia?.get(node)?.matches===false) continue;
      const img=pictureElement(node);
      if (img.localName!=="img" || (!v.browserImages.has(img) &&
          (!img.naturalWidth || !img.currentSrc || img.currentSrc.startsWith(pendingPixel)))) return true;
    }
    return false;
  });
}
function showPictureStatus(v) {
  if (v !== currentView) return;
  const missing=missingPictures(v);
  const reasons = [...new Set(missing.map(key=>v.failed.get(key)))];
  const button = $("pictureStatus");
  button.hidden = $("richArea").hidden || !missing.length;
  if (button.hidden && $("picturePanel").matches(":popover-open")) $("picturePanel").hidePopover();
  $("retryPictures").hidden = v.busy || !reasons.some(canRetryImage);
  $("pictureInfo").textContent = v.busy ? tr("Loading images…") :
    missing.length ? (missing.length===1 && uiLocale==="en"?"1 image unavailable · ":missing.length+tr(" images unavailable · "))+
      reasons.map(r => imageReasons[r]).join(uiLocale==="en"?", ":"，") : "";
  button.title = $("pictureInfo").textContent;
  button.setAttribute("aria-label",button.title+tr(". Show details"));
}
$("picturePanel").addEventListener("beforetoggle", e => {
  if (e.newState !== "open") return;
  const rect = $("pictureStatus").getBoundingClientRect();
  $("picturePanel").style.top = Math.max(8, Math.min(innerHeight-190,rect.bottom+6))+"px";
  $("picturePanel").style.right = Math.max(12, Math.min(innerWidth-356,innerWidth-rect.right))+"px";
});
// Prefer visible pictures and nearby backgrounds as the reader scrolls.
// Continue through all remaining images, including stylesheet references.
function nextPicture(v,queue) {
  if (queue.length===1) return queue.pop();
  const box=$("reader").getBoundingClientRect();
  const origin=v.frame.getBoundingClientRect().top;
  let best=0, score=Infinity;
  for (let i=0;i<queue.length;i++) {
    for (const node of v.nodes.get(queue[i])||[]) {
      let parent=node, rect=node.getBoundingClientRect();
      // A pending image may be hidden until its real size is known.
      // Score its containing row rather than treating every logo as offscreen.
      while (!rect.width && !rect.height && parent.parentElement && parent.localName!=="style") {
        parent=parent.parentElement;
        rect=parent.getBoundingClientRect();
      }
      let distance=Math.max(0,box.top-origin-rect.bottom,origin+rect.top-box.bottom);
      if (node.localName==="style") distance=1;
      else if (!rect.width && !rect.height) distance=1e7;
      if (distance<score) {score=distance;best=i;}
    }
    if (score===0) break;
  }
  return queue.splice(best,1)[0];
}
const pictureWorkers=5;
async function loadPictures(v,keys) {
  if (v.busy || v !== currentView) return;
  v.busy = true;
  const queue=[];
  for (const id of keys) {
    if (!pictureApplies(v,id)) {
      v.deferredPictures.add(id);
      continue;
    }
    v.deferredPictures.delete(id);
    queue.push(id);
  }
  showPictureStatus(v);
  // Both transports return independent images as soon as they arrive.
  async function worker() {
    while (queue.length && v === currentView) {
      const id=keys.length<=pictureWorkers ? queue.shift() : nextPicture(v,queue);
      try {
        if (v.bytes>=pictureLimit) {
          v.failed.set(id,"size");
          continue;
        }
        const r=await api("pictures",{...v.key,ticket:v.ticket,keys:[id]},v.abort.signal);
        if (v!==currentView) return;
        const pic=r.images?.find(p=>p.key===id);
        if (!pic) {
          const problem=r.failures?.find(f=>f.key===id);
          if (await browserArtwork(v,id,problem)) continue;
          v.failed.set(id,problem?.reason || (r.error==="missing" ? "missing" : "network"));
          continue;
        }
        const before=v.bytes;
        const reason=addPicture(v,pic);
        if (reason) {v.failed.set(id,reason);continue;}
        const size=v.bytes-before;
        const img=new Image();
        img.src=v.blobs.get(id);
        try {
          await img.decode();
          v.failed.delete(id);
        } catch {
          URL.revokeObjectURL(v.blobs.get(id));
          v.blobs.delete(id);
          v.bytes-=size;
          v.failed.set(id,"format");
        }
      } catch {
        if (!v.blobs.has(id)) v.failed.set(id,"network");
      } finally {
        // Also release reserved boxes when transport or size checks fail.
        updatePictures(v,v.bindings.get(id));
      }
    }
  }
  await Promise.all(Array.from({length:Math.min(pictureWorkers,queue.length)},worker));
  v.busy = false;
  if (v===currentView) fitLetter(v);
  // A resize or a theme change can happen while this batch is running.
  resumePictures(v);
}
$("retryPictures").onclick = () => {
  const v = currentView;
  if (v && !v.busy) {
    const keys = missingPictures(v).filter(key => canRetryImage(v.failed.get(key)));
    if (keys.length) loadPictures(v,keys);
  }
};
$("switchView").onclick = () => {
  if (!currentView) return;
  $("richArea").hidden = !$("richArea").hidden;
  if ($("richArea").hidden && !$("body").firstChild) showPlain(active.body || tr("No plain text"));
  $("body").hidden = !$("richArea").hidden;
  $("switchView").textContent = $("richArea").hidden ? tr("Show Original") : tr("Show Plain Text");
  showPictureStatus(currentView);
  if (!$("richArea").hidden) fitLetter(currentView);
};

// A read receipt belongs to a message on this page, not to the reader
// selection. A later explicit flag change supersedes any older receipt.
const seenEdits = new Map();
let flagClock = 0, selectedUID = 0;
function markRow(m,unread,waiting=false) {
  if (m.unread!==unread) adjustUnread(folder,unread?1:-1);
  const edit = {unread,waiting,stamp:++flagClock};
  seenEdits.set(m.uid,edit);
  m.unread = unread;
  const row = $("list").querySelector('[data-uid="'+m.uid+'"]');
  if (row) {
    row.mail.unread = unread;
    updateRow(row);
  }
  if (active?.m.uid===m.uid) {
    active.m.unread = unread;
    updateActions(active.m);
  }
  return edit;
}
async function confirmSeen(m,receipt,edit) {
  let ok = false;
  try {ok = (await api("receipt",{email,receipt})).seen;} catch {}
  if (seenEdits.get(m.uid)!==edit) return;
  markRow(m,!ok);
  if (!ok && selectedUID===m.uid) toast(messages.unseen);
}

// The previous request may already have committed a Seen receipt. Let it
// finish independently. The host also rejects out-of-order selections.
let lastPick=0;
function updateActions(m) {
  $("flag").querySelector("span").textContent = m.starred ? tr("Unflag") : tr("Flag");
  $("seen").querySelector("span").textContent = m.unread ? tr("Mark Message as Read") : tr("Mark Message as Unread");
}
// Linkify readable HTTP(S) URLs without interpreting a single byte as
// markup. Keep punctuation, quotation marks and the original text intact.
function plainLinks(node,budget) {
  if (!budget) return budget;
  const text=node.textContent;
  if (!text.includes("://")) return budget;
  let last=0;
  const content=document.createDocumentFragment();
  for (const m of text.matchAll(/\bhttps?:\/\/[^\s<>"'“”‘’「」『』【】（），。！？；、]+/giu)) {
    if (m[0].length>8192 || /[\\\p{Cc}\p{Cf}]/u.test(m[0])) continue;
    let label=m[0].replace(/[.!?,;:]+$/,"");
    if (label.endsWith(")") && label.split(")").length>label.split("(").length) label=label.slice(0,-1);
    if (label.endsWith("]") && !label.includes("[")) label=label.slice(0,-1);
    let url;
    try { url=new URL(label); } catch { continue; }
    if (!url.hostname || url.username || url.password) continue;
    const link=element("a",label);
    link.href=url.href;
    link.target="_blank";
    link.rel="noopener noreferrer nofollow";
    link.dir="ltr";
    link.translate=false;
    content.append(text.slice(last,m.index),link);
    last=m.index+label.length;
    if (--budget===0) break;
  }
  if (last) {
    content.append(text.slice(last));
    node.replaceChildren(content);
  }
  return budget;
}
// Thousands of plain-text lines can take longer to lay out than to
// retrieve. Put every character in the DOM immediately, keep the first
// lines visible and let Edge lay out distant paragraphs as needed. Finish
// in small groups while idle so readers using innerText see the full body.
function showPlain(text) {
  const body=$("body");
  let linkBudget=128;
  const lines=text.length>=16384 && globalThis.requestIdleCallback && CSS.supports("contain-intrinsic-block-size","auto 1lh") ? text.split("\n") : null;
  if (!lines || lines.length<=320) {
    body.textContent=text;
    if (text.includes("://")) plainLinks(body,linkBudget);
    return;
  }
  const size=Math.max(160,Math.ceil(lines.length/64));
  const parts=document.createDocumentFragment();
  for (let from=0;from<lines.length;from+=size) {
    const end=Math.min(from+size,lines.length);
    const chunk=lines.slice(from,end).join("\n")+(end<lines.length?"\n":"");
    if (!chunk) break;
    const span=element("span",chunk,"textSlice");
    if (chunk.includes("://")) linkBudget=plainLinks(span,linkBudget);
    if (from) {
      span.style.contentVisibility="auto";
      span.style.containIntrinsicBlockSize="auto "+(end-from-Number(chunk.endsWith("\n") && end===lines.length))+"lh";
    }
    parts.append(span);
  }
  body.replaceChildren(parts);
  const first=body.firstElementChild;
  let next=first.nextElementSibling;
  function finish() {
    if (!first.isConnected) return;
    for (let i=0;next && i<4;i++) {
      next.style.contentVisibility="";
      next=next.nextElementSibling;
    }
    if (next) requestAnimationFrame(()=>requestIdleCallback(finish,{timeout:160}));
  }
  setTimeout(()=>{if (first.isConnected) requestIdleCallback(finish,{timeout:160});},260);
}
function showRecipients(m,d) {
  const box=$("recipients");
  box.replaceChildren();
  const showHidden=["sent","drafts"].includes(role());
  const reply=d.reply && d.reply.toLowerCase()!==m.from?.toLowerCase() && d.reply;
  for (const [title,list] of [[tr("To"),d.to],[tr("Cc"),d.cc],[tr("Bcc"),showHidden && d.bcc],[tr("Reply-To"),reply]]) {
    if (!list) continue;
    const line=element("div","");
    const names=list.split(/,\s*/);
    line.append(element("span",title+(uiLocale==="en"?": ":"：")),element("bdi",names[0]));
    if (names.length>1) {
      const more=element("button",tr("and ")+(names.length-1)+tr(" more"),"addresses");
      more.type="button";
      more.setAttribute("aria-expanded","false");
      const separator=uiLocale==="en"?", ":"、";
      const rest=element("bdi",separator+names.slice(1).join(separator));
      rest.hidden=true;
      more.onclick=()=>{
        rest.hidden=!rest.hidden;
        more.setAttribute("aria-expanded",String(!rest.hidden));
        more.textContent=rest.hidden?tr("and ")+(names.length-1)+tr(" more"):tr("Show Less");
      };
      line.append(rest,more);
    }
    box.append(line);
  }
}
async function read(m, button) {
  if (active?.m.uid===m.uid && active.key.folder===folder && active.key.validity===validity &&
      !m.unread && !reconnect && !failedRead && !active.clipped) {
    $("inbox").classList.add("reading");
    $("reader").scrollTop=0;
    return;
  }
  const pick = ++selection, listRevision = revision, stamp = flagClock;
  selectedUID = m.uid;
  failedRead = null;
  active = null;
  // Coalesce same-turn selections before sending a read. Start the request
  // before tearing down a long previous message or forcing another layout.
  await Promise.resolve();
  if (pick!==selection || revision!==listRevision) return;
  const key = {email,folder,uid:m.uid,validity};
  lastPick=Math.max(lastPick+1,Math.floor((performance.timeOrigin+performance.now())*1000));
  const pendingBody=api("read",{...key,pick:lastPick});
  // Reset a visible pane before changing the DOM to avoid laying out the
  // empty intermediate state. A collapsed mobile pane must be shown first.
  const readerVisible=$("reader").getClientRects().length>0;
  if (readerVisible) $("reader").scrollTop=0;
  resetHeaders();
  resetView();
  document.querySelector(".message.active")?.classList.remove("active");
  button.classList.add("active");
  $("inbox").classList.add("reading");
  $("empty").hidden = true;
  document.querySelector("article").hidden = false;
  $("subject").textContent = m.subject || tr("(No Subject)");
  $("name").textContent = m.name || m.from || tr("Unknown Sender");
  const initials=(m.name || m.from || "").trim().split(/\s+/u);
  $("initial").textContent=(initials[0].match(/[\p{L}\p{N}]/u)?.[0] || "?").toUpperCase()+
    (initials.length>1 && /^[a-z]/i.test(initials[0]) ? (initials.at(-1).match(/^[a-z]/i)?.[0] || "").toUpperCase() : "");
  $("from").textContent = m.name ? m.from : "";
  $("time").textContent = dateOf(m,true);
  $("body").textContent = "";
  const loading = setTimeout(() => {
    if (pick === selection && !active) $("body").textContent = tr("Loading message…");
  },180);
  $("clip").hidden = true;
  $("downloads").replaceChildren();
  $("recipients").textContent = "";
  for (const id of ["reply","replyAll","edit","forward","more","move","trash"]) $(id).hidden = true;
  if (!readerVisible) $("reader").scrollTop=0;
  try {
    const r = await pendingBody;
    clearTimeout(loading);
    if (!r || revision !== listRevision) return;
    if ((r.seen || r.receipt) && (seenEdits.get(m.uid)?.stamp || 0)<=stamp) {
      const edit = markRow(m,false,!!r.receipt);
      if (r.receipt) confirmSeen(m,r.receipt,edit);
    }
    if (pick !== selection) return;
    if (r.error === "changed") return start();
    if (r.error) {
      if (r.error==="network") retryRead(pick,m,button);
      else $("body").textContent = describe(r.error);
      return;
    }
    if (!reconnect) retryStep = 0;
    const d = r.mail || {};
    if (role()==="sent") rememberAddresses(d.to,d.cc);
    // Backfill for servers that omitted BODYSTRUCTURE in the list.
    if (d.files?.length && !m.attachment) {
      m.attachment=true;
      const row=$("list").querySelector('[data-uid="'+m.uid+'"]');
      if (row) {
        row.mail.attachment=true;
        updateRow(row);
        button=row;
      }
    }
    active = {m,key,d,body:r.body || "",clipped:r.clipped};
    $("clip").hidden = !r.clipped;
    // Keep the plain part for quoting. Avoid splitting thousands of lines
    // into hidden nodes unless the reader actually switches to plain text.
    if (r.view?.html) {
      $("body").textContent="";
      showRich(r.view,key);
    } else showPlain(active.body || tr("No plain text"));
    if (r.warning === "unseen") toast(messages.unseen);
    showRecipients(m,d);
    const row=$("list").querySelector('[data-uid="'+m.uid+'"]');
    if (row && !row.mail.preview && active.body) {
      setPreview(row,Array.from(active.body.slice(0,1024).replace(/[\p{Cf}]/gu,"").replace(/\s+/g," ").trim()).slice(0,96).join(""));
    }
    for (const f of d.files || []) {
      const size=f.size ? formatBytes(f.size) : f.approx ? tr("About ")+formatBytes(f.approx) : "";
      const label="↓ "+f.name+(size?"　"+size:"");
      const b = element("button",label);
      b.title = tr("Download ") + f.name;
      b.original=label;
      b.transferID=transferID(key,f.part);
      b.onclick=()=>downloadFile(key,f);
      syncDownloadButton(b);
      $("downloads").append(b);
    }
    const draft = role() === "drafts";
    $("edit").hidden = !draft || !!r.clipped;
    const targets = replyTargets(active);
    $("reply").hidden = draft || !targets.reply;
    $("replyAll").hidden = draft || !targets.reply;
    $("forward").hidden = !!r.clipped;
    updateActions(m);
    showCommands();
    clearTimeout(hintTimer);
    hintTimer=setTimeout(()=>{
      if (pick===selection && button.isConnected) nearby(button);
    },85);
  } catch {
    clearTimeout(loading);
    if (pick===selection) retryRead(pick,m,button);
  }
}
function positionMenu(menu,anchor,right) {
  if (!anchor) return menu.hidePopover();
  const pos=anchor.getBoundingClientRect();
  const left=right?pos.right-menu.offsetWidth:pos.left;
  menu.style.left=Math.max(7,Math.min(innerWidth-menu.offsetWidth-7,left))+"px";
  menu.style.top=Math.max(7,Math.min(innerHeight-menu.offsetHeight-7,pos.bottom+4))+"px";
}
function bindMenu(id,anchor) {
  const menu=$(id);
  menu.addEventListener("toggle",e=>{
    if (e.newState==="open") positionMenu(menu,$(anchor),anchor==="more"||anchor==="batchMore");
  });
  menu.onclick=()=>menu.hidePopover();
}
bindMenu("actions","more");
bindMenu("folderMenu","folderBtn");
bindMenu("customMenu","editFolder");
bindMenu("batchMenu","batchMore");

let preferArchive=false;
function canMoveTo(key) {
  return !!(allowMove && special(key) && special(key)!==folder);
}
function quickCommands() {
  return !!(allowMove || allowStar || allowFlags || allowPurge);
}
function primaryArchive() {
  return preferArchive && canMoveTo("archive") && role()!=="trash";
}
function showCommands() {
  const trash=role()==="trash", restore=canMoveTo("inbox"), archive=primaryArchive();
  const canDelete=trash?allowPurge:canMoveTo("trash");
  $("archive").hidden=!canMoveTo("archive");
  $("menuDelete").hidden=!canDelete;
  $("menuDelete").querySelector("span").textContent=trash?tr("Delete Permanently…"):tr("Delete Message");
  $("trash").hidden=$("batchTrash").hidden=!archive && !canDelete;
  $("batchTrash").textContent=archive?tr("Archive"):trash?tr("Delete Permanently"):tr("Trash");
  $("trash").title=archive?tr("Archive Message"):trash?tr("Delete Permanently…"):tr("Delete Message");
  $("trash").setAttribute("aria-label",$("trash").title);
  $("trash").replaceChildren(symbol(archive?"box":"bin"));
  $("restore").hidden=$("batchRestore").hidden=!restore;
  $("restore").querySelector("span").textContent=$("batchRestore").textContent=role()==="junk"?tr("Not Junk"):tr("Move Message to Inbox");
  $("junk").hidden=$("batchJunk").hidden=!canMoveTo("junk");
  $("move").hidden=$("menuMove").hidden=$("batchMove").hidden=!allowMove || folders.length<2;
  $("seen").hidden=$("batchRead").hidden=$("batchUnread").hidden=!allowFlags;
  $("flag").hidden=$("batchStar").hidden=$("batchUnstar").hidden=!allowStar;
  $("batchMore").hidden=!$("batchMenu").querySelector("button:not([hidden])");
  for (const id of ["Reply","ReplyAll","Forward"]) $("menu"+id).hidden=$(id[0].toLowerCase()+id.slice(1)).hidden;
  $("downloadMail").hidden=!!active?.clipped;
  syncDownloadButtons();
  $("more").hidden=!active;
}
$("archiveOption").onclick=()=>{
  preferArchive=!preferArchive;
  $("archiveOption").setAttribute("aria-checked",String(preferArchive));
  if (active || selecting) showCommands();
};
function listCommands(r,unstableCounts=false) {
  if (r.unseen) {
    unreadCounts.clear();
    for (const f of folders) {
      const count=r.unseen[f.name];
      if (unstableCounts && f.name===folder) continue;
      if (Number.isInteger(count) && count>=0) unreadCounts.set(f.name,count);
    }
    for (const b of folderButtons.values()) badge(b);
  }
  $("list").classList.toggle("withPreviews",["inbox","sent","archive"].includes(role()) && !filter && !search && !fields.since && !fields.through);
  allowFlags=!!r.flags;
  allowStar=!!r.star;
  allowMove=!!r.move;
  allowPurge=!!r.purge && role()==="trash";
  separator=r.separator||"";
  $("archiveOption").hidden=!allowMove || !special("archive");
  $("emptyTrash").hidden=!allowPurge;
  $("readFolder").hidden=!allowFlags;
  $("folderBtn").hidden=!$("folderMenu").querySelector("button:not([hidden])");
  $("renameFolder").hidden=$("deleteFolder").hidden=role()!=="";
  if (active || selecting) showCommands();
}
const listRows=()=>[...$("list").querySelectorAll(".message")];
const batchItems=()=>listRows().filter(row=>checked.has(row.mail.uid)).map(row=>row.mail);
let rangeAnchor=0, rangeBase;
function syncBatch() {
  const rows=listRows();
  const available=new Set(rows.map(b=>b.mail.uid));
  for (const id of checked) if (!available.has(id)) checked.delete(id);
  $("selectBtn").disabled=!rows.length || !(allowMove||allowFlags||allowStar||allowPurge);
  if (!selecting) return;
  if (!rows.length) return selectMode(false);
  for (const row of rows) row.querySelector(".pickRow").checked=checked.has(row.mail.uid);
  $("allRows").checked=checked.size===rows.length;
  $("allRows").indeterminate=checked.size>0 && checked.size<rows.length;
  $("batchCount").textContent=checked.size?(uiLocale==="en"?checked.size+" selected":tr("Selected · ")+checked.size+tr(" selected")):tr("Select Page");
  for (const id of ["batchMore","batchMove","batchTrash"]) $(id).disabled=!checked.size || changing;
}
function selectMode(on) {
  if (!on && selecting) {
    const focus=document.activeElement;
    if (focus?.matches(".pickRow")) focus.closest(".message")?.querySelector(".openRow")?.focus({preventScroll:true});
    for (const box of $("list").querySelectorAll(".pickRow:checked")) box.checked=false;
    $("allRows").checked=$("allRows").indeterminate=false;
  }
  selecting=on;
  rangeAnchor=0;
  rangeBase=null;
  checked.clear();
  $("list").classList.toggle("selecting",on);
  $("selectBtn").setAttribute("aria-pressed",String(on));
  $("selectBtn").title=on?tr("Deselect All"):tr("Select Messages");
  $("batch").hidden=!on;
  if (on) showCommands();
  syncBatch();
}
function toggleRow(m,on) {
  rangeAnchor=m.uid;
  rangeBase=null;
  if (on) checked.add(m.uid);
  else checked.delete(m.uid);
  syncBatch();
}
$("selectBtn").onclick=()=>selectMode(!selecting);
$("allRows").onchange=()=>{
  rangeAnchor=0;
  rangeBase=null;
  checked.clear();
  if ($("allRows").checked) for (const b of listRows()) checked.add(b.mail.uid);
  syncBatch();
};
// Extend and shrink a selection by UID. Never open (or mark Seen) the
// intervening messages. Keep disjoint Ctrl selections outside the range.
function selectThrough(target,from) {
  const rows=listRows(), end=rows.indexOf(target);
  const anchor=rangeAnchor || from?.mail.uid || selectedUID;
  const start=rows.findIndex(row=>row.mail.uid===anchor);
  if (start<0 || end<0) return false;
  if (!selecting) selectMode(true);
  if (!rangeBase) rangeBase=new Set(checked);
  rangeAnchor=anchor;
  checked.clear();
  for (const uid of rangeBase) checked.add(uid);
  for (const row of rows.slice(Math.min(start,end),Math.max(start,end)+1)) checked.add(row.mail.uid);
  syncBatch();
  return true;
}
function addRowCheckbox(button,m,title) {
  const box=element("input","","pickRow");
  box.type="checkbox";
  box.setAttribute("aria-label",tr("Select ")+title);
  box.checked=checked.has(m.uid);
  box.onclick=e=>{
    e.stopPropagation();
    // The native input toggles before click. A cancelled click would
    // restore its previous state after syncBatch had painted the range.
    if (!e.shiftKey || !selectThrough(button)) toggleRow(m,box.checked);
  };
  button.append(box);
}
function addRowMenu(button,m) {
  const quick=element("button","","quick");
  quick.append(symbol("more"));
  quick.title=tr("Quick Actions");
  quick.setAttribute("aria-label",quick.title);
  quick.setAttribute("aria-haspopup","menu");
  const menu=$("quickMenu");
  quick.onclick=e=>{
    e.stopPropagation();
    clearTimeout(hintTimer);
    menu.replaceChildren();
    const add=(label,fn,danger=false)=>{
      const b=element("button",label,danger?"danger":"");
      b.onclick=()=>{if (button.isConnected && !selecting) fn();};
      menu.append(b);
    };
    if (allowStar) add(m.starred?tr("Unflag"):tr("Flag"),()=>change(m.starred?"unstar":"star",undefined,[m]));
    if (allowFlags) add(m.unread?tr("Mark as Read"):tr("Mark as Unread"),()=>change(m.unread?"read":"unread",undefined,[m]));
    if (allowMove && folders.length>1) add(tr("Move Message…"),()=>moveItems([m]));
    if (canMoveTo("archive")) add(tr("Archive Message"),()=>change("move",special("archive"),[m]));
    if (canMoveTo("inbox")) add(role()==="junk"?tr("Not Junk"):tr("Move to Inbox"),()=>change("move",special("inbox"),[m]));
    if (canMoveTo("junk")) add(tr("Move Message to Junk"),()=>change("move",special("junk"),[m]));
    if (canMoveTo("trash") || allowPurge) add(allowPurge?tr("Delete Permanently…"):tr("Delete Message"),()=>deleteItems([m]),true);
    if (!menu.childElementCount) return;
    menu.showPopover();
    positionMenu(menu,quick,true);
  };
  button.append(quick);
}
$("quickMenu").onclick=()=>$("quickMenu").hidePopover();
function confirmAction(title,info,label,fn,danger=true) {
  const version=revision;
  $("actionTitle").textContent=title;
  $("actionInfo").textContent=info;
  $("actionOK").textContent=label;
  $("actionOK").className=danger?"danger":"primary";
  $("actionOK").onclick=()=>{
    $("confirmAction").close();
    if (version===revision) fn();
  };
  $("confirmAction").showModal();
}
$("actionCancel").onclick=()=>$("confirmAction").close();
function removeMoved(uid) {
  seenEdits.delete(uid);
  if (uid===selectedUID) {
    selection++;
    active = failedRead = null;
    selectedUID = 0;
    resetView();
    resetHeaders();
    $("inbox").classList.remove("reading");
    document.querySelector("article").hidden = true;
    $("empty").hidden = false;
    $("downloads").replaceChildren();
    $("body").textContent = "";
  }
  const row = $("list").querySelector('[data-uid="'+uid+'"]');
  if (!row) { refreshQueued = true; return; }
  row.remove();
  pageTotal=Math.max(0,pageTotal-1);
}
function afterMove() {
  const n=listRows().length;
  pageCounts(pageTotal,n);
  if (!n && offset>=pageTotal && offset) {
    offset = Math.max(0,offset-30);
    load();
  } else if (pageTotal>offset+n) refreshQueued=true;
  else if (!n) notice(filter || search || fields.since || fields.through ? tr("No matching messages") : tr("No messages"));
}
async function change(action,destination,items=active?[active.m]:[]) {
  if (!items.length || changing || !validity || (action==="move" && !destination)) return;
  const version=revision;
  const [uid,...uids]=items.map(m=>m.uid);
  changing=true;
  $("more").disabled=true;
  syncBatch();
  try {
    const r=await api("change",{email,folder,validity,uid,uids,change:action,destination});
    if (version!==revision) return;
    if (r.error==="changed") return start();
    if (r.error) return toast(describe(r.error));
    mutation++;
    if (action==="move" || action==="purge") {
      const n=items.filter(m=>m.unread).length;
      adjustUnread(folder,-n);
      if (action==="move") adjustUnread(destination,n);
      for (const m of items) removeMoved(m.uid);
      afterMove();
      const f=folders.find(f=>f.name===destination);
      toast(action==="purge"?tr("Permanently deleted · ")+messageCount(items.length):tr("Moved to “")+(folderName[f?.role]||destination)+"”",2600);
    } else {
      for (const m of items) {
        if (action==="star" || action==="unstar") m.starred=action==="star";
        else markRow(m,action==="unread");
        const previous=$("list").querySelector('[data-uid="'+m.uid+'"]');
        if (previous) {
          previous.mail.starred=m.starred;
          updateRow(previous);
        }
        if (active?.m.uid===m.uid) {
          active.m.starred=m.starred;
          updateActions(active.m);
        }
        if (((filter==="starred" || filter.endsWith("Starred")) && !m.starred) ||
            (filter.startsWith("unread") && !m.unread) || (filter.startsWith("read") && m.unread)) refreshQueued=true;
      }
    }
    if (selecting) selectMode(false);
  } catch {toast(messages.action);}
  finally {changing=false; $("more").disabled=false; syncBatch(); flushRefresh();}
}
function deleteItems(items) {
  if (role()!=="trash") return change("move",special("trash"),items);
  if (allowPurge) confirmAction(tr("Permanently delete ")+messageCount(items.length)+(uiLocale==="en"?"?":"？"),tr("These messages will be permanently removed from iCloud Trash. This can’t be undone."),tr("Delete Permanently"),()=>change("purge",undefined,items));
}
function moveItems(items) {
  const version=revision;
  $("dest").replaceChildren(...folders.filter(f=>f.name!==folder).map(folderOption));
  $("doMove").onclick=()=>{
    $("choose").close();
    if (revision===version) change("move",$("dest").value,items);
  };
  $("choose").showModal();
}
$("cancelMove").onclick=()=>$("choose").close();
$("seen").onclick=()=>change(active.m.unread?"read":"unread");
$("flag").onclick=()=>change(active.m.starred?"unstar":"star");
for (const action of ["Read","Unread","Star","Unstar"]) {
  $("batch"+action).onclick=()=>change(action.toLowerCase(),undefined,batchItems());
}
for (const [id,key] of [["archive","archive"],["restore","inbox"],["junk","junk"]]) {
  $(id).onclick=()=>change("move",special(key));
  if (id!=="archive") $("batch"+id[0].toUpperCase()+id.slice(1)).onclick=()=>change("move",special(key),batchItems());
}
function primaryAction(items) {
  if (primaryArchive()) return change("move",special("archive"),items);
  deleteItems(items);
}
$("trash").onclick=()=>primaryAction([active.m]);
$("batchTrash").onclick=()=>primaryAction(batchItems());
$("menuDelete").onclick=()=>deleteItems([active.m]);
for (const name of ["Reply","ReplyAll","Forward","Move"]) {
  $("menu"+name).onclick=()=>$(name[0].toLowerCase()+name.slice(1)).click();
}
$("move").onclick=()=>moveItems([active.m]);
$("batchMove").onclick=()=>moveItems(batchItems());
function resetHeaders() {
  $("allHeaders").hidden=true;
  $("allHeaders").textContent="";
  $("headers").disabled=false;
  $("headers").querySelector("span").textContent=tr("Show All Headers");
}
$("headers").onclick=async()=>{
  if (!$("allHeaders").hidden) return resetHeaders();
  const pick=selection;
  $("headers").disabled=true;
  try {
    const r=await api("headers",active.key);
    if (pick!==selection) return;
    if (r.error) return toast(describe(r.error));
    $("allHeaders").textContent=r.body+(r.clipped?tr("\n(Headers truncated)"):"");
    $("allHeaders").hidden=false;
    $("headers").querySelector("span").textContent=tr("Show Default Headers");
  } catch {toast(messages.network);}
  finally {if (pick===selection) $("headers").disabled=false;}
};
$("print").onclick=()=>window.print();
$("downloadMail").onclick=()=>{
  if (active) downloadFile(active.key,{name:"MAIL-"+active.key.uid+".eml",part:0});
};

async function manageFolder(action,destination,ticket) {
  if (changing || !validity) return;
  const version=revision;
  changing=true;
  try {
    const r=await api("folder",{email,folder,validity,change:action,destination,ticket});
    if (version!==revision) return;
    if (r.error) return toast(describe(r.error));
    if (action==="preview") {
      if (!r.total) return toast(tr("Trash is empty."));
      return confirmAction(tr("Empty Trash?"),tr("This will permanently delete ")+messageCount(r.total)+tr(" from Trash. This can’t be undone."),tr("Delete Permanently"),()=>manageFolder("empty",undefined,r.next));
    }
    mutation++;
    if (action==="readAll") setUnread(folder,0);
    if (action==="empty" || action==="delete" || action==="rename") setUnread(folder);
    if (action==="rename" || action==="create") folder=destination;
    if (action==="delete") folder="INBOX";
    offset=0;
    resetSearch();
    await load();
  } catch {toast(messages.action);}
  finally {changing=false; flushRefresh();}
}
function folderForm(rename) {
  const version=revision;
  const i=separator?folder.lastIndexOf(separator):-1;
  const parent=i<0?"":folder.slice(0,i);
  $("folderTitle").textContent=rename?tr("Rename or Move Folder"):tr("New Folder");
  $("folderInput").setCustomValidity("");
  $("folderInput").oninput=()=>$("folderInput").setCustomValidity("");
  $("folderInput").value=rename?folder.slice(i<0?0:i+separator.length):"";
  $("parentFolder").hidden=!separator;
  $("parentFolder").replaceChildren(new Option(tr("Top Level"),""),...folders.filter(f=>!f.role && (!rename || (f.name!==folder && !f.name.startsWith(folder+separator)))).map(folderOption));
  $("parentFolder").value=rename?parent:"";
  $("folderForm").onsubmit=e=>{
    e.preventDefault();
    const name=$("folderInput").value.trim(), path=$("parentFolder").value;
    if (!name || /[*%]/.test(name) || (separator && name.includes(separator))) {
      $("folderInput").setCustomValidity(tr("Enter a name without *, %, or folder separators."));
      return $("folderInput").reportValidity();
    }
    const dest=(path?path+separator:"")+name;
    $("folderDialog").close();
    if (version===revision && (!rename || dest!==folder)) manageFolder(rename?"rename":"create",dest);
  };
  $("folderDialog").showModal();
  $("folderInput").select();
}
$("cancelFolder").onclick=()=>$("folderDialog").close();
$("createFolder").onclick=()=>folderForm(false);
$("renameFolder").onclick=()=>folderForm(true);
$("deleteFolder").onclick=()=>confirmAction(tr("Delete empty folder?"),tr("Delete “")+folder+tr("” from iCloud? The folder must contain no messages or subfolders."),tr("Delete"),()=>manageFolder("delete"));
$("emptyTrash").onclick=()=>manageFolder("preview");
$("readFolder").onclick=()=>confirmAction(tr("Mark all as read?"),tr("This marks every unread message in this folder as read, across all pages and filters."),tr("Mark All as Read"),()=>manageFolder("readAll"),false);

// The reader is replaced on every click. File transfers belong to the tab,
// identified independently of the currently displayed message or folder.
const transfers=new Map();
function downloading() {
  for (const job of transfers.values()) if (job.running) return true;
  return false;
}
// While an explicit transfer owns the bandwidth, avoid speculative bodies.
// Direct reads, page navigation and mailbox refreshes remain available.
function resumePreviews() {
  if (downloading() || $("inbox").hidden || !email) return;
  visibleHint();
  prepareMore();
  planNext();
}
function transferID(key,part) {
  return JSON.stringify([key.email,key.folder,key.validity,key.uid,part]);
}
function syncDownloadButton(b) {
  const job=transfers.get(b.transferID);
  if (b.disabled!==!!job?.running) b.disabled=!!job?.running;
  const label=b.disabled ? job.label : b.original;
  if (b.textContent!==label) b.textContent=label;
}
function syncDownloadButtons() {
  for (const b of $("downloads").children) syncDownloadButton(b);
  $("downloadMail").disabled=!!active && !!transfers.get(transferID(active.key,0))?.running;
}
function releaseFile(job) {
  clearTimeout(job.expiry);
  if (job.link) {
    URL.revokeObjectURL(job.link.href);
    job.link=null;
    job.action.hidden=true;
  }
}
function dismissTransfer(job,resume=true) {
  job.controller.abort();
  clearTimeout(job.slow);
  clearTimeout(job.timeout);
  releaseFile(job);
  job.row.remove();
  transfers.delete(job.id);
  $("transfers").hidden=!transfers.size;
  if (job.running && !downloading()) {
    $("mailLanguage").disabled=false;
    if (resume) resumePreviews();
  }
  syncDownloadButtons();
}
function trimTransfers() {
  const finished=[...transfers.values()].filter(t=>!t.running);
  for (const t of finished.slice(0,-3)) dismissTransfer(t);
}
function downloadFile(key,f) {
  const id=transferID(key,f.part), prior=transfers.get(id);
  if (prior?.running || key.email!==email) return;
  // A second click on the attachment is the same gesture as Save Again.
  // Reuse only the completed file for this mailbox generation and part.
  // Do not renew its lifetime or reuse an export of the whole message.
  if (prior?.link && key.validity && f.part>0 && prior.filename===f.name) {
    prior.link.click();
    return;
  }
  if (prior) dismissTransfer(prior);
  const row=element("div","","transfer");
  const body=element("div","","transferBody");
  const name=element("bdi",f.name,"transferName");
  name.title=f.name;
  const status=element("span",tr("Queued"),"transferStatus");
  // The progress element exposes the current value without announcing
  // a stream of byte counts. Announce only the final result.
  status.setAttribute("role","status");
  status.setAttribute("aria-live","off");
  const progress=element("progress","");
  progress.max=100;
  progress.setAttribute("aria-label",f.name);
  const action=element("button",tr("Cancel"));
  const close=element("button","×","dismiss");
  close.title=tr("Close");
  close.setAttribute("aria-label",tr("Close")+" · "+f.name);
  close.hidden=true;
  body.append(name,status,progress);
  row.append(symbol("download"),body,action,close);
  const job={id,row,action,filename:f.name,controller:new AbortController(),running:true,
    label:tr("Waiting to download ")+f.name};
  transfers.set(id,job);
  // Changing the interface language reloads the whole tab.
  $("mailLanguage").disabled=true;
  $("transfers").append(row);
  $("transfers").hidden=false;
  syncDownloadButtons();
  close.onclick=()=>dismissTransfer(job);
  action.onclick=()=>dismissTransfer(job);
  const current=()=>transfers.get(id)===job && key.email===email;
  const samples=[];
  let stamped=-Infinity, speed=0;
  function report(percent,bytes) {
    if (!current() || job.controller.signal.aborted) return;
    const now=performance.now();
    if (now-stamped<150 && percent<100 && progress.value) return;
    stamped=now;
    clearTimeout(job.slow);
    clearTimeout(job.timeout);
    const amount=formatBytes(bytes);
    const count=(percent ? percent+"% · " : "")+amount;
    job.slow=setTimeout(()=>{
      status.textContent=tr("Waiting for iCloud…")+" · "+count;
    },8000);
    job.timeout=setTimeout(()=>job.controller.abort(),60000);
    if (percent) progress.value=percent;
    else progress.removeAttribute("value");
    // Ranges can finish together. Measure decoded bytes over 16 seconds
    // (or since the request started), with at most one sample per second.
    if (!samples.length || now-samples.at(-1).time>=1000) {
      while (samples.length>1 && now-samples[1].time>=16000) samples.shift();
      const base=samples[0];
      if (base) speed=(bytes-base.bytes)*1000/(now-base.time);
      samples.push({time:now,bytes});
    }
    status.textContent=bytes ? count+(speed ? " · "+formatBytes(Math.round(speed))+"/s" : "") : tr("Connecting to iCloud…");
    job.label="↓ "+(percent ? percent+"%" : amount)+"　"+f.name;
    syncDownloadButtons();
  }
  fetchFile(key,f.part,report,null,job.controller.signal).then(file=>{
    if (!current() || job.controller.signal.aborted) return;
    // Edge owns the final save and its destination. Browser settings may
    // prompt or block it, so keep a direct user gesture available briefly.
    const link=document.createElement("a");
    link.href=URL.createObjectURL(file);
    link.download=file.name;
    job.link=link;
    job.expiry=setTimeout(()=>releaseFile(job),120000);
    name.textContent=name.title=file.name;
    status.setAttribute("aria-live","polite");
    status.textContent=tr("Sent to Edge · Ctrl+J → Show in folder");
    action.textContent=tr("Save Again");
    action.onclick=()=>job.link?.click();
    link.click();
  }).catch(err=>{
    if (!current()) return;
    row.classList.add("failed");
    status.setAttribute("aria-live","polite");
    status.textContent=job.controller.signal.aborted ? tr("No data for 60 seconds. Check your connection.") :
      Object.values(messages).includes(err.message) ? err.message : tr("Download interrupted. No file was saved.");
    action.textContent=tr("Retry");
    action.onclick=()=>downloadFile(key,f);
  }).finally(()=>{
    clearTimeout(job.slow);
    clearTimeout(job.timeout);
    if (!current()) return;
    job.running=false;
    $("mailLanguage").disabled=downloading();
    resumePreviews();
    progress.hidden=true;
    close.hidden=false;
    syncDownloadButtons();
    trimTransfers();
  });
}

function decode(str) {
  if (Uint8Array.fromBase64) return Uint8Array.fromBase64(str);
  const data = atob(str), bytes = new Uint8Array(data.length);
  for (let i=0; i<data.length; i++) bytes[i]=data.charCodeAt(i);
  return bytes;
}
// Keep one ordered IMAP decoder per window. A ticket only advances when
// the previous chunk reached this page. Never save a partial file.
let downloadQueue = Promise.resolve();
async function readFileStream(response,onProgress,signal) {
  const name=decodeURIComponent(response.headers.get("X-Mail-Name") || "");
  const estimate=Number(response.headers.get("X-Mail-Bytes"));
  if (!name || !Number.isSafeInteger(estimate) || estimate<0 || !response.body) throw Error(messages.attachment);
  const input=response.body.getReader(), chunks=[];
  let size=0;
  try {
    for (;;) {
      const {value,done}=await input.read();
      signal?.throwIfAborted();
      if (done) break;
      size+=value.byteLength;
      chunks.push(value);
      onProgress(estimate ? Math.min(99,Math.floor(size*100/estimate)) : 0,size);
    }
  } finally {input.releaseLock();}
  // EOF includes the server's tagged success. A failed or aborted response
  // must never create a File, even when the estimated size was reached.
  onProgress(100,size);
  return new File(chunks,name,{type:"application/octet-stream"});
}
function fetchFile(key,part,onProgress,stage = null,signal) {
  const run = async () => {
    signal?.throwIfAborted();
    if (!stage) onProgress(0,0);
    let offset = 0, ticket = "", name;
    const chunks = [];
    do {
      signal?.throwIfAborted();
      if (email !== key.email) throw new Error(messages.changed);
      const req = {...key,part,chunked:true,offset,ticket};
      const r = stage
        ? await api("stageAttachment",{...req,staged:stage.ticket,at:stage.offset})
        : await api("download",req,signal,onProgress);
      signal?.throwIfAborted();
      if (email !== key.email) throw new Error(messages.changed);
      if (r.complete instanceof File) return r.complete;
      if (r.error || !r.file) throw new Error(describe(r.error));
      const data = stage ? null : decode(r.file.data || "");
      const size = stage ? r.file.size || 0 : data.length;
      if ((ticket && (name!==r.file.name || (r.next && ticket!==r.next))) ||
          !Number.isSafeInteger(size) || size<0 || size>blockSize || (r.next && !size)) {
        throw new Error(messages.attachment);
      }
      name = r.file.name;
      offset += size;
      if (stage) {
        if ((size && !r.staged) || (stage.ticket && stage.ticket!==r.staged)) throw new Error(messages.attachment);
        stage.ticket = r.staged || "";
        stage.offset += size;
        if (encodedBytes(offset)>stage.remaining) throw new Error(messages.mailSize);
      } else chunks.push(new Blob([data]));
      ticket = r.next || "";
      onProgress(ticket ? Math.min(99,r.progress || 0) : 100,offset);
    } while (ticket);
    if (email !== key.email) throw new Error(messages.changed);
    if (stage) return {name,size:offset};
    return new File(chunks,name,{type:"application/octet-stream"});
  };
  const result = downloadQueue.then(run);
  downloadQueue = result.then(()=>{},()=>{});
  return result;
}
// The host returns validated bare addresses. Never copy hidden recipients
// into a reply, including replies from the Sent folder.
function replyTargets({m,d}) {
  const used = new Set([email.toLowerCase()]);
  const take = value => (value || "").split(",").map(s=>s.trim()).filter(s=>{
    const address = s.toLowerCase();
    if (!address || used.has(address)) return false;
    used.add(address);
    return true;
  });
  const sent = role()==="sent" || m.from?.toLowerCase()===email.toLowerCase();
  const reply = sent ? [] : take(d.reply || m.from);
  take(m.from);
  const to = take(d.to), cc = take(d.cc);
  if (sent) {
    if (!to.length && cc.length) to.push(cc.shift());
    return {reply:to[0],to:to.join(", "),cc:cc.join(", ")};
  }
  return {reply:reply.join(", "),to:reply.join(", "),cc:[...to,...cc].join(", ")};
}
// Use only explicit To/Cc addresses of successfully sent or opened Sent
// messages. Never learn from incoming mail, drafts or Bcc, never send
// keystrokes to a lookup service, and never choose an address implicitly.
const recentAddresses=new Map();
let addressSweep;
function sweepAddresses() {
  clearTimeout(addressSweep);
  const now=Date.now();
  for (const [key,entry] of recentAddresses) if (entry.until<=now) recentAddresses.delete(key);
  for (const entry of recentAddresses.values()) {
    addressSweep=setTimeout(()=>{hideAddresses();sweepAddresses();},Math.max(1,entry.until-now));
    break;
  }
}
function rememberAddresses(...fields) {
  for (const field of fields) {
    // Commas in quoted display names are not address delimiters.
    if (!field || /["<>()]/.test(field)) continue;
    for (const raw of (field||"").split(/[,;；，]/)) {
      const text=raw.trim();
      const key=text.toLowerCase();
      if (key===email.toLowerCase() || text.length>254 || !/^[a-z0-9_+.%'-]+@[a-z0-9-]+(?:\.[a-z0-9-]+)+$/i.test(text)) continue;
      recentAddresses.delete(key);
      recentAddresses.set(key,{text,until:Date.now()+300000});
      if (recentAddresses.size>50) recentAddresses.delete(recentAddresses.keys().next().value);
    }
  }
  sweepAddresses();
}
function hideAddresses() {
  const menu=$("addressOptions");
  menu.hidden=true;
  menu.replaceChildren();
  for (const id of ["to","cc","bcc"]) {
    $(id).setAttribute("aria-expanded","false");
    $(id).removeAttribute("aria-activedescendant");
  }
}
function suggestAddress(input) {
  hideAddresses();
  const value=input.value;
  const token=value.split(/[,;，；]/).at(-1).trimStart();
  const prefix=token.toLowerCase();
  if (sending || document.activeElement!==input || prefix.length<2 ||
      input.selectionStart!==value.length || /\s|[<>"]/.test(prefix)) return;
  const rest=value.slice(0,value.length-token.length);
  const used=new Set([rest,...[$("to"),$("cc"),$("bcc")].filter(e=>e!==input).map(e=>e.value)]
    .flatMap(s=>s.toLowerCase().split(/[,;，；]/).map(x=>x.trim())));
  const menu=$("addressOptions");
  for (const [key,{text,until}] of Array.from(recentAddresses).reverse()) {
    if (until<=Date.now() || !key.startsWith(prefix) || key===prefix || used.has(key) ||
        rest.length+text.length>input.maxLength) continue;
    const option=element("div",text);
    option.id="addressChoice"+menu.childElementCount;
    option.setAttribute("role","option");
    option.setAttribute("aria-selected","false");
    option.onmousedown=e=>e.preventDefault();
    option.onclick=()=>{
      if (sending || input.value!==value || !option.isConnected || until<=Date.now()) return hideAddresses();
      input.setRangeText(text,rest.length,value.length,"end");
      input.dispatchEvent(new Event("input",{bubbles:true}));
      hideAddresses();
    };
    menu.append(option);
    if (menu.childElementCount===4) break;
  }
  if (menu.childElementCount) {
    input.parentElement.append(menu);
    input.setAttribute("aria-expanded","true");
    menu.hidden=false;
  }
}
for (const id of ["to","cc","bcc"]) {
  const input=$(id);
  input.setAttribute("role","combobox");
  input.setAttribute("aria-autocomplete","list");
  input.setAttribute("aria-controls","addressOptions");
  input.spellcheck=false;
  input.onblur=hideAddresses;
  input.oninput=e=>e.isComposing ? hideAddresses() : suggestAddress(input);
  input.onkeydown=e=>chooseOption(e,$("addressOptions"),hideAddresses);
}
let composeSource;
let files = [], replyID = "", dirty = false, sending = false, uncertainSend = false;
// The plain textarea stays native until the writer asks for formatting.
// Only visible text and bounded emphasis runs leave this editor. Never use
// contenteditable HTML, pasted styling, URLs or element attributes as mail.
const formatKeys={b:"bold",i:"italic",u:"underline"};
function formatState() {
  const editor=$("styledText");
  if (editor.hidden || $("typeset").hidden || !editor.contains(document.getSelection()?.anchorNode)) return;
  for (const b of $("typeset").children) {
    const cmd=b.dataset.command;
    if (cmd!=="removeFormat") b.setAttribute("aria-pressed",String(document.queryCommandState(cmd)));
  }
}
function enableFormats(show=true) {
  const editor=$("styledText"), plain=$("text");
  $("typeset").hidden=!show;
  $("formatText").setAttribute("aria-expanded",String(show));
  if (editor.hidden) {
    const t=document.createTextNode(plain.value), start=plain.selectionStart, end=plain.selectionEnd;
    editor.replaceChildren(t);
    editor.style.height=plain.style.height;
    plain.hidden=true;
    editor.hidden=false;
    editor.focus();
    document.getSelection().setBaseAndExtent(t,start,t,end);
    editor.scrollTop=plain.scrollTop;
  } else editor.focus();
  formatState();
}
// Match the native UTF-8 limit for both plain and formatted messages.
// Skip encoding when even three bytes per UTF-16 code unit would fit.
function oversizedBody(text) {
  const limit=$("text").maxLength;
  return text.length>limit || (text.length*3>limit && new TextEncoder().encode(text).byteLength>limit);
}
function formattedText() {
  const root=$("styledText"), body=root.textContent ? root.innerText : "";
  if (oversizedBody(body) || body.includes("\x00")) throw new Error(messages.large);
  const runs=[];
  const append=(text,style)=>{
    if (!text) return;
    if (runs.length && runs.at(-1).style===style) runs.at(-1).text+=text;
    else runs.push({text,style});
  };
  // Chromium uses both BRs and DIVs for line breaks. Its rendered text
  // preserves Enter, Shift+Enter, empty lines and preformatted whitespace.
  // Map text nodes onto that exact string. Do not silently drop a line.
  let at=0;
  const nodes=document.createTreeWalker(root,NodeFilter.SHOW_TEXT);
  for (let node=nodes.nextNode();node;node=nodes.nextNode()) {
    const text=node.data;
    if (!text) continue;
    const begin=at;
    while (body[at]==="\n" && !body.startsWith(text,at)) at++;
    if (!body.startsWith(text,at)) throw new Error(messages.formatting);
    append(body.slice(begin,at),0);
    const parent=node.parentElement, css=getComputedStyle(parent);
    const underline=parent.closest("u") || css.textDecorationLine.includes("underline");
    const style=(+css.fontWeight>=600?1:0)|(css.fontStyle==="italic"?2:0)|(underline?4:0);
    append(text,style);
    at+=text.length;
    if (runs.length>4096) throw new Error(messages.formatting);
  }
  if (!/^\n*$/.test(body.slice(at))) throw new Error(messages.formatting);
  append(body.slice(at),0);
  if (runs.length>4096) throw new Error(messages.formatting);
  return runs.some(r=>r.style) ? {body,runs} : {body};
}
function applyFormat(command) {
  if (sending || !$("write").open) return;
  enableFormats();
  if (command==="removeFormat" && document.getSelection().isCollapsed) {
    const editor=$("styledText"), plain=$("text");
    plain.value=editor.textContent ? editor.innerText : "";
    plain.style.height=editor.style.height;
    plain.hidden=false;
    editor.hidden=$("typeset").hidden=true;
    editor.replaceChildren();
    $("formatText").setAttribute("aria-expanded","false");
    plain.focus();
    dirty=true;
    checkSize();
    writeStatus("");
    return;
  }
  // Use the browser's editing history so Undo/Redo and IME keep working.
  document.execCommand("styleWithCSS",false,false);
  document.execCommand(command,false);
  formatState();
}
// Reopen the simple emphasis produced by MAIL only when the text matches
// the draft's plain alternative. Never import a mail DOM node, link, style,
// image or attribute into the editable surface.
function restoreEmphasis(body) {
  const doc=currentView?.frame.contentDocument, root=doc?.body?.firstElementChild;
  if (!root || root.localName!=="div" || doc.body.childElementCount!==1 ||
      !root.querySelector("strong,em,u") || root.childElementCount>4096) return;
  const result=document.createDocumentFragment();
  let count=0;
  function copyText(src,dst,depth) {
    for (const part of src.childNodes) {
      if (++count>16000) return false;
      if (part.nodeType===Node.TEXT_NODE) dst.append(part.data);
      else if (part.localName==="br") dst.append("\n");
      else if (depth<3 && ["strong","em","u"].includes(part.localName)) {
        const mark=document.createElement(part.localName);
        if (!copyText(part,mark,depth+1)) return false;
        dst.append(mark);
      } else return false;
    }
    return true;
  }
  if (!copyText(root,result,0)) return;
  const text=result.textContent;
  let start=0,end=text.length;
  while (start<end && text[start]==="\n") start++;
  while (end>start && text[end-1]==="\n") end--;
  if (text.slice(start,end)!==body.replace(/\r\n?/g,"\n")) return;
  $("styledText").replaceChildren(result);
  $("styledText").hidden=false;
  $("text").hidden=true;
}
$("formatText").onclick=()=>enableFormats($("typeset").hidden);
for (const b of [$("formatText"),...$("typeset").children]) {
  b.onmousedown=e=>e.preventDefault();
  if (b.dataset.command) b.onclick=()=>applyFormat(b.dataset.command);
}
document.addEventListener("selectionchange",formatState);
$("write").addEventListener("beforeinput",e=>{
  if (e.target===$("styledText") && (sending || ["insertFromPaste","insertFromDrop","insertFromPasteAsQuotation"].includes(e.inputType))) {
    e.preventDefault();
  }
});
$("write").addEventListener("drop",e=>{
  if ($("styledText").contains(e.target)) e.preventDefault();
});
function resetWrite() {
  hideAddresses();
  composeSource=null;
  uncertainSend = false;
  files = [];
  replyID = "";
  dirty = false;
  $("styledText").replaceWith($("styledText").cloneNode(false));
  $("styledText").hidden=$("typeset").hidden=true;
  $("styledText").inert=false;
  $("text").hidden=false;
  $("formatText").setAttribute("aria-expanded","false");
  for (const id of ["to","cc","bcc","title","text","upload"]) $(id).value = "";
  $("uploads").replaceChildren();
  clearDrop();
  checkSize();
  $("ccRow").hidden = $("bccRow").hidden = $("status").hidden = true;
  $("expand").hidden = false;
}
function writeStatus(value,pending=false) {
  $("status").hidden = !value;
  $("status").textContent = value;
  $("status").classList.toggle("pending",pending);
}
let sizeRevision = 0, sizeTimer, overLimit = false;
function formatBytes(size) {
  if (size<1000) return size+" B";
  const mb = size>=1000000;
  return Number((size/(mb?1000000:1000)).toFixed(2)) + (mb?" MB":" KB");
}
function composeText() {
  const text=$("styledText").hidden ? {body:$("text").value} : formattedText();
  if ($("styledText").hidden && oversizedBody(text.body)) throw new Error(messages.large);
  return {to:$("to").value,cc:$("cc").value,bcc:$("bcc").value,subject:$("title").value,...text,replyID,files:[]};
}
// The count next to the file name is its original size. The second
// figure also includes the encoded text, attachment headers and Base64.
function checkSize() {
  const seq = ++sizeRevision, out = $("fileSize");
  clearTimeout(sizeTimer);
  overLimit = tooLarge();
  out.hidden = !files.length;
  out.classList.remove("over");
  if (!files.length) {out.textContent="";return;}
  const unknown = files.some(f=>f.key && !f.size && !f.approx);
  const approximate = files.some(f=>f.approx);
  const total = files.reduce((n,f)=>n+(f.size || f.approx || 0),0);
  const label = (approximate?tr("Attachments ≈ "):tr("Attachments · "))+formatBytes(total);
  const warn = (estimateOnly=false) => {
    overLimit = !estimateOnly;
    out.classList.add("over");
    out.textContent = estimateOnly ? tr("The message may exceed 20 MB. MAIL checks the size before sending.") :
      tr("Estimated size exceeds 20 MB. Remove attachments or shorten the message.");
  };
  if (overLimit) return warn();
  out.textContent = unknown ? tr("Some file sizes are unknown. MAIL checks before sending.") : label;
  sizeTimer=setTimeout(async ()=>{
    if (seq!==sizeRevision || sending || !$("write").open) return;
    try {
      const compose = composeText();
      compose.files = files.map(f=>({name:f.name,size:f.size || f.approx || 0}));
      const r=await api("estimate",{email,compose});
      if (seq!==sizeRevision || sending || !$("write").open) return;
      if (r.error==="mailSize") return warn(approximate);
      if (!unknown && r.estimated) out.textContent = label+tr(" · Message ≈ ")+formatBytes(r.estimated)+" / 20 MB";
    } catch { /* Sending always repeats the check on the full message. */ }
  },160);
}
function showFiles() {
  $("uploads").replaceChildren(...files.map((f,i)=>{
    const b = element("button","");
    const name=element("span",f.name,"fileName");
    name.dir="auto";
    b.append(name);
    if (!f.key || f.size || f.approx) b.append(element("span",f.approx?tr("About ")+formatBytes(f.approx):formatBytes(f.size),"bytes"));
    b.append(element("span","×"));
    b.title = tr("Remove ") + f.name;
    b.setAttribute("aria-label",b.title);
    b.onclick = () => {
      files.splice(i,1);
      dirty=true;
      writeStatus("");
      showFiles();
    };
    return b;
  }));
  checkSize();
}
function addFiles(selected) {
  if (sending || !$("write").open || !selected.length) return;
  files=files.concat(selected);
  dirty=true;
  writeStatus("");
  showFiles();
}
function fileDrag(e) {
  return e.dataTransfer && Array.from(e.dataTransfer.types).includes("Files");
}
document.addEventListener("dragover",e=>{
  if (!fileDrag(e)) return;
  e.preventDefault();
  const target=$("write").open && !sending && $("write").contains(e.target);
  e.dataTransfer.dropEffect=target?"copy":"none";
  $("write").classList.toggle("dropping",target);
});
function clearDrop() { $("write").classList.remove("dropping"); }
document.addEventListener("dragleave",e=>{
  if (!$("write").contains(e.relatedTarget)) clearDrop();
});
document.addEventListener("dragend",clearDrop);
document.addEventListener("drop",e=>{
  clearDrop();
  if (!fileDrag(e)) return;
  e.preventDefault();
  if (!$("write").contains(e.target)) return;
  const selected = [...e.dataTransfer.items].filter(it=>it.kind==="file" && !it.webkitGetAsEntry?.()?.isDirectory)
    .map(it=>it.getAsFile()).filter(Boolean);
  addFiles(e.dataTransfer.items.length ? selected : [...e.dataTransfer.files]);
});
$("write").addEventListener("paste",e=>{
  if (!e.clipboardData || sending) return;
  const images = [...e.clipboardData.files].filter(f=>f.type.startsWith("image/"));
  if (!images.length) {
    if ($("styledText").contains(e.target)) {
      e.preventDefault();
      const text=e.clipboardData.getData("text/plain");
      if (oversizedBody(text)) return writeStatus(messages.large);
      if (text) document.execCommand("insertText",false,text);
    }
    return;
  }
  e.preventDefault();
  addFiles(images.map((f,i)=>f.name==="image.png" ?
    new File([f],tr("Screenshot-")+Date.now()+"-"+(i+1)+".png",{type:f.type}) : f));
});
function expand() {
  $("ccRow").hidden = $("bccRow").hidden = false;
  $("expand").hidden = true;
}
function compose(mode) {
  resetWrite();
  $("writeTitle").textContent=({reply:tr("Reply"),all:tr("Reply All"),forward:tr("Forward")})[mode] || tr("New Message");
  $("draft").hidden = !special("drafts");
  if (mode) {
    const {m,d,body,key} = active;
    if (["reply","all","forward"].includes(mode)) {
      composeSource={...key,change:mode==="forward"?"forwarded":"answered"};
    }
    const title = m.subject || "";
    if (mode==="reply" || mode==="all") {
      const targets = replyTargets(active);
      $("to").value = mode==="all" ? targets.to : targets.reply;
      if (mode==="all" && targets.cc) { expand(); $("cc").value = targets.cc; }
      $("title").value = /^re:/i.test(title) ? title : "Re: " + title;
      replyID = d.id || "";
    } else {
      if (mode==="edit") {
        $("to").value = d.to || "";
        if (d.cc || d.bcc) expand();
        $("cc").value = d.cc || "";
        $("bcc").value = d.bcc || "";
        $("title").value = title;
        $("text").value = body;
        restoreEmphasis(body);
      } else {
        $("title").value = "Fwd: " + title;
        $("text").value = tr("\n\n---------- Forwarded message ----------\nFrom: ")+m.from+tr("\nDate: ")+dateOf(m,true)+tr("\nSubject: ")+title+"\n\n"+body;
      }
      files = (d.files || []).map(f=>({...f,key}));
      showFiles();
    }
  }
  $("write").showModal();
  $(!$("to").value ? "to" : $("text").hidden ? "styledText" : "text").focus();
}
$("new").onclick = () => compose();
for (const id of ["reply","forward","edit"]) $(id).onclick = () => compose(id);
$("replyAll").onclick = () => compose("all");
$("expand").onclick = () => {expand(); $("cc").focus();};
$("attach").onclick = () => $("upload").click();
$("upload").onchange = () => {
  const added = [...$("upload").files];
  $("upload").value = "";
  addFiles(added);
};
$("write").oninput = e => {
  if (e.target===$("upload")) return;
  dirty=true;
  if (files.length) {
    if ($("status").textContent===messages.mailSize) writeStatus("");
    checkSize();
  }
};
$("write").oncancel = e => { e.preventDefault(); $("close").click(); };
function discardWrite() {
  $("write").close();
  resetWrite();
}
$("close").onclick = () => {
  if (sending) return;
  if (!dirty) return discardWrite();
  const draft=!$("draft").hidden;
  $("closeTitle").textContent=draft?tr("Save this message as a draft?"):tr("Discard this message?");
  $("closeInfo").textContent=draft?tr("Find the new draft in your iCloud Drafts folder."):tr("Closing will discard unsaved changes.");
  $("saveWrite").hidden=!draft;
  $("closeWrite").showModal();
};
$("keepWriting").onclick=()=>$("closeWrite").close();
$("discardWrite").onclick=()=>{ $("closeWrite").close(); discardWrite(); };
$("saveWrite").onclick=()=>{ $("closeWrite").close(); submit(true); };
window.addEventListener("beforeunload", e => {
  if (dirty || sending || downloading()) {
    e.preventDefault();
    e.returnValue="";
  }
});
// First reject files whose Base64 with CRLF cannot fit even in an
// empty letter. The host estimates the rest and validates the final MIME.
const messageLimit = 20000000;
const blockSize = 384*1024;
function encodedBytes(size) {
  const chars=4*Math.ceil(size/3);
  return chars ? chars+2*Math.floor((chars-1)/76) : 0;
}
function tooLarge() {
  return files.reduce((total,f)=>total+encodedBytes(f.size||0),0)>messageLimit;
}
function readBlock(blob) {
  return new Promise((resolve,reject)=>{
    const reader = new FileReader();
    reader.onload = () => resolve(reader.result.split(",")[1]);
    reader.onerror = () => reject(new Error(messages.attachment));
    reader.readAsDataURL(blob);
  });
}
// Local files share one upload stream with attachments already on iCloud.
// Keep adjacent local files together so many small files cost one request.
async function collectFiles(compose,stage) {
  for (let i=0; i<files.length;) {
    const entry = files[i];
    if (entry.key) {
      const f = await fetchFile(entry.key,entry.part,p=>{
        writeStatus(tr("Preparing forwarded attachments ")+p+"%",true);
      },stage);
      compose.files.push(f);
      stage.remaining -= encodedBytes(f.size);
      i++;
      continue;
    }
    const parts = [];
    while (i<files.length && !files[i].key) {
      const f = files[i++];
      stage.remaining -= encodedBytes(f.size);
      if (stage.remaining<0) throw new Error(messages.mailSize);
      parts.push(f);
      compose.files.push({name:f.name,size:f.size});
    }
    const payload = new Blob(parts);
    for (let pos=0; pos<payload.size; pos+=blockSize) {
      writeStatus(tr("Preparing attachments ")+Math.floor(100*pos/payload.size)+"%",true);
      const part = payload.slice(pos,pos+blockSize);
      const block = await readBlock(part);
      const ack = await api("upload",{email:stage.sender,ticket:stage.ticket,offset:stage.offset,block});
      if (ack.error) throw new Error(describe(ack.error));
      if (!ack.next || (stage.ticket && stage.ticket!==ack.next)) throw new Error(messages.attachment);
      stage.ticket = ack.next;
      stage.offset += part.size;
    }
  }
}
// Update only the originating row after a confirmed send. A later sync
// gets the server flags. Never treat a rendering error as a failed send.
function showReplyStatus(original) {
  if (original.folder!==folder || original.validity!==validity || original.email!==email) return;
  const row=$("list").querySelector('[data-uid="'+original.uid+'"]');
  if (!row) return;
  row.mail[original.change]=true;
  const replacement=item(row.mail);
  replacement.classList.toggle("active",selectedUID===original.uid);
  row.replaceWith(replacement);
}
async function submit(draft,confirmed=false,emptyTitle=false) {
  if (sending || $("resend").open || $("closeWrite").open || $("confirmAction").open || !$("write").open) return;
  if (overLimit || tooLarge()) {
    $("fileSize").scrollIntoView({block:"nearest"});
    return;
  }
  if (!draft && ![$("to"),$("cc"),$("bcc")].some(el=>el.value.trim())) return writeStatus(messages.recipient);
  if (!draft && uncertainSend && !confirmed) return $("resend").showModal();
  if (!draft && !emptyTitle && !$("title").value.trim()) {
    return confirmAction(tr("Send without a subject?"),tr("This message has no subject."),tr("Send"),()=>submit(false,confirmed,true),false);
  }
  sending = true;
  const sender = email;
  const controls = $("write").querySelectorAll("button,input,textarea");
  controls.forEach(b=>b.disabled=true);
  $("styledText").inert=true;
  const stage = {sender,ticket:"",offset:0,remaining:messageLimit};
  let submitted = false;
  try {
    const compose = composeText();
    await collectFiles(compose,stage);
    writeStatus(draft?tr("Saving…"):tr("Sending…"),true);
    if (email!==sender) throw new Error(messages.changed);
    const sendID = draft ? undefined : crypto.randomUUID();
    submitted = true;
    const original=draft ? null : composeSource;
    const r = await api(draft?"draft":"send",{...original,email:sender,compose,ticket:stage.ticket,sendID});
    if (r.error) {
      if (!draft && r.error==="uncertain") uncertainSend = true;
      return writeStatus(describe(r.error));
    }
    $("write").close();
    resetWrite();
    if (!draft) rememberAddresses(compose.to,compose.cc);
    if (original) queueMicrotask(()=>showReplyStatus(original));
    toast(draft?tr("Saved as a new draft"):r.warning?tr("Message sent. No copy was confirmed in Sent. Don’t send it again."):tr("Message sent"));
    if (role()===(draft?"drafts":"sent")) {offset=0;load();}
  } catch (e) {
    if (submitted && !draft) uncertainSend = true;
    const reason = Object.values(messages).includes(e.message) ? e.message : messages.attachment;
    writeStatus(submitted ? (draft?messages.draft:messages.uncertain) : reason);
  } finally {
    if (!submitted && stage.ticket) api("discardUpload",{email:sender,ticket:stage.ticket}).catch(()=>{});
    sending=false;
    $("styledText").inert=false;
    controls.forEach(b=>b.disabled=false);
  }
}
$("cancelResend").onclick = () => $("resend").close();
$("doResend").onclick = () => { $("resend").close(); submit(false,true); };
$("send").onclick = () => submit(false);
$("draft").onclick = () => submit(true);

// Windows shortcuts from iCloud Mail. Keep destructive commands local to
// the focused message list. Never consume keys from mail content, editors,
// other dialogs or an IME. The browser may reserve some combinations.
document.addEventListener("keydown",e=>{
  if (!e.isTrusted || e.defaultPrevented || e.isComposing || e.metaKey ||
      $("inbox").hidden || document.querySelector(":popover-open")) return;
  const target=e.target, key=e.key.toLowerCase();
  if ($("write").open) {
    if (!sending && (target===$("text") || target===$("styledText")) && e.ctrlKey &&
        !e.altKey && !e.shiftKey && Object.hasOwn(formatKeys,key)) {
      e.preventDefault();
      if (!e.repeat) applyFormat(formatKeys[key]);
      return;
    }
    if (!sending && $("write").contains(target) && e.ctrlKey && !e.altKey && !e.shiftKey &&
        key==="s" && !$("draft").hidden) {
      e.preventDefault();
      if (!e.repeat) $("draft").click();
    }
    return;
  }
  if (document.querySelector("dialog[open]") || target.isContentEditable ||
      target.closest("input:not(.pickRow),textarea,select,a,[role=textbox]")) return;
  if (e.altKey) {
    if (e.shiftKey && !e.ctrlKey && key==="n" && !e.repeat) {
      e.preventDefault();
      $("new").click();
    }
    return;
  }
  if (!validity || changing) return;
  if (key==="escape" && selecting) {
    e.preventDefault();
    selectMode(false);
    return;
  }
  const row=target.closest(".message");
  if (!row || !$("list").contains(row) || !target.matches(".openRow,.pickRow")) return;
  const arrow=key==="arrowup" || key==="arrowdown";
  if (arrow && !e.ctrlKey) {
    if (e.shiftKey && $("selectBtn").disabled) return;
    e.preventDefault();
    const next=key==="arrowup"?row.previousElementSibling:row.nextElementSibling;
    if (!next?.mail) return;
    if (e.shiftKey) selectThrough(next,row);
    next.querySelector(".openRow").focus({preventScroll:true});
    next.scrollIntoView({block:"nearest"});
    if (!selecting) read(next.mail,next);
    return;
  }
  if (e.ctrlKey && !e.shiftKey && key==="a" && !$("selectBtn").disabled) {
    e.preventDefault();
    if (!selecting) selectMode(true);
    $("allRows").checked=true;
    $("allRows").onchange();
    return;
  }
  const items=selecting ? batchItems() : [row.mail];
  if (!items.length || (!selecting && row.mail.uid!==selectedUID)) return;
  let perform;
  if (key==="backspace" && !e.ctrlKey && !e.shiftKey && (allowPurge || canMoveTo("trash"))) {
    perform=()=>deleteItems(items);
  } else if (e.ctrlKey && !e.shiftKey && key==="arrowdown" && canMoveTo("archive")) {
    perform=()=>change("move",special("archive"),items);
  } else if (e.ctrlKey && e.shiftKey) {
    const junkTarget=role()==="junk"?"inbox":"junk";
    if (key==="j" && canMoveTo(junkTarget)) perform=()=>change("move",special(junkTarget),items);
    if (key==="l" && allowStar) perform=()=>change(items.every(m=>m.starred)?"unstar":"star",undefined,items);
    if (key==="u" && allowFlags) perform=()=>change(items.some(m=>m.unread)?"read":"unread",undefined,items);
    if (key==="r" && !selecting && active && !$("reply").hidden) perform=()=>$("reply").click();
  }
  if (perform) {
    e.preventDefault();
    if (!e.repeat) perform();
  }
});

$("logout").onclick = () => {
  $("forgetError").textContent = "";
  $("confirm").showModal();
};
$("keep").onclick = () => $("confirm").close();
$("confirm").oncancel = e => {if (busy) e.preventDefault();};
$("remove").onclick = async () => {
  busy = true;
  $("keep").disabled = $("remove").disabled = true;
  try {
    const r = await api("forget",{email});
    if (r.error) { $("forgetError").textContent = describe(r.error); return; }
    $("confirm").close();
    email = "";
    showForm();
    loginStatus(tr("Saved password removed."), true);
  } catch {if (!$("write").open) offline();}
  finally {busy = false; $("keep").disabled = $("remove").disabled = false;}
};
async function checkSession() {
  if (busy || sending || !$("unavailable").hidden) return;
  try {
    if (!email || $("inbox").hidden || $("write").open) {
      if (!extension) await api("ping");
      return;
    }
    const user = email;
    const r = await startupState();
    // The editor may have opened while the vault check was in flight.
    if (busy || user !== email || sending || $("write").open) return;
    if (r.error) return offline(describe(r.error));
    if (r.email !== user) {
      for (const d of document.querySelectorAll("dialog[open]")) d.close();
      email = "";
      showForm(tr("The account on this PC changed. Reopen MAIL."));
    }
  } catch {if (!$("write").open) offline();}
}
// Keep the current reading pane, its image URLs, focus and scroll position.
// Even if a message falls off the first page, do not interrupt the reader.
let checking = false, changing = false, lastCheck = 0, mutation = 0, refreshQueued = false;
function canCheck() {
  return email && !busy && !changing && !checking && !document.hidden && !$("inbox").hidden &&
    !$("refreshBtn").disabled && !document.querySelector("dialog[open]");
}
function canSync() {
  return canCheck() && validity && !authFailed && !reconnect &&
    folder==="INBOX" && !offset && !search && !filter && $("find").hidden;
}
function flushRefresh() {
  if (!refreshQueued || checking || changing) return;
  refreshQueued = false;
  if (canCheck() && validity) refreshList(false,true);
  else scheduleRetry();
}
function updatePage(rows,total,stamp=flagClock,snapshot=false) {
  const list = $("list"), old = [...list.querySelectorAll(".message")];
  const previous = new Map(old.map(b=>[b.dataset.uid,b]));
  const priorUnread=old.filter(b=>b.mail.unread).length;
  const scroll = list.scrollTop;
  const listTop = scroll>0 && list.getBoundingClientRect().top;
  const anchor = scroll>0 && old.find(b=>b.getBoundingClientRect().bottom>listTop);
  const top = anchor && anchor.getBoundingClientRect().top;
  const focus = document.activeElement?.closest(".message")?.dataset.uid;
  const items = rows.map(m=>{
    const b = previous.get(String(m.uid));
    const edit = seenEdits.get(m.uid);
    if (edit && (edit.waiting || edit.stamp>stamp)) m.unread = edit.unread;
    const selected = selectedUID===m.uid;
    // Reuse the model captured by the click handler, including while the
    // body is still loading or the button needs a different icon.
    const model = selected && active ? active.m : b?.mail;
    if (model?.attachment) m.attachment = true;
    if (model) m = Object.assign(model,m);
    if (selected && active) updateActions(m);
    if (b && b.mail===m) {
      updateRow(b);
      b.classList.toggle("active",selected);
      return b;
    }
    const next = item(m);
    next.classList.toggle("active",selected);
    return next;
  });
  if (!snapshot && unreadCounts.has(folder) && !partialPage && total>items.length) {
    // A different set of rows can hide a delivery or deletion outside the
    // page. Never estimate that change from a partial list.
    if (old.length===items.length && pageTotal===total && items.every(b=>previous.has(b.dataset.uid))) {
      adjustUnread(folder,items.filter(b=>b.mail.unread).length-priorUnread);
    } else setUnread(folder);
  }
  if (!items.length) notice(filter || search || fields.since || fields.through ? tr("No matching messages") : tr("No messages"));
  else if (items.length!==old.length || items.some((b,i)=>old[i]!==b)) {
    // Add only missing nodes and keep the pointer, keyboard and scroll
    // anchor on existing rows. Most updates are a pure append or prepend.
    if (!old.length) list.replaceChildren(...items);
    else {
      const retained=new Set(items);
      for (const b of old) if (!retained.has(b)) b.remove();
      let cursor=list.firstElementChild;
      for (const b of items) {
        if (b===cursor) cursor=cursor.nextElementSibling;
        else list.insertBefore(b,cursor);
      }
    }
    if (focus && document.activeElement?.closest(".message")?.dataset.uid!==focus) {
      items.find(b=>b.dataset.uid===focus)?.querySelector(".openRow").focus({preventScroll:true});
    }
    const same = anchor && items.find(b=>b.dataset.uid===anchor.dataset.uid);
    if (scroll) list.scrollTop = same ? list.scrollTop+same.getBoundingClientRect().top-top : scroll;
  }
  for (const [uid,edit] of seenEdits) {
    if (!edit.waiting && edit.stamp<=stamp) seenEdits.delete(uid);
  }
  pageCounts(total,rows.length);
}
let pageTotal = 0;
function pageCounts(total,n) {
  pageTotal = total;
  if (!filter && !search && !fields.since && !fields.through && !offset && n===total && !partialPage) {
    setUnread(folder,listRows().filter(b=>b.mail.unread).length);
  }
  syncBatch();
  $("count").textContent = partialPage && n<Math.min(30,total) ? tr("Loaded ")+n+" / "+messageCount(total) : total<=30 ? messageCount(total) : (offset+1)+" – "+(offset+n)+" / "+total;
  $("prev").hidden = $("next").hidden = total<=30;
  $("prev").disabled = offset===0;
  $("next").disabled = offset+30>=total;
}
async function refreshList(manual=false,recovery=false,attempt=0) {
  if (checking || changing) {
    if (manual || recovery) refreshQueued = true;
    return;
  }
  if (manual && !validity) return load();
  if (!manual && !(recovery ? canCheck() : canSync())) return;
  const version = revision, stamp = flagClock, before = mutation;
  checking = true;
  if (manual) $("refreshBtn").disabled = true;
  try {
    const poll=!manual && !recovery && attempt<5 && !partialPage;
    const r = await api("list",{email,folder,filter,search,...fields,offset,background:!manual,validity:poll?validity:0});
    if (version!==revision) return;
    // Changing the selection doesn't obsolete the folder list. A move or
    // flag change does, so coalesce a single fresh read after it settles.
    if (before!==mutation || changing) { refreshQueued = true; return; }
    if (r.warning==="downloading") {
      downloadQueue.then(()=>{
        if (version===revision && before===mutation && canSync()) refreshList();
      });
      return;
    }
    if (poll && r.warning==="busy") {
      clearTimeout(recheckTimer);
      recheckTimer=setTimeout(()=>{
        if (version===revision && before===mutation && canSync()) refreshList(false,false,attempt+1);
      },180*2**attempt);
      return;
    }
    if (r.error==="changed") return start();
    if (r.error==="auth") {
      cancelRetry();
      authFailed = true;
      if (manual && !$("write").open) return showForm(describe(r.error));
      return toast(describe(r.error));
    }
    if (r.error) {
      if (r.error==="network") scheduleRetry();
      else cancelRetry();
      if (manual) toast(describe(r.error));
      return;
    }
    if (r.validity!==validity) return load();
    const rows = r.messages || [];
    if (!rows.length && offset) {offset=Math.max(0,offset-30); return load();}

    if ((manual || partialPage) && r.folders?.length) {
      folders = r.folders;
      renderFolders();
    }
    partialPage=false;
    clearTimeout(expandTimer);
    listCommands(r,stamp!==flagClock);
    lastCheck = Date.now();
    authFailed = false;
    updatePage(rows,r.total || 0,stamp,!!r.unseen);
    planNext();
    prepareMore();
    if (failedRead && failedRead.pick===selection) {
      if (document.querySelector("dialog[open]")) return scheduleRetry();
      const {m,button} = failedRead;
      const row = $("list").querySelector('[data-uid="'+m.uid+'"]') || button;
      // A successful list does not mean the body can be read yet.
      // Preserve the backoff until that specific read succeeds.
      cancelRetry(false);
      read(row.mail || m,row);
    } else cancelRetry();
  } catch {
    if (version!==revision) return;
    scheduleRetry();
    if (manual) toast(messages.network);
  } finally {
    checking=false;
    if (manual && version===revision) $("refreshBtn").disabled=false;
    flushRefresh();
  }
}
setInterval(()=>refreshList(),120000);
let lastTick = Date.now();
setInterval(()=>{
  const now = Date.now(), woke = now-lastTick>75000;
  lastTick = now;
  if (woke && now-lastCheck>=15000) resumeInbox(true);
  else checkSession();
},45000);
$("write").addEventListener("close",()=>{clearDrop();checkSession();});
document.addEventListener("close",()=>{if (reconnect) recoverPage();},true);
async function resumeInbox(woke=false) {
  const version = revision;
  await checkSession();
  if (version!==revision) return;
  if (partialPage) fillInbox();
  else prepareMore();
  if (reconnect || (woke && Date.now()-lastCheck>=15000)) recoverPage(woke);
  else if (canSync() && Date.now()-lastCheck>=15000) refreshList();
  if (!updateState) backgroundUpdate();
}
document.addEventListener("visibilitychange", () => {
  if (!document.hidden) resumeInbox();
});
window.addEventListener("online",()=>recoverPage(true));
window.addEventListener("pagehide", ()=>{
  if (webReader && token) api("leave").catch(()=>{});
  clearMail();
});
window.addEventListener("pageshow", e => {if (e.persisted) start();});

// The update format has a fixed file list. Keep both UI languages in this
// bundle so earlier clients can install it without new extension permissions.
const chinese = Object.freeze({
  "Press Ctrl+D to add MAIL to your Edge favorites. Open the favorite to check your inbox.":"按 Ctrl+D 将此页添加到 Edge 收藏夹。以后点收藏即可打开收件箱。",
  "Open Inbox":"打开收件箱",
  "Press Ctrl+D before signing in to save MAIL to your favorites.":"登录前按 Ctrl+D 收藏此页，以后可以直接打开收件箱。",
  "iCloud email address":"iCloud 邮箱地址",
  "Sign In":"登录",
  "Use an":"首次登录使用",
  "Create a password in your Apple Account":"在 Apple 账户中生成",
  "app-specific password":"App 专用密码",
  " for automatic sign-in.":"，下次自动登录。",
  "Check for Updates":"检查更新",
  "Back":"返回",
  "Retry":"重试",
  "Show password":"显示密码",
  "Windows Credential Manager stores the password after verification.":"验证后由本机 Windows 凭据管理器保存。",
  "Never enter your main Apple Account password.":"请勿输入 Apple 账户主密码。",
  "Create an app-specific password":"生成 App 专用密码",
  "Cancel":"取消",
  "Updates":"更新",
  "Sign Out":"退出",
  "Mailboxes":"邮箱",
  "Refresh":"刷新",
  "Mailbox Settings":"邮箱设置",
  "Close mailboxes":"关闭邮箱列表",
  "Show Archive in Toolbar":"工具栏显示归档",
  "Empty Trash…":"清空废纸篓…",
  "Mark All as Read…":"全部标为已读…",
  "Folders":"文件夹",
  "Add Folder":"添加文件夹",
  "Rename or Move…":"重新命名或移动…",
  "Delete Empty Folder…":"删除空文件夹…",
  "Mailbox List":"邮箱列表",
  "Inbox":"收件箱",
  "New Message (Alt+Shift+N)":"写邮件 (Alt+Shift+N)",
  "Compose":"写邮件",
  "Select Messages":"选择邮件",
  "Filter Messages":"过滤电子邮件",
  "Search":"搜索",
  "Search Mail":"搜索邮件",
  "Search Terms":"搜索条件",
  "Search Suggestions":"搜索建议",
  "Filter By":"过滤方式",
  "All":"全部",
  "Unread":"未读",
  "Read":"已读",
  "Flagged":"有旗标",
  "Unread and Flagged":"未读且有旗标",
  "Read and Flagged":"已读且有旗标",
  "Find":"查找",
  "Field and date range":"指定字段和日期",
  "Search Field":"搜索字段",
  "From, To, Cc, or Subject":"发件人、收件人、抄送或主题",
  "From":"发件人",
  "To":"收件人",
  "Cc":"抄送",
  "Subject":"主题",
  "Body":"正文",
  "Start date":"开始日期",
  "to":"至",
  "End date":"结束日期",
  "Select all messages on this page":"选择本页全部邮件",
  "Select Page":"本页全选",
  "Mark":"标记",
  "Move":"移动",
  "Trash":"废纸篓",
  "Flag":"旗标",
  "Unflag":"取消旗标",
  "Mark as Read":"标记为已读",
  "Mark as Unread":"标记为未读",
  "Move to Junk":"移到“垃圾邮件”",
  "Move to Inbox":"移到收件箱",
  "Previous Page":"上一页",
  "Next Page":"下一页",
  "Select a message":"选择一封邮件",
  "Show missing images":"查看未加载的图片",
  "Use as New Message":"用作新邮件",
  "Reply":"回复",
  "Reply All":"回复全部",
  "Forward":"转发",
  "Move Message":"移动邮件",
  "Delete Message":"删除邮件",
  "More Actions":"更多操作",
  "Mark Message as Unread":"将邮件标记为未读",
  "Move Message…":"移动邮件…",
  "Archive Message":"归档邮件",
  "Move Message to Inbox":"将邮件移至收件箱",
  "Move Message to Junk":"将邮件移至垃圾邮件",
  "Show All Headers":"显示所有标头",
  "Print…":"打印…",
  "Download Message":"下载邮件",
  "This message is large. Only part of it is shown.":"邮件较大，只显示部分内容。",
  "Show Plain Text":"显示纯文本",
  "Close":"关闭",
  "New Message":"新邮件",
  "Send":"发送",
  "Cc / Bcc":"抄送 / 密送",
  "Bcc":"密送",
  "Recent Recipients":"最近的收件地址",
  "Text Formatting":"文本格式",
  "Bold":"粗体",
  "Bold (Ctrl+B)":"粗体 (Ctrl+B)",
  "Italic":"斜体",
  "Italic (Ctrl+I)":"斜体 (Ctrl+I)",
  "Underline":"下划线",
  "Underline (Ctrl+U)":"下划线 (Ctrl+U)",
  "Clear formatting from the selection":"清除所选文字的格式",
  "Clear Formatting":"清除格式",
  "Formatting":"格式",
  "Choose a file, drag it here, or paste a screenshot":"选择或拖入文件，也可以粘贴截图",
  "Attach":"附件",
  "Save as New Draft (Ctrl+S)":"存为新草稿 (Ctrl+S)",
  "Save as New Draft":"存为新草稿",
  "Save this message as a draft?":"要将这封邮件存为草稿吗？",
  "Find the new draft in your iCloud Drafts folder.":"存为新草稿后，可以在 iCloud 的“草稿”中找到这封邮件。",
  "Keep Editing":"继续编写",
  "Discard":"不存储",
  "Save Draft":"存为草稿",
  "Delivery Unconfirmed":"上次发送结果未确认",
  "The recipient may already have this message. Check Sent before sending it again.":"对方可能已经收到这封邮件。建议先检查“已发送”，再次发送可能造成重复。",
  "Back to Message":"返回写信",
  "Send Again":"仍要发送",
  "Folder Name":"文件夹名称",
  "Parent Folder":"上级文件夹",
  "Save":"保存",
  "Move to Folder":"移到文件夹",
  "Destination":"目标文件夹",
  "Software Update":"软件更新",
  "Automatic Updates":"自动更新",
  "Update the extension and Windows app together":"一起更新扩展和本机程序",
  "GitHub Releases":"GitHub 发布页",
  "Update Now":"立即更新",
  "Sign out of MAIL?":"退出 MAIL？",
  "This removes the saved app-specific password from this PC. You’ll need it to sign in again.":"这会删除本机保存的专用密码，下次需要重新登录。",
  "The account on this PC changed. Reopen MAIL.":"本机账户已更改，请重新打开 MAIL。",
  "Enter your primary @icloud.com, @me.com, or @mac.com email address.":"请填写主要 iCloud 邮箱地址，支持 @icloud.com、@me.com 或 @mac.com。",
  "Check your entries and try again.":"请检查输入后重试。",
  "The formatting is too complex. Deselect the text and use Clear Formatting.":"文字格式过于复杂。请取消选区，点“清除格式”后再试。",
  "Apple declined the sign-in. Check your primary email address and app-specific password.":"Apple 未接受登录。请检查主邮箱地址和 App 专用密码是否仍然有效。",
  "Paste all four groups of the app-specific password with the hyphens. Never use your main password.":"请粘贴 Apple 生成的四组专用密码，保留连字符。不要输入账户主密码。",
  "Can’t reach iCloud Mail. Check your connection, system clock, and IMAP access.":"无法读取 iCloud 邮件。请检查网络、系统时间及 IMAP 连接后重试。",
  "Verification canceled. Your settings are unchanged.":"已取消验证，原有设置未更改。",
  "Message opened. iCloud hasn’t confirmed the read status. Try again in More Actions.":"已打开邮件，但 iCloud 未确认已读状态。可以在更多操作中重试。",
  "Can’t access Windows Credential Manager. Check your account permissions and system services.":"无法读写 Windows 凭据管理器，请检查系统服务和账户权限。",
  "The message may have moved. Refresh and try again.":"邮件可能已移动，或收件箱已更改。请刷新后再试。",
  "Too much data to process at once. Shorten the message or check for updates.":"内容过大，无法一次处理。请缩短正文或检查 MAIL 是否已更新。",
  "The encoded message exceeds iCloud’s 20 MB limit. Remove attachments, shorten the message, or split it up.":"整封邮件编码后超过 iCloud 的 20 MB 上限。请移除部分附件、缩短正文或分开发送。",
  "The server’s message size limit was exceeded. Try smaller attachments.":"邮件超过服务器允许的大小，请减小附件后重试。",
  "Attachment transfer interrupted. Retry or choose the file again.":"附件传输中断。请重试或重新选择文件。",
  "The message is incomplete. The attachment can’t be downloaded.":"邮件未完整读取，无法下载该附件。",
  "Check the recipient addresses. Separate multiple addresses with commas.":"请检查收件人地址，多个地址用逗号分隔。",
  "Can’t reach the outgoing server. Check your connection and access to port 587.":"连接发件服务器失败，请检查网络和 587 端口。",
  "A secure connection couldn’t be established. Sending stopped.":"未能建立加密连接，已停止发信。",
  "iCloud rejected the outgoing sign-in. Check your app-specific password.":"iCloud 发信验证未通过，请检查专用密码。",
  "iCloud rejected this message. Check its size and your sending permissions.":"iCloud 拒绝了这封邮件，请检查邮件大小和发件权限。",
  "Delivery couldn’t be confirmed. Check Sent before trying again.":"无法确认是否已发送。请先检查“已发送”，避免重复发送。",
  "Draft save unconfirmed. Check Drafts before trying again.":"无法确认草稿是否已保存。请先检查草稿箱。",
  "This folder doesn’t support that action.":"此文件夹不支持这项操作。",
  "Move messages and subfolders out of this folder first.":"请先移出文件夹里的邮件和子文件夹。",
  "That name is invalid or already in use. Choose another name.":"名称无效或文件夹已存在，请更换名称。",
  "iCloud didn’t confirm the copy. MAIL kept the originals. Check the destination folder before retrying.":"iCloud 未确认完整复制。MAIL 已保留原件，请检查目标文件夹后再试。",
  "Action unconfirmed. Refresh and check the folder.":"操作未确认，请先刷新并检查文件夹。",
  "This message couldn’t be decoded.":"无法读取这封邮件的正文。",
  "Something went wrong. Try again.":"操作失败，请重试。",
  "Sent":"已发送",
  "Drafts":"草稿",
  "Archive":"归档",
  "Junk":"垃圾邮件",
  "Reopen MAIL from your Edge favorites.":"请从 Edge 收藏夹重新打开 MAIL。",
  "Can’t connect to the Windows app. Close MAIL tabs, run the latest MAIL download from GitHub, then reopen your favorite.":"无法连接本机程序。请关闭 MAIL 标签页，双击从 GitHub 下载的最新版 MAIL 程序，再打开收藏的 MAIL。",
  "This reading session ended. Reopen MAIL from your Edge favorites.":"本次阅读已结束。请点原来的 MAIL 收藏夹重新打开。",
  "This page is temporary. Run MAIL with --portable again or double-click the download to set up your favorite.":"这是临时页面。请用 --portable 重新打开，或双击下载的 MAIL 程序设置收藏夹。",
  "Can’t write update files. Check disk space and folder permissions.":"无法写入更新文件。请检查剩余空间和安装目录的写入权限。",
  "Installation incomplete. Run the latest MAIL download from GitHub to repair it.":"安装文件不完整，请双击从 GitHub 下载的最新版 MAIL 程序修复。",
  "Update stopped because the version or file verification failed.":"版本或文件校验未通过，已停止更新。",
  "Can’t reach GitHub for updates. Try again later.":"无法从 GitHub 获取更新，请稍后重试。",
  "GitHub’s request limit was reached. ":"GitHub 暂时限制了检查次数。",
  "Retry after ":"请在 ",
  ". ":" 后重试。",
  "Try again later. ":"请稍后重试。",
  "You can also download from GitHub Releases below.":"也可以从下方发布页下载。",
  "Can’t connect to the Windows app. Reopen MAIL.":"无法连接本机程序，请重新打开 MAIL。",
  "MAIL checks once a day while open.":"使用 MAIL 时，每天自动检查一次。",
  "Automatic updates are off. You can still check manually.":"自动更新已关闭，可随时手动检查。",
  "For automatic updates, run the downloaded MAIL app to set up your Edge favorite.":"当前为临时或旧版安装。双击下载的 MAIL 程序完成设置后可自动更新。",
  "MAIL is up to date.":"已是最新版本。",
  "Another MAIL window is updating. Check again soon.":"另一个 MAIL 窗口正在更新，请稍后查看。",
  "New version available · ":"发现新版本 ",
  " Download it from GitHub.":"请从 GitHub 下载新版程序。",
  "Updated to ":"已更新至 ",
  ". Close every MAIL tab, then reopen your favorite.":"。关闭所有 MAIL 标签页后，再从收藏夹打开即可使用。",
  "Reading version…":"正在读取版本…",
  "Checking for and installing updates…":"正在检查并自动安装可用更新…",
  "Checking GitHub for updates…":"正在检查 GitHub 上的新版本…",
  "Downloading, verifying, and installing…":"正在下载、校验并安装更新…",
  "Saving settings…":"正在保存设置…",
  "Last checked ":"上次检查 ",
  "Update available":"有可用更新",
  "Hide password":"隐藏密码",
  "Verifying…":"正在验证…",
  "Yesterday":"昨天",
  "Replied":"已回复",
  "Forwarded":"已转发",
  "Has attachments":"有附件",
  "Unknown Sender":"未知发件人",
  "(No Subject)":"（无主题）",
  "Connection lost. MAIL will retry when you’re back online.":"连接中断，恢复后将重新读取这封邮件。",
  "Waiting for a connection…":"正在等待网络连接…",
  "Retry Now":"立即重试",
  "Checking for mail…":"正在收取邮件…",
  "Sign In Again":"重新验证",
  "No matching messages":"没有符合条件的邮件",
  "No messages":"暂无邮件",
  " unread":" 封未读邮件",
  "Manage Folder":"管理文件夹",
  "Last week":"上周",
  "Last month":"上月",
  "Last year":"去年",
  "Today":"今天",
  "This week":"本周",
  "This month":"本月",
  "This year":"今年",
  "Up to 4 search terms":"最多 4 个关键词",
  "Add another term":"继续添加关键词",
  "Remove search term · ":"移除搜索条件 ",
  "Recent":"最近搜索",
  "Mail":"邮件",
  " contains":"包含",
  "The start date must be on or before the end date.":"开始日期不能晚于结束日期。",
  "Message image":"邮件图片",
  "Message body":"图文邮件正文",
  "Can’t reach the image server. Check your connection or system proxy":"无法连接图片服务器，请检查网络或系统代理",
  "Image server timed out":"连接图片服务器超时",
  "No image returned by the server":"图片服务器没有提供文件",
  "Unsupported or damaged image":"图片格式不支持或文件已损坏",
  "Image too large":"图片过大",
  "No public address was found for this image. Check DNS or system proxy settings":"图片域名没有解析到可用的公网地址，请检查 DNS 或系统代理",
  "The image address has no matching TUN route. Check the virtual adapter or system proxy":"图片域名使用了虚拟地址，但未找到对应的 TUN 路由。请检查代理的虚拟网卡或系统代理设置",
  "Too many redirects from the image server":"图片服务器重定向次数过多",
  "Check the system proxy address":"系统代理设置不可用，请检查代理地址",
  "Connection blocked to a restricted address":"目标地址受限，已阻止连接",
  "Reopen the message":"请重新打开邮件",
  "Loading images…":"正在加载图片…",
  " images unavailable · ":" 张图片未能加载 · ",
  ". Show details":"，查看详情",
  "No plain text":"无纯文本正文",
  "Show Original":"显示图文",
  "Mark Message as Read":"将邮件标记为已读",
  "Reply-To":"回复给",
  "and ":"另 ",
  " more":" 位",
  "Show Less":"收起",
  "Loading message…":"正在读取正文…",
  "About ":"约 ",
  "Downloads":"下载",
  "Queued":"等待下载",
  "Connecting to iCloud…":"正在连接 iCloud…",
  "Waiting for iCloud…":"正在等待 iCloud 响应…",
  "Sent to Edge · Ctrl+J → Show in folder":"已交给 Edge 保存 · Ctrl+J → 在文件夹中显示",
  "Save Again":"再次保存",
  "Download interrupted. No file was saved.":"下载中断，未保存文件。",
  "No data for 60 seconds. Check your connection.":"已连续 60 秒未收到数据，请检查网络。",
  "Download ":"下载 ",
  "Waiting to download ":"等待下载　",
  "Delete Permanently…":"永久删除…",
  "Delete Permanently":"永久删除",
  "Not Junk":"报告非垃圾邮件",
  "Selected · ":"已选 ",
  " selected":" 封",
  "Deselect All":"取消选择",
  "Select ":"选择 ",
  "Quick Actions":"快速操作",
  "Permanently deleted · ":"已永久删除 ",
  " messages":" 封邮件",
  "Moved to “":"已移到“",
  "Permanently delete ":"永久删除 ",
  "These messages will be permanently removed from iCloud Trash. This can’t be undone.":"这些邮件将从 iCloud 废纸篓中移除，无法恢复。",
  "\n(Headers truncated)":"\n（标头过长，已截断）",
  "Show Default Headers":"显示默认标头",
  "Trash is empty.":"废纸篓为空。",
  "Empty Trash?":"清空废纸篓？",
  "This will permanently delete ":"将永久删除废纸篓中的 ",
  "Rename or Move Folder":"重命名或移动文件夹",
  "New Folder":"新建文件夹",
  "Top Level":"顶层文件夹",
  "Enter a name without *, %, or folder separators.":"请填写名称，避开 *、% 和文件夹分隔符。",
  "Delete empty folder?":"删除空文件夹？",
  "Delete “":"将从 iCloud 删除“",
  "” from iCloud? The folder must contain no messages or subfolders.":"”。若仍有邮件或子文件夹，操作会停止。",
  "Delete":"删除",
  "Mark all as read?":"全部标为已读？",
  "This marks every unread message in this folder as read, across all pages and filters.":"这会将当前文件夹中所有页面的未读邮件标为已读，包括筛选范围外的邮件。",
  "Mark All as Read":"全部标为已读",
  "Attachments ≈ ":"附件约 ",
  "Attachments · ":"附件合计 ",
  "The message may exceed 20 MB. MAIL checks the size before sending.":"整封邮件可能超过 20 MB，发送前会核对实际大小。",
  "Estimated size exceeds 20 MB. Remove attachments or shorten the message.":"预计整封邮件超过 20 MB，请移除部分附件或缩短正文。",
  "Some file sizes are unknown. MAIL checks before sending.":"部分附件大小未知，发送前会核对实际大小。",
  " · Message ≈ ":"　·　整封约 ",
  "Remove ":"移除 ",
  "Screenshot-":"截图-",
  "\n\n---------- Forwarded message ----------\nFrom: ":"\n\n---------- 转发邮件 ----------\n发件人　",
  "\nDate: ":"\n日期　",
  "\nSubject: ":"\n主题　",
  "Discard this message?":"放弃这封邮件？",
  "Closing will discard unsaved changes.":"关闭后会丢失尚未保存的内容。",
  "Preparing forwarded attachments ":"正在读取转发附件　",
  "Preparing attachments ":"正在准备附件　",
  "Send without a subject?":"发送无主题邮件？",
  "This message has no subject.":"这封邮件没有填写主题。",
  "Saving…":"正在保存…",
  "Sending…":"正在发送…",
  "Saved as a new draft":"已保存为新草稿",
  "Message sent. No copy was confirmed in Sent. Don’t send it again.":"邮件已发出，未能确认“已发送”中的副本。请勿重复发送。",
  "Message sent":"邮件已发出",
  "Saved password removed.":"已删除本机凭据。",
  "Loaded ":"已加载 ",
  "App-Specific Password":"App 专用密码",
  " from Trash. This can’t be undone.":"，无法恢复。",
  "Unable to save your language. Try again.":"无法保存语言设置，请重试。",
  "Switch to English":"切换到英文",
  "Switch to Simplified Chinese":"切换到简体中文"
});

// The first await in start() lets the bookmark or local session handshake
// run while we capture the static labels, before any user data is rendered.
start();
initializeLanguage();
