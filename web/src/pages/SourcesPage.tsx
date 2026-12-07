import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, num, type Sources, type SourceStatus } from "../api";
import { Failed, Loading } from "../components/Status";

const typeName: Record<string, string> = {
  aria: "Aria Operations", unisphere: "Unisphere for PowerMax", mds: "Cisco MDS", powerflex: "PowerFlex",
  openshift: "OpenShift", ucs: "UCS Central", kuparashit: "vCenter inventory (kuparashit)",
};
const how: Record<string, string> = {
  aria: "Suite API bulk stats query, average and 20-second peak, from the last stored sample",
  unisphere: "Enhanced REST API, one session per Unisphere, bulk performance categories just after each interval closes",
  mds: "NX-API, one call per switch per cycle, switches 25 s apart; zones and logins hourly",
  powerflex: "Gateway REST, one statistics call per system; inventory hourly",
  openshift: "Kubernetes API, PVs and pods paged, hourly",
  ucs: "XML API (configResolveClass), read-only login, hourly",
  kuparashit: "Reads the esx, vms and ds JSON exports; rebuilds the topology when they change",
};
const statusTag: Record<string, string> = { healthy: "ok", late: "warn", failing: "crit", unknown: "info" };

// What each system needs: condensed from the plan and the mockup.
const needs: [string, string, string, string, string][] = [
  ["vCenter", "7.0 or later", "None for SANset", "n/a", "Topology comes from kuparashit exports; metrics from Aria. vCenter events are not collected."],
  ["Aria Operations", "8.x (VCF Operations 9)", "Read-only user", "443", "5-minute values average 15 vCenter samples, so the 20-second peak metrics are collected too. No per-path I/O."],
  ["Unisphere for PowerMax", "10.1 or later (enhanced API)", "Monitor role", "8443", "At most 5 REST clients and 50 GET/s per Unisphere. Register arrays for real-time stats so maximums are real."],
  ["ONTAP", "9.11.1 or later", "readonly role", "443", "Read by Harvest with REST collectors only; ZAPI turns itself off after 30 days unused from 9.14."],
  ["PowerFlex", "4.x (3.x login supported)", "Monitor user", "443", "SDC traffic is not FC: the topology maps volumes to SDCs, not zones."],
  ["Cisco MDS", "NX-OS 9.x recommended", "network-operator role", "8443", "Needs feature nxapi. On 8.4(2) enabling it can hang; upgrade first."],
  ["UCS Central", "2.x (UCS Manager 4.x also works)", "Read-only (LDAP or local)", "443", "Read-only XML API methods only: aaaLogin, configResolveClass, aaaLogout."],
  ["OpenShift", "4.x", "Service account with get/list on PVs and pods", "6443", "Token from a mounted file."],
];

function ago(t: number | null): string {
  if (t === null) return "never";
  const s = Math.max(0, Date.now() / 1000 - t);
  if (s < 90) return `${Math.round(s)} s ago`;
  if (s < 5400) return `${Math.round(s / 60)} min ago`;
  if (s < 172800) return `${Math.round(s / 3600)} h ago`;
  return `${Math.round(s / 86400)} days ago`;
}

function Row({ s }: { s: SourceStatus }) {
  return (
    <tr>
      <td><b>{s.Name}</b><small className="muted" style={{ display: "block" }}>{typeName[s.Type] ?? s.Type}</small></td>
      <td>{s.Version || <span className="muted">not reported</span>}</td>
      <td className="note" style={{ maxWidth: 320 }}>{how[s.Type] ?? ""}</td>
      <td>{s.Interval}</td>
      <td>
        <span className={`tag ${statusTag[s.Status] ?? "info"}`}>{s.Status}</span> {ago(s.LastSuccess)}
        {s.Why && <small className="muted" style={{ display: "block" }}>{s.Why}</small>}
      </td>
      <td className="n">{s.Duration === null ? "" : `${s.Duration.toFixed(1)} s`}</td>
      <td className="n">{s.Objects === null ? "" : num(Math.round(s.Objects))}</td>
      <td className="n">{s.Calls === null ? "" : num(Math.round(s.Calls))}</td>
      <td className="n">{s.FailuresHour ? <span className="tag crit">{num(Math.round(s.FailuresHour))}</span> : ""}</td>
    </tr>
  );
}

export function SourcesPage() {
  const [type, setType] = useState("");
  const [status, setStatus] = useState("");
  const q = useQuery({ queryKey: ["sources"], queryFn: ({ signal }) => api<Sources>("/api/sources", signal), refetchInterval: 60_000 });
  if (q.isPending) return <Loading what="sources" />;
  if (q.isError) return <Failed error={q.error} />;
  const all = q.data.Sources;
  const count = (st: string) => all.filter((s) => s.Status === st).length;
  const rows = all.filter((s) => (!type || s.Type === type) && (!status || s.Status === status));
  const types = [...new Set(all.map((s) => s.Type))];
  return (
    <>
      <h1>Sources and versions</h1>
      <p className="muted" style={{ margin: "6px 0 14px" }}>
        {num(all.length)} sources{count("failing") ? `; ${count("failing")} failing` : ""}{count("late") ? `, ${count("late")} late` : ""}. Status from each job's own pull metrics.
      </p>
      {q.data.Error && <div className="err" style={{ marginBottom: 10 }}>Pull metrics unavailable: {q.data.Error}. Showing the configured list only.</div>}
      <div className="toolbar" style={{ marginBottom: 14 }}>
        <label className="fl">Source type
          <select className="sel" value={type} onChange={(e) => setType(e.target.value)}>
            <option value="">All types</option>
            {types.map((t) => <option key={t} value={t}>{typeName[t] ?? t}</option>)}
          </select>
        </label>
        <label className="fl">Status
          <select className="sel" value={status} onChange={(e) => setStatus(e.target.value)}>
            <option value="">Any status</option>
            {["failing", "late", "healthy", "unknown"].map((s) => <option key={s} value={s}>{s} ({count(s)})</option>)}
          </select>
        </label>
      </div>
      <section className="pn">
        <div className="ph pb"><h2>Collectors</h2><span className="note">One active collector polls every source; the standby takes over within 15 s</span></div>
        <div className="scroll">
          <table>
            <thead><tr><th>Source</th><th>Found</th><th>How it is read</th><th>Every</th><th>Last success</th><th className="n">Last pull</th><th className="n">Objects</th><th className="n">Calls</th><th className="n">Failures, 1 h</th></tr></thead>
            <tbody>{rows.map((s) => <Row key={s.Type + s.Name} s={s} />)}</tbody>
          </table>
        </div>
        {rows.length === 0 && <div className="empty">No sources match.</div>}
      </section>
      <section className="pn" style={{ marginTop: 16 }}>
        <div className="ph pb"><h2>What each system needs</h2><span className="note">Check against each vendor's current compatibility matrix</span></div>
        <div className="scroll">
          <table>
            <thead><tr><th>System</th><th>Version</th><th>Account</th><th>Port</th><th>Notes</th></tr></thead>
            <tbody>{needs.map(([a, b, c, d, e]) => <tr key={a}><td><b>{a}</b></td><td>{b}</td><td>{c}</td><td>{d}</td><td className="note">{e}</td></tr>)}</tbody>
          </table>
        </div>
      </section>
    </>
  );
}
