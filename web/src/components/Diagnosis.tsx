import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, type DiagCheck, type DiagHop, type Diagnosis as Diag } from "../api";

const hopTag: Record<DiagHop["Status"], { cls: string; text: string }> = {
  cause: { cls: "crit", text: "Likely cause" },
  suspect: { cls: "warn", text: "Off normal" },
  confirms: { cls: "info", text: "Confirms it" },
  ok: { cls: "ok", text: "Ruled out" },
  nodata: { cls: "info", text: "No data" },
};

function fmt(v: number | null | undefined, unit: DiagCheck["Unit"]): string {
  if (v == null) return "–";
  switch (unit) {
    case "ms": return `${v < 10 ? v.toFixed(1) : v.toFixed(0)} ms`;
    case "%": return `${v < 10 ? v.toFixed(1) : v.toFixed(0)}%`;
    case "iops": return v >= 1000 ? `${(v / 1000).toFixed(1)}k` : v.toFixed(0);
    case "x": return `${v.toFixed(1)}×`;
  }
  return Math.round(v).toLocaleString("en-US");
}

function limit(c: DiagCheck): string {
  if (c.Unit === "count" && c.Bad === 1) return "any is bad";
  if (c.Bad > 0 && c.Warn > 0 && c.Warn !== c.Bad) return `warn ${fmt(c.Warn, c.Unit)}, bad ${fmt(c.Bad, c.Unit)}`;
  if (c.Bad > 0) return `bad from ${fmt(c.Bad, c.Unit)}`;
  if (c.Unit === "ms" && c.Normal != null) return "slow at 5 ms and 2× normal";
  return "";
}

export function useDiagnosis(vc: string, name: string) {
  return useQuery({
    queryKey: ["diagnosis", vc, name],
    queryFn: ({ signal }) => api<Diag>(`/api/vms/${enc(vc)}/${enc(name)}/diagnosis`, signal),
    retry: false, refetchInterval: 60_000,
  });
}

/** Short name of the hop a verdict points at, for the page's status pill. */
export const causeLabel: Record<string, string> = {
  vm: "in the host or guest", "host-port": "fabric, host side", "array-port": "fabric, array side",
  fe: "array front end", group: "storage group", pool: "array back end",
};

/** "Why is it slow": the verdict, each hop ruled out or not, and the numbers behind it. */
export function Diagnosis({ vc, name }: { vc: string; name: string }) {
  const q = useDiagnosis(vc, name);
  const [open, setOpen] = useState<Record<string, boolean>>({});
  if (q.isPending) return <section className="pn"><div className="ph"><h2>Why is it slow</h2></div><div className="pb note">Checking every hop…</div></section>;
  if (q.isError) return <section className="pn"><div className="ph"><h2>Why is it slow</h2></div><div className="pb note">Needs the metrics store: {String(q.error)}</div></section>;
  const d = q.data;
  const v = d.Verdict;
  const isOpen = (h: DiagHop) => open[h.Key] ?? (h.Status === "cause" || h.Status === "suspect" || h.Status === "confirms");
  const vcls = v.State === "cause" ? "crit" : v.State === "clean" ? "ok" : "info";
  return (
    <section className="pn diag" aria-labelledby="diag-h" id="why">
      <div className="ph">
        <h2 id="diag-h">{d.VM.Slow ? "Why is it slow" : "Is anything off on the path"}</h2>
        <span className="note">Every hop checked now (15 min) and at its worst in the last 24 h</span>
      </div>
      <div className="pb">
        <div className={`verdict ${vcls}`}>
          <div className="vk">{v.State === "cause" ? "Likely cause" : v.State === "clean" ? "Verdict" : "Not enough data"}</div>
          <h3>{v.Title}</h3>
          <p>{v.Detail}</p>
          {(v.Next ?? []).length > 0 && (
            <>
              <div className="vk" style={{ marginTop: 10 }}>Check next</div>
              <ol>{(v.Next ?? []).map((n) => <li key={n}>{n}</li>)}</ol>
            </>
          )}
          {(v.Also ?? []).length > 0 && (
            <>
              <div className="vk" style={{ marginTop: 10 }}>{v.State === "cause" ? "Also off normal" : "Worth a look"}</div>
              <ul>{(v.Also ?? []).map((n) => <li key={n}>{n}</li>)}</ul>
            </>
          )}
          {(d.Neighbours ?? []).length > 0 && (
            <p className="nb">
              IOPS jumped on the same array:{" "}
              {(d.Neighbours ?? []).map((n, i) => (
                <span key={n.Group}>{i > 0 && ", "}<Link to={`/luns?group=${enc(n.Array + "/" + n.Group)}`}>{n.Group}</Link> {fmt(n.IOPS, "iops")} vs {fmt(n.Normal, "iops")} normal</span>
              ))}
            </p>
          )}
        </div>

        <ol className="ladder" aria-label="Hops from the VM to the array">
          {d.Hops.map((h) => {
            const t = hopTag[h.Status];
            return (
              <li key={h.Key} className={`rung ${t.cls}`}>
                <button type="button" aria-expanded={isOpen(h)} aria-controls={`ev-${h.Key}`} onClick={() => setOpen({ ...open, [h.Key]: !isOpen(h) })}>
                  <span className="rl">{h.Layer}</span>
                  <span className={`tag ${t.cls}`}>{t.text}</span>
                  <span className="rw">{h.Why}</span>
                </button>
              </li>
            );
          })}
        </ol>

        {d.Hops.filter((h) => (h.Items ?? []).length > 0).map((h) => {
          const items = h.Items ?? [];
          const labels = items[0].Checks.map((c) => c.Label);
          return (
            <div key={h.Key} id={`ev-${h.Key}`} className="ev" hidden={!isOpen(h)}>
              <h3>{h.Layer} <span className={`tag ${hopTag[h.Status].cls}`}>{hopTag[h.Status].text}</span></h3>
              <div className="tw">
                <table>
                  <thead>
                    <tr>
                      <th scope="col">{h.Key.endsWith("port") ? "Switch port" : h.Key === "fe" ? "Port or director" : h.Key === "vm" ? "VM" : "Name"}</th>
                      {labels.map((l, i) => <th key={l} scope="col">{l}<small>{limit(items.find((it) => it.Checks[i].Normal != null)?.Checks[i] ?? items[0].Checks[i])}</small></th>)}
                    </tr>
                  </thead>
                  <tbody>
                    {items.map((it) => (
                      <tr key={it.Name + it.Sub} className={it.Status === "bad" ? "rowbad" : ""}>
                        <th scope="row">
                          {it.Link ? <Link to={it.Link}>{it.Name}</Link> : <b>{it.Name}</b>}
                          <small>{it.Fabric ? `Fabric ${it.Fabric}, ` : ""}{it.Sub}</small>
                        </th>
                        {it.Checks.map((c) => (
                          <td key={c.Label} className={`ck ${c.State}`} title={c.Note || undefined}>
                            <b>{fmt(c.Now, c.Unit)}</b>
                            {c.Peak != null && <small>peak {fmt(c.Peak, c.Unit)}</small>}
                            {c.Normal != null && <small>normal {fmt(c.Normal, c.Unit)}</small>}
                            {c.Note && (c.State === "bad" || c.State === "warn") && <small className="cn">{c.Note}</small>}
                          </td>
                        ))}
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>
          );
        })}

        {(d.NotCollected ?? []).length > 0 && (
          <details className="nc">
            <summary>What SANset cannot see on this path</summary>
            <ul>{(d.NotCollected ?? []).map((n) => <li key={n}>{n}</li>)}</ul>
          </details>
        )}
        {(d.Errors ?? []).length > 0 && <p className="note">Some numbers could not be read: {(d.Errors ?? []).slice(0, 2).join("; ")}</p>}
      </div>
    </section>
  );
}

