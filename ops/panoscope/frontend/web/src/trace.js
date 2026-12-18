// SPDX-License-Identifier: Apache-2.0
//
// Feed trace page (ADR 1365): for one key, which sites ask for it and does it
// arrive at each? The server decides every state (`/api/trace`, feed_trace.rs);
// this file draws the answer. A trace runs when a person asks for one or opens a
// link that names a key. It never polls: each trace opens a session to every
// site's router.

import { handleResponse } from "./session.js";

/**
 * @typedef {Object} SiteTrace
 * @property {string} site
 * @property {string} state
 * @property {string} reason
 * @property {{ key: string; by: string; }[]} asked
 * @property {string[]} catch_all
 * @property {Record<string, number>} arrived
 * @property {number} arrived_unattributed
 */
/**
 * @typedef {Object} TraceReport
 * @property {string} key
 * @property {string[]} published_at
 * @property {number} window_secs
 * @property {number} generated_at_ms
 * @property {SiteTrace[]} sites
 */

/** Label, color and link shape of each state. The shape repeats the color for a
 *  reader who cannot tell the colors apart. */
const STATES = {
  green: { label: "arriving", color: "state-green", line: "solid" },
  amber: { label: "silent", color: "state-amber", line: "dashed" },
  red: { label: "not reached", color: "state-red", line: "broken" },
  grey: { label: "not determined", color: "trace-unknown", line: "dotted" },
  not_asked: { label: "not asked", color: "state-dim", line: "none" },
};

/** A state this page does not know is shown by its name, never as healthy. */
export function stateOf(state) {
  return Object.hasOwn(STATES, state)
    ? STATES[state]
    : { label: state, color: "trace-unknown", line: "dotted" };
}

/** One sentence for the whole trace, in the order `goat flow --sites` sets its
 *  exit code: a known failure outranks an unknown (ADR 1365).
 *  @param {TraceReport} report */
export function verdict(report) {
  const at = (...states) =>
    report.sites.filter((s) => states.includes(s.state)).map((s) => s.site);
  const failing = at("amber", "red");
  const known = at("green", "not_asked", "amber", "red");
  const unknown = report.sites.filter((s) => !known.includes(s.site)).map((s) => s.site);
  if (failing.length) {
    const color = at("red").length ? "state-red" : "state-amber";
    const also = unknown.length ? `; could not be determined at ${unknown.join(", ")}` : "";
    return { text: `Not arriving at ${failing.join(", ")}${also}`, color };
  }
  if (unknown.length) {
    return { text: `Could not be determined at ${unknown.join(", ")}`, color: "trace-unknown" };
  }
  if (!report.sites.length) {
    return { text: "Could not be determined: no site answered", color: "trace-unknown" };
  }
  if (at("green").length) {
    return { text: "Arriving at every site that asks for it", color: "state-green" };
  }
  return { text: "No site asks for this key", color: "state-amber" };
}

const $ = (id) => document.getElementById(id);

function el(tag, text, cls) {
  const e = document.createElement(tag);
  if (text !== undefined) e.textContent = text;
  if (cls) e.className = cls;
  return e;
}

/** @param {SiteTrace} s  @param {string} from */
function row(s, from) {
  const st = stateOf(s.state);
  const tr = el("tr");
  tr.dataset.site = s.site;
  tr.dataset.state = s.state;
  const link = el("td");
  const line = el("span", undefined, `trace-line trace-line-${st.line} ${st.color}`);
  line.setAttribute("aria-hidden", "true");
  link.append(line);

  const asked = el("td");
  for (const a of s.asked) asked.append(el("div", `${a.by} ${a.key}`));
  for (const key of s.catch_all) {
    asked.append(el("div", `catch-all ${key}: sees this site only`, "anchor-sub"));
  }
  if (!asked.childNodes.length) asked.append(el("span", "—", "state-dim"));

  const heard = el("td");
  for (const [site, n] of Object.entries(s.arrived)) {
    heard.append(el("div", `${n} from ${site}`));
  }
  if (s.arrived_unattributed > 0) {
    heard.append(el("div", `${s.arrived_unattributed} of unknown origin`));
  }
  if (!heard.childNodes.length) heard.append(el("span", "—", "state-dim"));

  const state = el("td");
  state.append(el("strong", st.label, st.color));
  tr.append(
    el("td", from, "state-dim"), link, el("td", s.site), state,
    el("td", s.reason, "trace-why"), asked, heard,
  );
  return tr;
}

/** @param {TraceReport} report */
function render(report) {
  const v = verdict(report);
  $("trace-verdict").textContent = v.text;
  $("trace-verdict").className = `trace-verdict ${v.color}`;
  const from = report.published_at.join(", ") || "unknown";
  $("trace-meta").textContent =
    `${report.key} · published at ${from} · listened up to ${report.window_secs} s · ` +
    new Date(report.generated_at_ms).toLocaleTimeString();
  $("trace-rows").replaceChildren(...report.sites.map((s) => row(s, from)));
  $("trace-result").hidden = false;
}

function say(text, color = "") {
  $("trace-status").textContent = text;
  $("trace-status").className = `trace-status ${color}`;
}

async function trace() {
  const params = new URLSearchParams();
  const key = $("trace-key").value.trim();
  const home = $("trace-home").value.trim();
  params.set("key", key);
  if (home) params.set("home", home);
  params.set("window_s", $("trace-window").value);
  history.replaceState(null, "", `/trace?${params}`);

  // An earlier answer must not stand beside a new key.
  $("trace-result").hidden = true;
  $("trace-run").disabled = true;
  say(`Asking every site's router, then listening for up to ${params.get("window_s")} s…`);
  try {
    const resp = await fetch(`/api/trace?${params}`);
    if (handleResponse(resp)) {
      say("");
      return;
    }
    if (!resp.ok) {
      say(`The trace did not run: ${(await resp.text()).trim() || `HTTP ${resp.status}`}`, "state-red");
      return;
    }
    render(await resp.json());
    say("");
  } catch (err) {
    say(`The trace did not run: ${err instanceof Error ? err.message : err}`, "state-red");
  } finally {
    $("trace-run").disabled = false;
  }
}

/** The spec imports `stateOf` and `verdict` outside a page. */
function start() {
  const asked = new URLSearchParams(location.search);
  $("trace-key").value = asked.get("key") ?? "";
  $("trace-home").value = asked.get("home") ?? "";
  if (asked.get("window_s") === "30") $("trace-window").value = "30";
  $("trace-form").addEventListener("submit", (e) => {
    e.preventDefault();
    if (!$("trace-run").disabled) void trace();
  });
  if ($("trace-key").value.trim()) void trace();
}

if (typeof document !== "undefined") start();
