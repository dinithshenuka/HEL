"use strict";

const $ = selector => document.querySelector(selector);
const tabs = document.querySelectorAll(".tabs button");
const statuses = {
  pending: "Pending", assigned: "Assigned", quoted: "Quoted", funded: "Funded",
  in_progress: "In progress", completed: "Completed", approved: "Approved",
  rejected: "Rejected", expired: "Expired", cancelled: "Cancelled"
};
const open = new Set(["pending", "assigned", "quoted", "funded", "in_progress"]);
const eventLabels = {
  create: "created the request", claim: "claimed the request", unclaim: "released the claim",
  quote: "submitted a price quote", fund: "confirmed payment authorization",
  start: "started work", complete: "submitted a result", approve: "approved the request",
  reject: "rejected the request", cancel: "cancelled the request", expire: "marked the request expired"
};
const actions = {
  claim: "Claim task", unclaim: "Unclaim", quote: "Send quote", start: "Start task",
  complete: "Complete task", approve: "Approve", reject: "Reject"
};
let user, selectedID, submitting, noticeTimer, searchTimer;
let tasks = [];
const pageSize = 50;
let offset = 0;
let total = 0;

function parseJSON(text) {
  return JSON.parse(text, (key, value, context) => {
    if (typeof value !== "number") return value;
    if (context && JSON.rawJSON && (!Number.isSafeInteger(value) || JSON.stringify(value) !== context.source)) {
      return JSON.rawJSON(context.source);
    }
    if (Number.isInteger(value) && !Number.isSafeInteger(value)) {
      throw new Error("Use a string for large integers in this browser.");
    }
    return value;
  });
}
let scope = "open";
let request = 0;

function notify(message) {
  clearTimeout(noticeTimer);
  $("#notice").textContent = message;
  $("#notice").hidden = false;
  noticeTimer = setTimeout(() => { $("#notice").hidden = true; }, 4000);
}

async function api(path, payload, key) {
  const headers = { "X-HEL-Queue": "1" };
  if (user) headers["X-HEL-Actor"] = user.id;
  if (key) headers.Authorization = "Bearer " + key;
  const options = { headers, signal: AbortSignal.timeout(15000) };
  if (payload) {
    headers["Content-Type"] = "application/json";
    options.method = "POST";
    options.body = JSON.stringify(payload);
  }
  const res = await fetch("/v1/" + path, options);
  const data = await res.text().then(parseJSON);
  if (!res.ok || !data) {
    const err = new Error(data?.error || "Could not load the queue. Please try again.");
    err.status = res.status;
    throw err;
  }
  return data;
}

function signOut(message = "") {
  request++;
  user = selectedID = null;
  tasks = [];
  offset = 0;
  sessionStorage.removeItem("hel.token");
  $("#workspace").hidden = $("#session").hidden = $("#loading").hidden = true;
  $("#profile").hidePopover();
  $("#filters").hidePopover();
  $("dialog").close();
  $("#response").reset();
  $("#notice").hidden = true;
  $("#login").hidden = false;
  $("#login .error").textContent = message;
  $("#token").focus();
}

async function signIn(key, demo = false) {
  $("#login button").disabled = true;
  $("#login").reset();
  try {
    const actor = key ? await api("session", {}, key) : await api("me");
    if (actor.role !== "human") throw new Error("Use a human access token for the work queue.");

    user = actor;
    $("#login").hidden = $("#loading").hidden = true;
    $("#workspace").hidden = $("#session").hidden = false;
    $("#identity").textContent = actor.id;
    $("#mode").textContent = demo ? "Demo workspace" : "Human operator";
    $(".product").textContent = demo ? "Human Execution Layer · Demo" : "Human Execution Layer";
    $(".name").textContent = actor.id;
    const names = actor.id.split(/[.\s_-]+/).filter(Boolean);
    $(".avatar").textContent = names.slice(0, 2).map(name => name[0]).join("").toUpperCase();
    $("#workspace").classList.remove("viewing");
    changeScope("open");
    $("#query").value = $("#kind").value = $("#status").value = "";
    await refresh(true, 0);
  } catch (err) {
    signOut(!key && err.status === 401 ? "" : err.message);
  } finally {
    $("#login button").disabled = false;
  }
}

async function connect() {
  sessionStorage.removeItem("hel.token");
  try {
    const res = await fetch("/demo.json", { cache: "no-store" });
    if (res.ok) {
      const demo = await res.json();
      if (demo.token) return signIn(demo.token, true);
    }
    return signIn();
  } catch {
    signOut("Connection failed. Check that HEL is running.");
  }
}

async function refresh(manual = false, start = offset) {
  if (!user || submitting || $("dialog").open) return;
  const current = ++request;
  $("#reload").disabled = true;
  try {
    const params = new URLSearchParams({ limit: pageSize, offset: start });
    const query = $("#query").value.trim();
    const kind = $("#kind").value;
    const status = $("#status").value;
    if (query) params.set("q", query);
    if (kind) params.set("kind", kind);
    if (status) {
      params.set("status", status);
    } else if (scope === "closed") {
      params.set("status", "completed,approved,rejected,expired,cancelled");
    } else {
      params.set("status", "pending,assigned,quoted,funded,in_progress");
    }
    if (scope === "mine") params.set("assignee", user.id);
    const data = await api("tasks?" + params.toString());
    // Ignore a response if a more recent action or session superseded it.
    if (current !== request || $("dialog").open) return;
    tasks = data.tasks || [];
    total = data.total || 0;
    offset = start;
    $("#pages").hidden = total <= pageSize;
    $("#pages span").textContent = `${start + 1}–${start + tasks.length} of ${total}`;
    $("#prev").disabled = !start;
    $("#next").disabled = start + tasks.length >= total;
    $("#connection").textContent = "Live";
    $("#connection").className = "live";
    render();
  } catch (err) {
    if (current !== request) return;
    if (err.status === 401) return signOut("Session expired. Sign in again.");
    $("#connection").textContent = "Offline";
    $("#connection").className = "";
    if (manual) notify(err.message);
  } finally {
    $("#reload").disabled = false;
  }
}

function relative(date) {
  const seconds = Math.floor(Math.abs(Date.now() - new Date(date)) / 1000);
  if (seconds < 60) return "<1m";
  if (seconds < 3600) return Math.floor(seconds / 60) + "m";
  if (seconds < 86400) return Math.floor(seconds / 3600) + "h";
  return Math.floor(seconds / 86400) + "d";
}

function timestamp(el, value) {
  const date = new Date(value);
  el.dateTime = value;
  el.title = date.toLocaleString();
  el.textContent = relative(date) + " ago";
}

function fullTime(value) {
  return new Date(value).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

function inScope(task, name) {
  if (name === "closed") return !open.has(task.status);
  return open.has(task.status) && (name === "open" || task.assignee === user.id);
}

function changeScope(name) {
  scope = name;
  for (const tab of tabs) tab.setAttribute("aria-pressed", tab.dataset.scope === scope);
  $("#status").length = 1;
  for (const [value, label] of Object.entries(statuses)) {
    if (scope === "mine" && value === "pending") continue;
    if (open.has(value) === (scope !== "closed")) $("#status").add(new Option(label, value));
  }
  $("#list").scrollTop = 0;
}

function resetFilters() {
  $("#query").value = $("#kind").value = $("#status").value = "";
  refresh(true, 0);
}

function setStatus(el, value) {
  el.dataset.status = value;
  el.textContent = statuses[value];
}

function taskRow(task) {
  const row = $("#row").content.firstElementChild.cloneNode(true);
  row.dataset.id = task.id;
  row.dataset.kind = task.kind;
  row.setAttribute("aria-current", task.id === selectedID);
  row.querySelector("use").setAttribute("href", "#" + task.kind);
  row.querySelector(".tile").title = task.kind === "approval" ? "Approval" : "Task";
  row.querySelector("strong").textContent = task.title;
  row.querySelector(".agent").textContent = task.created_by;
  setStatus(row.querySelector(".status"), task.status);
  timestamp(row.querySelector("time"), task.created_at);
  return row;
}

function render() {
  const query = $("#query").value.trim().toLowerCase();
  const kind = $("#kind").value;
  const status = $("#status").value;
  const count = Number(!!kind) + Number(!!status);
  $("#count").hidden = !count;
  $("#count").textContent = count;
  const matches = tasks.filter(task => {
    if (kind && kind !== task.kind) return false;
    return !query || [task.title, task.id, task.created_by, task.assignee, task.description, task.requester?.name, task.requester?.email, task.requester?.phone]
      .some(value => value?.toLowerCase().includes(query));
  });
  for (const tab of tabs) {
    tab.querySelector("span").textContent = tab.dataset.scope === scope ? total : "";
  }
  const visible = matches.filter(t => inScope(t, scope) && (!status || t.status === status));
  const selection = visible.find(item => item.id === selectedID) || visible[0];
  const changed = selectedID !== selection?.id;
  selectedID = selection?.id;

  const list = $("#list");
  const focused = document.activeElement.closest(".row")?.dataset.id;
  list.replaceChildren(...visible.map(taskRow));
  if (focused) {
    const previous = Array.from(list.children).find(row => row.dataset.id === focused);
    previous?.focus({ preventScroll: true });
  }
  if (changed) {
    $(".scroll").scrollTop = 0;
    list.scrollTop = 0;
    $("#workspace").classList.remove("viewing");
  }
  $("#detail").hidden = !selection;
  $("#placeholder").hidden = $("#empty").hidden = !!selection;
  if (selection) {
    showTask(selection);
  } else {
    const filtered = query || count;
    $("#empty p").textContent = filtered ? "No matching tasks" : "No tasks in this view";
    $("#reset").hidden = !filtered;
  }
}

function activity(event) {
  const item = $("#event").content.firstElementChild.cloneNode(true);
  const icon = { create: "bot", claim: "claim", start: "clock", expire: "clock", reject: "close", cancel: "close" }[event.action] || "check";
  item.querySelector("use").setAttribute("href", "#" + icon);
  item.querySelector("strong").textContent = event.actor;
  item.querySelector("div span").textContent = eventLabels[event.action] || event.action;
  timestamp(item.querySelector("time"), event.at);
  return item;
}

function showTask(task) {
  $(".kind").dataset.kind = task.kind;
  $(".kind use").setAttribute("href", "#" + task.kind);
  $(".kind span").textContent = task.kind === "approval" ? "Approval" : "Task";
  $("#copy-id code").textContent = "#" + task.id.slice(0, 8);
  $("#copy-id").title = "Copy " + task.id;
  setStatus($(".summary .status"), task.status);
  $("#title").textContent = task.title;
  $("#description").textContent = task.description;
  $("#creator").textContent = task.created_by;
  $("#assignee").textContent = task.assignee || "Unassigned";
  $("#created").textContent = fullTime(task.created_at);
  const expires = task.expires_at;
  const soon = expires && open.has(task.status) && new Date(expires) - Date.now() <= 86400000;
  $("#expires").classList.toggle("soon", !!soon);
  $("#expires").textContent = expires ? fullTime(expires) : "No deadline";

  if (task.requester) {
    const r = task.requester;
    const lines = [];
    if (r.name) lines.push("Name: " + r.name);
    if (r.email) lines.push("Email: " + r.email);
    if (r.phone) lines.push("Phone: " + r.phone);
    if (r.channel) lines.push("Channel: " + r.channel);
    lines.push(r.can_contact_directly ? "Direct follow-up allowed" : "Contact via agent only");
    $("#requester-info").textContent = lines.join("\n");
    $("#requester").hidden = false;
  } else {
    $("#requester").hidden = true;
  }

  if (task.requires_quote || task.quote || task.payment) {
    const lines = [];
    if (task.quote) {
      lines.push(`Quote: ${task.quote.currency} ${task.quote.amount}`);
      if (task.quote.valid_until) lines.push("Valid until: " + fullTime(task.quote.valid_until));
      if (task.quote.notes) lines.push("Notes: " + task.quote.notes);
    } else if (task.requires_quote) {
      lines.push("Quote required before payment and execution.");
    }
    if (task.payment) {
      lines.push(`Payment: ${task.payment.status.toUpperCase()} (${task.payment.currency} ${task.payment.amount}, ref: ${task.payment.reference})`);
    } else if (task.status === "quoted") {
      lines.push("Payment: Waiting for agent to confirm payment authorization.");
    }
    $("#billing-info").textContent = lines.join("\n");
    $("#billing").hidden = false;
  } else {
    $("#billing").hidden = true;
  }

  $("#outcome").hidden = !(task.reason || task.result);
  $("#outcome h3").textContent = task.reason ? "Rejection reason" : "Result";
  $("#outcome pre").textContent = task.reason || JSON.stringify(task.result, null, 2) || "";
  $("#events").replaceChildren(...task.events.slice().reverse().map(activity));

  const mine = task.assignee === user.id;
  $("footer").hidden = !open.has(task.status) || (!mine && task.status !== "pending");
  $("#reject").hidden = !mine;
  $("#unclaim").hidden = !(mine && (task.status === "assigned" || task.status === "quoted"));
  let action = "claim";
  if (mine) {
    if (task.kind === "approval") {
      action = "approve";
    } else if (task.status === "assigned") {
      action = task.requires_quote ? "quote" : "start";
    } else if (task.status === "quoted") {
      action = "";
    } else if (task.status === "funded") {
      action = "start";
    } else {
      action = "complete";
    }
  }
  $("#advance").hidden = !action;
  if (action) {
    $("#advance").dataset.action = action;
    $("#advance span").textContent = actions[action];
    $("#advance use").setAttribute("href", action === "claim" ? "#claim" : "#check");
  }
}

function respond(action) {
  $("#response").reset();
  $("#response").dataset.action = action;
  $("#response .error").textContent = "";
  $("#decision").textContent = actions[action] + (action === "complete" || action === "quote" ? "" : " request?");
  $("#subject").textContent = $("#title").textContent;
  $("#answer").hidden = action !== "complete";
  $("#quote-fields").hidden = action !== "quote";
  $("#quote-amount").disabled = $("#quote-currency").disabled = $("#quote-ttl").disabled = $("#quote-notes").disabled = action !== "quote";
  $("#input").hidden = $("#reply").disabled = action === "approve" || action === "quote";
  $("#input label").textContent = action === "reject" ? "Reason for rejection" : "Result";
  $("#submit").textContent = actions[action];
  $("#submit").classList.toggle("danger", action === "reject");
  $("dialog").showModal();
  if (action === "quote") $("#quote-amount").focus();
  else if (action !== "approve") $("#reply").focus();
}

function payloadFor(action) {
  if (action === "approve") return {};
  if (action === "quote") {
    const amount = Number($("#quote-amount").value);
    if (!Number.isFinite(amount) || amount <= 0) throw new Error("Enter a positive quote amount.");
    const currency = $("#quote-currency").value.trim().toUpperCase();
    if (!/^[A-Z]{3}$/.test(currency)) throw new Error("Currency must be a 3-letter code (e.g. LKR, USD).");
    const quote = { amount, currency };
    const notes = $("#quote-notes").value.trim();
    if (notes) quote.notes = notes;
    const hours = Number($("#quote-ttl").value);
    if (hours > 0) quote.valid_until = new Date(Date.now() + hours * 3600 * 1000).toISOString();
    return { quote };
  }
  const value = $("#reply").value.trim();
  if (!value) throw new Error("Please enter a response.");
  if (action === "reject") return { reason: value };
  if ($("#format").value === "text") return { result: { text: value } };
  let result;
  try {
    result = parseJSON(value);
  } catch (err) {
    if (!(err instanceof SyntaxError)) throw err;
    throw new Error("Check the JSON syntax and try again.");
  }
  if (!result || typeof result !== "object" || Array.isArray(result) || !Object.keys(result).length) {
    throw new Error("Enter a JSON object with at least one field.");
  }
  return { result };
}

async function act(action, payload = {}) {
  if (submitting) return;
  submitting = true;
  const current = ++request;
  const id = selectedID;
  const buttons = document.querySelectorAll("footer button, dialog button");
  buttons.forEach(button => { button.disabled = true; });
  try {
    const updated = await api("tasks/" + encodeURIComponent(id) + "/" + action, payload);
    if (current !== request) return;
    tasks = tasks.map(task => task.id === id ? updated : task);
    $("dialog").close();
    if (selectedID === id) {
      if (!open.has(updated.status)) changeScope("closed");
      $("#status").value = "";
    }
    render();
    notify(statuses[updated.status] + " · " + updated.title);
  } catch (err) {
    if (current !== request) return;
    if (err.status === 401) return signOut("Session expired. Sign in again.");
    if (err.status === 409 || err.status === 403) $("dialog").close();
    if ($("dialog").open) $("#response .error").textContent = err.message;
    else notify(err.message);
  } finally {
    buttons.forEach(button => { button.disabled = false; });
    submitting = false;
    if (current === request) refresh();
  }
}

$("#login").onsubmit = e => {
  e.preventDefault();
  signIn($("#token").value.trim());
};
$("#prev").onclick = () => refresh(true, Math.max(0, offset - pageSize));
$("#next").onclick = () => refresh(true, offset + pageSize);
$("#reload").onclick = () => refresh(true);
$("#signout").onclick = async () => {
  try {
    const res = await fetch("/v1/session", { method: "DELETE", headers: { "X-HEL-Queue": "1" } });
    if (!res.ok) throw new Error();
    signOut();
  } catch {
    notify("Sign out failed. Retry when connected.");
  }
};
$("#query").oninput = () => {
  clearTimeout(searchTimer);
  searchTimer = setTimeout(() => refresh(true, 0), 200);
};
$("#filters").onchange = () => refresh(true, 0);
$("#filters").onreset = e => {
  e.preventDefault();
  $("#kind").value = $("#status").value = "";
  refresh(true, 0);
};
$("#reset").onclick = resetFilters;
for (const tab of tabs) {
  tab.onclick = () => {
    changeScope(tab.dataset.scope);
    refresh(true, 0);
  };
}
$("#list").onclick = e => {
  const row = e.target.closest(".row");
  if (!row) return;
  selectedID = row.dataset.id;
  $(".scroll").scrollTop = 0;
  render();
  $("#workspace").classList.add("viewing");
  if (matchMedia("(max-width: 800px)").matches) $("#title").focus();
};
$("#back").onclick = () => {
  $("#workspace").classList.remove("viewing");
  $('.row[aria-current="true"]')?.focus();
};
$("#copy-id").onclick = async () => {
  try {
    await navigator.clipboard.writeText(selectedID);
    notify("Task ID copied");
  } catch {
    notify(selectedID);
  }
};
$("#advance").onclick = () => {
  const action = $("#advance").dataset.action;
  if (action === "claim" || action === "start") act(action);
  else respond(action);
};
$("#unclaim").onclick = () => act("unclaim");
$("#reject").onclick = () => respond("reject");
$("#dismiss").onclick = () => $("dialog").close();
$("#response").onsubmit = e => {
  e.preventDefault();
  const action = e.currentTarget.dataset.action;
  try {
    act(action, payloadFor(action));
  } catch (err) {
    $("#response .error").textContent = err.message;
  }
};

connect();
setInterval(() => {
  if (!document.hidden) refresh();
}, 15000);
