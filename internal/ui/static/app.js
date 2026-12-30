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
let operator = null; // the VMNodePools and HostConfigs, when the page may show them
let ceph = null; // null when there is no Ceph
let hardware = {}; // the disks and networks of each node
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
const speed = (n) => `${bytes(n)}/s`;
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

function matches(text) {
  text = text.join(" ").toLowerCase();
  return $("search").value.toLowerCase().split(/\s+/).filter(Boolean).every((w) => text.includes(w));
}

function wanted(g) {
  return matches([g.name, g.id, g.pool, KINDS[g.kind], ...g.tags]) && (!$("mine").checked || g.operator) &&
    (!$("problems").checked || PROBLEMS.includes(g.state));
}

const filtering = () => $("search").value.trim() !== "" || $("mine").checked || $("problems").checked;

const DISK = { healthy: "healthy", warning: "worn", failed: "failing", unknown: "health unknown" };
const NETWORK = { healthy: "up", warning: "down", stopped: "down" };
const DISKS = { ssd: "SSD", hdd: "Hard disk", nvme: "NVMe SSD", usb: "USB disk" };
const disksOf = (n) => (hardware[n.name] && hardware[n.name].disks) || [];
const networksOf = (n) => (hardware[n.name] && hardware[n.name].networks) || [];
const hardwareOf = (n) => [...disksOf(n), ...networksOf(n)];

function networkText(i) {
  return [i.kind, i.vlan ? `VLAN ${i.vlan}${i.device ? ` on ${i.device}` : ""}` : "", i.ports.length ? `with ${i.ports.join(", ")}` : "", i.addresses.join(", ")].filter(Boolean).join(" · ");
}

// hardwareDetails returns what the dialog shows of a disk or network.
function hardwareDetails(key) {
  for (const n of map.nodes) {
    const d = disksOf(n).find((x) => `disk/${n.name}/${x.name}` === key);
    if (d) {
      return { title: d.name, more: [], rows: [["Kind", DISKS[d.kind] || "Disk"], ["State", state(d, DISK)], ["Why", d.reason], ["Node", n.name], ["Model", d.model],
        ["Size", bytes(d.size)], ["Used for", d.use], ["Life used", d.worn === null ? "" : `${d.worn}% of what it is rated for`]] };
    }
    const i = networksOf(n).find((x) => `network/${n.name}/${x.name}` === key);
    if (i) return { title: i.name, more: [], rows: [["Kind", networkText(i)], ["State", state(i, NETWORK)], ["Why", i.reason], ["Node", n.name]] };
  }
  return null;
}

let hardwareAt = 0;
async function refreshHardware() {
  hardwareAt = Date.now();
  try {
    const res = await fetch("api/hardware", { cache: "no-store", signal: AbortSignal.timeout(30000) });
    if (!res.ok) return; // the map's request deals with an ended session
    hardware = Object.fromEntries((await res.json()).map((h) => [h.node, h]));
    draw();
  } catch { /* the map's request tells it */ }
}

function nodeCard(n) {
  const guests = n.guests.filter(wanted);
  const storages = filtering() ? n.storages.filter((s) => $("problems").checked && PROBLEMS.includes(s.state)) : n.storages;
  const disks = disksOf(n).filter((d) => !filtering() || ($("problems").checked && isProblem(d)));
  // The others are in the node's dialog.
  const networks = networksOf(n).filter((i) => isProblem(i) && (!filtering() || $("problems").checked));
  const parts = [];
  if (guests.length) parts.push(el("h3", null, "VMs, containers and templates"), el("div", { class: "tiles" }, ...guests.map((g) => guestTile(n.name, g))));
  if (storages.length) parts.push(el("h3", null, "Its own storages"), el("div", { class: "tiles" }, ...storages.map((s) => storageTile(n.name, s))));
  if (disks.length) parts.push(el("h3", null, "Disks"), el("div", { class: "tiles" }, ...disks.map((d) => tile(`disk/${n.name}/${d.name}`, d.name, [DISKS[d.kind], bytes(d.size), d.use].filter(Boolean).join(" · "), state(d, DISK)))));
  if (networks.length) parts.push(el("h3", null, "Networks with a problem"), el("div", { class: "tiles" }, ...networks.map((i) => tile(`network/${n.name}/${i.name}`, i.name, i.kind, state(i, NETWORK)))));
  if (!parts.length) parts.push(el("p", { class: "empty" }, filtering() ? "Nothing here matches." : "Nothing that this token may see."));
  return el("article", { class: "node" },
    el("div", { class: "head" }, el("h2", null, el("button", { type: "button", "data-key": `node/${n.name}`, onclick: () => show(`node/${n.name}`) }, n.name)), state(n, ONLINE)),
    n.reason ? el("p", { class: "reason" }, n.reason) : null,
    n.state === "failed" ? null : el("div", { class: "meters" }, meter("CPU", n.cpu, cores), meter("Memory", n.memory, space)),
    ...parts);
}

const READY = { healthy: "ready", stopped: "paused" };
const isProblem = (i) => PROBLEMS.includes(i.state);
const phase = (v) => ({ [v.state]: v.phase === "Ready" ? STATES[v.state][1] : v.phase.toLowerCase(), healthy: "ready" });
const step = (h) => ({ [h.state]: h.step.toLowerCase() });

function tile(key, title, small, stateLine) {
  return el("button", { type: "button", class: "tile", "data-key": key, title, onclick: () => show(key) },
    el("b", null, title), el("small", null, small), stateLine);
}

// operatorCard is a VMNodePool or a HostConfig, with its VMs or hosts.
function operatorCard(kind, o, text, tiles, none) {
  const key = `${kind}/${o.name}`;
  return el("article", { class: "node" },
    el("div", { class: "head" }, el("h2", null, el("button", { type: "button", "data-key": key, onclick: () => show(key) }, o.name)), state(o, READY)),
    el("p", { class: "reason" }, text), o.reason && !/^\d+\/\d+ VMs ready$/.test(o.reason) ? el("p", { class: "reason" }, o.reason) : null,
    tiles.length ? el("div", { class: "tiles" }, ...tiles) : none ? el("p", { class: "empty" }, none) : null);
}

function drawOperator() {
  const cards = [];
  // Someone who looks for a pool wants to see all of it.
  const part = (o, kind, items, text) => {
    if ($("problems").checked) items = items.filter(isProblem);
    if (!matches([o.name, kind])) items = items.filter((i) => matches([o.name, kind, ...text(i)]));
    else if (!$("problems").checked || isProblem(o)) return items;
    return items.length ? items : null;
  };
  for (const p of operator ? operator.pools : []) {
    const vms = part(p, "VMNodePool", p.vms, (v) => [v.name, v.id, v.proxmoxNode, ...(v.addresses || [])]);
    if (vms) cards.push(operatorCard("pool", p, `VMNodePool · ${p.ready} of ${p.desired} ${p.desired === 1 ? "VM" : "VMs"} ready`,
      vms.map((v) => tile(`vm/${v.name}`, v.name, v.id ? `VM ${v.id} on ${v.proxmoxNode}` : "VM", state(v, phase(v)))),
      filtering() ? "" : "No VMs at the moment."));
  }
  for (const c of operator ? operator.hostConfigs : []) {
    const hosts = part(c, "HostConfig", c.hosts, (h) => [h.host]);
    if (hosts) cards.push(operatorCard("config", c, `HostConfig · ${c.summary || "0/0"} configured`,
      hosts.map((h) => tile(`host/${c.name}/${h.host}`, h.host, h.lastRun ? `last run ${ago(h.lastRun)}` : "first run", state(h, step(h)))),
      filtering() ? "" : "No hosts at the moment."));
  }
  $("operator").hidden = !cards.length;
  $("operator").querySelector(".cards").replaceChildren(...cards);
}

const HEALTH = { healthy: "healthy", failed: "failing" };
const OSD = { healthy: "up", failed: "down", stopped: "out" };
const osdState = (o) => state(o, o.up ? { ...OSD, failed: "almost full", warning: "filling up" } : OSD);
const percent = (share) => `${share > 0 && share < 0.01 ? "under 1" : Math.round(share * 100)}%`;

function drawCeph() {
  let osds = ceph ? ceph.osds : [];
  let pools = ceph ? ceph.pools : [];
  if (filtering()) {
    const all = matches(["ceph"]) && !$("mine").checked;
    osds = osds.filter((o) => all || matches(["ceph", o.name, o.node]));
    pools = pools.filter((p) => all || matches(["ceph", p.name]));
    if ($("problems").checked) { osds = osds.filter(isProblem); pools = []; }
    if ($("mine").checked) { osds = []; pools = []; }
  }
  const shown = ceph && (!filtering() || osds.length || pools.length || ($("problems").checked && !$("mine").checked && isProblem(ceph) && matches(["ceph"])));
  $("ceph").hidden = !shown && !$("ceph-notice").textContent;
  if (!shown) { $("ceph").querySelector(".cards").replaceChildren(); return; }
  const of = (list, good) => `${list.filter(good).length} of ${list.length}`;
  $("ceph").querySelector(".cards").replaceChildren(el("article", { class: "node" },
    el("div", { class: "head" }, el("h2", null, el("button", { type: "button", "data-key": "ceph", onclick: () => show("ceph") }, "Health")), state(ceph, HEALTH)),
    ceph.reason ? el("p", { class: "reason" }, ceph.reason) : null,
    el("p", { class: "reason" }, [ceph.osds.length ? `${of(ceph.osds, (o) => o.up)} OSDs up` : "", `${of(ceph.monitors, (m) => m.state === "healthy")} monitors work`,
      `reads ${speed(ceph.read)}, writes ${speed(ceph.write)}`, ceph.recovery ? `recovers ${speed(ceph.recovery)}` : ""].filter(Boolean).join(" · ")),
    ceph.missing ? el("p", { class: "reason" }, `? ${ceph.missing}`) : null,
    el("div", { class: "meters" }, meter("Used, with all copies", ceph.usage, space)),
    osds.length ? el("h3", null, "OSDs") : null,
    osds.length ? el("div", { class: "tiles" }, ...osds.map((o) => tile(`osd/${o.name}`, o.name, `${o.node} · ${percent(o.usage.total ? o.usage.used / o.usage.total : 0)} used`, osdState(o)))) : null,
    pools.length ? el("h3", null, "Pools") : null,
    pools.length ? el("div", { class: "tiles" }, ...pools.map((p) => tile(`cephpool/${p.name}`, p.name, `${copies(p)} · ${percent(p.share)} used`, null))) : null));
}

const copies = (p) => (p.kind === "erasure" ? `${p.copies} parts` : `${p.copies} ${p.copies === 1 ? "copy" : "copies"}`);

// cephDetails returns what the dialog shows of Ceph, an OSD or a pool.
function cephDetails(key) {
  if (!ceph) return null;
  if (key === "ceph") {
    return {
      title: "Ceph",
      rows: [["State", state(ceph, HEALTH)], ["Used", `${space(ceph.usage)}, with all copies`],
        ["Monitors", ceph.monitors.map((m) => `${m.name}${m.state === "healthy" ? "" : " (doesn't take part)"}`).join(", ")],
        ["Traffic", `reads ${speed(ceph.read)}, writes ${speed(ceph.write)}`], ["Recovery", ceph.recovery ? speed(ceph.recovery) : ""],
        ["Placement groups", ceph.groups.map((g) => `${g.count} ${g.state}`).join(", ")]],
      more: ceph.checks.length ? list("What is wrong", ceph.checks.map((k) => el("li", null,
        k.muted ? el("span", null, "muted") : el("span", { class: k.state }, `${STATES[k.state][0]} ${k.state === "failed" ? "error" : STATES[k.state][1]}`),
        k.message, el("span", null, k.name), ...k.details.map((d) => el("span", null, d))))) : [],
    };
  }
  const o = ceph.osds.find((x) => `osd/${x.name}` === key);
  if (o) {
    return { title: o.name, more: [], rows: [["Kind", `Ceph OSD${o.kind ? `, ${o.kind}` : ""}`], ["State", osdState(o)], ["Why", o.reason], ["Node", o.node],
      ["Used", o.usage.total ? space(o.usage) : ""], ["Latency", o.up ? `${o.latencyMs} ms` : ""]] };
  }
  const p = ceph.pools.find((x) => `cephpool/${x.name}` === key);
  return p ? { title: p.name, more: [], rows: [["Kind", `Ceph pool, ${p.kind}`], ["Keeps", copies(p)], ["Works with", p.needed ? `at least ${p.needed} of them` : ""],
    ["Used", `${bytes(p.used)}, with all ${p.kind === "erasure" ? "parts" : "copies"}`], ["Share", `${percent(p.share)} of the space it can have`]] } : null;
}

let cephAt = 0;
async function refreshCeph() {
  cephAt = Date.now();
  try {
    const res = await fetch("api/ceph", { cache: "no-store", signal: AbortSignal.timeout(30000) });
    if (!res.ok) return; // the map's request deals with an ended session
    const a = await res.json();
    ceph = a.ceph;
    notice("ceph-notice", a.error ? `${a.error}. ${ceph ? `This is its state as of ${new Date(a.updated).toLocaleTimeString()}.` : ""}`.trim() : "");
  } catch {
    if (ceph) notice("ceph-notice", "Ceph's state isn't answered at the moment. This is the last known one.");
  }
  draw();
}

function ago(t) {
  const s = Math.max(0, (Date.now() - new Date(t)) / 1000);
  return s < 60 ? "just now" : `${duration(s)} ago`;
}

function draw() {
  if (!map) return;
  const focused = document.activeElement && document.activeElement.dataset.key;
  drawOperator();
  drawCeph();
  drawAvailability();
  drawBackups();
  drawSDN();
  drawFirewall();
  drawTasks();
  $("cluster").textContent = map.cluster.name ? `Proxmox cluster ${map.cluster.name}` : "Proxmox cluster";
  const guests = map.nodes.flatMap((n) => n.guests);
  const count = (list, one, many) => `${list.length} ${list.length === 1 ? one : many}`;
  const quorum = { healthy: "", failed: ` · ✕ ${map.cluster.reason}`, unknown: map.cluster.reason ? ` · ? ${map.cluster.reason}` : "" };
  $("summary").textContent = [
    count(map.nodes, "node", "nodes"),
    `${guests.filter((g) => g.state === "healthy").length} running`,
    count(guests.filter((g) => g.operator), "of the operator", "of the operator"),
    count([...map.nodes, ...guests, ...map.nodes.flatMap((n) => [...n.storages, ...hardwareOf(n)]), ...map.shared,
      ...(operator ? [// A pool counts only when it is more than the trouble of its VMs.
        ...operator.pools.flatMap((p) => (p.vms.some(isProblem) ? p.vms : [p])), ...operator.hostConfigs] : []),
      ...(ceph ? (ceph.osds.some(isProblem) ? ceph.osds : [ceph]) : []), ...(backups ? backups.jobs : []), ...(firewall ? [firewall] : []), ...(sdn ? [...sdn.zones.filter((z) => z.state !== "failed"), ...sdn.networks] : []), ...(availability ? [...availability.nodes, ...availability.replications,
        ...availability.guests.filter((g) => !(guestOf(g.guest) && isProblem(guestOf(g.guest))))] : [])].filter(isProblem), "problem", "problems"),
  ].join(" · ") + (quorum[map.cluster.state] || "");
  // Nodes that have nothing to show step back while someone filters.
  const nodes = map.nodes.filter((n) => !filtering() || n.guests.some(wanted) ||
    ($("problems").checked && [n, ...n.storages, ...hardwareOf(n)].some((i) => PROBLEMS.includes(i.state))));
  $("nodes").replaceChildren(...(nodes.length ? nodes.map(nodeCard) : [el("p", { class: "empty" }, "Nothing matches.")]));
  const shared = map.shared.filter((s) => !filtering() || ($("problems").checked && PROBLEMS.includes(s.state)));
  $("shared").hidden = !shared.length;
  $("shared").querySelector(".tiles").replaceChildren(...shared.map((s) => storageTile("", s)));
  if (focused) document.querySelector(`[data-key="${CSS.escape(focused)}"]`)?.focus();
  if (open) fill();
}

function findOperator(key) {
  if (!operator) return null;
  for (const p of operator.pools) {
    if (`pool/${p.name}` === key) return { pool: p };
    for (const v of p.vms) if (`vm/${v.name}` === key || (v.id && `guest/${v.id}` === key)) return { vm: v, of: p };
  }
  for (const c of operator.hostConfigs) {
    if (`config/${c.name}` === key) return { config: c };
    for (const h of c.hosts) if (`host/${c.name}/${h.host}` === key) return { host: h };
  }
  return null;
}

function vmRows(v, pool) {
  const n = v.node;
  return [
    ["VMNodePool", pool.name], ["Phase", v.phase], [v.state === "healthy" || v.state === "busy" ? "Message" : "Problem", v.reason && el("span", { class: v.state }, `${STATES[v.state][0]} ${v.reason}`)], ["Addresses", (v.addresses || []).join(", ")],
    ["Created", v.created && ago(v.created)], ["Outdated", (v.outdated || []).join(", ")], ["To be replaced", v.named && "yes, someone asked for it"],
    ["Kubernetes node", n && `${n.name}, ${n.ready ? "Ready" : `not Ready: ${n.reason}`}${n.cordoned ? ", cordoned" : ""}, ${n.version}`],
    ...v.hosts.map((h) => [`HostConfig ${h.config}`, hostText(h)]),
  ];
}

const hostText = (h) => [h.step, h.reason, h.lastRun && `last run ${ago(h.lastRun)}`].filter(Boolean).join(", ");

function list(title, items) {
  return items.length ? [el("h3", null, title), el("ul", { class: "log" }, ...items)] : [];
}

// operatorDetails returns the rows and lists of the dialog for something of the operator.
function operatorDetails({ pool, config, host }) {
  if (host) return { title: host.host, rows: [["HostConfig", host.config], ["State", state(host, step(host))], ["Reason", host.reason], ["Last run", host.lastRun && ago(host.lastRun)]], more: [] };
  const o = pool || config;
  return {
    title: o.name,
    rows: [
      ["Kind", pool ? "VMNodePool" : "HostConfig"], ["State", state(o, READY)], ["Why", o.reason],
      ...(pool ? [["VMs", `${o.ready} of ${o.desired} ready`]] : [["Hosts", `${o.summary || "0/0"} configured`], ["Running now", o.job && `Job ${o.job}`]]),
    ],
    more: [
      ...list("Conditions", o.conditions.map((c) => el("li", null, el("b", null, `${c.type}: ${c.status}`), ` ${c.message || c.reason}`, el("span", null, `${c.reason}, since ${ago(c.since).replace(" ago", "").replace("just now", "a moment")}`)))),
      ...list("Recent events", o.events.map((e) => el("li", null, e.warning ? el("span", { class: "warning" }, "▲ warning") : null, e.message, el("span", null, `${e.reason}, ${ago(e.time)}`)))),
      ...(o.events.length ? [] : [el("p", { class: "empty" }, "No recent events. Kubernetes keeps them for an hour.")]),
    ],
  };
}

let availability = null; // null when the token may not read it
const HA = (g) => ({ [g.state]: g.is });
const REPLICATION = { healthy: "last run worked", failed: "last run failed", busy: "running", stopped: "turned off", unknown: "never ran" };

function drawAvailability() {
  let { guests = [], nodes = [], replications = [], missing = "" } = availability || {};
  if (filtering()) {
    const wantedGuest = (id, ...text) => matches([guestName(id), id, ...text]) && (!$("mine").checked || (guestOf(id) && guestOf(id).operator));
    guests = guests.filter((g) => wantedGuest(g.guest, "high availability", g.node, g.group, g.comment) && (!$("problems").checked || isProblem(g)));
    replications = replications.filter((r) => wantedGuest(r.guest, "replication", r.from, r.to, r.comment) && (!$("problems").checked || isProblem(r)));
    nodes = nodes.filter((n) => matches(["high availability", n.name]) && !$("mine").checked && (!$("problems").checked || isProblem(n)));
    missing = "";
  }
  $("availability").hidden = ![guests, nodes, replications].some((l) => l.length) && !missing && !$("availability-notice").textContent;
  const tiles = (title, items) => (items.length ? [el("h3", null, title), el("div", { class: "tiles" }, ...items)] : []);
  $("availability").querySelector(".node").replaceChildren(
    ...tiles("Kept running by Proxmox HA", guests.map((g) => tile(`ha/${g.guest}`, guestName(g.guest), `on ${g.node || "no node"}${g.group ? ` · group ${g.group}` : ""}`, state(g, HA(g))))),
    ...tiles("Nodes whose HA service needs attention", nodes.map((n) => tile(`hanode/${n.name}`, n.name, n.reason, state(n, { busy: "maintenance" })))),
    ...tiles("Replication", replications.map((r) => tile(`replication/${r.id}`, guestName(r.guest), `${r.from} to ${r.to}`, state(r, REPLICATION)))),
    ...(missing ? [el("p", { class: "empty" }, `? ${missing}`)] : []));
}

function availabilityDetails(key) {
  if (!availability) return null;
  const named = (id) => `${guestName(id)}${guestOf(id) ? ` (${id})` : ""}`;
  const g = availability.guests.find((x) => `ha/${x.guest}` === key);
  if (g) return { title: guestName(g.guest), more: [], rows: [["Kind", "Kept running by Proxmox HA"], ["Guest", named(g.guest)], ["State", state(g, HA(g))], ["Wanted", g.wanted], ["Why", g.reason], ["Node", g.node], ["Group", g.group], ["Comment", g.comment]] };
  const n = availability.nodes.find((x) => `hanode/${x.name}` === key);
  if (n) return { title: n.name, more: [], rows: [["Kind", "Proxmox node"], ["State", state(n, { busy: "maintenance" })], ["Why", n.reason]] };
  const r = availability.replications.find((x) => `replication/${x.id}` === key);
  return r ? { title: guestName(r.guest), more: [], rows: [["Kind", `Replication job ${r.id}`], ["Guest", named(r.guest)], ["State", state(r, REPLICATION)], ["Why", r.reason], ["From", r.from], ["To", r.to], ["When", r.schedule],
    ["Last copy", r.last ? `${new Date(r.last * 1000).toLocaleString()}, ${ago(r.last * 1000)}` : "none yet"], ["Next run", r.next && new Date(r.next * 1000).toLocaleString()], ["Comment", r.comment]] } : null;
}

let availabilityAt = 0;
async function refreshAvailability() {
  availabilityAt = Date.now();
  let problem = "";
  try {
    const res = await fetch("api/availability", { cache: "no-store", signal: AbortSignal.timeout(30000) });
    if (res.ok) availability = await res.json();
    else if (availability && res.status !== 401) problem = "This can't be read at the moment. It is what was last known.";
  } catch {
    if (availability) problem = "This isn't answered at the moment. It is what was last known.";
  }
  const used = availability && [availability.guests, availability.nodes, availability.replications].some((l) => l.length);
  notice("availability-notice", used ? problem : "");
  draw();
}

let sdn = null; // null when the token may not read it
const NETWORKS = { healthy: "available", warning: "not applied", failed: "doesn't work" };

function drawSDN() {
  let { zones = [], networks = [], missing = [] } = sdn || {};
  const used = zones.length || networks.length;
  if (filtering()) {
    const wantedItem = (i, ...text) => !$("mine").checked && matches(["virtual network", i.name, ...text]) && (!$("problems").checked || isProblem(i));
    zones = zones.filter((z) => wantedItem(z, "zone", z.kind));
    networks = networks.filter((n) => wantedItem(n, n.zone, n.tag, n.comment, ...(n.subnets || []).map((s) => s.cidr)));
    missing = [];
  }
  $("sdn").hidden = !zones.length && !networks.length && !(used && missing.length) && !$("sdn-notice").textContent;
  const tiles = (title, items) => (items.length ? [el("h3", null, title), el("div", { class: "tiles" }, ...items)] : []);
  $("sdn").querySelector(".node").replaceChildren(
    ...tiles("Zones", zones.map((z) => tile(`sdn/zone/${z.name}`, z.name, z.kind, state(z, NETWORKS)))),
    ...tiles("Networks", networks.map((n) => tile(`sdn/network/${n.name}`, n.name, [n.comment, `zone ${n.zone}`, n.tag && `tag ${n.tag}`].filter(Boolean).join(" · "), state(n, NETWORKS)))),
    ...(used ? missing : []).map((m) => el("p", { class: "empty" }, `? ${m}`)));
}

const settingText = (s) => `${s.name}: ${s.is}`;
const changeText = (c) => `${c.name}: ${c.was ? `${c.was}, then ` : ""}${c.is || "not set"}`;

function sdnDetails(key) {
  const [part, kind, name] = key.split("/");
  if (!sdn || part !== "sdn") return null;
  const i = (kind === "zone" ? sdn.zones : sdn.networks).find((x) => x.name === name);
  if (!i) return null;
  const more = [
    ...list("Changes that aren't applied yet", (i.changes || []).map((c) => el("li", null, changeText(c)))),
    ...list("Subnets", (i.subnets || []).map((s) => el("li", null, el("b", null, s.cidr), s.reason ? el("span", { class: s.state }, `${STATES[s.state][0]} ${s.reason}`) : null,
      ...(s.settings.length ? [el("span", null, s.settings.map(settingText).join(" · "))] : []), ...(s.changes || []).map((c) => el("span", { class: "warning" }, changeText(c)))))),
    ...list("Settings", i.settings.map((s) => el("li", null, settingText(s)))),
  ];
  const inZone = kind === "zone" ? sdn.networks.filter((n) => n.zone === name).map((n) => n.name).join(", ") : "";
  return { title: i.name, more, rows: [["Kind", kind === "zone" ? `Zone, ${i.kind}` : "Virtual network"], ["State", state(i, NETWORKS)], ["Why", i.reason], ["Zone", i.zone], ["Tag", i.tag], ["Comment", i.comment], ["Networks", inZone]] };
}

let sdnAt = 0;
async function refreshSDN() {
  sdnAt = Date.now();
  let problem = "";
  try {
    const res = await fetch("api/sdn", { cache: "no-store", signal: AbortSignal.timeout(30000) });
    if (res.ok) sdn = await res.json();
    else if (sdn && res.status !== 401) problem = "This can't be read at the moment. It is what was last known.";
  } catch {
    if (sdn) problem = "This isn't answered at the moment. It is what was last known.";
  }
  notice("sdn-notice", sdn && (sdn.zones.length || sdn.networks.length) ? problem : "");
  draw();
}

let firewall = null; // the cluster's; null when the token may not read it
const FIREWALL = { healthy: "on", warning: "needs attention", stopped: "off" };
const amount = (n, one, many) => `${n} ${n === 1 ? one : many}`;

function drawFirewall() {
  const { groups = [], sets = [], rules = [] } = firewall || {};
  const tiles = !firewall ? [] : [
    { item: firewall, tile: () => tile("firewall/cluster", "Whole cluster", amount(rules.length, "rule", "rules"), state(firewall, FIREWALL)), words: ["whole cluster"] },
    ...groups.map((g) => ({ item: {}, tile: () => tile(`firewall/group/${g.name}`, g.name, "Security group", el("small", null, g.comment || "")), words: ["security group", g.name, g.comment] })),
    ...sets.map((s) => ({ item: {}, tile: () => tile(`firewall/set/${s.name}`, s.name, "IP set", el("small", null, s.comment || "")), words: ["ip set", s.name, s.comment] })),
  ].filter((t) => !filtering() || (matches(["firewall", ...t.words]) && !$("mine").checked && (!$("problems").checked || isProblem(t.item))));
  $("firewall").hidden = !tiles.length && !$("firewall-notice").textContent;
  $("firewall").querySelector(".node").replaceChildren(...(tiles.length ? [el("div", { class: "tiles" }, ...tiles.map((t) => t.tile()))] : []));
}

function firewallDetails(key) {
  if (!firewall || !key.startsWith("firewall/")) return null;
  if (key === "firewall/cluster") return { title: "Firewall of the whole cluster", more: firewallShown, rows: [["State", state(firewall, FIREWALL)], ["Why", firewall.reason], ["Other incoming traffic", firewall.in], ["Other outgoing traffic", firewall.out]] };
  const [, kind, name] = key.split("/");
  const of = (kind === "group" ? firewall.groups : firewall.sets || []).find((x) => x.name === name);
  if (!of) return null;
  readFirewall(key, { [kind]: name });
  return { title: name, more: ofFirewall.shown, rows: [["Kind", kind === "group" ? "Security group" : "IP set"], ["Comment", of.comment]] };
}

function rulesShown(f, title) {
  const directions = { in: "Incoming", out: "Outgoing", forward: "Forwarded", group: "Security group" };
  return f.rules.length ? list(title, f.rules.map((r) => el("li", null, el("b", null, `${directions[r.direction] || r.direction}: ${r.action}`),
    el("span", null, [r.match || (r.direction === "group" ? "" : "everything"), r.state === "stopped" ? "turned off" : "", r.comment].filter(Boolean).join(" · ")),
    r.reason ? el("span", { class: r.state }, `${STATES[r.state][0]} ${r.reason}`) : null))) : [el("h3", null, title), el("p", { class: "empty" }, "None.")];
}

// The firewall of what is in the dialog, like contents below.
let ofFirewall = { of: null };
let firewallShown = [];

async function readFirewall(key, query) {
  if (ofFirewall.of === key && Date.now() - ofFirewall.at < 60000) return;
  const mine = ofFirewall = { of: key, at: Date.now(), shown: ofFirewall.of === key ? ofFirewall.shown : [el("p", { class: "empty" }, "Reading the firewall…")] };
  let problem = "";
  try {
    const res = await fetch(`api/firewall?${new URLSearchParams(query)}`, { cache: "no-store", signal: AbortSignal.timeout(30000) });
    if (res.status === 401) { location.reload(); return; }
    if (res.ok) {
      const f = await res.json();
      mine.shown = "set" in query ? entriesShown(f) : "group" in query ? rulesShown(f, "Rules") : [
        el("h3", null, "Firewall"), el("ul", { class: "log" }, el("li", null, el("span", { class: f.state }, `${STATES[f.state][0]} ${FIREWALL[f.state] || STATES[f.state][1]}`), f.reason ? el("span", { class: f.state }, f.reason) : null,
          f.in ? el("span", null, `Other traffic: ${f.in} incoming, ${f.out} outgoing`) : null)),
        ...(f.rules.length ? rulesShown(f, "Firewall rules") : [])];
    } else problem = res.status === 403 ? "" : "Its firewall can't be read at the moment.";
    if (res.status === 403) mine.shown = [];
  } catch {
    problem = "The web page's server doesn't answer.";
  }
  if (problem) mine.shown = [el("p", { class: "empty" }, problem)];
  if (ofFirewall === mine && open === key) fill();
}

function entriesShown(f) {
  const entries = f.entries || [];
  return [...list("Addresses", entries.map((e) => el("li", null, `${e.except ? "not " : ""}${e.cidr}`, e.comment ? el("span", null, e.comment) : null, e.reason ? el("span", { class: "failed" }, `${STATES.failed[0]} ${e.reason}`) : null))),
    entries.length ? null : el("p", { class: "empty" }, "It is empty."),
    f.total > entries.length ? el("p", { class: "empty" }, `These are the first ${entries.length} of ${f.total}.`) : null].filter(Boolean);
}

let firewallAt = 0;
async function refreshFirewall() {
  firewallAt = Date.now();
  let problem = "";
  try {
    const res = await fetch("api/firewall", { cache: "no-store", signal: AbortSignal.timeout(30000) });
    if (res.ok) {
      firewall = await res.json();
      firewallShown = [...rulesShown(firewall, "Rules"), ...list("Names for addresses", (firewall.aliases || []).map((a) => el("li", null, a.name, el("span", null, [a.cidr, a.comment].filter(Boolean).join(" · ")))))];
    } else if (firewall && res.status !== 401) problem = "This can't be read at the moment. It is what was last known.";
  } catch {
    if (firewall) problem = "This isn't answered at the moment. It is what was last known.";
  }
  notice("firewall-notice", problem);
  draw();
}

let backups = null; // null when the token may not read them
const JOB = { healthy: "last run worked", failed: "last run failed", warning: "last run had warnings", busy: "running", stopped: "turned off", unknown: "no recent run" };
const COUNT = (n, one) => `${n} ${n === 1 ? one : `${one}s`}`;
const jobWhat = (j) => (j.all ? `All guests${j.exclude.length ? ` but ${j.exclude.join(", ")}` : ""}` : j.pool ? `Pool ${j.pool}` : j.guests.length <= 3 ? j.guests.map(guestName).join(", ") : COUNT(j.guests.length, "guest"));
const guestOf = (id) => map.nodes.flatMap((n) => n.guests).find((g) => g.id === id);
const guestName = (id) => { const g = guestOf(id); return (g && g.name) || `guest ${id}`; };

function drawBackups() {
  let jobs = backups ? backups.jobs : [];
  let without = backups ? backups.without : [];
  if (filtering()) {
    jobs = jobs.filter((j) => matches(["backup", j.comment, j.storage, j.pool, j.schedule, ...j.guests.flatMap((id) => [guestName(id), id])]) && (!$("problems").checked || isProblem(j)) && !$("mine").checked);
    without = without.filter((g) => matches(["backup", g.name, g.id]) && !$("problems").checked && !$("mine").checked);
  }
  const none = backups && !backups.jobs.length;
  if (none) without = [];
  $("backups").hidden = !jobs.length && !without.length && !$("backups-notice").textContent && !(none && !filtering());
  $("backups").querySelector(".node").replaceChildren(...[
    none ? el("p", { class: "empty" }, "Proxmox has no backup jobs.") : null,
    jobs.length ? el("h3", null, "Jobs") : null,
    jobs.length ? el("div", { class: "tiles" }, ...jobs.map((j) => tile(`job/${j.id}`, jobWhat(j), `${j.schedule} to ${j.storage}`, state(j, JOB)))) : null,
    without.length ? el("h3", null, "In no backup job") : null,
    without.length ? el("div", { class: "tiles" }, ...without.map((g) => tile(`nobackup/${g.id}`, g.name || `guest ${g.id}`, `${KINDS[g.kind]} ${g.id}`, null))) : null,
  ].filter(Boolean));
}

function backupDetails(key) {
  if (!backups) return null;
  const g = key.startsWith("nobackup/") && backups.without.find((x) => `nobackup/${x.id}` === key);
  if (g) return { title: g.name || `guest ${g.id}`, more: [], rows: [["Kind", `${KINDS[g.kind]} ${g.id}`], ["Backup", "No backup job covers it. If that isn't on purpose, add it to one in Proxmox."]] };
  const j = backups.jobs.find((x) => `job/${x.id}` === key);
  if (!j) return null;
  return { title: jobWhat(j), rows: [["Kind", "Backup job"], ["State", state(j, JOB)], ["Comment", j.comment], ["Backs up", j.guests.map((id) => `${guestName(id)}${guestOf(id) ? ` (${id})` : ""}`).join(", ") || jobWhat(j)],
    ["To", j.storage], ["When", j.schedule], ["Runs on", j.node || "all nodes"], ["Last run", j.last && `${new Date(j.last * 1000).toLocaleString()}, ${ago(j.last * 1000)}`], ["Next run", j.next && new Date(j.next * 1000).toLocaleString()]],
    more: [...list("What went wrong", j.reasons.map((r) => el("li", null, r))),
      ...(j.state === "unknown" ? [el("p", { class: "empty" }, "Its last run isn't among the latest tasks that Proxmox keeps, or it never ran.")] : [])] };
}

let backupsAt = 0;
async function refreshBackups() {
  backupsAt = Date.now();
  let problem = "";
  try {
    const res = await fetch("api/backups", { cache: "no-store", signal: AbortSignal.timeout(30000) });
    if (res.ok) backups = await res.json();
    else if (backups && res.status !== 401) problem = "The backup jobs can't be read at the moment. This is what was last known.";
  } catch {
    if (backups) problem = "The backup jobs aren't answered at the moment. This is what was last known.";
  }
  notice("backups-notice", problem);
  draw();
}

let tasks = null;
let allTasks = false; // whether the older ones are shown too
const SHOWN = 10;
const TASK = { healthy: "done", busy: "running", warning: "warnings", failed: "failed" };
const TASKS = {
  qmstart: "Start", qmstop: "Stop", qmshutdown: "Shut down", qmreboot: "Reboot", qmreset: "Reset", qmcreate: "Create", qmdestroy: "Delete", qmclone: "Clone", qmconfig: "Change settings", qmmigrate: "Migrate",
  qmsnapshot: "Take a snapshot", qmdelsnapshot: "Delete a snapshot", qmrollback: "Go back to a snapshot", qmtemplate: "Make a template", qmrestore: "Restore", qmmove: "Move a disk", qmsuspend: "Pause", qmresume: "Resume", resize: "Resize a disk",
  vzstart: "Start", vzstop: "Stop", vzshutdown: "Shut down", vzreboot: "Reboot", vzcreate: "Create", vzdestroy: "Delete", vzclone: "Clone", vzmigrate: "Migrate", vzsnapshot: "Take a snapshot", vzrestore: "Restore",
  vzdump: "Back up", imgcopy: "Copy an image", imgdel: "Delete an image or disk", download: "Download a file", vncproxy: "Open the console", vncshell: "Open a shell", termproxy: "Open a terminal", spiceproxy: "Open the console",
  aptupdate: "Look for updates", startall: "Start all guests", stopall: "Stop all guests", migrateall: "Migrate all guests", srvreload: "Reload a service", srvrestart: "Restart a service", srvstart: "Start a service", srvstop: "Stop a service",
};

// about returns what a task works on.
function about(t) {
  const g = /^\d+$/.test(t.about || "") && map.nodes.flatMap((n) => n.guests).find((x) => x.id === Number(t.about));
  return { guest: g, text: g ? `${g.name || KINDS[g.kind]} (${g.id})` : t.about ? (/^\d+$/.test(t.about) ? `guest ${t.about}` : t.about) : "" };
}

const took = (t) => { const s = (t.end || Date.now() / 1000) - t.start; return s < 60 ? `${Math.max(0, Math.round(s))} s` : duration(s); };

function drawTasks() {
  const found = (tasks || []).filter((t) => {
    const { guest, text } = about(t);
    return matches([TASKS[t.type] || "", t.type, text, t.node, t.user]) && (!$("mine").checked || (guest && guest.operator)) && (!$("problems").checked || isProblem(t));
  });
  $("tasks").hidden = !found.length && !$("tasks-notice").textContent;
  $("tasks").querySelector(".node").hidden = !found.length;
  const shown = allTasks ? found : found.filter((t, i) => i < SHOWN || t.state === "busy");
  $("tasks").querySelector("ul").replaceChildren(...shown.map((t) => el("li", null, el("button", { type: "button", "data-key": `task/${t.id}`, onclick: () => show(`task/${t.id}`) },
    state(t, TASK), el("span", null, [TASKS[t.type] || t.type, about(t).text].filter(Boolean).join(": ")), el("small", null, `${t.node} · ${ago(t.start * 1000)}`), el("small", null, `${t.end ? "took" : "for"} ${took(t)}`),
    t.reason ? el("span", { class: "reason" }, t.reason) : null))));
  $("all-tasks").hidden = found.length <= SHOWN || (!allTasks && shown.length === found.length);
  $("all-tasks").textContent = allTasks ? "Show fewer" : `Show all ${found.length}`;
}

let tasksAt = 0;
async function refreshTasks() {
  tasksAt = Date.now();
  let problem = "";
  try {
    const res = await fetch("api/tasks", { cache: "no-store", signal: AbortSignal.timeout(30000) });
    if (res.ok) tasks = await res.json();
    else if (tasks && res.status !== 401) problem = "The tasks can't be read at the moment. These are the last known ones.";
  } catch {
    if (tasks) problem = "The tasks aren't answered at the moment. These are the last known ones.";
  }
  notice("tasks-notice", problem);
  draw();
}

// The log of the task in the dialog, like contents below.
let log = { of: null };

async function readLog(t) {
  if (log.of === t.id && log.end === t.end && (t.end || Date.now() - log.at < 5000)) return;
  const mine = log = { of: t.id, end: t.end, at: Date.now(), shown: log.of === t.id ? log.shown : [el("p", { class: "empty" }, "Reading its log…")] };
  let shown;
  try {
    const res = await fetch(`api/tasklog?${new URLSearchParams({ id: t.id })}`, { cache: "no-store", signal: AbortSignal.timeout(30000) });
    if (res.status === 401) { location.reload(); return; }
    if (res.ok) {
      const l = await res.json();
      shown = [el("h3", null, "Log"), l.cut ? el("p", { class: "empty" }, `Only a part of it, ${l.lines.length} lines. All of it is in Proxmox.`) : null,
        l.lines.length ? el("pre", { tabindex: "0", "aria-label": "Log" }, l.lines.join("\n")) : el("p", { class: "empty" }, "Nothing yet.")].filter(Boolean);
    }
    else shown = [el("p", { class: "empty" }, res.status === 403 ? "The token may not read its log: it needs Sys.Audit on the node." : "Its log can't be read at the moment.")];
  } catch {
    shown = [el("p", { class: "empty" }, "The web page's server doesn't answer.")];
  }
  mine.shown = shown;
  if (log !== mine || open !== `task/${t.id}`) return;
  const old = $("more").querySelector("pre");
  const from = old && old.scrollHeight - old.scrollTop - old.clientHeight > 20 ? old.scrollTop : null;
  fill();
  const pre = $("more").querySelector("pre");
  if (pre) pre.scrollTop = from === null ? pre.scrollHeight : from; // the end says how it went, unless someone reads elsewhere
}

// What is in the storage in the dialog: its key, when it was read, and the elements that show it.
let contents = { of: null };
const VOLUMES = { iso: "ISO images", vztmpl: "Container templates", import: "Images to import", images: "Disks of VMs", rootdir: "Disks of containers", backup: "Backups", snippets: "Snippets" };

async function readContents(key, node, name) {
  if (contents.of === key && Date.now() - contents.at < 60000) return;
  const mine = contents = { of: key, at: Date.now(), shown: contents.of === key ? contents.shown : [el("p", { class: "empty" }, "Reading what is in it…")] };
  let problem = "";
  try {
    const res = await fetch(`api/contents?${new URLSearchParams(node ? { storage: name, node } : { storage: name })}`, { cache: "no-store", signal: AbortSignal.timeout(30000) });
    if (res.status === 401) { location.reload(); return; }
    if (res.ok) mine.shown = contentsShown(await res.json());
    else problem = { 403: "The token may not read what is in it: it needs Datastore.Audit.", 409: "What is in it can't be read, because no node reaches it." }[res.status] || "What is in it can't be read at the moment.";
  } catch {
    problem = "The web page's server doesn't answer.";
  }
  if (problem) mine.shown = [el("p", { class: "empty" }, problem)];
  if (contents === mine && open === key) fill();
}

function contentsShown(c) {
  const guests = map.nodes.flatMap((n) => n.guests);
  const text = (v) => {
    const g = v.guest && guests.find((x) => x.id === v.guest);
    return [bytes(v.size), v.created ? new Date(v.created * 1000).toLocaleString([], { dateStyle: "medium", timeStyle: "short" }) : "", v.guest ? `of ${g ? g.name || KINDS[g.kind] : "a guest that isn't on the map"} (${v.guest})` : ""].filter(Boolean).join(" · ");
  };
  const kinds = [...new Set([...Object.keys(VOLUMES), ...c.volumes.map((v) => v.kind)])];
  return [
    ...kinds.flatMap((k) => list(VOLUMES[k] || k, c.volumes.filter((v) => v.kind === k).map((v) => el("li", null, v.name, el("span", null, text(v)))))),
    c.total > c.volumes.length ? el("p", { class: "empty" }, `These are the newest ${c.volumes.length} of ${c.total}.`) : null,
    el("p", { class: "empty" }, `${c.total ? "" : "Nothing that this token may see. "}Proxmox leaves out disks and backups when the token may only read.`),
  ].filter(Boolean);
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
  if (open.startsWith("task/")) {
    const t = tasks.find((x) => `task/${x.id}` === open);
    if (!t) return; // it is no longer among the latest: what is shown stays
    readLog(t);
    put({ title: TASKS[t.type] || t.type, more: log.shown, rows: [["State", state(t, TASK)], ["Why", t.reason], ["About", about(t).text], ["Node", t.node], ["Started", `${new Date(t.start * 1000).toLocaleString()}, by ${t.user}`],
      [t.end ? "Took" : "Running for", took(t)], ["Proxmox's name", t.type]] });
    return;
  }
  const ofCeph = cephDetails(open);
  if (ofCeph) { put(ofCeph); return; }
  const ofAvailability = availabilityDetails(open);
  if (ofAvailability) { put(ofAvailability); return; }
  const ofSDN = sdnDetails(open);
  if (ofSDN) { put(ofSDN); return; }
  const firewallOf = firewallDetails(open);
  if (firewallOf) { put(firewallOf); return; }
  const ofBackups = backupDetails(open);
  if (ofBackups) { put(ofBackups); return; }
  const ofHardware = hardwareDetails(open);
  if (ofHardware) { put(ofHardware); return; }
  const ours = findOperator(open);
  if (ours && !ours.vm) { put({ ...operatorDetails(ours), actions: actionsFor(ours) }); return; }
  const n = map.nodes.find((x) => `node/${x.name}` === open);
  if (n) {
    const missing = hardware[n.name] && hardware[n.name].missing;
    readFirewall(open, { node: n.name });
    const more = [...list("Networks", networksOf(n).map((i) => el("li", null, el("b", null, i.name), el("span", { class: i.state }, `${STATES[i.state][0]} ${NETWORK[i.state]}${i.reason ? `: ${i.reason}` : ""}`), el("span", null, networkText(i))))),
      ...(missing ? [el("p", { class: "empty" }, `? ${missing}`)] : []), ...ofFirewall.shown];
    put({ title: n.name, more, usageOf: open, rows: [["Kind", "Proxmox node"], ["State", state(n, ONLINE)], ["Why", n.reason],
      ["CPU", n.cpu.total ? cores(n.cpu) : ""], ["Memory", n.memory.total ? space(n.memory) : ""], ["Running for", n.uptime ? duration(n.uptime) : ""]] });
    return;
  }
  const { node, guest: g, storage: s } = find(ours && ours.vm.id ? `guest/${ours.vm.id}` : open) || {};
  if (!g && !s && !ours) { $("details").close(); return; }
  // Proxmox may not show the VM yet, or not to this token.
  const rows = ours && !g ? [["Kind", ours.vm.id ? `VM ${ours.vm.id}` : "VM"], ["Node", ours.vm.proxmoxNode]] : g ? [
    ["Kind", `${KINDS[g.kind]} ${g.id}`], ["State", state(g)], ["Why", g.reason], ["Node", node.name], ["Pool", g.pool],
    ["Tags", g.tags.join(", ")], ["CPU", g.cpu.total ? cores(g.cpu) : ""], ["Memory", g.memory.total ? space(g.memory) : ""],
    ["Running for", g.uptime ? duration(g.uptime) : ""], ["Operator", g.operator ? "in the operator's pool" : ""],
  ] : [
    ["Kind", s.kind], ["State", state(s, AVAILABLE)], ["Why", s.reason], ["Node", node ? node.name : "shared between nodes"],
    ["Used", s.usage.total ? space(s.usage) : ""],
  ];
  if (ours) rows.push(...vmRows(ours.vm, ours.of));
  if (s && !g) readContents(open, node && node.name, s.name);
  if (g) readFirewall(open, { guest: g.id });
  put({ title: (g || s || ours.vm).name || open, rows, more: s && !g ? contents.shown : g ? ofFirewall.shown : [], usageOf: g && g.kind !== "template" ? `guest/${g.id}` : null, actions: [...actionsFor(ours), ...powerFor(g)] });
}

// What someone who may act can do with a VM of a pool, or a HostConfig.
function actionsFor(ours) {
  if (!mayAct || !ours) return [];
  const { vm: v, of: pool, config: c } = ours;
  if (v && v.phase !== "Deleting") {
    const about = { name: pool.name, vm: v.name };
    return v.named ? [{
      label: "Don't replace it", ask: `Keep ${v.name}? If its replacement has begun, the operator stops it. A new VM that is already there may stay or go, as the VMNodePool's settings say.`,
      yes: "Keep it", done: "The operator keeps it.", body: { action: "keep", ...about },
    }] : [{
      label: "Replace…", ask: `Replace ${v.name}? The operator creates a new VM first. Then it moves the pods off this one and deletes it with its disks.`,
      yes: "Replace it", done: "The operator replaces it. The conditions of the VMNodePool say how far it is.", body: { action: "replace", ...about },
    }];
  }
  if (c) {
    return [{
      label: "Run again…", ask: `Run ${c.name} again on all its ${c.hosts.length} hosts? Its playbooks can restart services there.`,
      yes: "Run it again", done: "The operator runs it again.", body: { action: "rerun", name: c.name },
    }];
  }
  return [];
}

// What someone who may can do with a guest, whoever made it.
function powerFor(g) {
  if (!mayPower || !g || g.kind === "template") return [];
  const name = g.name || `${g.id}`;
  const back = g.operator ? " It belongs to the operator, which starts it again." : "";
  const done = "Proxmox began. The latest tasks at the bottom of the page say how it ends.";
  const body = (action) => ({ action, name: g.name, id: g.id });
  if (g.state === "stopped") return [{ label: "Start…", ask: `Start ${name}?`, yes: "Start it", done, body: body("start") }];
  if (g.state !== "healthy") return [];
  return [
    { label: "Restart…", ask: `Restart ${name}? It is asked to shut down, and started again.`, yes: "Restart it", done, body: body("reboot") },
    { label: "Shut down…", ask: `Shut down ${name}? What runs on it ends properly.${back}`, yes: "Shut it down", done, body: body("shutdown") },
    { label: "Stop…", ask: `Stop ${name} at once? It is like pulling the plug: what isn't saved is lost. Use it when shutting down doesn't work.${back}`, yes: "Stop it at once", done, body: body("stop") },
  ];
}

let mayPower = false;
let mayAct = false;
let asking = null; // the action that waits for a yes, or is being done
let shownActions = "";

function drawActions(actions) {
  if (asking && !asking.busy && !actions.some((a) => a.label === asking.label)) asking = null; // it became pointless
  const now = JSON.stringify([open, asking, actions]);
  if (now === shownActions) return; // the buttons stay as they are, with the focus on them
  shownActions = now;
  $("act").hidden = !asking && !actions.length;
  const choose = (a) => { asking = a; notice("done", ""); drawActions(actions); const first = $("act").querySelector("button"); if (first) first.focus(); };
  if (!asking) {
    $("act").replaceChildren(el("div", null, ...actions.map((a) => el("button", { type: "button", onclick: () => choose({ ...a }) }, a.label))));
    return;
  }
  const off = asking.busy ? "" : null;
  $("act").replaceChildren(el("p", null, asking.ask), el("div", null,
    el("button", { type: "button", disabled: off, onclick: () => choose(null) }, "Cancel"),
    el("button", { type: "button", disabled: off, onclick: act }, asking.busy ? "Asking…" : asking.yes)));
}

async function act() {
  const a = asking, key = open;
  a.busy = true;
  fill();
  let text = a.done;
  try {
    const res = await fetch("api/actions", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(a.body), signal: AbortSignal.timeout(30000) });
    if (res.status === 401) { location.reload(); return; }
    if (!res.ok) text = `▲ It wasn't done: ${(await res.text()).trim()}.`;
  } catch {
    text = "▲ The web page's server didn't answer, so it may or may not have been done.";
  }
  if (asking === a) asking = null;
  if (open === key) notice("done", text);
  await refresh();
  if (open === key) fill();
}

function put({ title, rows, more, usageOf, actions = [] }) {
  drawActions(actions);
  $("usage").hidden = !usageOf;
  if (usageOf) readUsage(usageOf);
  $("details-title").textContent = title;
  // The same elements stay as they are, so that text can be selected.
  const old = $("more").childNodes;
  if (more.length !== old.length || more.some((e, i) => e !== old[i])) $("more").replaceChildren(...more);
  $("details").querySelector("dl").replaceChildren(...rows.filter(([, v]) => v).flatMap(([k, v]) => [el("dt", null, k), el("dd", null, v)]));
}

function show(key) {
  open = key;
  asking = null;
  notice("done", "");
  usage = { item: null };
  fill();
  $("details").showModal();
}

// The usage over time of what is in the dialog.
let usage = { item: null }; // item and timeframe it is about, when it was read, and the answer
const CHARTS = [
  { title: "CPU", lines: [["used", "cpu"]], text: (n) => `${n.toFixed(n < 1 ? 2 : 1)} cores`, top: (h, most) => Math.min(h.cpuTotal || Infinity, round(Math.max(most, h.cpuTotal / 10), 10)) },
  { title: "Memory", lines: [["used", "memory"]], text: bytes, top: (h, most) => h.memoryTotal || round(most, 1024) },
  { title: "Network", lines: [["in", "netIn"], ["out", "netOut"]], text: speed, top: (h, most) => round(Math.max(most, 1024), 1024) },
  { title: "Disk", lines: [["read", "diskRead"], ["written", "diskWrite"]], text: speed, top: (h, most) => round(Math.max(most, 1024), 1024) },
];

// round returns the next number that is easy to read: 1, 2, 5, 10, 20, 50... of a unit.
function round(n, unit) {
  let size = 1;
  while (n >= size * unit) size *= unit;
  while (n < size) size /= unit;
  const f = [1, 2, 5, 10, 20, 50, 100, 200, 500, 1024].find((x) => x * size >= n);
  return f * size;
}

async function readUsage(item) {
  const timeframe = $("timeframe").value;
  if (usage.item === item && usage.timeframe === timeframe && Date.now() - usage.at < 60000) return;
  if (usage.item !== item || usage.timeframe !== timeframe) {
    $("charts").replaceChildren();
    $("at").hidden = true;
    notice("usage-notice", "Reading…");
  }
  const mine = usage = { item, timeframe, at: Date.now(), history: usage.item === item && usage.timeframe === timeframe ? usage.history : null };
  let problem = "";
  try {
    const res = await fetch(`api/usage?${new URLSearchParams({ item, time: timeframe })}`, { cache: "no-store", signal: AbortSignal.timeout(30000) });
    if (res.status === 401) { location.reload(); return; }
    if (res.ok) mine.history = await res.json();
    else problem = res.status === 403 ? "The token may not read this: it needs VM.Audit, or Sys.Audit for a node." : "The usage can't be read at the moment.";
  } catch {
    problem = "The web page's server doesn't answer.";
  }
  if (usage !== mine) return; // something else was selected in the meantime
  notice("usage-notice", problem);
  if (!problem) drawUsage();
}

function drawUsage() {
  const h = usage.history;
  const has = (key) => h.points.some((p) => p[key] !== null);
  const charts = CHARTS.filter((c) => c.lines.some(([, key]) => has(key)));
  notice("usage-notice", charts.length ? "" : "Proxmox measured nothing in this time.");
  $("charts").replaceChildren(...charts.map((c) => chart(c, h)));
  $("at").hidden = !charts.length;
  const slider = $("at").querySelector("input");
  const last = h.points.findLastIndex((p) => charts.some((c) => c.lines.some(([, key]) => p[key] !== null)));
  const atEnd = !Number(slider.max) || slider.value === slider.max || slider.dataset.of !== `${usage.item} ${usage.timeframe}`;
  slider.dataset.of = `${usage.item} ${usage.timeframe}`;
  slider.max = Math.max(last, 0);
  if (atEnd) slider.value = slider.max;
  mark(Number(slider.value));
}

function svg(tag, attrs, ...children) {
  const e = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  e.append(...children);
  return e;
}

function chart(c, h) {
  const values = h.points.flatMap((p) => c.lines.map(([, key]) => p[key])).filter((v) => v !== null);
  const top = c.top(h, Math.max(...values));
  const x = (i) => (h.points.length > 1 ? (i / (h.points.length - 1)) * 100 : 50);
  // A line ends where nothing was measured.
  const path = (key) => h.points.map((p, i) => (p[key] === null ? "" :
    `${i && h.points[i - 1][key] !== null ? "L" : "M"}${x(i).toFixed(2)} ${(100 - Math.min(p[key] / top, 1) * 100).toFixed(2)}`)).join("") || "M0 0";
  return el("figure", null,
    el("figcaption", null, el("b", null, c.title), ...c.lines.map(([name, key], n) => el("span", { "data-key": key },
      c.lines.length > 1 ? el("i", { class: `line${n + 1}`, "aria-hidden": "true" }) : null, `${name} `, el("output", null)))),
    el("small", null, c.text(top)),
    svg("svg", { viewBox: "0 0 100 100", preserveAspectRatio: "none", role: "img", "aria-label": `${c.title}, at most ${c.text(Math.max(...values))}` },
      svg("path", { class: "grid", d: "M0 0H100M0 50H100M0 100H100" }),
      ...c.lines.map(([, key], n) => svg("path", { class: `line${n + 1}`, d: path(key) })),
      svg("path", { class: "mark", d: "M0 0" })));
}

const clock = (t) => new Date(t * 1000).toLocaleString([], usage.timeframe === "hour" ? { timeStyle: "short" } : { dateStyle: "medium", timeStyle: "short" });

// mark shows the values of one moment, in all charts at once.
function mark(i) {
  const h = usage.history;
  const p = h && h.points[i];
  if (!p) return;
  $("at").querySelector("output").textContent = clock(p.time);
  for (const line of $("charts").querySelectorAll("[data-key]")) {
    const c = CHARTS.find((x) => x.lines.some(([, key]) => key === line.dataset.key));
    const v = p[line.dataset.key];
    line.querySelector("output").textContent = v === null ? "not measured" : c.text(v);
  }
  const x = h.points.length > 1 ? (i / (h.points.length - 1)) * 100 : 50;
  for (const m of $("charts").querySelectorAll(".mark")) m.setAttribute("d", `M${x} 0V100`);
}

$("timeframe").addEventListener("input", () => { if (usage.item) readUsage(usage.item); });
$("at").querySelector("input").addEventListener("input", (e) => mark(Number(e.target.value)));
$("charts").addEventListener("pointermove", (e) => {
  const plot = e.target.closest("figure")?.querySelector("svg").getBoundingClientRect();
  if (!plot || !usage.history) return;
  const last = usage.history.points.length - 1;
  mark(Math.max(0, Math.min(last, Math.round(((e.clientX - plot.left) / plot.width) * last))));
});
$("charts").addEventListener("pointerleave", () => mark(Number($("at").querySelector("input").value)));

function notice(id, text) {
  if ($(id).textContent !== text) $(id).textContent = text;
  $(id).hidden = !text;
}

async function refresh() {
  try {
    const res = await fetch("api/map", { cache: "no-store", signal: AbortSignal.timeout(30000) });
    if (res.status === 401) { location.reload(); return; } // the session is over: the server shows the sign-in page
    if (!res.ok) throw new Error(`${res.status}`);
    const a = await res.json();
    $("signout").hidden = !a.signIn;
    mayAct = a.mayAct;
    mayPower = a.mayPower;
    if (a.operator) operator = a.operator;
    notice("operator-notice", a.operatorError ? `${a.operatorError}. ${operator ? "The operator's part shows the last known state." : ""}`.trim() : "");
    if (a.map) {
      map = a.map;
      $("updated").textContent = `As of ${new Date(a.updated).toLocaleTimeString()}, refreshed every few seconds`;
    }
    notice("notice", a.error ? `${a.error}. ${a.map ? "The map shows the last known state." : ""}`.trim() : "");
    draw();
  } catch {
    notice("notice", "The web page's server doesn't answer. Is the port-forward still running?");
  }
}

async function loop() {
  // A tab in the background doesn't ask.
  if (!document.hidden && Date.now() - cephAt >= 30000) refreshCeph(); // it may take long, so nothing waits for it
  if (!document.hidden && Date.now() - hardwareAt >= 60000) refreshHardware();
  if (!document.hidden && Date.now() - tasksAt >= 9000) refreshTasks();
  if (!document.hidden && Date.now() - availabilityAt >= 14000) refreshAvailability();
  if (!document.hidden && Date.now() - sdnAt >= 60000) refreshSDN();
  if (!document.hidden && Date.now() - firewallAt >= 60000) refreshFirewall();
  if (!document.hidden && Date.now() - backupsAt >= 60000) refreshBackups();
  if (!document.hidden) await refresh();
  setTimeout(loop, 5000);
}

for (const id of ["search", "mine", "problems"]) $(id).addEventListener("input", draw);
$("all-tasks").addEventListener("click", () => { allTasks = !allTasks; draw(); });
$("details").addEventListener("close", () => { open = null; });
document.addEventListener("visibilitychange", () => { if (!document.hidden) refresh(); });
loop();
