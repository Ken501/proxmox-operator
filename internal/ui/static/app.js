"use strict";

// Everything from Proxmox is put on the page as text, never as HTML.
const $ = (id) => document.getElementById(id);
const STATES = {
  healthy: ["●", "running"], busy: ["◐", "in progress"], warning: ["▲", "warning"],
  failed: ["✕", "failed"], stopped: ["○", "stopped"], unknown: ["?", "unknown"],
};
const KINDS = { vm: "VM", container: "Container", template: "Template" };
const PROBLEMS = ["warning", "failed"];
let map = null;
let open = null; // key of the item in the dialog

function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k === "onclick") e.onclick = v;
    else if (v !== undefined && v !== null) e.setAttribute(k, v);
  }
  e.append(...children.filter((c) => c !== null && c !== undefined));
  return e;
}

function bytes(n) {
  const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return `${n >= 100 || i === 0 ? Math.round(n) : n.toFixed(1)} ${units[i]}`;
}

function duration(s) {
  if (s >= 86400) return `${Math.floor(s / 86400)} d ${Math.floor((s % 86400) / 3600)} h`;
  if (s >= 3600) return `${Math.floor(s / 3600)} h ${Math.floor((s % 3600) / 60)} min`;
  return `${Math.floor(s / 60)} min`;
}

const cores = (u) => `${u.used.toFixed(1)} of ${u.total} cores`;
const space = (u) => `${bytes(u.used)} of ${bytes(u.total)}`;

function stateText(item, words) {
  if (item.kind === "template" && ["stopped", "healthy"].includes(item.state)) return "template";
  return (words && words[item.state]) || STATES[item.state][1];
}

function state(item, words) {
  return el("span", { class: `state ${item.state}` },
    el("span", { "aria-hidden": "true" }, STATES[item.state][0] + " "), stateText(item, words));
}

function meter(name, usage, text) {
  if (!usage.total) return null;
  return el("div", { class: "meter" }, `${name}: ${text(usage)}`,
    el("progress", { value: usage.used, max: usage.total, "aria-label": name }));
}

const ONLINE = { healthy: "online", failed: "offline" };
const AVAILABLE = { healthy: "available", failed: "almost full", warning: "filling up", unknown: "not available" };

function guestTile(node, g) {
  return el("button", {
    type: "button", class: `tile${g.operator ? " mine" : ""}`, "data-key": `guest/${g.id}`,
    title: g.name, onclick: () => show(`guest/${g.id}`),
  }, el("b", null, g.name || `${KINDS[g.kind]} ${g.id}`), el("small", null, `${KINDS[g.kind]} ${g.id}${g.operator ? " · operator" : ""}`), state(g));
}

function storageTile(node, s) {
  const key = `storage/${node}/${s.name}`;
  return el("button", { type: "button", class: "tile", "data-key": key, title: s.name, onclick: () => show(key) },
    el("b", null, s.name),
    el("small", null, s.usage.total ? `${Math.round((s.usage.used / s.usage.total) * 100)}% of ${bytes(s.usage.total)}` : s.kind),
    state(s, AVAILABLE));
}

function wanted(g) {
  const words = $("search").value.toLowerCase().split(/\s+/).filter(Boolean);
  const text = [g.name, g.id, g.pool, KINDS[g.kind], ...g.tags].join(" ").toLowerCase();
  return words.every((w) => text.includes(w)) && (!$("mine").checked || g.operator) &&
    (!$("problems").checked || PROBLEMS.includes(g.state));
}

const filtering = () => $("search").value.trim() !== "" || $("mine").checked || $("problems").checked;

function nodeCard(n) {
  const guests = n.guests.filter(wanted);
  const storages = filtering() ? n.storages.filter((s) => $("problems").checked && PROBLEMS.includes(s.state)) : n.storages;
  const parts = [];
  if (guests.length) parts.push(el("h3", null, "VMs, containers and templates"), el("div", { class: "tiles" }, ...guests.map((g) => guestTile(n.name, g))));
  if (storages.length) parts.push(el("h3", null, "Its own storages"), el("div", { class: "tiles" }, ...storages.map((s) => storageTile(n.name, s))));
  if (!parts.length) parts.push(el("p", { class: "empty" }, filtering() ? "Nothing here matches." : "Nothing that this token may see."));
  return el("article", { class: "node" },
    el("div", { class: "head" }, el("h2", null, n.name), state(n, ONLINE)),
    n.reason ? el("p", { class: "reason" }, n.reason) : null,
    n.state === "failed" ? null : el("div", { class: "meters" }, meter("CPU", n.cpu, cores), meter("Memory", n.memory, space)),
    ...parts);
}

function draw() {
  if (!map) return;
  const focused = document.activeElement && document.activeElement.dataset.key;
  $("cluster").textContent = map.cluster.name ? `Proxmox cluster ${map.cluster.name}` : "Proxmox cluster";
  const guests = map.nodes.flatMap((n) => n.guests);
  const count = (list, one, many) => `${list.length} ${list.length === 1 ? one : many}`;
  const quorum = { healthy: "", failed: ` · ✕ ${map.cluster.reason}`, unknown: map.cluster.reason ? ` · ? ${map.cluster.reason}` : "" };
  $("summary").textContent = [
    count(map.nodes, "node", "nodes"),
    `${guests.filter((g) => g.state === "healthy").length} running`,
    count(guests.filter((g) => g.operator), "of the operator", "of the operator"),
    count([...map.nodes, ...guests, ...map.nodes.flatMap((n) => n.storages), ...map.shared].filter((i) => PROBLEMS.includes(i.state)), "problem", "problems"),
  ].join(" · ") + (quorum[map.cluster.state] || "");
  // Nodes that have nothing to show step back while someone filters.
  const nodes = map.nodes.filter((n) => !filtering() || n.guests.some(wanted) ||
    ($("problems").checked && [n, ...n.storages].some((i) => PROBLEMS.includes(i.state))));
  $("nodes").replaceChildren(...(nodes.length ? nodes.map(nodeCard) : [el("p", { class: "empty" }, "Nothing matches.")]));
  const shared = map.shared.filter((s) => !filtering() || ($("problems").checked && PROBLEMS.includes(s.state)));
  $("shared").hidden = !shared.length;
  $("shared").querySelector(".tiles").replaceChildren(...shared.map((s) => storageTile("", s)));
  if (focused) document.querySelector(`[data-key="${CSS.escape(focused)}"]`)?.focus();
  if (open) fill();
}

function find(key) {
  for (const n of map.nodes) {
    for (const g of n.guests) if (`guest/${g.id}` === key) return { node: n, guest: g };
    for (const s of n.storages) if (`storage/${n.name}/${s.name}` === key) return { node: n, storage: s };
  }
  const s = map.shared.find((x) => `storage//${x.name}` === key);
  return s ? { storage: s } : null;
}

function fill() {
  const { node, guest: g, storage: s } = find(open) || {};
  if (!g && !s) { $("details").close(); return; }
  const rows = g ? [
    ["Kind", `${KINDS[g.kind]} ${g.id}`], ["State", state(g)], ["Why", g.reason], ["Node", node.name], ["Pool", g.pool],
    ["Tags", g.tags.join(", ")], ["CPU", g.cpu.total ? cores(g.cpu) : ""], ["Memory", g.memory.total ? space(g.memory) : ""],
    ["Running for", g.uptime ? duration(g.uptime) : ""], ["Operator", g.operator ? "in the operator's pool" : ""],
  ] : [
    ["Kind", s.kind], ["State", state(s, AVAILABLE)], ["Why", s.reason], ["Node", node ? node.name : "shared between nodes"],
    ["Used", s.usage.total ? space(s.usage) : ""],
  ];
  $("details-title").textContent = (g || s).name || open;
  $("details").querySelector("dl").replaceChildren(...rows.filter(([, v]) => v).flatMap(([k, v]) => [el("dt", null, k), el("dd", null, v)]));
}

function show(key) {
  open = key;
  fill();
  $("details").showModal();
}

function notice(text) {
  if ($("notice").textContent !== text) $("notice").textContent = text;
  $("notice").hidden = !text;
}

async function refresh() {
  try {
    const res = await fetch("api/map", { cache: "no-store", signal: AbortSignal.timeout(30000) });
    if (res.status === 401) { location.reload(); return; } // the session is over: the server shows the sign-in page
    if (!res.ok) throw new Error(`${res.status}`);
    const a = await res.json();
    $("signout").hidden = !a.signIn;
    if (a.map) {
      map = a.map;
      $("updated").textContent = `As of ${new Date(a.updated).toLocaleTimeString()}, refreshed every few seconds`;
    }
    notice(a.error ? `${a.error}. ${a.map ? "The map shows the last known state." : ""}`.trim() : "");
    draw();
  } catch {
    notice("The web page's server doesn't answer. Is the port-forward still running?");
  }
}

async function loop() {
  // A tab in the background doesn't ask.
  if (!document.hidden) await refresh();
  setTimeout(loop, 5000);
}

for (const id of ["search", "mine", "problems"]) $(id).addEventListener("input", draw);
$("details").addEventListener("close", () => { open = null; });
document.addEventListener("visibilitychange", () => { if (!document.hidden) refresh(); });
loop();
