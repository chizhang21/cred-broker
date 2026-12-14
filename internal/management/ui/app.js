"use strict";

const $ = selector => document.querySelector(selector);
const workspace = $("#workspace"), dialog = $("dialog"), notice = $("#notice");
const localLogin = $("#local-login");
const statuses = {active: "可用", disabled: "已停用", deleting: "销毁中", destroyed: "已销毁"};
let me, pending = false, scope = {}, onSubmit;
const compare = (a, b) => a.localeCompare(b, "zh-CN");
const unique = items => [...new Set(items)];

// All names and IDs from the server are text, including catalog entries.
function el(tag, props, ...children) {
  const node = document.createElement(tag);
  Object.assign(node, props);
  node.append(...children.filter(c => c != null));
  return node;
}
const div = (className, ...children) => el("div", {className}, ...children);
const text = value => el("span", {}, value);
const small = value => el("small", {}, value);
const button = (label, onclick, className = "outline") => el("button", {type: "button", className, onclick}, label);
const field = (label, input) => el("label", {className: "field"}, text(label), input);
const input = (placeholder, props) => el("input", {placeholder, ...props});

function picker(options, value) {
  const select = el("select", {});
  for (const [id, label] of options) select.append(new Option(label, id));
  if (options.some(([id]) => id === value)) select.value = value;
  return select;
}
function alertUser(message = "", error = false) {
  notice.hidden = !message;
  notice.className = error ? "error" : "";
  notice.textContent = message;
  if (message) notice.scrollIntoView({block: "nearest"});
}
function signedOut(message) {
  me = null;
  scope = {};
  dialog.close();
  workspace.replaceChildren();
  workspace.hidden = $("nav").hidden = $("#account").hidden = true;
  $("#welcome").hidden = false;
  alertUser(message);
}

async function request(path, method = "GET", body) {
  const headers = {};
  if (method !== "GET") {
    headers["X-Cred-Broker"] = "1";
    if (path !== "/login") headers["X-Cred-Broker-User"] = me.userId;
    if (body) headers["Content-Type"] = "application/json";
  }
  const payload = JSON.stringify(body);
  if (payload && new TextEncoder().encode(payload).length > 32768) {
    throw Error("请求超过 32 KiB，请减少所选工具数量。");
  }
  let res;
  try {
    res = await fetch(path, {method, headers, body: payload, redirect: "error"});
  } catch {
    throw Error("连接失败，请刷新确认当前状态。");
  }
  if (res.status === 401) {
    if (path === "/login") throw Error("登录口令不正确，请重试。");
    signedOut(me ? "登录已过期，请重新登录。" : "");
    return;
  }
  if (!res.ok) {
    const errors = {400: "请检查字段格式和长度，密钥无需 Bearer 前缀。", 403: "当前账号无权执行这项操作。",
      409: "归属、版本或绑定状态已变化，请刷新后再试。"};
    throw Error(errors[res.status] || "服务暂时不可用，请稍后刷新确认。");
  }
  if (method === "GET" || res.status === 201) return res.json();
}

if (localLogin) localLogin.onsubmit = async event => {
  event.preventDefault();
  if (pending) return;
  const field = $("#local-password"), submit = localLogin.querySelector("button");
  const password = field.value.trim();
  field.value = "";
  pending = submit.disabled = true;
  try {
    await request("/login", "POST", {password});
    await refresh();
  } catch (error) {
    alertUser(error.message, true);
    field.focus();
  } finally {
    pending = submit.disabled = false;
  }
};

// Serialize reload and logout. A stale tab cannot open a form while the
// browser is fetching a possibly different account from another login.
async function refresh(message = "") {
  if (document.body.inert) return;
  document.body.inert = true;
  dialog.close();
  try {
    const data = await request("/v1/me");
    if (!data) return;
    if (me && me.userId !== data.userId) {
      scope = {};
      message = "当前登录账户已变更，请重新核对凭据。";
    }
    me = data;
    $("#welcome").hidden = true;
    workspace.hidden = $("nav").hidden = $("#account").hidden = false;
    render();
    alertUser(message);
  } catch {
    me = null;
    scope = {};
    $("nav").hidden = $("#account").hidden = true;
    workspace.replaceChildren(button("重新加载", () => refresh()));
    workspace.hidden = false;
    alertUser("无法读取账户信息，请重试。", true);
  } finally {
    document.body.inert = false;
  }
}

function openDialog(title, fields, action, callback, danger = false) {
  $("#dialog-title").textContent = title;
  $("#fields").replaceChildren(...fields);
  $("#submit").textContent = action;
  $("#submit").className = danger ? "danger" : "primary";
  $("#dialog-error").hidden = true;
  onSubmit = callback;
  dialog.showModal();
}
$("#cancel").onclick = () => dialog.close();
dialog.oncancel = event => { if (pending) event.preventDefault(); };
dialog.onclose = () => {
  if (dialog.open) return;
  $("#editor").reset();
  $("#fields").replaceChildren();
  onSubmit = null;
};
$("#editor").onsubmit = async event => {
  event.preventDefault();
  if (pending) return;
  pending = $("#submit").disabled = $("#cancel").disabled = true;
  try {
    const message = await onSubmit();
    dialog.close();
    if (me && message) await refresh(message);
  } catch (error) {
    $("#dialog-error").hidden = false;
    $("#dialog-error").textContent = error.message;
  } finally {
    pending = $("#submit").disabled = $("#cancel").disabled = false;
  }
};

const targetLabel = t => `${t.service} · ${t.targetId}`;
const credentialLabel = c => `${c.name} · v${c.version} · ${c.credentialId.slice(0, 8)}`;
const byID = id => me.credentials.find(c => c.credentialId === id);
const service = id => me.targets.find(t => t.targetId === id)?.service || id;
const count = c => [...me.bindings, ...me.discoveryBindings].filter(b => b.credentialId === c.credentialId).length;
function credentialEditor(credential, targetId) {
  const target = picker(me.targets.map(t => [t.targetId, `${targetLabel(t)} / ${t.gatewayId}`]), targetId);
  const name = input("例如 工作账号", {required: true, maxLength: 128});
  const secret = input(localLogin ? "例如 demo-token" : "粘贴 API 密钥，无需 Bearer 前缀", {type: "password", autocomplete: "new-password",
    required: true, spellcheck: false});
  const fields = credential
    ? [el("p", {}, `${credentialLabel(credential)} 的 ${count(credential)} 项绑定将使用新密钥。`)]
    : [field("目标服务", target), field("凭据名称", name)];
  fields.push(field(credential ? "新密钥" : localLogin ? "测试密钥" : "个人 API 密钥", secret),
    small(localLogin ? "请使用测试值，切勿填写登录口令或真实密钥。" : "密钥保存后无法查看原文。请勿填入网关 Key。"));
  openDialog(credential ? "轮换凭据" : "添加凭据", fields, credential ? "确认轮换" : "保存凭据", async () => {
    if (!credential && !name.value.trim()) throw Error("请填写凭据名称。");
    const value = secret.value.trim();
    secret.value = "";
    if (!value || new TextEncoder().encode(value).length > 4096) throw Error("密钥不能为空，且不能超过 4096 字节。");
    if (credential) {
      await request(`/v1/credentials/${credential.credentialId}/rotate`, "POST", {value, version: credential.version});
      return localLogin ? "测试密钥已轮换。" : "密钥已轮换，后续调用将使用新版本。";
    }
    const created = await request("/v1/credentials", "POST", {name: name.value.trim(), targetId: target.value, value});
    if (created) scope.credential = created.credentialId;
    return "凭据已保存。请前往工具绑定，选择允许使用它的工具。";
  });
}
function retire(c, remove) {
  const action = remove ? "删除" : "停用";
  const consequence = remove ? "同时解除所有绑定并排队销毁密钥，操作不可撤销。" : "保留绑定并拒绝后续使用，无法重新启用。";
  openDialog(action + "凭据", [el("p", {}, `${credentialLabel(c)} 关联了 ${count(c)} 项绑定。${consequence}`)],
    "确认" + action, async () => {
      await request(`/v1/credentials/${c.credentialId}${remove ? "" : "/disable"}`, remove ? "DELETE" : "POST");
      return remove ? "已解除绑定，密钥正在销毁。刷新可查看进度。" : "凭据已停用。";
    }, true);
}

function title(name, hint, ...actions) {
  return div("title", div("", el("h1", {}, name), el("p", {}, hint)),
    div("actions", button("刷新", () => refresh()), ...actions));
}
function empty(heading, hint, action) {
  return div("empty", el("h3", {}, heading), el("p", {}, hint), action);
}
function userID() {
  return div("identity", text("用户 ID"), el("code", {}, me.userId));
}
function gotoBindings(c) {
  const target = me.targets.find(t => t.targetId === c.targetId);
  scope = {gateway: target.gatewayId, target: target.targetId, credential: c.credentialId};
  location.hash = "bindings";
}
function credentialsPage() {
  const add = button("＋ 添加凭据", () => credentialEditor(), "primary");
  add.disabled = !me.targets.length;
  workspace.append(title("我的凭据", "管理个人 API 密钥，查看工具绑定和密钥版本。", add));
  if (!me.keys.length) {
    workspace.append(div("panel", empty("等待网关 Key 登记", "请把用户 ID 发给网关管理员，完成登记后点击刷新。", userID())));
  } else if (!me.targets.length) {
    workspace.append(div("panel", empty("暂无可用目标", "请联系管理员登记需要个人凭据的服务。")));
  }
  if (me.credentials.length) {
    const list = div("table");
    const search = input("搜索凭据名称或服务", {type: "search"});
    search.setAttribute("aria-label", "搜索凭据");
    const filter = picker([["", "全部状态"], ...Object.entries(statuses)]);
    filter.setAttribute("aria-label", "凭据状态");
    search.oninput = filter.onchange = () => {
      const rows = me.credentials.filter(c => (!filter.value || c.status === filter.value) &&
        [c.name, service(c.targetId), c.targetId].some(s => s.toLowerCase().includes(search.value.trim().toLowerCase())));
      list.replaceChildren(div("line labels", ...["凭据名称", "服务", "状态", "绑定", "操作"].map(text)));
      if (!rows.length) list.append(empty("没有匹配的凭据", "请调整关键词或筛选条件。"));
      for (const c of rows.sort((a,b) => compare(a.name, b.name))) {
        const actions = div("actions");
        const active = c.status === "active";
        if (active && me.targets.some(t => t.targetId === c.targetId)) actions.append(button("绑定", () => gotoBindings(c), "quiet"));
        if (active) actions.append(button("轮换", () => credentialEditor(c), "quiet"), button("停用", () => retire(c, false), "quiet"));
        if (active || c.status === "disabled") actions.append(button("删除", () => retire(c, true), "quiet red"));
        list.append(div("line",
          div("name", el("strong", {}, c.name), small(`v${c.version} · ${c.credentialId.slice(0, 8)}`)),
          div("name", text(service(c.targetId)), small(c.targetId)),
          div("", el("span", {className: "badge " + c.status}, statuses[c.status])),
          text(count(c) + " 项"), actions));
      }
    };
    search.oninput();
    workspace.append(div("panel", div("toolbar", search, filter), list));
  } else if (me.targets.length) {
    workspace.append(div("panel", empty("添加第一份凭据", localLogin ?
      "使用 demo-token 等测试值保存凭据，然后点击“绑定”选择示例工具。" : "准备好服务商提供的个人 API 密钥，保存后即可绑定工具。")));
  }
  if (me.keys.length) {
    workspace.append(div("section-head", el("h2", {}, "已登记的网关 Key"), small("这里只展示标识，无需输入网关密钥。")),
      div("keys", ...me.keys.map(k => div("key", div("diamond", "◇"), div("name", el("strong", {}, k.keyId), small(k.gatewayId))))), userID());
  }
}

// Revocation stops new grants but does not delete the owner's bindings.
function inactiveBindings() {
  const rows = [];
  for (const b of [...me.bindings, ...me.discoveryBindings]) {
    const legacy = b.operation && !b.operation.trim();
    if (!legacy && me.keys.some(k => k.gatewayId === b.gatewayId && k.keyId === b.keyId) &&
        me.targets.some(t => t.targetId === b.targetId)) continue;
    const path = [b.gatewayId, b.keyId, b.targetId].map(encodeURIComponent).join("/");
    const name = [b.gatewayId, b.keyId, b.targetId, legacy ? "历史空白工具名" : b.operation || "工具发现"].join(" / ");
    const remove = () => openDialog("解除失效绑定", [el("p", {}, name)], "确认解除", async () => {
      if (legacy) await request("/v1/bindings/" + path + "/" + encodeURIComponent(b.operation), "DELETE");
      else if (b.operation) await request("/v1/bindings/" + path, "DELETE", {operations: [b.operation]});
      else await request("/v1/discovery-bindings/" + path, "DELETE");
      return "已解除失效绑定。";
    }, true);
    rows.push(div("discovery", div("name", text(name), small(credentialLabel(byID(b.credentialId)))),
      button("解除失效绑定", remove, "quiet red")));
  }
  if (rows.length) workspace.append(div("panel", div("toolbar", el("h2", {}, "待清理的失效绑定")), ...rows));
}

function bindingsPage() {
  workspace.append(title("工具绑定", "分别配置每个网关 Key 的调用凭据和工具发现凭据。"));
  inactiveBindings();
  if (!me.targets.length) {
    workspace.append(div("panel", empty("暂无可绑定的目标", "请先确认网关 Key 和目标服务已登记。", userID())));
    return;
  }
  const keys = me.keys.filter(k => me.targets.some(t => t.gatewayId === k.gatewayId));
  const index = keys.findIndex(k => k.gatewayId === scope.gateway && (!scope.key || k.keyId === scope.key));
  const key = picker(keys.map((k,i) => [String(i), `${k.gatewayId} / ${k.keyId}`]), String(index));
  const selected = keys[key.selectedIndex];
  const targets = me.targets.filter(t => t.gatewayId === selected.gatewayId);
  const target = picker(targets.map(t => [t.targetId, targetLabel(t)]), scope.target);
  const current = targets.find(t => t.targetId === target.value);
  Object.assign(scope, {gateway: selected.gatewayId, key: selected.keyId, target: current.targetId});
  key.onchange = () => {
    const k = keys[key.selectedIndex];
    scope = {gateway: k.gatewayId, key: k.keyId};
    render();
  };
  target.onchange = () => { scope.target = target.value; render(); };
  const matches = b => b.gatewayId === scope.gateway && b.keyId === scope.key && b.targetId === scope.target;
  const path = [scope.gateway, scope.key, scope.target].map(encodeURIComponent).join("/");
  const options = me.credentials.filter(c => c.targetId === scope.target && c.status === "active")
    .map(c => [c.credentialId, credentialLabel(c)]);
  const add = button("＋ 添加凭据", () => credentialEditor(null, scope.target), "quiet");
  workspace.append(div("panel context", field("网关 / Key 标识", key), field("目标服务", target), add));
  if (!options.length) workspace.append(el("p", {className:"hint"}, "该服务暂无可用凭据。添加后即可绑定。"));
  const discovery = me.discoveryBindings.find(matches);
  if (current.discoveryEnabled || discovery) {
    const pick = picker([["", "请选择发现凭据"], ...options], discovery?.credentialId);
    pick.setAttribute("aria-label", "发现凭据");
    const change = remove => {
      const action = remove ? "解除发现绑定" : "设置发现凭据";
      const note = remove ? "下次工具发现将无法使用个人凭据。" : `使用 ${credentialLabel(byID(pick.value))} 获取工具目录。`;
      openDialog(action, [el("p", {}, [scope.gateway, scope.key, targetLabel(current)].join(" / ")),
        el("p", {}, note + "已有的工具调用绑定保持不变。")], "确认", async () => {
        await request("/v1/discovery-bindings/"+path, remove ? "DELETE" : "PUT", remove ? undefined : {credentialId: pick.value});
        return remove ? "已解除发现绑定。" : "已设置发现凭据。";
      }, remove);
    };
    const set = button("设置发现凭据", () => change(false));
    pick.onchange = () => { set.disabled = !pick.value || pick.value === discovery?.credentialId; };
    pick.onchange();
    const bound = discovery && byID(discovery.credentialId);
    const summary = bound ? credentialLabel(bound) + " · " + statuses[bound.status] : "未绑定";
    workspace.append(div("panel discovery", div("name", el("h2", {}, "工具发现"), small(
      (current.discoveryEnabled ? "仅用于获取工具目录" : "平台已关闭发现授权") + " · " + summary)),
      div("actions", current.discoveryEnabled ? pick : null, current.discoveryEnabled ? set : null,
        discovery ? button("解除发现绑定", () => change(true), "quiet red") : null)));
  }
  const existing = new Map(me.bindings.filter(b => matches(b) && b.operation.trim()).map(b => [b.operation, byID(b.credentialId)]));
  const operations = unique([...current.operations, ...existing.keys()]).sort(compare);
  const chosen = new Set();
  const search = input("搜索工具名", {type:"search"});
  search.setAttribute("aria-label", "搜索工具");
  const list = div("tools");
  const checkAll = input("", {type:"checkbox"});
  const counter = text("");
  const pick = picker([["", "请选择调用凭据"], ...options], scope.credential);
  pick.setAttribute("aria-label","调用凭据");
  const bind = button("绑定所选", () => apply(false), "primary");
  const unbind = button("解除绑定", () => apply(true), "outline");
  const visible = () => operations.filter(op => op.toLowerCase().includes(search.value.trim().toLowerCase()));
  function update() {
    const count = chosen.size;
    const items = visible(), checked = items.filter(op => chosen.has(op)).length;
    checkAll.checked = checked > 0 && checked === items.length;
    checkAll.indeterminate = checked > 0 && checked !== items.length;
    checkAll.disabled = !items.length;
    counter.textContent = `已选 ${count} / 100`;
    bind.disabled = !count || !pick.value || count > 100;
    unbind.disabled = !count || count > 100 || ![...chosen].every(op => existing.has(op));
  }
  function draw() {
    const rows = visible().map(op => {
      const box = input("", {type:"checkbox", checked:chosen.has(op)});
      box.onchange = () => { box.checked ? chosen.add(op) : chosen.delete(op); update(); };
      const c = existing.get(op);
      const label = c ? credentialLabel(c) + (c.status === "active" ? "" : " · 已停用") : "未绑定";
      return el("label", {className:"tool"}, box, el("code", {}, op), el("span", {className:c ? "" : "muted"}, label));
    });
    list.replaceChildren(...rows);
    if (!rows.length) list.append(empty(operations.length ? "未匹配到工具" : "暂未提供工具目录", "可手动输入服务提供的原始工具名。"));
    update();
  }
  function apply(remove) {
    const ops = [...chosen];
    const changed = ops.filter(op => existing.has(op) && existing.get(op).credentialId !== pick.value).length;
    const action = remove ? "解除绑定" : "确认绑定";
    const detail = remove ? "所选工具将停止使用当前凭据。" :
      `使用 ${credentialLabel(byID(pick.value))}。将替换 ${changed} 项已有绑定。`;
    openDialog(action, [el("p", {}, `${scope.gateway} / ${scope.key} · ${targetLabel(current)}`),
      el("p", {}, `共 ${ops.length} 个工具。${detail}`), div("summary", ...ops.map(op => el("code",{},op)))],
      action, async () => {
        await request("/v1/bindings/"+path, remove ? "DELETE" : "PUT",
          remove ? {operations: ops} : {operations: ops, credentialId: pick.value});
        scope.credential = pick.value;
        return `已${remove ? "解除" : "保存"} ${ops.length} 项工具绑定。`;
      }, remove);
  }
  function manual() {
    const names = el("textarea", {rows:5, required:true, placeholder:"每行一个原始工具名，例如 firecrawl_credit_usage"});
    openDialog("手动添加工具", [field("工具名称", names), small("不含网关聚合前缀。确认绑定前仅保留在当前页面。")],
      "加入选择", () => {
        const extra = unique(names.value.split(/\r?\n/).map(n => n.trim()).filter(Boolean));
        if (!extra.length || extra.some(n => new TextEncoder().encode(n).length > 256)) throw Error("请输入长度不超过 256 字节的工具名。");
        if (new Set([...chosen, ...extra]).size > 100) throw Error("单次最多选择 100 个工具。");
        for (const name of extra) {
          if (!operations.includes(name)) operations.push(name);
          chosen.add(name);
        }
        search.value = "";
        draw();
      });
  }
  pick.onchange = update;
  search.oninput = draw;
  checkAll.onchange = () => {
    for (const op of visible()) checkAll.checked ? chosen.add(op) : chosen.delete(op);
    draw();
  };
  const reset = button("清空选择", () => { chosen.clear(); draw(); }, "quiet");
  workspace.append(div("panel", div("toolbar", el("h2", {}, "工具调用"),
    div("actions", search, button("手动添加", manual))),
    div("tool labels", el("label", {className:"row"}, checkAll, text("全选当前结果")), text("当前凭据")),
    list, div("apply", div("row", counter, reset), div("actions", pick, unbind, bind))));
  draw();
}

function render() {
  workspace.replaceChildren();
  if (localLogin) workspace.append(el("p", {className: "hint"}, "本地单用户模式 · 绑定仅用于示例，不会向真实网关转发请求。请使用测试密钥。"));
  const tools = location.hash === "#bindings";
  $("#nav-credentials").classList.toggle("current", !tools);
  $("#nav-bindings").classList.toggle("current", tools);
  document.title = (tools ? "工具绑定" : "我的凭据") + " · cred-broker";
  if (tools) bindingsPage(); else credentialsPage();
}
window.onhashchange = () => {
  if (me && !pending && !document.body.inert) {
    dialog.close();
    alertUser();
    render();
    window.scrollTo(0,0);
  }
};
$("#copy").onclick = async () => {
  try {
    await navigator.clipboard.writeText(me.userId);
    alertUser("已复制用户 ID。");
  } catch { alertUser("请手动复制用户 ID  " + me.userId); }
};
$("#logout").onclick = async () => {
  if (document.body.inert) return;
  document.body.inert = true;
  try {
    await request("/logout", "POST");
    signedOut("已退出登录。");
  } catch (error) { alertUser(error.message, true); }
  finally { document.body.inert = false; }
};
window.onpageshow = event => { if (event.persisted) location.reload(); };
refresh();
