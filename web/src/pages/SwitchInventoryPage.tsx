import "./fabric.css";
import "./fabricmap.css";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, num, type HardwareResp, type InventoryResp, type InventoryRow, type LicenceRow, type PortUsage } from "../api";
import { Failed, Loading } from "../components/Status";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { Answer, type Tone } from "../components/Answer";
import { Term } from "../components/Term";
import { Chips } from "../components/Chips";
import { SortTh, sortRows } from "../components/SortTh";
import { useUrlState } from "../components/urlState";

/** NX-OS writes licence ends as "2027-Jan-01"; the app writes dates "Jan 1, 2027". Anything else stays as read. */
const expiryText = (e = "") => e.replace(/^(\d{4})-([A-Za-z]{3})-0?(\d{1,2})$/, (_m, y: string, mo: string, d: string) => `${mo} ${d}, ${y}`);

// Switch inventory (NDFC SAN "Inventory" and "Port usage"): model, serial,
// release, modules, fans, power, temperatures, licences and VSANs per MDS
// switch (docs/fabric-map.md). Read every few hours with plain show commands.

const when = (iso?: string) => (iso && !iso.startsWith("0001") ? new Date(iso).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" }) : "");
const days = (l: LicenceRow) => (l.DaysLeft <= 0 ? "ends today" : `${num(l.DaysLeft)} day${l.DaysLeft === 1 ? "" : "s"} left`);

/** Used, ISL and free fc ports as one bar. */
export function PortBar({ u }: { u: PortUsage }) {
  if (!u.Total) return <span className="muted">–</span>;
  const w = (n: number) => `${(100 * n) / u.Total}%`;
  return (
    <div title={`${num(u.Up - u.ISL)} up to hosts and storage, ${num(u.ISL)} ISL, ${num(u.Total - u.Up)} not up (${num(u.Free)} with nothing logged in)`}>
      <div className="hw-bar" aria-hidden="true"><i className="up" style={{ width: w(u.Up - u.ISL) }} /><i className="isl" style={{ width: w(u.ISL) }} /></div>
      <span className="note" style={{ whiteSpace: "nowrap" }}>{num(u.Up)}/{num(u.Total)} up · {num(u.Free)} free</span>{u.Licensed ? <span className="note" style={{ whiteSpace: "nowrap" }}> · {num(u.Licensed)} licensed</span> : null}
    </div>
  );
}

/** The switch page's Hardware tab. */
export function SwitchHardware({ name }: { name: string }) {
  const q = useQuery({ queryKey: ["switch-hw", name], queryFn: ({ signal }) => api<HardwareResp>(`/api/fabric/${enc(name)}/hardware`, signal) });
  if (q.isPending) return <Loading what="hardware" />;
  if (q.isError) return <div className="pb note">Hardware not available: {(q.error as Error).message}</div>;
  const d = q.data;
  const h = d.HW;
  if (!h) return <p className="note fz-foot">No hardware read for {name} yet. SANset reads it every few hours with show inventory, show environment, show license usage and show vsan.</p>;
  // Fans and power supplies are listed with their state below.
  const mods = (h.items ?? []).filter((x) => !/chassis|power|fan|psu/i.test(x.name));
  const chassis = (h.items ?? []).find((x) => /chassis/i.test(x.name));
  const speeds = Object.entries(d.Ports.BySpeed ?? {}).sort((a, b) => b[1] - a[1]);
  return (
    <div className="pb">
      <div className="fz-facts" style={{ marginBottom: 12 }}>
        <div><small>Model</small><b>{chassis?.pid || "–"}</b>{chassis?.desc && <div className="note">{chassis.desc}</div>}</div>
        <div><small>Serial</small><b className="mono">{chassis?.serial || "–"}</b></div>
        <div><small>NX-OS</small><b>{d.Version || "–"}</b></div>
        <div><small>Hostname</small><b>{d.Hostname || "–"}</b>{d.MgmtIP && <div className="note mono">{d.MgmtIP}</div>}</div>
        <div style={{ minWidth: 240 }}><small>Ports</small><PortBar u={d.Ports} /></div>
        <div><small>Up ports by speed</small><b>{speeds.length ? speeds.map(([s, n]) => `${num(n)} × ${s.replace(/\s*Gbps$/i, "G")}`).join(" · ") : "–"}</b></div>
      </div>
      {h.refused?.length ? <p className="note warn">Not read on this release: {h.refused.join("; ")}</p> : null}
      <div className="hw-grid">
        <div>
          <h3>Modules<span className="count">{num(mods.length)}</span></h3>
          <table className="hw-tbl"><thead><tr><th>Slot</th><th>Module</th><th>Serial</th></tr></thead>
            <tbody>{mods.map((m) => <tr key={m.name}><td>{m.name}</td><td>{m.desc || m.pid}<div className="note mono">{m.pid}</div></td><td className="mono">{m.serial || "–"}</td></tr>)}</tbody></table>
        </div>
        <div>
          <h3>Fans and power</h3>
          <table className="hw-tbl"><thead><tr><th>Item</th><th>Model</th><th>State</th></tr></thead>
            <tbody>{[...(h.fans ?? []), ...(h.power ?? [])].map((x) => <tr key={x.name}><td>{x.name}</td><td className="mono note">{x.model || "–"}</td><td className={x.ok ? undefined : "crit"}>{x.status}</td></tr>)}</tbody></table>
          {!h.fans?.length && !h.power?.length && <p className="note">Not read.</p>}
        </div>
        <div>
          <h3>Temperatures</h3>
          <table className="hw-tbl"><thead><tr><th>Module</th><th>Sensor</th><th className="r">Now</th><th className="r">Alarm at</th></tr></thead>
            <tbody>{(h.temps ?? []).map((t) => {
              const cls = t.major && t.celsius >= t.major ? "crit" : t.minor && t.celsius >= t.minor ? "warn" : undefined;
              return <tr key={`${t.module}/${t.sensor}`}><td>{t.module || "–"}</td><td>{t.sensor}</td><td className={`r${cls ? ` ${cls}` : ""}`}>{num(t.celsius)} °C</td><td className="r note">{t.minor ? `${t.minor} / ${t.major} °C` : "–"}</td></tr>;
            })}</tbody></table>
          {!h.temps?.length && <p className="note">Not read.</p>}
        </div>
        <div>
          <h3>Licences</h3>
          <table className="hw-tbl"><thead><tr><th>Feature</th><th>Installed</th><th>Ends</th></tr></thead>
            <tbody>{(d.Licences ?? []).map((l) => (
              <tr key={l.feature}><td className="mono">{l.feature}</td><td>{l.installed ? (l.count ? `yes · ${num(l.count)}` : "yes") : <span className="muted">no</span>}</td>
                <td className={l.Ends && l.installed && l.DaysLeft <= 30 ? "crit" : l.Ends && l.installed && l.DaysLeft <= 90 ? "warn" : undefined}>{l.Ends ? `${expiryText(l.expiry)} · ${days(l)}` : <span className="muted">{l.expiry && l.expiry !== "-" ? l.expiry : "–"}</span>}</td></tr>
            ))}</tbody></table>
          {!d.Licences?.length && <p className="note">Not read.</p>}
        </div>
        <div>
          <h3>VSANs</h3>
          <table className="hw-tbl"><thead><tr><th className="r">VSAN</th><th>Name</th><th>State</th><th>Load balancing</th></tr></thead>
            <tbody>{(h.vsans ?? []).map((v) => <tr key={v.id}><td className="r">{v.id}</td><td>{v.name || "–"}</td><td>{[v.state, v.oper].filter(Boolean).join(", ") || "–"}</td><td className="note mono">{v.lb || "–"}</td></tr>)}</tbody></table>
          {!h.vsans?.length && <p className="note">Not read.</p>}
        </div>
      </div>
      <p className="note">Read {when(h.at)} with plain show commands, every few hours. <Link to="/switch-inventory">Every switch</Link></p>
    </div>
  );
}

function faults(r: InventoryRow) { return (r.Faults ?? []).length; }

/** Plain answer: is any switch broken or about to lose a feature, and who acts. */
function InvAnswer({ d, bad, show }: { d: InventoryResp; bad: InventoryRow[]; show: (v: string) => void }) {
  const soon = d.Licences.filter((l) => l.DaysLeft <= 30).length;
  // Hardware not read yet is not "healthy": only the switches read count, the rest are named as unread.
  const unread = d.Rows.length - d.HWRead;
  const tone: Tone = !d.Rows.length || (!bad.length && !d.Licences.length && d.HWRead === 0) ? "none"
    : bad.length || soon ? "crit" : d.Licences.length ? "warn" : unread > 0 ? "none" : "ok";
  const parts = [
    bad.length ? <button key="f" type="button" className="linkish" onClick={() => show("faults")}>{num(bad.length)} switch{bad.length === 1 ? " has" : "es have"} a hardware fault</button> : null,
    d.Licences.length ? <button key="l" type="button" className="linkish" onClick={() => show("licences")}>{num(d.Licences.length)} licence{d.Licences.length === 1 ? " ends" : "s end"} within 90 days{soon ? ` (${num(soon)} within 30)` : ""}</button> : null,
  ].filter(Boolean);
  const headline = !d.Rows.length ? "No switches read yet."
    : parts.length ? <>{parts.map((p, i) => <span key={i}>{i ? "; " : ""}{p}</span>)}.</>
    : d.HWRead === 0 ? <>No switch hardware read yet: SANset reads it every few hours, so fans, power and licences are not known yet.</>
    : unread > 0 ? <>{num(d.HWRead)} of {num(d.Rows.length)} switches read: no fan, power or heat fault and no licence ending soon on those; {num(unread)} not read yet.</>
    : <>All {num(d.Rows.length)} switches are healthy: no fan, power or heat fault, and no licence ending soon.</>;
  return (
    <Answer tone={tone} headline={headline} lines={[
      { label: "What this shows", body: <>The hardware of every SAN switch: model, software (<Term k="nxos">NX-OS</Term>), fans, power, licences and free ports.</> },
      ...(parts.length ? [{ label: "What to do", body: <>{bad.length ? "A fan, power or heat fault is for the SAN network team: open a case with the vendor. " : ""}{d.Licences.length ? "Renew a licence before it ends, or its feature stops." : ""}</> }] : []),
    ]} />
  );
}

export function SwitchInventoryPage() {
  const [u, set] = useUrlState({ sort: "name", show: "", fabric: "" });
  const q = useQuery({ queryKey: ["switch-inventory"], queryFn: ({ signal }) => api<InventoryResp>("/api/fabric/inventory", signal), refetchInterval: 300_000 });
  if (q.isPending) return <Loading what="switch inventory" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const bad = d.Rows.filter((r) => faults(r) > 0);
  let rows = d.Rows.filter((r) => (!u.fabric || r.Fabric === u.fabric) && (u.show !== "faults" || faults(r) > 0) && (u.show !== "licences" || r.LicenceEnd));
  rows = sortRows(rows, u.sort, { name: (r) => r.Name, model: (r) => r.Model, version: (r) => r.Version, used: (r) => (r.Ports.Total ? r.Ports.Up / r.Ports.Total : 0), free: (r) => r.Ports.Free, faults: faults });
  const th = (id: string, label: string, first: "" | "-" = "") => <SortTh id={id} sort={u.sort} onSort={(v) => set({ sort: v })} first={first}>{label}</SortTh>;
  const models = Object.entries(d.Models).sort((a, b) => b[1] - a[1]);
  const rels = Object.entries(d.Releases).sort((a, b) => b[1] - a[1]);
  return (
    <div className="fz inv">
      <div className="fz-head">
        <div><h1>Switch inventory<small>{num(d.Rows.length)} switches{bad.length ? ` · ${num(bad.length)} with hardware faults` : ""}{d.HWRead < d.Rows.length ? ` · hardware of ${num(d.Rows.length - d.HWRead)} not read yet` : ""}{d.Licences.length ? ` · ${num(d.Licences.length)} licence${d.Licences.length === 1 ? "" : "s"} ending` : ""}</small></h1><Purpose /></div>
      </div>
      <StaleNote types={["mds"]} />
      <InvAnswer d={d} bad={bad} show={(v) => set({ show: v })} />
      <div className="inv-kpis">
        <div><small>Ports up</small><b>{num(d.Ports.Up)}</b> <span className="note">of {num(d.Ports.Total)}</span></div>
        <div><small>Free ports</small><b>{num(d.Ports.Free)}</b> <span className="note">nothing logged in</span></div>
        {d.Ports.ISL > 0 && <div title="fc ports in ISL (E) mode, port-channel members counted one by one; the Fabric map counts the links (a port-channel is one)"><small>ISL ports</small><b>{num(d.Ports.ISL)}</b> <span className="note">fc ports in E mode</span></div>}
        {/* A count only over the switches read: "0" next to "12 not read" read as healthy. */}
        <div><small>Hardware faults</small>{d.HWRead === 0 && d.Rows.length ? <><b className="muted">–</b> <span className="note">not read yet</span></> : <><b className={bad.length ? "crit" : undefined}>{num(bad.length)}</b> <span className="note">{d.HWRead < d.Rows.length ? `of ${num(d.HWRead)} switches read` : "switches"}</span></>}</div>
        <div><small>Licences ending in 90 days</small>{d.HWRead === 0 && d.Rows.length ? <><b className="muted">–</b> <span className="note">not read yet</span></> : <b className={d.Licences.length ? "warn" : undefined}>{num(d.Licences.length)}</b>}</div>
        <div><small>Models</small><b style={{ fontSize: 14 }}>{models.length ? models.map(([m, n]) => `${num(n)} × ${m}`).join(", ") : "not read"}</b></div>
        <div><small>NX-OS releases</small><b style={{ fontSize: 14 }}>{rels.length ? rels.map(([m, n]) => `${num(n)} × ${m}`).join(", ") : "–"}</b> {rels.length > 1 && <Link className="note" to="/rollouts">compare</Link>}</div>
      </div>
      {d.HWRead < d.Rows.length && <p className="note">{num(d.Rows.length - d.HWRead)} switch{d.Rows.length - d.HWRead === 1 ? "" : "es"} not read yet: hardware is read every few hours.</p>}
      {d.Licences.length > 0 && (
        <section className="pn" aria-labelledby="h-lic">
          <div className="ph"><h2 id="h-lic">Licences ending soon</h2><span className="note">Renew before they end: an ended licence turns off its feature (ports, analytics).</span></div>
          <div className="pb"><table className="hw-tbl"><thead><tr><th>Switch</th><th>Feature</th><th>Ends</th></tr></thead>
            <tbody>{d.Licences.map((l) => <tr key={`${l.Switch}/${l.feature}`}><td><Link to={`/fabric/${enc(l.Switch)}?tab=hardware`}>{l.Switch}</Link></td><td className="mono">{l.feature}</td><td className={l.DaysLeft <= 30 ? "crit" : "warn"}>{expiryText(l.expiry)} · {days(l)}</td></tr>)}</tbody></table></div>
        </section>
      )}
      <section className="pn" aria-labelledby="h-sw" style={{ marginTop: 14 }}>
        <div className="ph"><h2 id="h-sw">Switches<span className="count">{num(rows.length)}</span></h2>
          <span style={{ display: "flex", gap: 12, flexWrap: "wrap" }}>
            <Chips label="Fabric" value={u.fabric} onChange={(v) => set({ fabric: v })} options={[{ value: "A", label: "Fabric A" }, { value: "B", label: "Fabric B" }]} />
            <Chips label="Show" value={u.show} onChange={(v) => set({ show: v })} options={[{ value: "faults", label: "Hardware faults", count: bad.length }, { value: "licences", label: "Licence ending", count: d.Rows.filter((r) => r.LicenceEnd).length }]} />
          </span></div>
        <div className="scroll">
          <table className="fm-tbl">
            <thead><tr>{th("name", "Switch")}{th("model", "Model")}<th>Serial</th>{th("version", "NX-OS")}<th className="r">Modules</th>{th("used", "Ports", "-")}{th("faults", "Hardware", "-")}<th>Licence</th></tr></thead>
            <tbody>
              {rows.map((r) => (
                <tr key={r.Name}>
                  <td style={{ whiteSpace: "nowrap" }}><Link to={`/fabric/${enc(r.Name)}?tab=hardware`}>{r.Name}</Link> <span className={r.Fabric === "B" ? "lane-b" : "lane-a"}>{r.Fabric}</span>{r.Site && <div className="note">{r.Site}</div>}</td>
                  <td style={{ whiteSpace: "nowrap" }}>{r.Model || <span className="muted">not read</span>}</td>
                  <td className="mono note">{r.Serial || "–"}</td>
                  <td>{r.Version || "–"}</td>
                  <td className="r">{r.HWRead ? num(r.Modules) : "–"}</td>
                  <td style={{ minWidth: 200 }}><PortBar u={r.Ports} /></td>
                  <td className={faults(r) ? "crit" : undefined}>{!r.HWRead ? <span className="muted">not read</span> : faults(r) ? (r.Faults ?? []).join(", ") : <span className="muted">fine</span>}</td>
                  <td className={r.LicenceEnd ? (r.LicenceEnd.DaysLeft <= 30 ? "crit" : "warn") : undefined}>{r.LicenceEnd ? `${r.LicenceEnd.feature} · ${days(r.LicenceEnd)}` : <span className="muted">–</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
      <p className="note">Read with show inventory, show environment, show license usage and show vsan every few hours; SANset never changes a switch. Free ports are fc ports that are not up and have nothing logged in.</p>
    </div>
  );
}
