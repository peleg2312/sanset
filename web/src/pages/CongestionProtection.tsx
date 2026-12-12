import { Link } from "react-router-dom";
import { useQuery, keepPreviousData } from "@tanstack/react-query";
import { api, enc, num, refLink, type SDVerdict, type SlowDrainOffender, type SlowDrainResp, type SlowDrainSwitch } from "../api";
import { Failed, Loading } from "../components/Status";
import { ErrText } from "../components/ErrText";
import { Chips } from "../components/Chips";
import { Select } from "../components/Select";
import { ListFilters, useListFilters } from "../components/ListFilters";
import { ArrayLink } from "../components/ArrayLink";

// Slow-drain protection (docs/slow-drain-protection.md): what protects each switch
// from a slow device, and the ports that stalled again and again with nothing to stop them.

const covText: Record<SlowDrainOffender["Coverage"], string> = {
  unprotected: "Unprotected", unknown: "Not known", portguard: "Portguard only", protected: "Protected",
};
const covWhy: Record<SlowDrainOffender["Coverage"], string> = {
  unprotected: "Nothing slows or isolates this device: no DIRL on its port, no FPIN that it acts on, no portguard",
  unknown: "A fact SANset does not read decides it (no config copy, release unknown, driver not in the FPIN table)",
  portguard: "Only port-monitor portguard: the switch flaps or shuts the port. Stops the spread, but the host loses that path",
  protected: "DIRL slows the port, or the switch sends FPIN and the host acts on it",
};
const covCls: Record<SlowDrainOffender["Coverage"], string> = { unprotected: "crit", unknown: "", portguard: "warn", protected: "ok" };

function Yn({ v, title }: { v: SDVerdict; title?: string }) {
  const t = v === "yes" ? "Yes" : v === "no" ? "No" : v === "bug" ? "Bug" : v === "unknown" ? "?" : "–";
  return <span className={`sd-yn sd-${v || "na"}`} title={title ?? (v === "bug" ? "Supported, but this ESXi release has the StorageFPIN bug: keep FPIN off until 8.0 U3e" : v === "unknown" ? "Not known" : undefined)}>{t}</span>;
}

function Attached({ o }: { o: SlowDrainOffender }) {
  if (o.Host) return <Link to={refLink("host", o.Host)}>{o.Attached}</Link>;
  if (o.Array) return <><ArrayLink name={o.Array} tab="frontend" />{o.ArrayPort && <> <span className="cg-fe">{o.ArrayPort}</span></>}</>;
  return <>{o.Attached}{o.Shared ? <span className="note"> · {num(o.Hosts)} hosts</span> : null}</>;
}

function SwitchRow({ s }: { s: SlowDrainSwitch }) {
  const h = s.HostFPIN ?? {};
  const acts = (s.Actions ?? []).join(", ");
  return (
    <tr>
      <td className="mono"><Link to={`/fabric/${enc(s.Switch)}`}>{s.Switch}</Link> <span className={s.Fabric === "B" ? "lane-b" : "lane-a"} title={`Fabric ${s.Fabric}`}>{s.Fabric}</span></td>
      <td className="mono" title={s.ReleaseNote}>{s.Version || "?"}{s.CanDIRL === "no" ? <span className="tag warn sd-tag">no DIRL/FPIN</span> : null}</td>
      <td><Yn v={s.DIRL} /></td>
      <td><Yn v={s.SendsFPIN} /></td>
      <td><Yn v={s.Portguard} title={acts ? `Portguard actions: ${acts}` : "No portguard action on the active edge policy"} /></td>
      <td title="system timeout slowport-monitor, edge ports">{s.ConfigDay ? (s.SlowportMs ? `${s.SlowportMs} ms` : "off") : "?"}</td>
      <td title="system timeout no-credit-drop, edge ports">{s.ConfigDay ? (s.NoCreditDropMs ? `${s.NoCreditDropMs} ms` : "off") : "?"}</td>
      <td className="r" title={`Hosts whose HBAs act on FPIN: ${num(h.yes ?? 0)} yes, ${num(h.no ?? 0)} no, ${num(h.bug ?? 0)} on a release with the FPIN bug, ${num(h.unknown ?? 0)} not known`}>
        {s.Hosts ? `${num(h.yes ?? 0)} of ${num(s.Hosts)}` : "–"}
      </td>
      <td className="r">{s.Offenders ? num(s.Offenders) : "–"}</td>
      <td className={`r${s.Unprotected ? " crit" : ""}`}>{s.Unprotected ? num(s.Unprotected) : "–"}</td>
      <td className="sd-fix">{s.Fix?.length ? <details><summary>{s.Fix.length} step{s.Fix.length === 1 ? "" : "s"}</summary><ul>{s.Fix.map((f) => <li key={f}>{f}</li>)}</ul></details> : "–"}</td>
    </tr>
  );
}

export function CongestionProtection() {
  const [f, set] = useListFilters("", { fabric: "", sw: "", cov: "", kind: "" });
  const qs = new URLSearchParams({ limit: "500" });
  if (f.fabric) qs.set("fabric", f.fabric);
  if (f.sw) qs.set("switch", f.sw);
  if (f.cov) qs.set("coverage", f.cov);
  if (f.kind) qs.set("kind", f.kind);
  if (f.q) qs.set("q", f.q);
  const q = useQuery({
    queryKey: ["slowdrain", qs.toString()], queryFn: ({ signal }) => api<SlowDrainResp>(`/api/fabric/slowdrain?${qs}`, signal),
    placeholderData: keepPreviousData, refetchInterval: 300_000,
  });
  if (q.isPending) return <Loading what="slow-drain protection" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const cov = d.Coverage ?? {};
  const all = Object.values(cov).reduce((a, b) => a + b, 0);
  return (
    <>
      <details className="fz-how">
        <summary>How to read it</summary>
        <ul className="fz-expl">
          <li><b>Repeat offender</b>: a host, UCS uplink or array port with at least {d.MinWindows} slow-drain 15-minute windows (waiting over {d.TxWaitWarn}% on a link that is not busy) or credit losses in 30 days, on at least {d.MinDays} days.</li>
          <li><b>DIRL</b> (NX-OS 8.5(1)+, <code>feature fpm</code>, <code>portguard DIRL</code>): the switch slows the slow device's port, so the others keep their buffers. On a UCS uplink it slows every host behind it.</li>
          <li><b>FPIN</b> (NX-OS 8.5(1)+, production 9.2(1)): the switch tells the device it is congested. It only helps if the host acts on it: ESXi 8.0 U3e or later with nfnic 5.0.0.45 or later. ESXi 8.0 U2 to U3d has a FPIN bug: keep FPIN off there.</li>
          <li><b>Portguard flap or error-disable</b>: the switch resets or shuts the port. It stops the spread, but the host loses that path.</li>
          <li><b>Score</b>: stalls (windows plus credit losses) times the VMs whose hosts use the same switch, since they share its buffers.</li>
          <li>SANset reads the daily config copy and the NX-OS release; it changes nothing. Host fixes go through a vSphere Lifecycle Manager image in vCenter (ESXi and driver), switch fixes in a change window.</li>
        </ul>
      </details>
      {d.Errors?.length ? <p className="note warn">Some facts are missing: <ErrText list={d.Errors} /></p> : null}
      <div className="sd-sum">
        {(["unprotected", "unknown", "portguard", "protected"] as const).map((c) => (
          <button key={c} type="button" className={`sd-tile ${covCls[c]}${f.cov === c ? " on" : ""}`} title={covWhy[c]} aria-pressed={f.cov === c}
            onClick={() => set({ cov: f.cov === c ? "" : c })}>
            <b>{num(cov[c] ?? 0)}</b><span>{covText[c]}</span>
          </button>
        ))}
        {d.Fabrics?.map((x) => (
          <div key={x.Fabric} className="sd-fab">
            <b>Fabric {x.Fabric}</b>
            <span>{num(x.WithDIRL)} of {num(x.Switches)} switches with DIRL · {num(x.WithFPIN)} send FPIN · {num(x.WithPortguard)} portguard</span>
            {x.NoRelease ? <span className="warn">{num(x.NoRelease)} on a release with no DIRL or FPIN</span> : null}
            {x.NoCopy ? <span className="note">{num(x.NoCopy)} with no config copy</span> : null}
          </div>
        ))}
      </div>
      <ListFilters f={f} set={set} clear={["fabric", "sw", "cov", "kind"]} className="solo" placeholder="Switch, port, host or array"
        count={`${num(d.Total)} of ${num(all)} offenders`}>
        <Chips label="Fabric" value={f.fabric} onChange={(v) => set({ fabric: v })} options={[{ value: "A", label: "Fabric A" }, { value: "B", label: "Fabric B" }]} />
        <Select size="sm" label="Switch" prefix="Switch" value={f.sw} onChange={(v) => set({ sw: v })}
          options={[{ value: "", label: "All" }, ...d.Switches.map((s) => ({ value: s.Switch, label: s.Switch }))]} />
        <Select size="sm" label="Attached" prefix="Attached" value={f.kind} onChange={(v) => set({ kind: v })}
          options={[{ value: "", label: "All" }, { value: "host", label: "Hosts" }, { value: "fi", label: "UCS uplinks" }, { value: "array", label: "Arrays" }]} />
      </ListFilters>
      <section className="pn fadein" aria-label="Repeat offenders">
        <div className="ph"><h2>Repeat offenders, 30 days<span className="count">{num(d.Total)}</span></h2><span className="note">unprotected first, by score</span></div>
        {!d.Offenders.length ? <p className="pb note">No port stalled again and again{f.cov || f.fabric || f.sw || f.kind || f.q ? " with these filters" : " in the last 30 days"}.</p> : (
          <div className="scroll">
            <table className="cg-tbl sd-off">
              <thead><tr>
                <th>Port</th><th>Connected to</th><th>Coverage</th>
                <th className="r" title="Slow-drain 15-minute windows in 30 days">Stalls</th>
                <th className="r" title="Days with a stall or a credit loss">Days</th>
                <th className="r" title="Credit-loss recoveries in 30 days: the link was reset for lack of credits">Credit loss</th>
                <th className="r" title="VMs whose hosts log in on this switch">VMs on switch</th>
                <th title="DIRL on for this port's switch">DIRL</th><th title="The switch sends FPIN">FPIN sent</th><th title="The host's HBA acts on FPIN">Host acts</th>
                <th className="r" title="(stalls + credit losses) x VMs on the switch">Score</th>
              </tr></thead>
              <tbody>
                {d.Offenders.map((o) => (
                  <tr key={`${o.Switch}/${o.Port}`} title={o.How}>
                    <td className="mono"><Link to={`/fabric/${enc(o.Switch)}?port=${enc(o.Port)}`}>{o.Switch} {o.Port}</Link> <span className={o.Fabric === "B" ? "lane-b" : "lane-a"}>{o.Fabric}</span></td>
                    <td className="cg-to" title={o.Drainer ? `${o.Attached}: ${o.Drainer}` : o.Attached}><Attached o={o} />{o.Drainer && <span className={`sub${o.Drainer.startsWith("likely") ? " crit" : ""}`}>{o.Drainer}</span>}</td>
                    <td><span className={`tag ${covCls[o.Coverage]}`} title={`${covWhy[o.Coverage]}. ${o.How}`}>{covText[o.Coverage]}</span></td>
                    <td className="r">{num(o.Windows)}</td>
                    <td className="r">{num(o.Days)}</td>
                    <td className={`r${o.CreditLoss ? " crit" : ""}`}>{o.CreditLoss ? num(o.CreditLoss) : "–"}</td>
                    <td className="r">{num(o.VMsOnSwitch)}</td>
                    <td><Yn v={o.DIRL} /></td>
                    <td><Yn v={o.SendsFPIN} /></td>
                    <td>{o.HostFPINLink ? <a href={o.HostFPINLink} target="_blank" rel="noreferrer" title={o.HostFPINWhy}><Yn v={o.HostFPIN} title={o.HostFPINWhy} /></a> : <Yn v={o.HostFPIN} title={o.HostFPINWhy} />}</td>
                    <td className="r">{num(o.Score)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
      <section className="pn fadein" aria-label="Protection per switch">
        <div className="ph"><h2>Per switch<span className="count">{num(d.Switches.length)}</span></h2><span className="note">from the NX-OS release and the daily config copy</span></div>
        <div className="scroll">
          <table className="cg-tbl sd-sw">
            <thead><tr>
              <th>Switch</th><th>NX-OS</th><th>DIRL</th><th>FPIN sent</th><th>Portguard</th><th>Slowport monitor</th><th>No-credit drop</th>
              <th className="r" title="ESXi hosts on this switch whose HBA acts on FPIN">Hosts act on FPIN</th><th className="r">Offenders</th><th className="r">Unprotected</th><th>What would help</th>
            </tr></thead>
            <tbody>{d.Switches.map((s) => <SwitchRow key={s.Switch} s={s} />)}</tbody>
          </table>
        </div>
      </section>
      <details className="pn sd-rules">
        <summary>Version table and sources</summary>
        <table className="cg-tbl">
          <thead><tr><th>Side</th><th>What</th><th>From</th><th>Note</th></tr></thead>
          <tbody>{d.Rules.map((r) => (
            <tr key={`${r.Side}/${r.What}/${r.From}`}><td>{r.Side}</td><td>{r.Link ? <a href={r.Link} target="_blank" rel="noreferrer">{r.What}</a> : r.What}</td><td className="mono">{r.From || "–"}</td><td>{r.Note}</td></tr>
          ))}</tbody>
        </table>
        <p className="note">The links open vendor pages and need a connected browser; the page itself makes no outside call.</p>
      </details>
    </>
  );
}
