import { useEffect, useState } from "react";
import { ErrText } from "../components/ErrText";
import { csvName, download, toCSV } from "../csv";
import { Link, useLocation } from "react-router-dom";
import { useQuery, keepPreviousData } from "@tanstack/react-query";
import { ErrLine } from "../components/Status";
import { api, lists, bytes, num, qs, refLink, type IdleItem, type IdleResp } from "../api";
import { useUrlState } from "../components/urlState";
import { hasPlatform, usePresent } from "../components/present";
import { FilterInput } from "../components/FilterInput";
import { SortTh } from "../components/SortTh";
import { ArrayLink } from "../components/ArrayLink";
import { objectHref, unitHref } from "../links";

const PAGE = 10;
const platforms: [string, string][] = [["", "All"], ["powermax", "PowerMax"], ["powerflex", "PowerFlex"], ["netapp", "NetApp"]];
const kindWord: Record<string, string> = { group: "Storage group", volume: "Volume", lun: "LUN" };
const platName: Record<string, string> = { powermax: "PowerMax", powerflex: "PowerFlex", netapp: "NetApp" };

function idleCSV(rows: IdleItem[]): string {
  return toCSV(["platform", "type", "array", "name", "where", "device", "devices", "size_bytes", "used_bytes", "peak_iops_30d", "hosts", "vms", "pvs", "users", "owner", "note"],
    rows.map((r) => [r.Platform, r.Kind, r.Array, r.Name, r.Where, r.Ref, r.Devices, r.SizeBytes, r.UsedBytes ?? "", r.PeakIOPS, r.Hosts, r.VMs, r.PVs, (r.Users ?? []).join("; "), r.Owner, r.Note]));
}

function Users({ it }: { it: IdleItem }) {
  const u = it.Users ?? [];
  if (u.length === 0) return <span className="muted">nothing SANset sees</span>;
  return <span title={u.join(", ")}>{u.join(", ")}</span>;
}

/**
 * Storage that still holds space but did no I/O for 30 days (Reclaim page).
 * Numbers that start less than 30 days ago do not count: those objects are
 * "too new" and only counted. docs/inactive.md.
 */
export function IdleStorage() {
  const present = usePresent();
  const [{ idp, idq, ido, ids }, set] = useUrlState({ idp: "", idq: "", ido: 0, ids: "-size" });
  const [exp, setExp] = useState("");
  const q = useQuery<IdleResp>({
    queryKey: ["reclaim-idle", idp, idq, ido, ids],
    queryFn: ({ signal }) => api<IdleResp>(`/api/reclaim/idle${qs({ platform: idp, q: idq, sort: ids, offset: ido, limit: PAGE })}`, signal).then((d) => lists(d, "Rows", "Errors")),
    placeholderData: keepPreviousData,
    retry: false,
  });
  const d = q.data;
  const all = d ? Object.values(d.Totals ?? {}).reduce((a, t) => ({ n: a.n + t.Count, b: a.b + t.Bytes }), { n: 0, b: 0 }) : { n: 0, b: 0 };
  const young = d ? Object.values(d.Young ?? {}).reduce((a, n) => a + n, 0) : 0;
  const noData = d ? Object.values(d.NoData ?? {}).reduce((a, n) => a + n, 0) : 0;
  const exportCSV = async () => {
    setExp("Exporting…");
    try {
      const one = (o: number) => api<IdleResp>(`/api/reclaim/idle${qs({ platform: idp, q: idq, sort: ids, offset: o, limit: 500 })}`);
      const full = await one(0);
      let rows = full.Rows ?? [];
      for (let o = 500; o < full.Total; o += 500) rows = rows.concat((await one(o)).Rows ?? []);
      download(csvName("sanset-no-io-30d"), idleCSV(rows));
      setExp("");
    } catch (e) {
      setExp(`Export failed: ${e instanceof Error ? e.message : String(e)}`);
    }
  };
  const sortBy = (s: string) => set({ ids: s, ido: 0 });
  // The LUN page links here as /reclaim?idq=<group or volume>#idle: scroll to this list once it is drawn.
  const { hash } = useLocation();
  const drawn = !!d;
  useEffect(() => {
    if (drawn && hash === "#idle") requestAnimationFrame(() => document.getElementById("idle")?.scrollIntoView({ block: "start" }));
  }, [drawn, hash]);
  return (
    <section className="pn" id="idle">
      <div className="ph">
        <h2>No I/O for {d?.Days ?? 30} days{d && all.b ? <span className="count">{bytes(all.b)}</span> : null}</h2>
        <div className="tools">
          <FilterInput className="inp sm" style={{ width: 220 }} type="search" placeholder="Name, array, owner or user" value={idq} onCommit={(v) => set({ idq: v, ido: 0 })} aria-label="Find an idle object" />
          <div className="seg sm" role="group" aria-label="Platform">
            {platforms.filter(([v]) => hasPlatform(present, v)).map(([v, l]) => (
              <button key={v} type="button" aria-pressed={idp === v} onClick={() => set({ idp: v, ido: 0 })}>{l}{v ? (d?.Totals?.[v] ? <small>{num(d.Totals[v].Count)}</small> : null) : d ? <small>{num(all.n)}</small> : null}</button>
            ))}
          </div>
          <button type="button" className="btn xs" disabled={!d || d.Total === 0 || exp === "Exporting…"} onClick={exportCSV} title="CSV of the filtered list. SANset changes nothing.">Export</button>
          {exp && <span className="note" role="status">{exp}</span>}
        </div>
      </div>
      {q.isPending ? (
        <div className="pb" aria-busy="true"><span className="skel" style={{ display: "block", height: 150 }} /></div>
      ) : q.isError ? (
        <ErrLine onRetry={() => void q.refetch()}>No I/O numbers: {(q.error as Error).message}</ErrLine>
      ) : !d || d.Rows.length === 0 ? (
        <div className="empty">{idp || idq ? "Nothing idle matches." : young > 0 && all.n === 0
          ? `Not enough history yet: an object counts here after ${d?.Days ?? 30} days of I/O numbers. ${num(young)} are quiet so far.`
          : `Nothing held space with no I/O for the whole ${d?.Days ?? 30} days.`}</div>
      ) : (
        <div className="scroll">
          <table className="st-tbl fixed st-1l" style={{ opacity: q.isPlaceholderData ? 0.5 : 1, transition: "opacity .18s" }}>
            <colgroup><col style={{ width: "15%" }} /><col style={{ width: "19%" }} /><col style={{ width: "7%" }} /><col style={{ width: "7%" }} /><col style={{ width: "14%" }} /><col style={{ width: "8%" }} /><col /></colgroup>
            <thead>
              <tr>
                <SortTh id="name" sort={ids} onSort={sortBy}>Object</SortTh>
                <SortTh id="array" sort={ids} onSort={sortBy}>Where</SortTh>
                <SortTh id="size" first="-" sort={ids} onSort={sortBy} className="n">Size</SortTh>
                <SortTh id="used" first="-" sort={ids} onSort={sortBy} className="n">Written</SortTh>
                <SortTh id="vms" first="-" sort={ids} onSort={sortBy}>Used by</SortTh>
                <SortTh id="owner" sort={ids} onSort={sortBy}>Owner</SortTh>
                <th>Before reclaiming</th>
              </tr>
            </thead>
            <tbody>
              {d.Rows.map((it) => (
                <tr key={it.Platform + it.Array + it.Where + it.Name}>
                  <td title={`${it.Name}, highest ${it.PeakIOPS.toFixed(2)} IOPS in ${d.Days} days`}>
                    {it.Ref ? <Link to={refLink("lun", it.Ref)}><b>{it.Name}</b></Link>
                      : it.Platform === "powermax" && it.Kind === "group" ? <Link to={objectHref("sg", { array: it.Array, sg: it.Name })} title="Open the storage group"><b>{it.Name}</b></Link>
                      : it.Platform !== "powermax" && it.Kind === "volume" && unitHref(it.Platform, it.Array, it.Where && it.Platform === "netapp" ? `${it.Where}/${it.Name}` : it.Name) ? <Link to={unitHref(it.Platform, it.Array, it.Where && it.Platform === "netapp" ? `${it.Where}/${it.Name}` : it.Name)} title="Open the volume"><b>{it.Name}</b></Link>
                      : <b>{it.Name}</b>}
                    <span className="sub">{platName[it.Platform]} {it.Kind === "lun" ? "LUN" : kindWord[it.Kind]?.toLowerCase()}{it.Kind === "group" && it.Devices > 1 ? `, ${num(it.Devices)} LUNs` : ""}</span>
                  </td>
                  <td title={`${it.Array}${it.Where ? ` · ${it.Where}` : ""}`}><ArrayLink name={it.Array} />{it.Where && <span className="sub">{it.Where}</span>}</td>
                  <td className="n">{bytes(it.SizeBytes)}</td>
                  <td className="n">{it.UsedBytes != null ? bytes(it.UsedBytes) : <span className="muted" title="The source gives no written figure">n/a</span>}</td>
                  <td><Users it={it} /></td>
                  <td title={it.OwnerBy === "name" ? "From the name (owner rules)" : it.OwnerBy === "use" ? "From who uses it" : "No user found"}>{it.OwnerBy === "none" ? <span className="muted">{it.Owner}</span> : it.Owner}</td>
                  <td className="note rc-step" title={it.Note}>{it.Note}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {d && d.Total > PAGE && (
        <div className="st-foot">
          <span>{`${num(ido + 1)} to ${num(ido + d.Rows.length)} of ${num(d.Total)}`}</span>
          <span style={{ display: "flex", gap: 6 }}>
            <button type="button" className="btn xs" disabled={ido === 0} onClick={() => set({ ido: Math.max(0, ido - PAGE) })}>Previous</button>
            <button type="button" className="btn xs" disabled={ido + PAGE >= d.Total} onClick={() => set({ ido: ido + PAGE })}>Next</button>
          </span>
        </div>
      )}
      <div className="st-foot">
        <span title={`Only objects with numbers from ${d?.Days ?? 30} days ago count. SnapMirror destinations are left out; an SRDF R2 gets no host I/O by design, so check replication. SANset changes nothing.`}>
          Under {d?.FloorIOPS ?? 1} IOPS at every sample for {d?.Days ?? 30} days.
          {young ? ` ${num(young)} quiet but newer than ${d?.Days ?? 30} days, not listed.` : ""}
          {noData ? ` ${num(noData)} without I/O numbers.` : ""} SRDF R2s get no host I/O by design.
        </span>
      </div>
      {d?.Errors?.length ? <div className="st-foot"><span className="warn">Partial: <ErrText list={d.Errors} /></span></div> : null}
    </section>
  );
}
