// UCS fabric interconnect state in plain words: the FI card of a SAN path lane and the answer at the
// top of the FI page. No runtime imports, so web/test/fistate.test.ts runs it under plain Node.
import type { FIDetail, FIHealth, FIPortChannel, FIPortNumbers } from "./data/fabric";
import type { PathRow } from "./data/inventory";

export type FITone = "ok" | "warn" | "crit" | "none";
type Lane = Pick<PathRow, "FISide" | "UCSDomain" | "Switch" | "SwitchPort" | "FIPortChannel" | "FIUplinks" | "FIUplinksDown" | "FIPinnedBy">;

const n0 = (n: number) => Math.round(n).toLocaleString("en-US");
export const isUp = (s: string) => /^(up|link-up)$/i.test(s);
export const pct = (x: number | null | undefined) => (x == null ? "–" : `${Math.round(Math.min(x, 1) * 100)}%`); // a counter wrap or a rate over a short window can pass 1
/** "pc-10" -> "port-channel 10", "1/25" -> "uplink 1/25". */
export const pinText = (p: string) => (!p ? "" : p.startsWith("pc-") ? `port-channel ${p.slice(3)}` : `uplink ${p}`);
export const pinnedByText: Record<string, string> = { ucs: "pinned by UCS", logins: "matched by fabric login", only: "the FI's only port-channel" };
pinnedByText.portchannel = "matched by F-port-channel (the FI port-channel whose members log in as one)";

/** How the vHBA leaves its FI, short enough for a path card: "PC 10, 4 uplinks", "uplink 1/25". */
export function fiUplink(p: Lane): string {
  const ups = p.FIUplinks ?? [];
  if (p.FIPortChannel) return `PC ${p.FIPortChannel}${ups.length ? `, ${ups.length} uplink${ups.length === 1 ? "" : "s"}` : ""}`;
  if (ups.length === 1) return `uplink ${ups[0]}`;
  if (ups.length) return `${ups.length} uplinks`;
  return "vHBA pinned here";
}

/** The lane's way out in a few characters, for "<this> · 35% busy": "PC 10", "uplink 1/25", "4 uplinks". */
function pcShort(p: Lane): string {
  const ups = p.FIUplinks ?? [];
  return p.FIPortChannel ? `PC ${p.FIPortChannel}` : ups.length === 1 ? `uplink ${ups[0]}` : ups.length ? `${ups.length} uplinks` : "uplinks";
}

export function fiTitle(p: Lane): string {
  const to = p.Switch ? ` to ${p.Switch} ${p.SwitchPort}` : "";
  if (p.FIPortChannel) return `FI-${p.FISide} SAN port-channel ${p.FIPortChannel}: uplinks ${(p.FIUplinks ?? []).join(", ")}${to}`;
  return (p.FIUplinks ?? []).length ? `FI-${p.FISide} uplink ${(p.FIUplinks ?? []).join(", ")}${to}` : `FI-${p.FISide}`;
}

/**
 * The FI step of one lane: its uplinks' state from the path row (UCS), faults, load and errors from
 * the hop health. Crit: every uplink of the lane down, or 90% busy. Warn: some down, a major or
 * critical fault on them, 70% busy, or errors in the last hour. sub fits the card (19 characters).
 */
export function fiLane(p: Lane, h?: FIHealth): { state: "ok" | "warn" | "crit"; sub: string; title: string; text: string } {
  const ups = p.FIUplinks ?? [];
  const down = p.FIUplinksDown ?? [];
  const pc = p.FIPortChannel;
  const lane = new Set([...ups, ...(pc ? [`pc-${pc}`] : [])]);
  const faults = (h?.Faults ?? []).filter((f) => (lane.size === 0 || lane.has(f.Port)) && (f.Severity === "critical" || f.Severity === "major"));
  // UCS's own counters, else the MDS port the uplinks land on (UCS Central 2.0+ keeps no port counters).
  const util = h?.Util ?? h?.MDSUtil ?? null;
  const errors = h?.Errors ?? h?.MDSErrors ?? null;
  const atMDS = h?.Util == null && h?.MDSUtil != null ? " (MDS end)" : "";
  const errAtMDS = h?.Errors == null && h?.MDSErrors != null;
  let state: "ok" | "warn" | "crit" = "ok";
  let sub = fiUplink(p);
  let text = "";
  const what = pc ? `port-channel ${pc}` : ups.length === 1 ? `uplink ${ups[0]}` : "its uplinks";
  const is = !pc && ups.length !== 1 ? "are" : "is";
  if (ups.length && down.length >= ups.length) {
    state = "crit";
    sub = pc ? `PC ${pc} down` : ups.length === 1 ? `uplink ${ups[0]} down` : "uplinks down";
    text = `${what} ${is} down: these HBAs have no way out of the FI.`;
  } else if (util != null && util >= 0.9) {
    state = "crit";
    sub = `uplinks ${pct(util)} busy`;
    text = `${what} ${is} ${pct(util)} busy toward the MDS${atMDS}: I/O queues there.`;
  } else if (down.length) {
    state = "warn";
    sub = pc ? `PC ${pc}: ${ups.length - down.length} of ${ups.length} up` : `${ups.length - down.length} of ${ups.length} uplinks up`;
    text = `${what} ${pc ? "runs" : "run"} on ${ups.length - down.length} of ${ups.length} uplinks (${down.join(", ")} down): less bandwidth, no outage.`;
  } else if (faults.length) {
    state = "warn";
    sub = `UCS fault ${faults[0].Code || faults[0].Port}`;
    text = `UCS reports a ${faults[0].Severity} fault on ${faults[0].Port}: ${faults[0].Descr || faults[0].Code}.`;
  } else if (util != null && util >= 0.7) {
    state = "warn";
    sub = `uplinks ${pct(util)} busy`;
    text = `${what} ${is} ${pct(util)} busy toward the MDS${atMDS}.`;
  } else if (errors != null && errors > 0) {
    state = "warn";
    sub = `${n0(errors)} errors/h`;
    text = errAtMDS ? `${n0(errors)} CRC errors in the last hour where ${what} land on the MDS: check the cable and SFP.`
      : `${n0(errors)} errors in the last hour on ${what} (CRC, discards, link failures): check the cable and SFP.`;
  }
  // Healthy: the load still shows ("PC 10 · 35% busy"), so every hop of the path carries its number.
  if (state === "ok" && util != null) sub = `${pcShort(p)} · ${pct(util)} busy`;
  const title = [
    fiTitle(p),
    down.length ? `down: ${down.join(", ")}` : "",
    p.FIPinnedBy ? pinnedByText[p.FIPinnedBy] ?? "" : "",
    util != null ? `busiest uplink ${pct(util)} (15 min)${atMDS}` : "",
    errors != null ? `${n0(errors)} errors in the last hour` : "",
    ...faults.map((f) => `${f.Severity} fault ${f.Code} on ${f.Port}: ${f.Descr}`),
  ].filter(Boolean).join("; ");
  return { state, sub, title, text };
}

/** Tone of one uplink's or port-channel's numbers, with the reasons worst first. Same limits as the path's switch port cards. */
export function numTone(n?: FIPortNumbers): { tone: FITone; why: string[] } {
  if (!n) return { tone: "ok", why: [] };
  const crit: string[] = [], warn: string[] = [];
  const util = n.Util ?? n.MDSUtil;
  if (util != null && util >= 0.9) crit.push(`${pct(util)} busy`);
  else if (util != null && util >= 0.7) warn.push(`${pct(util)} busy`);
  if (n.MDSTxWait != null && n.MDSTxWait >= 10) crit.push(`slow drain ${Math.round(n.MDSTxWait)}% at the MDS`);
  else if (n.MDSTxWait != null && n.MDSTxWait >= 1) warn.push(`credit wait ${n.MDSTxWait.toFixed(1)}% at the MDS`);
  if (n.MDSCRC != null && n.MDSCRC > 100) crit.push(`${n0(n.MDSCRC)} CRC errors/h at the MDS`);
  else if (n.MDSCRC != null && n.MDSCRC > 0) warn.push(`${n0(n.MDSCRC)} CRC errors/h at the MDS`);
  if (n.Errors != null && n.Errors > 0) warn.push(`${n0(n.Errors)} errors/h in UCS`);
  if (n.MDSCredit != null && n.MDSCredit > 0) warn.push(`${n0(n.MDSCredit)} credit loss in 24 h`);
  return { tone: crit.length ? "crit" : warn.length ? "warn" : "ok", why: [...crit, ...warn] };
}

export type FICheck = { k: string; label: string; tone: FITone; text: string; to?: string; open?: string };

/** The plain answer at the top of the FI page: are the uplinks up, how busy, what is wrong. */
export function fiVerdict(d: FIDetail): { tone: FITone; headline: string; checks: FICheck[] } {
  const ups = d.Uplinks ?? [];
  const pcs = d.PortChannels ?? [];
  const nums = d.Numbers ?? {};
  const faults = d.Faults ?? [];
  const upN = ups.filter((u) => isUp(u.State)).length;
  const down = ups.filter((u) => !isUp(u.State));
  const pcDown = pcs.filter((p) => (p.Members > 0 ? p.MembersUp === 0 : !isUp(p.State)));
  const pcPart = pcs.filter((p) => p.Members > 0 && p.MembersUp > 0 && p.MembersUp < p.Members);
  const bad = faults.filter((f) => f.Severity === "critical" || f.Severity === "major");
  // Busiest port-channel or lone uplink, by UCS counters or else the MDS end of the same link.
  const loads = [
    ...pcs.map((p) => ({ name: `port-channel ${p.ID}`, speed: p.Speed, n: nums[`pc-${p.ID}`] })),
    ...ups.filter((u) => !u.PortChannel).map((u) => ({ name: `uplink ${u.Port}`, speed: u.Speed, n: nums[u.Port] })),
  ].map((x) => ({ ...x, util: x.n?.Util ?? x.n?.MDSUtil ?? null }));
  const busiest = loads.filter((x) => x.util != null).sort((a, b) => b.util! - a.util!)[0];
  const tones = [
    ...pcs.map((p) => ({ name: `port-channel ${p.ID}`, ...numTone(nums[`pc-${p.ID}`]) })),
    ...ups.map((u) => ({ name: `uplink ${u.Port}`, ...numTone(nums[u.Port]) })),
  ];
  const hot = tones.filter((t) => t.tone !== "ok");
  const pcWord = (p: FIPortChannel) => `port-channel ${p.ID}`;

  let tone: FITone = "ok";
  let headline: string;
  if (ups.length === 0) {
    tone = "none";
    headline = "UCS reports no FC uplinks for this fabric interconnect.";
  } else if (upN === 0) {
    tone = "crit";
    headline = `All ${ups.length} uplinks are down: servers on FI-${d.Side} have no SAN path through it.`;
  } else if (pcDown.length) {
    tone = "crit";
    headline = `${pcDown.map(pcWord).join(", ")} ${pcDown.length > 1 ? "are" : "is"} down. Servers pinned to ${pcDown.length > 1 ? "them" : "it"} lose fabric ${d.Side}.`;
  } else if (down.length) {
    tone = "warn";
    headline = pcPart.length
      ? `${pcPart.map((p) => `${pcWord(p)} runs on ${p.MembersUp} of ${p.Members} links`).join("; ")}. Less bandwidth, no outage.`
      : `${down.length} of ${ups.length} uplinks down: ${down.map((u) => u.Port).join(", ")}.`;
  } else {
    const where = busiest ? `, ${busiest.name} at ${pct(busiest.util)}${busiest.speed ? ` of ${n0(busiest.speed)} Gbps` : ""}` : "";
    headline = `All ${ups.length} uplinks up${where}.`;
  }
  if (tone === "ok" && hot.length) {
    const h = hot.find((t) => t.tone === "crit") ?? hot[0];
    tone = h.tone;
    headline = `Uplinks up, but ${h.name}: ${h.why[0]}.`;
  }
  if (tone === "ok" && bad.length) {
    tone = bad.some((f) => f.Severity === "critical") ? "crit" : "warn";
    headline = `Uplinks up, but UCS has ${bad.length} open ${bad.length > 1 ? "faults" : "fault"}: ${bad[0].Descr || bad[0].Code}.`;
  }

  const anyNum = Object.values(nums).some((n) => n.Util != null || n.MDSUtil != null || n.MDSCRC != null || n.MDSTxWait != null);
  const anyTW = Object.values(nums).some((n) => n.MDSTxWait != null);
  const errs = tones.filter((t) => t.why.some((w) => /error/.test(w)));
  const drain = tones.filter((t) => t.why.some((w) => /drain|credit/.test(w)));
  // UCS Central 2.0+ keeps no port counters: say where the numbers come from, never a bare green.
  const mdsOnly = d.StatsAvailable === false;
  const none = mdsOnly ? "UCS Central gives no port counters and no MDS port was found for these uplinks" : "no counters yet";
  const src = mdsOnly && anyNum ? " (MDS end: UCS Central gives no port counters)" : "";
  const checks: FICheck[] = [
    { k: "up", label: "Uplinks", tone: ups.length === 0 ? "none" : upN === 0 || pcDown.length ? "crit" : down.length ? "warn" : "ok",
      text: ups.length ? `${upN} of ${ups.length} up${pcs.length ? `, ${pcs.length} port-channel${pcs.length > 1 ? "s" : ""}` : ""}` : "none reported", to: "#fi-up", open: "See" },
    { k: "load", label: "Load", tone: !busiest ? "none" : busiest.util! >= 0.9 ? "crit" : busiest.util! >= 0.7 ? "warn" : "ok",
      text: busiest ? `busiest: ${busiest.name}, ${pct(busiest.util)}${src}` : none },
    { k: "err", label: "Errors", tone: !anyNum ? "none" : errs.some((t) => t.tone === "crit") ? "crit" : errs.length ? "warn" : "ok",
      text: (errs.length ? errs.map((t) => `${t.name}: ${t.why.find((w) => /error/.test(w))}`).join("; ") : anyNum ? "none in the last hour" : none) + (anyNum ? src : "") },
    // TxWait not reported (NX-OS 8.2 has no JSON for "show interface counters detailed"): not measured, not "never waited".
    { k: "drain", label: "Slow drain", tone: !anyNum || (!anyTW && !drain.length) ? "none" : drain.some((t) => t.tone === "crit") ? "crit" : drain.length ? "warn" : "ok",
      text: drain.length ? drain.map((t) => `${t.name}: ${t.why.find((w) => /drain|credit/.test(w))}`).join("; ") : !anyNum ? none
        : anyTW ? "the MDS never waited on this FI" : "not measured: the MDS switch does not report TxWait on its release" },
    { k: "faults", label: "UCS faults", tone: bad.some((f) => f.Severity === "critical") ? "crit" : bad.length ? "warn" : "ok",
      text: faults.length ? `${faults.length} open, ${bad.length} major or critical` : "none open on the uplinks", to: faults.length ? "#fi-faults" : undefined, open: "See" },
    { k: "pin", label: "Pinning", tone: "ok", text: d.PinningKnown ? "read from UCS" : "not reported by UCS: matched by fabric login" },
  ];
  return { tone, headline, checks };
}
