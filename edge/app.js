"use strict";
const $ = id => document.getElementById(id);
const extension = location.protocol === "chrome-extension:";
let favoriteTip = extension && location.hash === "#favorite";
if (favoriteTip) history.replaceState(null, "", location.pathname);
let token = "";
if (!extension && location.hostname === "127.0.0.1") {
  const fragment = location.hash.slice(1);
  if (fragment) {
    history.replaceState(null, "", "/");
    if (/^[a-f0-9]{64}$/.test(fragment)) sessionStorage.setItem("window", fragment);
  }
  token = sessionStorage.getItem("window") || "";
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
    signal, body:JSON.stringify(req)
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
  action:"操作未确认，请先刷新并检查文件夹。",
  decode:"无法读取这封邮件的正文。"
};
const describe = key => messages[key] || "操作失败，请重试。";
let email = "", filter = "", search = "", offset = 0, validity = 0;
const folderName = {inbox:"收件箱", sent:"已发送", trash:"废纸篓", drafts:"草稿", archive:"归档", junk:"垃圾邮件"};
let folder = "INBOX", folders = [], active, allowMove, allowFlags;
let revision = 0, selection = 0, busy = false;

function clearMail() {
  resetView();
  clearSecret();
  revision++;
  selection++;
  $("list").replaceChildren();
  resetSearch();
  active = null;
  $("downloads").replaceChildren();
  $("folders").replaceChildren(new Option("收件箱","INBOX"));
  folders = [];
  folder = "INBOX";
  resetWrite();
  $("count").textContent = "";
  $("toast").hidden = true;
  $("inbox").classList.remove("reading");
  document.querySelector("article").hidden = true;
  $("empty").hidden = false;
  for (const id of ["name","subject","body","from","time","email","recipients"]) $(id).textContent = "";
}
function showForm(reason = "") {
  clearMail();
  $("onboard").hidden = false;
  $("inbox").hidden = true;
  $("login").hidden = false;
  $("unavailable").hidden = true;
  $("backToInbox").hidden = !email;
  $("address").value = email;
  loginStatus(reason);
}
function offline(message) {
  for (const d of document.querySelectorAll("dialog[open]")) d.close();
  email = "";
  showForm();
  $("login").hidden = true;
  $("unavailable").hidden = false;
  $("reason").textContent = message || (extension ?
    "无法连接本机程序。请关闭 MAIL 标签页，双击从 GitHub 下载的最新版 MAIL 程序，再打开收藏的 MAIL。" :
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
  load(extension ? 0 : -1);
  if (favoriteTip) {
    favoriteTip = false;
    toast("按 Ctrl+D，把 MAIL 保存到 Edge 收藏夹。", 12000);
  }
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
async function start() {
  try {
    const state = await startupState();
    if (state.error) return offline(describe(state.error));
    email = state.email || "";
    if (email) showMail();
    else showForm();
    setTimeout(backgroundUpdate,1500);
  } catch { offline(); }
}
$("retry").onclick = start;
$("backToInbox").onclick = showMail;
$("login").onsubmit = async e => {
  e.preventDefault();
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
  if (busy || !$("auth").open) return;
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
    showMail();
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
function dateOf(m, full = false) {
  const d = new Date(m.date * 1000);
  if (isNaN(d) || d.getFullYear()<1900) return "";
  if (full) return d.toLocaleString("zh-CN",{dateStyle:"medium",timeStyle:"short"});
  if (d.toDateString() === new Date().toDateString()) return d.toLocaleTimeString("zh-CN",{hour:"2-digit",minute:"2-digit"});
  return d.toLocaleDateString("zh-CN",{month:"short",day:"numeric",year:d.getFullYear()!==new Date().getFullYear()?"numeric":undefined});
}
let hintTimer;
function hintMessage(m,button) {
  clearTimeout(hintTimer);
  const page = revision;
  if (button.classList.contains("active") || !["inbox","sent","archive"].includes(role())) return;
  hintTimer = setTimeout(() => {
    if (page !== revision || document.hidden || !button.isConnected || button.classList.contains("active")) return;
    api("hint",{email,folder,validity,uid:m.uid}).catch(() => {});
  },140);
}
function item(m) {
  const button = element("button", "", m.unread ? "message unread" : "message");
  button.dataset.uid = m.uid;
  const top = element("div", "", "row");
  if (m.starred) {
    const star = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    const use = document.createElementNS(star.namespaceURI, "use");
    use.setAttribute("href","#star");
    star.append(use);
    top.append(star);
  }
  const who = (["drafts","sent"].includes(role()) && m.to) || m.name || m.from || "未知发件人";
  const title = m.subject || "（无主题）";
  button.setAttribute("aria-label", [m.unread?"未读":"",m.starred?"星标":"",who,title].join(" "));
  top.append(element("bdi", who, "fromName"), element("time",dateOf(m)));
  button.append(top,element("div",title,"titleLine"));
  button.onpointerenter = e => { if (e.pointerType === "mouse") hintMessage(m,button); };
  button.onfocus = () => { if (button.matches(":focus-visible")) hintMessage(m,button); };
  button.onpointerleave = button.onblur = () => clearTimeout(hintTimer);
  button.onclick = () => { clearTimeout(hintTimer); read(m,button); };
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
const startupDelays = [1500, 4000, 10000, 20000];
let retryInbox;
window.addEventListener("online", () => retryInbox?.());
async function load(attempt = -1) {
  retryInbox = null;
  resetView();
  const version = ++revision;
  selection++;
  active = null;
  $("inbox").classList.remove("reading");
  document.querySelector("article").hidden = true;
  $("empty").hidden = false;
  $("body").textContent = $("count").textContent = "";
  $("prev").hidden = $("next").hidden = true;
  $("refreshBtn").disabled = $("prev").disabled = $("next").disabled = true;
  notice("正在收取邮件…");
  try {
    const r = await api("list", {email,folder,filter,search,offset});
    if (version !== revision) return;
    if (r.error === "changed") return start();
    if (r.error === "auth") return notice(describe(r.error),"重新验证", () => showForm());
    // At boot the local vault may be ready before Wi-Fi. Only retry this
    // initial inbox read, never an authentication failure or a write.
    if (r.error === "network" && attempt >= 0) {
      const retry = () => {
        if (version === revision && email && !$("inbox").hidden) load(attempt+1);
      };
      retryInbox = retry;
      if (attempt < startupDelays.length) {
        notice("正在等待网络连接…","立即重试",retry);
        setTimeout(retry, startupDelays[attempt]);
      } else {
        notice(describe(r.error),"重试",() => load(0));
      }
      return;
    }
    if (r.error) return notice(describe(r.error),"重试",() => load());
    if (r.folders?.length) {
      folders = r.folders;
      $("folders").replaceChildren(...folders.map(folderOption));
      $("folders").value = folder;
    }
    allowMove = !!r.move;
    allowFlags = !!r.flags;
    validity = r.validity;
    const rows = r.messages || [], total = r.total || 0;
    if (!rows.length && offset) {offset = 0; return load();}
    if (!rows.length) notice(filter || search ? "没有符合条件的邮件" : "暂无邮件");
    else $("list").replaceChildren(...rows.map(item));
    $("list").scrollTop = 0;
    $("count").textContent = total <= 30 ? total + " 封邮件" : (offset + 1) + " – " + (offset + rows.length) + " / " + total;
    $("prev").hidden = $("next").hidden = total <= 30;
    $("prev").disabled = offset === 0;
    $("next").disabled = offset + 30 >= total;
  } catch { if (version === revision && !$("write").open) offline(); }
  finally { if (version === revision) $("refreshBtn").disabled = false; }
}
function resetSearch() {
  $("find").hidden = true;
  $("searchBtn").setAttribute("aria-expanded","false");
  filter = search = $("filter").value = $("query").value = "";
}
$("folders").onchange = () => {
  folder = $("folders").value;
  offset = 0;
  resetSearch();
  load();
};
$("find").onsubmit = e => {
  e.preventDefault();
  search = $("query").value.trim();
  filter = $("filter").value;
  offset = 0;
  load();
};
$("query").oninput = () => { if (search && !$("query").value) $("find").requestSubmit(); };
$("filter").onchange = () => $("find").requestSubmit();
$("searchBtn").onclick = () => {
  if (!$("find").hidden) {
    const reload = search || filter;
    resetSearch();
    if (reload) {offset = 0; load();}
    return;
  }
  $("find").hidden = false;
  $("searchBtn").setAttribute("aria-expanded","true");
  $("query").focus();
};
$("prev").onclick = () => {offset = Math.max(0,offset-30); load();};
$("next").onclick = () => {offset += 30; load();};
$("refreshBtn").onclick = () => {offset = 0; load();};
$("back").onclick = () => $("inbox").classList.remove("reading");

// The only HTML sink is a scriptless frame. Its document has a separate CSP,
// and sees neither the login form nor the application's styles.
let currentView;
function resetView() {
  const v = currentView;
  currentView = null;
  if (v) {
    v.abort.abort();
    v.observer.disconnect();
    cancelAnimationFrame(v.animation);
    for (const url of v.blobs.values()) URL.revokeObjectURL(url);
  }
  if ($("picturePanel").matches(":popover-open")) $("picturePanel").hidePopover();
  $("richArea").replaceChildren();
  $("richArea").hidden = $("switchView").hidden = $("pictureStatus").hidden = true;
  $("body").hidden = false;
}
function fitLetter(v) {
  cancelAnimationFrame(v.animation);
  v.animation = requestAnimationFrame(() => {
    if (v !== currentView || $("richArea").hidden) return;
    const f = v.frame, doc = f.contentDocument;
    if (!doc?.body || !f.clientWidth) return;
    const root = doc.documentElement;
    root.style.setProperty("zoom","1","important");
    f.style.height = "1px";
    const natural = root.scrollWidth;
    if (natural > f.clientWidth + 1) {
      // Fixed-width newsletters are common. Keep their column layout intact.
      root.style.setProperty("zoom",String(Math.max(.4,f.clientWidth/natural)),"important");
    }
    f.style.height = Math.min(100000,Math.max(32,root.scrollHeight + 2)) + "px";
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
function bindPictures(v) {
  const doc = v.frame.contentDocument;
  v.bindings = [];
  const bind = (node,attr,text) => {
    if (!text?.includes(pendingPixel)) return;
    const template = text.replaceAll(pendingPixel,"");
    v.bindings.push(() => {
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
    });
  };
  for (const node of doc.querySelectorAll("style,[style],[src],[srcset],[background]")) {
    if (node.localName === "style") bind(node,null,node.textContent);
    for (const attr of ["style","src","srcset","background"]) bind(node,attr,node.getAttribute(attr));
  }
  updatePictures(v);
}
function updatePictures(v) {
  if (v !== currentView) return;
  for (const apply of v.bindings) apply();
  fitLetter(v);
}
function showRich(view,key) {
  const frame = document.createElement("iframe");
  frame.title = "图文邮件正文";
  frame.referrerPolicy = "no-referrer";
  // allow-same-origin lets the parent measure height. Scripts, form submission,
  // top navigation, frames and automatic downloads remain disabled.
  frame.setAttribute("sandbox","allow-same-origin allow-popups allow-popups-to-escape-sandbox");
  const v = {frame,blobs:new Map(),bytes:0,abort:new AbortController(),width:0,
             bindings:[],key,ticket:view.ticket,failed:new Map(),busy:false};
  currentView = v;
  frame.onload = () => {
    if (v !== currentView || !frame.contentDocument?.body) return;
    frame.contentDocument.addEventListener("load",() => {
      if (v === currentView) fitLetter(v);
    },true);
    bindPictures(v);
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
  if (Array.isArray(view.remote) && view.remote.length) loadPictures(v,view.remote);
}
const canRetryImage = reason => ["network","timeout","http","format","dns","redirect","proxy"].includes(reason);
const imageReasons = {
  network:"无法连接图片服务器，请检查网络或系统代理",
  timeout:"连接图片服务器超时",
  http:"图片服务器没有提供文件",
  format:"图片格式不支持或文件已损坏",
  size:"图片过大",
  dns:"当前网络没有返回可用的公网地址，请检查 DNS 或系统代理",
  redirect:"图片服务器重定向次数过多",
  proxy:"系统代理设置不可用，请检查代理地址",
  blocked:"目标地址受限，已阻止连接",
  missing:"请重新打开邮件"
};
function showPictureStatus(v) {
  if (v !== currentView) return;
  const reasons = [...new Set(v.failed.values())];
  const button = $("pictureStatus");
  button.hidden = $("richArea").hidden || !v.failed.size;
  if (button.hidden && $("picturePanel").matches(":popover-open")) $("picturePanel").hidePopover();
  $("retryPictures").hidden = v.busy || !reasons.some(canRetryImage);
  $("pictureInfo").textContent = v.busy ? "正在加载图片…" :
    v.failed.size ? v.failed.size+" 张图片未能加载 · "+reasons.map(r => imageReasons[r]).join("，") : "";
  button.title = $("pictureInfo").textContent;
  button.setAttribute("aria-label",button.title+"，查看详情");
}
$("picturePanel").addEventListener("beforetoggle", e => {
  if (e.newState !== "open") return;
  const rect = $("pictureStatus").getBoundingClientRect();
  $("picturePanel").style.top = Math.max(8, Math.min(innerHeight-190,rect.bottom+6))+"px";
  $("picturePanel").style.right = Math.max(12, Math.min(innerWidth-356,innerWidth-rect.right))+"px";
});
async function loadPictures(v,keys) {
  if (v.busy || v !== currentView) return;
  v.busy = true;
  const queue = [...keys];
  showPictureStatus(v);
  // Both transports return independent images as soon as they arrive.
  async function worker() {
    while (queue.length && v === currentView) {
      const batch = queue.splice(0,1);
      if (v.bytes >= pictureLimit) {
        for (const id of batch) v.failed.set(id,"size");
        continue;
      }
      try {
        const r = await api("pictures",{...v.key,ticket:v.ticket,keys:batch},v.abort.signal);
        if (v !== currentView) return;
        for (const id of batch) {
          if (v !== currentView) return;
          const pic = r.images?.find(p => p.key === id);
          if (!pic) {
            const reason = r.failures?.find(f => f.key === id)?.reason;
            v.failed.set(id,reason || (r.error === "missing" ? "missing" : "network"));
            continue;
          }
          const before = v.bytes;
          const reason = addPicture(v,pic);
          if (reason) {v.failed.set(id,reason); continue;}
          const size = v.bytes - before;
          const img = new Image();
          img.src = v.blobs.get(id);
          try {
            await img.decode();
            v.failed.delete(id);
          } catch {
            URL.revokeObjectURL(v.blobs.get(id));
            v.blobs.delete(id);
            v.bytes -= size;
            v.failed.set(id,"format");
          }
        }
        updatePictures(v);
      } catch {
        for (const id of batch) if (!v.blobs.has(id)) v.failed.set(id,"network");
      }
    }
  }
  await Promise.all(Array.from({length:Math.min(5,keys.length)},worker));
  v.busy = false;
  showPictureStatus(v);
}
$("retryPictures").onclick = () => {
  const v = currentView;
  if (v && !v.busy) {
    const keys = [...v.failed.keys()].filter(key => canRetryImage(v.failed.get(key)));
    if (keys.length) loadPictures(v,keys);
  }
};
$("switchView").onclick = () => {
  if (!currentView) return;
  $("richArea").hidden = !$("richArea").hidden;
  $("body").hidden = !$("richArea").hidden;
  $("switchView").textContent = $("richArea").hidden ? "显示图文" : "显示纯文本";
  showPictureStatus(currentView);
  if (!$("richArea").hidden) fitLetter(currentView);
};

function markRow(m,button,unread) {
  m.unread = unread;
  const row = button.isConnected ? button : $("list").querySelector('[data-uid="'+m.uid+'"]');
  if (!row) return;
  row.classList.toggle("unread",unread);
  row.setAttribute("aria-label",(unread?"未读 ":"")+row.getAttribute("aria-label").replace(/^未读 /,""));
}
async function confirmSeen(pick,m,button,receipt) {
  let ok = false;
  try {ok = (await api("receipt",{email,receipt})).seen;} catch {}
  if (!ok && pick === selection && active?.m === m) {
    markRow(m,button,true);
    $("seen").textContent = "标为已读";
    toast(messages.unseen);
  }
}

async function read(m, button) {
  resetView();
  const pick = ++selection, listRevision = revision;
  active = null;
  document.querySelector(".message.active")?.classList.remove("active");
  button.classList.add("active");
  $("inbox").classList.add("reading");
  $("empty").hidden = true;
  document.querySelector("article").hidden = false;
  $("reader").scrollTop = 0;
  $("subject").textContent = m.subject || "（无主题）";
  $("name").textContent = m.name || m.from || "未知发件人";
  $("from").textContent = m.name ? m.from : "";
  $("time").textContent = dateOf(m,true);
  $("body").textContent = "";
  const loading = setTimeout(() => {
    if (pick === selection && !active) $("body").textContent = "正在读取正文…";
  },180);
  $("clip").hidden = true;
  $("downloads").replaceChildren();
  $("recipients").textContent = "";
  for (const id of ["reply","edit","forward","more"]) $(id).hidden = true;
  try {
    const key = {email,folder,uid:m.uid,validity};
    const r = await api("read", key);
    clearTimeout(loading);
    if (revision !== listRevision) return;
    if (r.seen || r.receipt) markRow(m,button,false);
    if (pick !== selection) return;
    if (r.error === "changed") return start();
    if (r.error) { $("body").textContent = describe(r.error); return; }
    const d = r.mail || {};
    active = {m,key,d,body:r.body || "",clipped:r.clipped};
    $("clip").hidden = !r.clipped;
    $("body").textContent = r.body || "无纯文本正文";
    if (r.receipt) confirmSeen(pick,m,button,r.receipt);
    if (r.warning === "unseen") toast(messages.unseen);
    if (r.view?.html) showRich(r.view,key);
    $("recipients").textContent = [d.to && "收件人　"+d.to, d.cc && "抄送　"+d.cc].filter(Boolean).join("　");
    for (const f of d.files || []) {
      const b = element("button", "↓ " + f.name);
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
        finally {b.disabled = false; b.textContent = "↓ " + f.name;}
      };
      $("downloads").append(b);
    }
    const draft = role() === "drafts";
    $("edit").hidden = !draft || !!r.clipped;
    $("reply").hidden = draft || !d.reply;
    $("replyAll").hidden = draft || !d.reply || !others().length;
    $("forward").hidden = !!r.clipped;
    $("flag").hidden = $("seen").hidden = !allowFlags;
    $("flag").textContent = m.starred ? "取消标记" : "标记旗标";
    $("seen").textContent = m.unread ? "标为已读" : "标为未读";
    $("archive").hidden = !allowMove || !special("archive") || role()==="archive";
    $("trash").hidden = !allowMove || !special("trash") || role()==="trash";
    $("move").hidden = !allowMove || folders.length < 2;
    $("more").hidden = !$("actions").querySelector("button:not([hidden])");
  } catch { clearTimeout(loading); if (pick === selection && !$("write").open) offline(); }
}
$("actions").addEventListener("beforetoggle", e => {
  if (e.newState === "open") {
    const pos = $("more").getBoundingClientRect();
    $("actions").style.top = Math.max(4,Math.min(pos.bottom+4,innerHeight-285)) + "px";
    $("actions").style.right = Math.max(7,innerWidth-pos.right) + "px";
  }
});
$("actions").onclick = () => $("actions").hidePopover();
async function change(action,destination) {
  if (!active) return;
  const key = active.key;
  const pick = selection;
  $("more").disabled = true;
  try {
    const r = await api("change",{...key,change:action,destination});
    if (r.error) toast(describe(r.error));
    else if (pick===selection) load();
  } catch {toast(messages.action);}
  finally {$("more").disabled = false;}
}
$("seen").onclick = () => change(active.m.unread ? "read":"unread");
$("flag").onclick = () => change(active.m.starred ? "unstar":"star");
$("archive").onclick = () => change("move",special("archive"));
$("trash").onclick = () => change("move",special("trash"));
$("move").onclick = () => {
  $("dest").replaceChildren(...folders.filter(f=>f.name!==folder).map(folderOption));
  $("choose").showModal();
};
$("cancelMove").onclick = () => $("choose").close();
$("doMove").onclick = () => { $("choose").close(); change("move",$("dest").value); };

function decode(str) {
  if (Uint8Array.fromBase64) return Uint8Array.fromBase64(str);
  const data = atob(str), bytes = new Uint8Array(data.length);
  for (let i=0; i<data.length; i++) bytes[i]=data.charCodeAt(i);
  return bytes;
}
// Keep one ordered IMAP decoder per window. A ticket only advances when
// the previous chunk reached this page. Never save a partial file.
let downloadQueue = Promise.resolve();
function fetchFile(key,part,onProgress,budget = Infinity) {
  const run = async () => {
    let offset = 0, ticket = "", name;
    const chunks = [];
    do {
      if (email !== key.email) throw new Error(messages.changed);
      const r = await api("download",{...key,part,chunked:true,offset,ticket});
      if (r.error || !r.file) throw new Error(describe(r.error));
      const data = decode(r.file.data || "");
      if ((ticket && (name!==r.file.name || (r.next && ticket!==r.next))) || (r.next && !data.length)) {
        throw new Error(messages.attachment);
      }
      name = r.file.name;
      offset += data.length;
      if (offset>budget) throw new Error(messages.mailSize);
      chunks.push(new Blob([data]));
      ticket = r.next || "";
      onProgress(ticket ? Math.min(99,r.progress || 0) : 100);
    } while (ticket);
    if (email !== key.email) throw new Error(messages.changed);
    return new File(chunks,name,{type:"application/octet-stream"});
  };
  const result = downloadQueue.then(run);
  downloadQueue = result.then(()=>{},()=>{});
  return result;
}
function others() {
  const d = active.d;
  const skip = new Set([email,active.m.from || "",...(d.reply || "").split(", ")].map(s=>s.toLowerCase()));
  return [...new Set([d.to,d.cc].filter(Boolean).join(", ").split(", ").filter(s=>s && !skip.has(s.toLowerCase())))];
}
let files = [], replyID = "", dirty = false, sending = false;
function resetWrite() {
  files = [];
  replyID = "";
  dirty = false;
  for (const id of ["to","cc","bcc","title","text","upload"]) $(id).value = "";
  $("uploads").replaceChildren();
  $("ccRow").hidden = $("bccRow").hidden = $("status").hidden = true;
  $("expand").hidden = false;
}
function writeStatus(value,pending=false) {
  $("status").hidden = !value;
  $("status").textContent = value;
  $("status").classList.toggle("pending",pending);
}
function showFiles() {
  $("uploads").replaceChildren(...files.map((f,i)=>{
    const b = element("button",f.name+"　×");
    b.title = "移除 " + f.name;
    b.onclick = () => {files.splice(i,1); dirty = true; showFiles(); writeStatus(tooLarge()?messages.mailSize:"");};
    return b;
  }));
}
function expand() {
  $("ccRow").hidden = $("bccRow").hidden = false;
  $("expand").hidden = true;
}
function compose(mode) {
  resetWrite();
  $("draft").hidden = !special("drafts");
  if (mode) {
    const {m,d,body,key} = active;
    const title = m.subject || "";
    if (mode==="reply" || mode==="all") {
      $("to").value = d.reply || "";
      if (mode==="all") { expand(); $("cc").value = others().join(", "); }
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
  files = files.concat(added);
  dirty = true;
  showFiles();
  writeStatus(tooLarge()?messages.mailSize:"");
};
$("write").oninput = () => {dirty=true;};
$("write").oncancel = e => { e.preventDefault(); $("close").click(); };
$("close").onclick = () => {
  if (sending || (dirty && !window.confirm("要放弃尚未保存的邮件吗？"))) return;
  $("write").close();
  resetWrite();
};
window.addEventListener("beforeunload", e => {
  if (dirty || sending) {e.preventDefault(); e.returnValue="";}
});
// Apple limits the entire encoded message. This is just a lower bound,
// excluding MIME headers and line wrapping. The host checks the final bytes.
const messageLimit = 20000000;
const blockSize = 384*1024;
const encodedBytes = size => 4*Math.ceil(size/3);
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
async function collectFiles(compose) {
  const parts = [];
  let remaining = messageLimit;
  for (const entry of files) {
    const f = entry.key ? await fetchFile(entry.key,entry.part,p=>{
      writeStatus("正在读取转发附件　"+p+"%",true);
    },Math.floor(remaining/4)*3) : entry;
    remaining -= encodedBytes(f.size);
    if (remaining<0) throw new Error(messages.mailSize);
    parts.push(f);
    compose.files.push({name:f.name,size:f.size});
  }
  return new Blob(parts);
}
async function submit(draft) {
  if (sending) return;
  if (tooLarge()) return writeStatus(messages.mailSize);
  if (!draft && ![$("to"),$("cc"),$("bcc")].some(el=>el.value.trim())) return writeStatus(messages.recipient);
  if (!draft && !$("title").value.trim() && !window.confirm("确定发送无主题邮件？")) return;
  sending = true;
  const sender = email;
  const controls = $("write").querySelectorAll("button,input,textarea");
  controls.forEach(b=>b.disabled=true);
  let submitted=false, ticket="";
  try {
    const compose = {to:$("to").value,cc:$("cc").value,bcc:$("bcc").value,subject:$("title").value,body:$("text").value,replyID,files:[]};
    const payload = await collectFiles(compose);
    for (let offset=0; offset<payload.size; offset+=blockSize) {
      writeStatus("正在准备附件　"+Math.floor(100*offset/payload.size)+"%",true);
      const block = await readBlock(payload.slice(offset,offset+blockSize));
      const ack = await api("upload",{email:sender,ticket,offset,block});
      if (ack.error) return writeStatus(describe(ack.error));
      if (!ack.next || (ticket && ticket!==ack.next)) throw new Error(messages.attachment);
      ticket = ack.next;
    }
    writeStatus(draft?"正在保存…":"正在发送…",true);
    if (email!==sender) throw new Error(messages.changed);
    submitted=true;
    const r = await api(draft?"draft":"send",{email:sender,compose,ticket});
    if (r.error) return writeStatus(describe(r.error));
    $("write").close();
    resetWrite();
    toast(draft?"已保存为新草稿":r.warning?"邮件已发出，未能确认“已发送”中的副本。请勿重复发送。":"邮件已发出");
    if (role()===(draft?"drafts":"sent")) {offset=0;load();}
  } catch (e) {
    const reason = Object.values(messages).includes(e.message) ? e.message : messages.attachment;
    writeStatus(submitted ? (draft?messages.draft:messages.uncertain) : reason);
  } finally {
    if (!submitted && ticket) api("discardUpload",{email:sender,ticket}).catch(()=>{});
    sending=false;
    controls.forEach(b=>b.disabled=false);
  }
}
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
    const r = await api("state");
    if (busy || user !== email) return;
    if (r.error) return offline(describe(r.error));
    if (r.email !== user) {
      for (const d of document.querySelectorAll("dialog[open]")) d.close();
      email = "";
      showForm("本机账户已更改，请重新打开 MAIL。");
    }
  } catch {if (!$("write").open) offline();}
}
// Refresh the first inbox page without interrupting reading or typing.
let checking = false;
function canSync() {
  return email && !busy && !document.hidden && !$("inbox").hidden && folder === "INBOX" &&
    !offset && !$("refreshBtn").disabled && $("find").hidden && !$("list").scrollTop &&
    !document.querySelector("dialog[open]") && !document.querySelector(".notice button");
}
setInterval(async () => {
  if (checking || !canSync()) return;
  const snapshot = revision;
  checking = true;
  try {
    const r = await api("list",{email,folder,background:true});
    if (!canSync() || snapshot !== revision || r.error) return;
    if (r.validity !== validity) return load();
    const rows = r.messages || [];
    if (!rows.length) {
      if ($("list").querySelector(".message")) load();
      return;
    }
    const existing = [...$("list").querySelectorAll(".message")];
    if (existing.length === rows.length && rows.every((m,i) => existing[i].dataset.uid === String(m.uid)
      && existing[i].classList.contains("unread") === m.unread
      && !!existing[i].querySelector("svg") === m.starred)) return;
    const items = rows.map(item);
    for (const b of items) if (active && b.dataset.uid===String(active.m.uid)) b.classList.add("active");
    $("list").replaceChildren(...items);
    $("count").textContent = r.total <= 30 ? r.total+" 封邮件" : "1 – "+rows.length+" / "+r.total;
    $("prev").hidden = $("next").hidden = r.total <= 30;
    $("next").disabled = r.total <= 30;
  } catch { /* Leave the current message readable on transient network failure. */ }
  finally { checking = false; }
},120000);
setInterval(checkSession, 45000);
document.addEventListener("visibilitychange", () => {
  if (!document.hidden) {
    checkSession();
    if (!updateState) backgroundUpdate();
  }
});
window.addEventListener("pagehide", clearMail);
window.addEventListener("pageshow", e => {if (e.persisted) start();});
start();
