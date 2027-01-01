"use strict";
const $ = id => document.getElementById(id);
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
  if (launchKey && !token) {
    let key = launchKey;
    if (webReader) {
      const res = await fetch("/start",{method:"POST",credentials:"omit",cache:"no-store",
        redirect:"error",headers:{"X-Mail-Launch":launchKey}});
      if (!res.ok) throw new Error("offline");
      key = (await res.json()).session;
    }
    if (!/^[a-f0-9]{64}$/.test(key)) throw new Error("offline");
    token=key;
    try {sessionStorage.setItem("window",token);} catch {}
  }
  if (!token) token=sessionStorage.getItem("window") || "";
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

async function api(op, data = {}, signal) {
  const req = {op, ...data};
  if (extension) return nativeMessage(req);
  if (!token) throw new Error("offline");
  const resp = await fetch("/api", {
    method:"POST", credentials:"omit", cache:"no-store", redirect:"error",
    headers:{"Content-Type":"application/json","X-Mail-Session":token},
    signal, keepalive:op==="leave", body:JSON.stringify(req)
  });
  if (!resp.ok) throw new Error("offline");
  return resp.json();
}

const messages = {
  changed:"本机账户已更改，请重新打开 MAIL。",
  address:"请填写主要 iCloud 邮箱地址，支持 @icloud.com、@me.com 或 @mac.com。",
  input:"请检查输入后重试。",
  auth:"Apple 未接受登录。请检查主邮箱地址和 App 专用密码是否仍然有效。",
  format:"请粘贴 Apple 生成的四组专用密码，保留连字符。不要输入账户主密码。",
  network:"无法读取 iCloud 邮件。请检查网络、系统时间及 IMAP 连接后重试。",
  cancel:"已取消验证，原有设置未更改。",
  unseen:"已打开邮件，但 iCloud 未确认已读状态。可以在更多操作中重试。",
  vault:"无法读写 Windows 凭据管理器，请检查系统服务和账户权限。",
  missing:"邮件可能已移动，或收件箱已更改。请刷新后再试。",
  large:"内容过大，无法一次处理。请缩短正文或检查 MAIL 是否已更新。",
  mailSize:"整封邮件编码后超过 iCloud 的 20 MB 上限。请移除部分附件、缩短正文或分开发送。",
  serverSize:"邮件超过服务器允许的大小，请减小附件后重试。",
  attachment:"附件传输中断。请重试或重新选择文件。",
  incomplete:"邮件未完整读取，无法下载该附件。",
  recipient:"请检查收件人地址，多个地址用逗号分隔。",
  smtp:"连接发件服务器失败，请检查网络和 587 端口。",
  tls:"未能建立加密连接，已停止发信。",
  smtpAuth:"iCloud 发信验证未通过，请检查专用密码。",
  rejected:"iCloud 拒绝了这封邮件，请检查邮件大小和发件权限。",
  uncertain:"无法确认是否已发送。请先检查“已发送”，避免重复发送。",
  draft:"无法确认草稿是否已保存。请先检查草稿箱。",
  readonly:"此文件夹不支持这项操作。",
  notEmpty:"请先移出文件夹里的邮件和子文件夹。",
  folderName:"名称无效或文件夹已存在，请更换名称。",
  copyUnknown:"iCloud 未确认完整复制。MAIL 已保留原件，请检查目标文件夹后再试。",
  action:"操作未确认，请先刷新并检查文件夹。",
  decode:"无法读取这封邮件的正文。"
};
const describe = key => messages[key] || "操作失败，请重试。";
let email = "", filter = "", search = "", offset = 0, validity = 0;
const folderName = {inbox:"收件箱", sent:"已发送", trash:"废纸篓", drafts:"草稿", archive:"归档", junk:"垃圾邮件"};
let folder = "INBOX", folders = [], active, allowMove, allowFlags;
let fields={};
let allowStar=false, allowPurge=false, separator="", selecting=false;
const checked=new Set();
let revision = 0, selection = 0, busy = false;

function clearMail() {
  resetPage();
  resetView();
  clearLayouts();
  clearSecret();
  revision++;
  selection++;
  $("list").replaceChildren();
  resetSearch();
  active = null;
  $("downloads").replaceChildren();
  folders=[{name:"INBOX",role:"inbox"}];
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
    showUnavailable(reason || "请从 Edge 收藏夹重新打开 MAIL。");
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
    "无法连接本机程序。请关闭 MAIL 标签页，双击从 GitHub 下载的最新版 MAIL 程序，再打开收藏的 MAIL。" :
    webReader ? "本次阅读已结束。请点原来的 MAIL 收藏夹重新打开。" :
    "这是临时页面。请用 --portable 重新打开，或双击下载的 MAIL 程序设置收藏夹。");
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
  const errors = {
    disk:"无法写入更新文件。请检查剩余空间和安装目录的写入权限。",
    repair:"安装文件不完整，请双击从 GitHub 下载的最新版 MAIL 程序修复。",
    invalid:"版本或文件校验未通过，已停止更新。",
    network:"无法从 GitHub 获取更新，请稍后重试。",
    offline:"无法连接本机程序，请重新打开 MAIL。"
  };
  const status = {
    idle:s.managed ? (s.auto ? "使用 MAIL 时，每天自动检查一次。" : "自动更新已关闭，可随时手动检查。") : "当前为临时或旧版安装。双击下载的 MAIL 程序完成设置后可自动更新。",
    current:"已是最新版本。",
    busy:"另一个 MAIL 窗口正在更新，请稍后查看。",
    available:"发现新版本 "+s.latest+"。"+(s.managed ? "" : "请从 GitHub 下载新版程序。"),
    ready:"已更新至 "+s.latest+"。关闭所有 MAIL 标签页后，再从收藏夹打开即可使用。"
  };
  const progress = {
    updateStatus:"正在读取版本…",updateAuto:"正在检查并自动安装可用更新…",
    updateCheck:"正在检查 GitHub 上的新版本…",updateInstall:"正在下载、校验并安装更新…",
    updateOff:"正在保存设置…",updateOn:"正在保存设置…"
  };
  $("updateVersion").textContent = s.current ? "MAIL  "+s.current : "MAIL";
  $("autoRow").hidden = !s.managed;
  $("autoUpdates").checked = !!s.auto;
  $("autoUpdates").disabled = !!updateJob || ready || state==="busy" || state==="repair";
  $("updateMessage").textContent = progress[updateJob] || errors[state] || status[state] || "正在读取版本…";
  $("updateMessage").classList.toggle("issue",!!errors[state] && !updateJob);
  $("lastCheck").textContent = s.checked ? "上次检查 "+new Date(s.checked*1000).toLocaleString("zh-CN",{month:"numeric",day:"numeric",hour:"2-digit",minute:"2-digit",hour12:false}) : "";
  $("openUpdates").classList.toggle("notice",!!available || ready || state==="invalid" || state==="disk" || state==="repair");
  $("openUpdates").title = ready ? "已更新至 "+s.latest : available ? "有可用更新" : "检查更新";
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
    try { return await api("state"); } catch { /* try a new port */ }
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
        if (r?.event==="signin") {email="";showForm();return;}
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
    await claimSession();
    const state = await startupState();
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
  $("reveal").title = "显示密码";
  $("reveal").setAttribute("aria-label","显示密码");
}
$("reveal").onclick = () => {
  const visible = $("secret").type === "password";
  $("secret").type = visible ? "text" : "password";
  $("reveal").setAttribute("aria-pressed",visible);
  $("reveal").title = visible ? "隐藏密码" : "显示密码";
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
  authInfo("正在验证…",true);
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
    if (d.toDateString()===today.toDateString()) return "昨天";
  }
  if (!dates.has(kind)) {
    const options=full?{dateStyle:"medium",timeStyle:"short"}:kind==="time"?{hour:"2-digit",minute:"2-digit"}:
      {month:"short",day:"numeric",year:kind==="year"?"numeric":undefined};
    dates.set(kind,new Intl.DateTimeFormat("zh-CN",options));
  }
  return dates.get(kind).format(d);
}
let hintTimer, pageTimer, scrollTimer, recheckTimer, expandTimer, aheadTimer;
let partialPage=false;
function fillInbox(delay=40,attempt=0) {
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
      const r=await api("expand",{email,folder,validity,offset,background:listRows().length>=Math.min(pageTotal,30)});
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
      listCommands(r);
      updatePage(r.messages,r.total || 0,0);
      if (partialPage) {
        if (attempt<90) fillInbox(attempt<12?100:400,attempt+1);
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
function prepareMore(delay=210,attempt=0) {
  clearTimeout(aheadTimer);
  if (partialPage || !validity || filter || search || fields.since || fields.through ||
      !["inbox","sent","archive"].includes(role()) || navigator.connection?.saveData || attempt>=32) return;
  const version=revision;
  aheadTimer=setTimeout(async()=>{
    if (version!==revision || document.hidden || !navigator.onLine) return;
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
function planNext(delay=650,attempt=0,warm=false) {
  clearTimeout(pageTimer);
  if (navigator.connection?.saveData || partialPage || filter || search || fields.since || fields.through || !validity || offset+30>=pageTotal) return;
  const version=revision, stamp=mutation;
  pageTimer=setTimeout(async()=>{
    if (version!==revision || stamp!==mutation || document.hidden) return;
    if (!canCheck() || (selectedUID && !active)) {
      if (attempt<5) planNext(600,attempt+1,warm);
      return;
    }
    try {
      const r=await api("pageHint",{email,folder,validity,offset:offset+30,background:warm});
      if (version!==revision || stamp!==mutation || r.error) return;
      if (r.warning==="busy") {
        if (attempt<5) planNext(600,attempt+1,warm);
      } else if (!warm) planNext(900,0,true);
    } catch {}
  },delay);
}
let retryHint, hintCycle=0;
async function hintRows(rows,attempt=0) {
  const cycle=++hintCycle;
  clearTimeout(retryHint);
  if (!validity || !canCheck() || !rows.length || !navigator.onLine || navigator.connection?.saveData ||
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
    const visible=listRows().filter(b=>{
      const pos=b.getBoundingClientRect();
      return pos.bottom>area.top && pos.top<area.bottom;
    });
    hintRows(scroll?visible.slice(-5):visible.slice(0,5));
  },scroll?95:45);
}
$("list").addEventListener("scroll",visibleHint,{passive:true});
$("next").onpointerenter=()=>{if (!$("next").disabled) planNext(80);};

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
function item(m) {
  const button = element("div", "", m.unread ? "message unread" : "message");
  button.dataset.uid = m.uid;
  button.mail = m;
  button.commands=quickCommands();
  const top = element("div", "", "row");
  const statuses=[];
  for (const [shown,icon,cls,label] of [
    [m.answered,"reply","answered","已回复"],[m.forwarded,"forward","forwarded","已转发"],
    [m.starred,"flag","star","旗标"],[m.attachment,"paperclip","paperclip","有附件"]
  ]) {
    if (!shown) continue;
    const mark=symbol(icon);
    mark.classList.add(cls);
    mark.setAttribute("aria-hidden","true");
    top.append(mark);
    statuses.push(label);
  }
  const who = (["drafts","sent"].includes(role()) && m.to) || m.name || m.from || "未知发件人";
  const title = m.subject || "（无主题）";
  const open=element("button","","openRow");
  open.setAttribute("aria-label", [m.unread?"未读":"",...statuses,who,title].filter(Boolean).join(" "));
  top.append(element("bdi", who, "fromName"), element("time",dateOf(m)));
  const preview=element("div",m.preview || "","previewLine");
  preview.dir="auto";
  open.append(top,element("div",title,"titleLine"),preview);
  button.append(open);
  addRowTools(button,m,title);
  button.onpointerenter = e => { if (e.pointerType === "mouse") hintMessage(m,button); };
  open.onfocus = () => { if (open.matches(":focus-visible")) hintMessage(m,button); };
  button.onpointerleave = open.onblur = () => clearTimeout(hintTimer);
  button.onclick = e => {
    clearTimeout(hintTimer);
    if ((e.ctrlKey || e.metaKey) && !selecting && !$("selectBtn").disabled) selectMode(true);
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
  $("body").textContent = "连接中断，恢复后将重新读取这封邮件。";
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
  notice("正在等待网络连接…","立即重试",()=>load());
  scheduleRetry();
}
async function load(retry=false,page=false,quick=false) {
  const previous=validity;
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
  if (!retry) notice("正在收取邮件…");
  try {
    const r = await api("list", {email,folder,filter,search,...fields,offset,page,quick,reset:true,validity:page?previous:0});
    if (version !== revision) return;
    if (r.error === "changed") return start();
    if (r.error === "auth") {
      authFailed = true;
      return notice(describe(r.error),"重新验证", () => showForm());
    }
    if (r.error === "network") return listFailure();
    if (r.error) return notice(describe(r.error),"重试",() => load());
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
    if (!rows.length) notice(filter || search || fields.since || fields.through ? "没有符合条件的邮件" : "暂无邮件");
    else $("list").replaceChildren(...rows.map(item));
    $("list").scrollTop = 0;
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
  $("find").hidden = true;
  $("searchBtn").setAttribute("aria-expanded","false");
  fields={};
  $("advanced").open=false;
  $("since").value=$("through").value=$("scope").value="";
  filter = search = $("filter").value = $("query").value = "";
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
function renderFolders() {
  $("folders").replaceChildren();
  $("customFolders").replaceChildren();
  $("boxName").textContent=folderName[role()] || folder;
  const order=Object.keys(folderIcons);
  const rank=f=>f.role==="system" && f.name.toLowerCase()==="vip"?0.5:
    order.includes(f.role)?order.indexOf(f.role):order.length;
  const sorted=[...folders].sort((a,b)=>rank(a)-rank(b)||a.name.localeCompare(b.name,"zh-CN",{numeric:true}));
  for (const f of sorted) {
    const row=element("div","","navRow");
    const b=element("button","","mailbox");
    const label=folderName[f.role]||f.name;
    b.dataset.name=f.name;
    b.title=label;
    b.append(symbol(folderIcons[f.role]||"move"),element("bdi",label));
    b.onclick=()=>{
      if (narrowNav.matches) setNav(false);
      if (folder===f.name && validity) return;
      folder=f.name;
      offset=0;
      resetSearch();
      renderFolders();
      load();
    };
    row.append(b);
    if (folder===f.name) {
      b.setAttribute("aria-current","true");
      if (!f.role) {
        const edit=element("button","");
        edit.id="editFolder";
        edit.title="管理文件夹";
        edit.setAttribute("aria-label",edit.title);
        edit.setAttribute("popovertarget","customMenu");
        edit.append(symbol("more"));
        row.append(edit);
      }
    }
    $(f.role?"folders":"customFolders").append(row);
  }
}
$("find").onsubmit = e => {
  e.preventDefault();
  const since=$("since").value, through=$("through").value;
  if (since && through && since>through) return toast("开始日期不能晚于结束日期。");
  fields={scope:$("scope").value,since,through};
  search = $("query").value.trim();
  filter = $("filter").value;
  offset = 0;
  load();
};
$("query").oninput = () => { if (search && !$("query").value) $("find").requestSubmit(); };
$("filter").onchange = () => $("find").requestSubmit();
$("searchBtn").onclick = () => {
  if (!$("find").hidden) {
    const reload = search || filter || fields.since || fields.through;
    resetSearch();
    if (reload) {offset = 0; load();}
    return;
  }
  $("find").hidden = false;
  $("searchBtn").setAttribute("aria-expanded","true");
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
            r.width<width*.55 || r.height<24 || Math.abs(r.left+r.right-width)>4 ||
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
  const blob = new Blob([decode(pic.data)],{type:pic.type});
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
  if (node.localName==="style" || (attr==="style" && node.getAttribute("style")?.includes("--"))) {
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
  const bind = (node,attr,text) => {
    if (!text?.includes(pendingPixel)) return;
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
  return (src,dst,css,saved,record)=>{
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
      return;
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
    if (shared) pool.set(key,{name,text});
    if (record) record(text);
  };
}
function copyAppearance(v,src,dst,write,record) {
  const css=src.ownerDocument.defaultView.getComputedStyle(src);
  if (write) write(src,dst,css,null,record);
  if (src.localName==="img" || css.backgroundImage!=="none" || dst.style.backgroundImage) {
    setArtwork(v,src,dst,css);
    return true;
  }
  return false;
}
function basicLetter(doc) {
  return !doc.querySelector('table,style:not(:first-of-type),body style,[background],[bgcolor],[color],body[text],[style*="color" i],[style*="background" i],[style*="position:" i]') &&
    blankPaint(doc.defaultView.getComputedStyle(doc.documentElement)) &&
    blankPaint(doc.defaultView.getComputedStyle(doc.body));
}
async function buildReader(v,doc,html) {
  if (!webReader || !doc.body.computedStyleMap) return;
  const count=doc.body.getElementsByTagName("*").length;
  if (count>2000) return;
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
  v.localURLs = new Set(v.blobs.values());
  v.simple=basicLetter(doc);
  if (count>40) {
    v.styles=document.createElement("style");
    v.frame.after(v.styles);
  }
  function copy(src,depth) {
    if (depth>110) throw new Error("layout");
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
    for (const child of src.childNodes) {
      const next = copy(child,depth+1);
      if (next) dst.append(next);
    }
    return dst;
  }
  surface.classList.toggle("simple",v.simple);
  const body=copy(doc.body,0);
  surface.append(body);
  const entry=id && layouts.get(id);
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
      if (globalThis.scheduler?.yield) await scheduler.yield();
      else await new Promise(resolve=>setTimeout(resolve,0));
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
    frame.title=src.alt || "邮件图片";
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
  frame.title = "图文邮件正文";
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
    if (view.remote?.length) bindPictures(v);
    fitNow(v);
    v.readerReady=buildReader(v,frame.contentDocument,view.html).catch(()=>{
      v.styles?.remove();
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
  $("switchView").textContent = "显示纯文本";
  for (const pic of view.images || []) addPicture(v,pic);
  frame.srcdoc = resolvePictures(v,view.html);
  $("richArea").replaceChildren(frame);
  v.observer.observe($("richArea"));
  fitLetter(v);
}
const canRetryImage = reason => ["network","timeout","http","format","dns","tunnel","redirect","proxy"].includes(reason);
const imageReasons = {
  network:"无法连接图片服务器，请检查网络或系统代理",
  timeout:"连接图片服务器超时",
  http:"图片服务器没有提供文件",
  format:"图片格式不支持或文件已损坏",
  size:"图片过大",
  dns:"图片域名没有解析到可用的公网地址，请检查 DNS 或系统代理",
  tunnel:"图片域名使用了虚拟地址，但未找到对应的 TUN 路由。请检查代理的虚拟网卡或系统代理设置",
  redirect:"图片服务器重定向次数过多",
  proxy:"系统代理设置不可用，请检查代理地址",
  blocked:"目标地址受限，已阻止连接",
  missing:"请重新打开邮件"
};
// A failed candidate is not a missing picture if every use has a decoded
// alternative. Keep failures for other uses (including CSS) and later resizes.
function missingPictures(v) {
  return [...v.failed.keys()].filter(id=>{
    const nodes=v.nodes?.get(id);
    if (!nodes?.size || v.backgroundKeys.has(id)) return true;
    for (const node of nodes) {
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
  $("pictureInfo").textContent = v.busy ? "正在加载图片…" :
    missing.length ? missing.length+" 张图片未能加载 · "+reasons.map(r => imageReasons[r]).join("，") : "";
  button.title = $("pictureInfo").textContent;
  button.setAttribute("aria-label",button.title+"，查看详情");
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
async function loadPictures(v,keys) {
  if (v.busy || v !== currentView) return;
  v.busy = true;
  const queue = [...keys];
  showPictureStatus(v);
  // Both transports return independent images as soon as they arrive.
  async function worker() {
    while (queue.length && v === currentView) {
      const id=nextPicture(v,queue);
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
  await Promise.all(Array.from({length:Math.min(5,keys.length)},worker));
  v.busy = false;
  if (v===currentView) fitLetter(v);
  showPictureStatus(v);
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
  if ($("richArea").hidden && !$("body").firstChild) showPlain(active.body || "无纯文本正文");
  $("body").hidden = !$("richArea").hidden;
  $("switchView").textContent = $("richArea").hidden ? "显示图文" : "显示纯文本";
  showPictureStatus(currentView);
  if (!$("richArea").hidden) fitLetter(currentView);
};

// A read receipt belongs to a message on this page, not to the reader
// selection. A later explicit flag change supersedes any older receipt.
const seenEdits = new Map();
let flagClock = 0, selectedUID = 0;
function markRow(m,unread,waiting=false) {
  const edit = {unread,waiting,stamp:++flagClock};
  seenEdits.set(m.uid,edit);
  m.unread = unread;
  const row = $("list").querySelector('[data-uid="'+m.uid+'"]');
  if (row) {
    row.mail.unread = unread;
    row.classList.toggle("unread",unread);
    const open=row.querySelector(".openRow");
    open.setAttribute("aria-label",(unread?"未读 ":"")+open.getAttribute("aria-label").replace(/^未读 /,""));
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
async function readSelected(key,pick) {
  await Promise.resolve();
  if (pick!==selection) return null;
  lastPick=Math.max(lastPick+1,Math.floor((performance.timeOrigin+performance.now())*1000));
  return api("read",{...key,pick:lastPick});
}
function updateActions(m) {
  $("flag").querySelector("span").textContent = m.starred ? "取消旗标" : "旗标";
  $("seen").querySelector("span").textContent = m.unread ? "将邮件标记为已读" : "将邮件标记为未读";
}
// Thousands of plain-text lines can take longer to lay out than to
// retrieve. Put every character in the DOM immediately, keep the first
// lines visible and let Edge lay out distant paragraphs as needed. Finish
// in small groups while idle so readers using innerText see the full body.
function showPlain(text) {
  const body=$("body");
  const lines=text.length>=16384 && globalThis.requestIdleCallback && CSS.supports("contain-intrinsic-block-size","auto 1lh") ? text.split("\n") : null;
  if (!lines || lines.length<=320) {
    body.textContent=text;
    return;
  }
  const size=Math.max(160,Math.ceil(lines.length/64));
  const parts=document.createDocumentFragment();
  for (let from=0;from<lines.length;from+=size) {
    const end=Math.min(from+size,lines.length);
    const chunk=lines.slice(from,end).join("\n")+(end<lines.length?"\n":"");
    if (!chunk) break;
    const span=element("span",chunk,"textSlice");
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
  for (const [title,list] of [["收件人",d.to],["抄送",d.cc],["密送",showHidden && d.bcc],["回复给",reply]]) {
    if (!list) continue;
    const line=element("div","");
    const names=list.split(/,\s*/);
    line.append(element("span",title+"："),element("bdi",names[0]));
    if (names.length>1) {
      const more=element("button","另 "+(names.length-1)+" 位","addresses");
      more.type="button";
      more.setAttribute("aria-expanded","false");
      const rest=element("bdi","、"+names.slice(1).join("、"));
      rest.hidden=true;
      more.onclick=()=>{
        rest.hidden=!rest.hidden;
        more.setAttribute("aria-expanded",String(!rest.hidden));
        more.textContent=rest.hidden?"另 "+(names.length-1)+" 位":"收起";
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
  resetHeaders();
  resetView();
  const pick = ++selection, listRevision = revision, stamp = flagClock;
  selectedUID = m.uid;
  failedRead = null;
  active = null;
  document.querySelector(".message.active")?.classList.remove("active");
  button.classList.add("active");
  $("inbox").classList.add("reading");
  $("empty").hidden = true;
  document.querySelector("article").hidden = false;
  $("reader").scrollTop = 0;
  $("subject").textContent = m.subject || "（无主题）";
  $("name").textContent = m.name || m.from || "未知发件人";
  const initials=(m.name || m.from || "").trim().split(/\s+/u);
  $("initial").textContent=(initials[0].match(/[\p{L}\p{N}]/u)?.[0] || "?").toUpperCase()+
    (initials.length>1 && /^[a-z]/i.test(initials[0]) ? (initials.at(-1).match(/^[a-z]/i)?.[0] || "").toUpperCase() : "");
  $("from").textContent = m.name ? m.from : "";
  $("time").textContent = dateOf(m,true);
  $("body").textContent = "";
  const loading = setTimeout(() => {
    if (pick === selection && !active) $("body").textContent = "正在读取正文…";
  },180);
  $("clip").hidden = true;
  $("downloads").replaceChildren();
  $("recipients").textContent = "";
  for (const id of ["reply","replyAll","edit","forward","more","move","trash"]) $(id).hidden = true;
  try {
    const key = {email,folder,uid:m.uid,validity};
    const r = await readSelected(key,pick);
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
    // Backfill for servers that omitted BODYSTRUCTURE in the list.
    if (d.files?.length && !m.attachment) {
      m.attachment=true;
      const row=$("list").querySelector('[data-uid="'+m.uid+'"]');
      if (row) {
        const next=item(m);
        next.classList.add("active");
        const focused=row.contains(document.activeElement);
        row.replaceWith(next);
        if (focused) next.querySelector(".openRow").focus({preventScroll:true});
        button=next;
      }
    }
    active = {m,key,d,body:r.body || "",clipped:r.clipped};
    $("clip").hidden = !r.clipped;
    // Keep the plain part for quoting. Avoid splitting thousands of lines
    // into hidden nodes unless the reader actually switches to plain text.
    if (r.view?.html) {
      $("body").textContent="";
      showRich(r.view,key);
    } else showPlain(active.body || "无纯文本正文");
    if (r.warning === "unseen") toast(messages.unseen);
    showRecipients(m,d);
    const row=$("list").querySelector('[data-uid="'+m.uid+'"]');
    if (row && !row.mail.preview && active.body) {
      setPreview(row,Array.from(active.body.slice(0,1024).replace(/[\p{Cf}]/gu,"").replace(/\s+/g," ").trim()).slice(0,96).join(""));
    }
    for (const f of d.files || []) {
      const size=f.size ? formatBytes(f.size) : f.approx ? "约 "+formatBytes(f.approx) : "";
      const label="↓ "+f.name+(size?"　"+size:"");
      const b = element("button",label);
      b.title = "下载 " + f.name;
      b.onclick = async () => {
        b.disabled = true;
        try {
          b.textContent = "等待下载　"+f.name;
          const file = await fetchFile(key,f.part,p=>{
            b.textContent = "↓ "+p+"%　"+f.name;
          });
          const url = URL.createObjectURL(file);
          const link = document.createElement("a");
          link.download = file.name;
          link.href = url;
          link.click();
          setTimeout(() => URL.revokeObjectURL(url),30000);
        } catch (e) {toast(e.message==="offline" ? messages.attachment : e.message);}
        finally {b.disabled = false; b.textContent = label;}
      };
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
  $("menuDelete").querySelector("span").textContent=trash?"永久删除…":"删除邮件";
  $("trash").hidden=$("batchTrash").hidden=!archive && !canDelete;
  $("batchTrash").textContent=archive?"归档":trash?"永久删除":"废纸篓";
  $("trash").title=archive?"归档邮件":trash?"永久删除…":"删除邮件";
  $("trash").setAttribute("aria-label",$("trash").title);
  $("trash").replaceChildren(symbol(archive?"box":"bin"));
  $("restore").hidden=$("batchRestore").hidden=!restore;
  $("restore").querySelector("span").textContent=$("batchRestore").textContent=role()==="junk"?"报告非垃圾邮件":"将邮件移至收件箱";
  $("junk").hidden=$("batchJunk").hidden=!canMoveTo("junk");
  $("move").hidden=$("menuMove").hidden=$("batchMove").hidden=!allowMove || folders.length<2;
  $("seen").hidden=$("batchRead").hidden=$("batchUnread").hidden=!allowFlags;
  $("flag").hidden=$("batchStar").hidden=$("batchUnstar").hidden=!allowStar;
  $("batchMore").hidden=!$("batchMenu").querySelector("button:not([hidden])");
  for (const id of ["Reply","ReplyAll","Forward"]) $("menu"+id).hidden=$(id[0].toLowerCase()+id.slice(1)).hidden;
  $("downloadMail").hidden=!!active?.clipped;
  $("more").hidden=!active;
}
$("archiveOption").onclick=()=>{
  preferArchive=!preferArchive;
  $("archiveOption").setAttribute("aria-checked",String(preferArchive));
  if (active || selecting) showCommands();
};
function listCommands(r) {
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
  $("batchCount").textContent=checked.size?"已选 "+checked.size+" 封":"本页全选";
  for (const id of ["batchMore","batchMove","batchTrash"]) $(id).disabled=!checked.size || changing;
}
function selectMode(on) {
  selecting=on;
  checked.clear();
  $("list").classList.toggle("selecting",on);
  $("selectBtn").setAttribute("aria-pressed",String(on));
  $("selectBtn").title=on?"取消选择":"选择邮件";
  $("batch").hidden=!on;
  if (on) showCommands();
  syncBatch();
}
function toggleRow(m,on) {
  if (on) checked.add(m.uid);
  else checked.delete(m.uid);
  syncBatch();
}
$("selectBtn").onclick=()=>selectMode(!selecting);
$("allRows").onchange=()=>{
  checked.clear();
  if ($("allRows").checked) for (const b of listRows()) checked.add(b.mail.uid);
  syncBatch();
};
function addRowTools(button,m,title) {
  const box=element("input","","pickRow");
  box.type="checkbox";
  box.setAttribute("aria-label","选择 "+title);
  box.checked=checked.has(m.uid);
  box.onclick=e=>e.stopPropagation();
  box.onchange=()=>toggleRow(m,box.checked);
  button.append(box);
  if (!quickCommands()) return;
  const quick=element("button","","quick");
  quick.append(symbol("more"));
  quick.title="快速操作";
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
    if (allowStar) add(m.starred?"取消旗标":"旗标",()=>change(m.starred?"unstar":"star",undefined,[m]));
    if (allowFlags) add(m.unread?"标记为已读":"标记为未读",()=>change(m.unread?"read":"unread",undefined,[m]));
    if (allowMove && folders.length>1) add("移动邮件…",()=>moveItems([m]));
    if (canMoveTo("archive")) add("归档邮件",()=>change("move",special("archive"),[m]));
    if (canMoveTo("inbox")) add(role()==="junk"?"报告非垃圾邮件":"移到收件箱",()=>change("move",special("inbox"),[m]));
    if (canMoveTo("junk")) add("将邮件移至垃圾邮件",()=>change("move",special("junk"),[m]));
    if (canMoveTo("trash") || allowPurge) add(allowPurge?"永久删除…":"删除邮件",()=>deleteItems([m]),true);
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
  else if (!n) notice(filter || search || fields.since || fields.through ? "没有符合条件的邮件" : "暂无邮件");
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
      for (const m of items) removeMoved(m.uid);
      afterMove();
      const f=folders.find(f=>f.name===destination);
      toast(action==="purge"?"已永久删除 "+items.length+" 封邮件":"已移到“"+(folderName[f?.role]||destination)+"”",2600);
    } else {
      for (const m of items) {
        if (action==="star" || action==="unstar") m.starred=action==="star";
        else markRow(m,action==="unread");
        const previous=$("list").querySelector('[data-uid="'+m.uid+'"]');
        if (previous) {
          const next=item(m);
          next.classList.toggle("active",previous.classList.contains("active"));
          previous.replaceWith(next);
        }
        if (active?.m.uid===m.uid) {
          active.m.starred=m.starred;
          updateActions(active.m);
        }
        if ((filter==="starred" && !m.starred) || (filter==="unread" && !m.unread) || (filter==="read" && m.unread)) refreshQueued=true;
      }
    }
    if (selecting) selectMode(false);
  } catch {toast(messages.action);}
  finally {changing=false; $("more").disabled=false; syncBatch(); flushRefresh();}
}
function deleteItems(items) {
  if (role()!=="trash") return change("move",special("trash"),items);
  if (allowPurge) confirmAction("永久删除 "+items.length+" 封邮件？","这些邮件将从 iCloud 废纸篓中移除，无法恢复。","永久删除",()=>change("purge",undefined,items));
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
  $("headers").querySelector("span").textContent="显示所有标头";
}
$("headers").onclick=async()=>{
  if (!$("allHeaders").hidden) return resetHeaders();
  const pick=selection;
  $("headers").disabled=true;
  try {
    const r=await api("headers",active.key);
    if (pick!==selection) return;
    if (r.error) return toast(describe(r.error));
    $("allHeaders").textContent=r.body+(r.clipped?"\n（标头过长，已截断）":"");
    $("allHeaders").hidden=false;
    $("headers").querySelector("span").textContent="显示默认标头";
  } catch {toast(messages.network);}
  finally {if (pick===selection) $("headers").disabled=false;}
};
$("print").onclick=()=>window.print();
$("downloadMail").onclick=async()=>{
  if (!active) return;
  const key=active.key;
  $("downloadMail").disabled=true;
  try {
    const file=await fetchFile(key,0,()=>{});
    const link=document.createElement("a");
    link.href=URL.createObjectURL(file);
    link.download=file.name;
    link.click();
    setTimeout(()=>URL.revokeObjectURL(link.href),30000);
  } catch(e) {toast(e.message==="offline"?messages.attachment:e.message);}
  finally {$("downloadMail").disabled=false;}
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
      if (!r.total) return toast("废纸篓为空。");
      return confirmAction("清空废纸篓？","将永久删除废纸篓中的 "+r.total+" 封邮件，无法恢复。","永久删除",()=>manageFolder("empty",undefined,r.next));
    }
    mutation++;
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
  $("folderTitle").textContent=rename?"重命名或移动文件夹":"新建文件夹";
  $("folderInput").setCustomValidity("");
  $("folderInput").oninput=()=>$("folderInput").setCustomValidity("");
  $("folderInput").value=rename?folder.slice(i<0?0:i+separator.length):"";
  $("parentFolder").hidden=!separator;
  $("parentFolder").replaceChildren(new Option("顶层文件夹",""),...folders.filter(f=>!f.role && (!rename || (f.name!==folder && !f.name.startsWith(folder+separator)))).map(folderOption));
  $("parentFolder").value=rename?parent:"";
  $("folderForm").onsubmit=e=>{
    e.preventDefault();
    const name=$("folderInput").value.trim(), path=$("parentFolder").value;
    if (!name || /[*%]/.test(name) || (separator && name.includes(separator))) {
      $("folderInput").setCustomValidity("请填写名称，避开 *、% 和文件夹分隔符。");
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
$("deleteFolder").onclick=()=>confirmAction("删除空文件夹？","将从 iCloud 删除“"+folder+"”。若仍有邮件或子文件夹，操作会停止。","删除",()=>manageFolder("delete"));
$("emptyTrash").onclick=()=>manageFolder("preview");
$("readFolder").onclick=()=>confirmAction("全部标为已读？","这会将当前文件夹中所有页面的未读邮件标为已读，包括筛选范围外的邮件。","全部标为已读",()=>manageFolder("readAll"),false);

function decode(str) {
  if (Uint8Array.fromBase64) return Uint8Array.fromBase64(str);
  const data = atob(str), bytes = new Uint8Array(data.length);
  for (let i=0; i<data.length; i++) bytes[i]=data.charCodeAt(i);
  return bytes;
}
// Keep one ordered IMAP decoder per window. A ticket only advances when
// the previous chunk reached this page. Never save a partial file.
let downloadQueue = Promise.resolve();
function fetchFile(key,part,onProgress,stage = null) {
  const run = async () => {
    let offset = 0, ticket = "", name;
    const chunks = [];
    do {
      if (email !== key.email) throw new Error(messages.changed);
      const req = {...key,part,chunked:true,offset,ticket};
      const r = stage
        ? await api("stageAttachment",{...req,staged:stage.ticket,at:stage.offset})
        : await api("download",req);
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
      onProgress(ticket ? Math.min(99,r.progress || 0) : 100);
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
let composeSource;
let files = [], replyID = "", dirty = false, sending = false, uncertainSend = false;
function resetWrite() {
  composeSource=null;
  uncertainSend = false;
  files = [];
  replyID = "";
  dirty = false;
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
  return {to:$("to").value,cc:$("cc").value,bcc:$("bcc").value,subject:$("title").value,body:$("text").value,replyID,files:[]};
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
  const label = (approximate?"附件约 ":"附件合计 ")+formatBytes(total);
  const warn = (estimateOnly=false) => {
    overLimit = !estimateOnly;
    out.classList.add("over");
    out.textContent = estimateOnly ? "整封邮件可能超过 20 MB，发送前会核对实际大小。" :
      "预计整封邮件超过 20 MB，请移除部分附件或缩短正文。";
  };
  if (overLimit) return warn();
  out.textContent = unknown ? "部分附件大小未知，发送前会核对实际大小。" : label;
  sizeTimer=setTimeout(async ()=>{
    if (seq!==sizeRevision || sending || !$("write").open) return;
    const compose = composeText();
    compose.files = files.map(f=>({name:f.name,size:f.size || f.approx || 0}));
    try {
      const r=await api("estimate",{email,compose});
      if (seq!==sizeRevision || sending || !$("write").open) return;
      if (r.error==="mailSize") return warn(approximate);
      if (!unknown && r.estimated) out.textContent = label+"　·　整封约 "+formatBytes(r.estimated)+" / 20 MB";
    } catch { /* Sending always repeats the check on the full message. */ }
  },160);
}
function showFiles() {
  $("uploads").replaceChildren(...files.map((f,i)=>{
    const b = element("button","");
    const name=element("span",f.name,"fileName");
    name.dir="auto";
    b.append(name);
    if (!f.key || f.size || f.approx) b.append(element("span",f.approx?"约 "+formatBytes(f.approx):formatBytes(f.size),"bytes"));
    b.append(element("span","×"));
    b.title = "移除 " + f.name;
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
  if (!images.length) return;
  e.preventDefault();
  addFiles(images.map((f,i)=>f.name==="image.png" ?
    new File([f],"截图-"+Date.now()+"-"+(i+1)+".png",{type:f.type}) : f));
});
function expand() {
  $("ccRow").hidden = $("bccRow").hidden = false;
  $("expand").hidden = true;
}
function compose(mode) {
  resetWrite();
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
      } else {
        $("title").value = "Fwd: " + title;
        $("text").value = "\n\n---------- 转发邮件 ----------\n发件人　"+m.from+"\n日期　"+dateOf(m,true)+"\n主题　"+title+"\n\n"+body;
      }
      files = (d.files || []).map(f=>({...f,key}));
      showFiles();
    }
  }
  $("write").showModal();
  $($("to").value ? "text":"to").focus();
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
$("close").onclick = () => {
  if (sending || (dirty && !window.confirm("要放弃尚未保存的邮件吗？"))) return;
  $("write").close();
  resetWrite();
};
window.addEventListener("beforeunload", e => {
  if (dirty || sending) {e.preventDefault(); e.returnValue="";}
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
        writeStatus("正在读取转发附件　"+p+"%",true);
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
      writeStatus("正在准备附件　"+Math.floor(100*pos/payload.size)+"%",true);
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
async function submit(draft,confirmed=false) {
  if (sending || $("resend").open || !$("write").open) return;
  if (overLimit || tooLarge()) {
    $("fileSize").scrollIntoView({block:"nearest"});
    return;
  }
  if (!draft && ![$("to"),$("cc"),$("bcc")].some(el=>el.value.trim())) return writeStatus(messages.recipient);
  if (!draft && !confirmed && !$("title").value.trim() && !window.confirm("确定发送无主题邮件？")) return;
  if (!draft && uncertainSend && !confirmed) return $("resend").showModal();
  sending = true;
  const sender = email;
  const controls = $("write").querySelectorAll("button,input,textarea");
  controls.forEach(b=>b.disabled=true);
  const stage = {sender,ticket:"",offset:0,remaining:messageLimit};
  let submitted = false;
  try {
    const compose = composeText();
    await collectFiles(compose,stage);
    writeStatus(draft?"正在保存…":"正在发送…",true);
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
    if (original) queueMicrotask(()=>showReplyStatus(original));
    toast(draft?"已保存为新草稿":r.warning?"邮件已发出，未能确认“已发送”中的副本。请勿重复发送。":"邮件已发出");
    if (role()===(draft?"drafts":"sent")) {offset=0;load();}
  } catch (e) {
    if (submitted && !draft) uncertainSend = true;
    const reason = Object.values(messages).includes(e.message) ? e.message : messages.attachment;
    writeStatus(submitted ? (draft?messages.draft:messages.uncertain) : reason);
  } finally {
    if (!submitted && stage.ticket) api("discardUpload",{email:sender,ticket:stage.ticket}).catch(()=>{});
    sending=false;
    controls.forEach(b=>b.disabled=false);
  }
}
$("cancelResend").onclick = () => $("resend").close();
$("doResend").onclick = () => { $("resend").close(); submit(false,true); };
$("send").onclick = () => submit(false);
$("draft").onclick = () => submit(true);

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
    loginStatus("已删除本机凭据。", true);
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
      showForm("本机账户已更改，请重新打开 MAIL。");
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
function updatePage(rows,total,stamp=flagClock) {
  const list = $("list"), old = [...list.querySelectorAll(".message")];
  const previous = new Map(old.map(b=>[b.dataset.uid,b]));
  const scroll = list.scrollTop;
  const listTop = list.getBoundingClientRect().top;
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
    if (b && b.commands===quickCommands() && b.classList.contains("unread")===m.unread &&
        !!b.querySelector(".answered")===!!m.answered && !!b.querySelector(".forwarded")===!!m.forwarded &&
        !!b.querySelector(".star")===m.starred && !!b.querySelector(".paperclip")===!!m.attachment &&
        b.querySelector("time").textContent===dateOf(m)) return b;
    const next = item(m);
    next.classList.toggle("active",selected);
    return next;
  });
  if (!items.length) notice(filter || search || fields.since || fields.through ? "没有符合条件的邮件" : "暂无邮件");
  else if (items.length!==old.length || items.some((b,i)=>old[i]!==b)) {
    list.replaceChildren(...items);
    if (focus) items.find(b=>b.dataset.uid===focus)?.querySelector(".openRow").focus({preventScroll:true});
    const same = anchor && items.find(b=>b.dataset.uid===anchor.dataset.uid);
    list.scrollTop = same ? list.scrollTop+same.getBoundingClientRect().top-top : scroll;
  }
  for (const [uid,edit] of seenEdits) {
    if (!edit.waiting && edit.stamp<=stamp) seenEdits.delete(uid);
  }
  pageCounts(total,rows.length);
}
let pageTotal = 0;
function pageCounts(total,n) {
  pageTotal = total;
  syncBatch();
  $("count").textContent = partialPage && n<Math.min(30,total) ? "已加载 "+n+" / "+total+" 封" : total<=30 ? total+" 封邮件" : (offset+1)+" – "+(offset+n)+" / "+total;
  $("prev").hidden = $("next").hidden = total<=30;
  $("prev").disabled = offset===0;
  $("next").disabled = offset+30>=total;
}
async function refreshList(manual=false,recovery=false) {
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
    const r = await api("list",{email,folder,filter,search,...fields,offset,background:!manual});
    if (version!==revision) return;
    // Changing the selection doesn't obsolete the folder list. A move or
    // flag change does, so coalesce a single fresh read after it settles.
    if (before!==mutation || changing) { refreshQueued = true; return; }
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
    listCommands(r);
    lastCheck = Date.now();
    authFailed = false;
    updatePage(rows,r.total || 0,stamp);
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
start();
