import "./fabric.css";
import { Link } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, enc, num, qs, refLink, type PortOff, type PortOffResp } from "../api";
import { Failed, Loading } from "../components/Status";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { ListFilters, useListFilters } from "../components/ListFilters";
import { Chips } from "../components/Chips";
import { ArrayLink, ArrayPortLink } from "../components/ArrayLink";
import { ErrText } from "../components/ErrText";
import { rate } from "../components/PortTraffic";
import { Answer, type Tone } from "../components/Answer";
import { ratio } from "../format";

// Ports off normal (docs/port-normals.md): each port against its own normal for this hour of the week.
const kindLabel: Record<string, string> = { switch: "Switch ports", powermax: "PowerMax ports", netapp: "NetApp ports" };
const LIMIT = 100; // off-normal ports are few; the worst first

function val(v: number, unit: string): string {
  switch (unit) {
    case "B/s": return rate(v);
    case "MB/s": return rate(v * 1e6);
    case "%": return `${Math.round(v)}%`;
    case "% of time": return `${v.toFixed(1)}%`;
    case "/h": return `${v < 10 ? v.toFixed(1) : Math.round(v)}/h`;
  }
  return String(v);
}

function PortCell({ p }: { p: PortOff }) {
  if (p.Kind === "switch") {
    return <><Link className="mono" to={`/fabric/${enc(p.Switch ?? "")}?port=${enc(p.Port ?? "")}`}>{p.Switch} {p.Port}</Link> <span className={p.Fabric === "B" ? "lane-b" : "lane-a"} title={`Fabric ${p.Fabric}`}>{p.Fabric}</span></>;
  }
  if (p.Kind === "powermax") return <><ArrayLink name={p.Array ?? ""} /> <ArrayPortLink array={p.Array} port={p.ArrayPort} platform="powermax" /></>;
  return <><ArrayLink name={p.Array ?? ""} /> <ArrayPortLink className="mono" array={p.Array} port={p.ArrayPort} /></>;
}

/** Who is on the other end: the host HBA, array port or UCS uplink of a switch port; the switch port an array port logs in on. */
function WhoCell({ p }: { p: PortOff }) {
  if (p.Kind !== "switch") {
    return p.Switch ? <>on <Link className="mono" to={`/fabric/${enc(p.Switch)}?port=${enc(p.Port ?? "")}`}>{p.Switch} {p.Port}</Link></> : <span className="muted">{p.Attached}</span>;
  }
  const more = p.Hosts && p.Hosts > 1 ? <span className="note"> · {num(p.Hosts)} hosts</span> : null;
  if (p.Host) return <><Link to={refLink("host", p.Host)}>{p.Attached || p.Host}</Link>{more}</>;
  if (p.Array) return <><ArrayLink name={p.Array} />{p.ArrayPort && <> <ArrayPortLink array={p.Array} port={p.ArrayPort} /></>}</>;
  return <span className="muted">{p.Attached || "nothing logged in"}{more}</span>;
}

function PortAnswer({ d, unread, young }: { d: PortOffResp; unread: boolean; young: boolean }) {
  if (young) return (
    <Answer tone="none" headline={<>No normal for {d.Hour} yet.</>} lines={[
      { label: "Why", body: <>Each port is judged against the same hour of the week over the last 4 weeks. The port numbers are read; the first answers come a week after SANset started storing them.</> },
    ]} />
  );
  if (unread) return (
    <Answer tone="none" headline={<>No port numbers read for this hour.</>} lines={[
      { label: "Why", body: <>No switch or array port counters are stored now: the sources were not read yet or fail. <Link to="/sources">Sources</Link> says which. A port not read is not judged.</> },
    ]} />
  );
  const tone: Tone = d.Off === 0 ? "ok" : "warn";
  return (
    <Answer tone={tone} headline={d.Off ? <>{num(d.Off)} port{d.Off === 1 ? " is" : "s are"} far from {d.Off === 1 ? "its" : "their"} usual {d.Hour}.</> : <>Every port is close to its usual {d.Hour}.</>} lines={[
      { label: "What this shows", body: <>Each port against its own normal: the same hour of the week over the last 4 weeks. A backup that runs every night at this hour is normal here. Traffic, use, errors and credit waits count.</> },
      ...(d.Off ? [{ label: "What to do", body: <>Open the port to see who drives the load. More traffic than usual from one host is a job or a move; errors or waits are for the SAN team (<Link to="/congestion">Congestion</Link>, <Link to="/optics">Optics</Link>).</> }] : []),
    ]} />
  );
}

export function PortNormalsPage() {
  const [f, set] = useListFilters("", { kind: "", fabric: "" });
  const q = useQuery({
    queryKey: ["port-normals", f.kind, f.fabric, f.q],
    queryFn: ({ signal }) => api<PortOffResp>(`/api/fabric/port-normals${qs({ kind: f.kind, fabric: f.fabric, q: f.q, offset: 0, limit: LIMIT })}`, signal),
    placeholderData: keepPreviousData,
    refetchInterval: 60_000,
  });
  if (q.isPending) return <Loading what="ports off normal" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const kinds = d.Kinds ?? {};
  const unread = d.Judged === 0 && !f.q && !f.kind && !f.fabric;
  // A fresh install: numbers are read, but no earlier week of this hour is stored (portnormals.go portNoNormal).
  // (older servers say "no port history read: " with nothing after it for the same case)
  const noNormal = (e: string) => e.startsWith("no normal yet") || /^no port history read:\s*$/.test(e);
  const young = unread && !d.Unread?.length && (d.Errors ?? []).some(noNormal);
  const errs = (d.Errors ?? []).filter((e) => !noNormal(e));
  // The window named (UX audit F136): now is the last 15 minutes, the normal is this hour of the week over 4 weeks.
  const sub = young ? "no normal yet" : unread ? "nothing read" : `${num(d.Off)} of ${num(d.Judged)} port numbers off · last 15 min against ${d.Hour}, last 4 weeks${d.Learning ? ` · ${num(d.Learning)} still learning` : ""}`;
  return (
    <div className="fz tp">
      <div className="fz-head">
        <div><h1>Ports off normal<small>{sub}</small></h1><Purpose /></div>
      </div>
      <StaleNote types={["mds", "unisphere"]} />
      <PortAnswer d={d} unread={unread} young={young} />
      <ListFilters f={f} set={set} clear={["kind", "fabric"]} className="solo" placeholder="Switch, port, host or array"
        count={d.Total > d.Rows.length ? `worst ${num(d.Rows.length)} of ${num(d.Total)}` : undefined}>
        <Chips label="Port" value={f.kind} onChange={(v) => set({ kind: v })} options={["switch", "powermax", "netapp"].map((k) => ({ value: k, label: kindLabel[k], count: kinds[k] ?? 0 }))} />
        <Chips label="Fabric" value={f.fabric} onChange={(v) => set({ fabric: v })} options={[{ value: "A", label: "Fabric A" }, { value: "B", label: "Fabric B" }]} />
      </ListFilters>
      {errs.length ? <p className="note warn">Some numbers could not be read: <ErrText list={errs} /></p> : null}
      {!d.Rows.length ? (
        !unread && <section className="pn cg-empty"><p>No port is off its normal{f.kind || f.fabric || f.q ? " that matches these filters" : ""}. Good news.</p></section>
      ) : (
        <section className={`pn fadein${q.isPlaceholderData ? " stale" : ""}`} aria-label="Ports off normal" aria-busy={q.isPlaceholderData}>
          <div className="scroll">
            <table className="fixed tp-tbl">
              <thead>
                <tr>
                  <th>Port</th><th>Connected to</th><th>What</th>
                  <th className="r" title="Last 15 minutes (error counts: last hour)">Now</th>
                  <th className="r" title={`Median of ${d.Hour} over the past weeks`}>Usual</th>
                  <th className="r" title="Now against the usual">× usual</th>
                </tr>
              </thead>
              <tbody>
                {d.Rows.map((p) => (
                  <tr key={`${p.Kind}/${p.Switch}/${p.Port}/${p.Array}/${p.ArrayPort}`}>
                    <td><PortCell p={p} /></td>
                    <td className="tp-to"><WhoCell p={p} /></td>
                    <td title={p.Text}>{p.What}{p.Dir === "low" ? " (drop)" : ""}{p.Also?.length ? <div className="note">also {p.Also.join(", ")}</div> : null}</td>
                    <td className={`r${p.Dir === "high" ? " warn" : ""}`}>{val(p.Now, p.Unit)}</td>
                    <td className="r">{p.Normal > 0 ? val(p.Normal, p.Unit) : "none"}<div className="note">{p.Seasons} weeks</div></td>
                    <td className="r">{p.Ratio > 0 ? ratio(p.Ratio) : "new"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}
      {d.Unread?.length ? <p className="note">Not read now, so not judged: {d.Unread.join(", ")}.</p> : null}
      <p className="note">Normal is the median of the same hour of the week over the last 4 weeks, with a robust spread; a port is off when it is at least twice its usual (or under a quarter of its usual traffic) and well outside that spread. Error counts are per hour.</p>
    </div>
  );
}
