import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { Select } from "../components/Select";
import { PathRows, pathLatencyQ } from "../components/PathLatency";
import { num } from "../format";
import "./fabric.css";

// Slow and imbalanced SAN paths of the whole estate (docs/path-latency.md): per host HBA x array port,
// from MDS SAN Analytics ITL rows. Imbalanced first: one path much slower than the host's other paths
// to the same array is a path problem (cable, SFP, switch port, array port), not the array.
export function PathsPage() {
  const [win, setWin] = useState("30m");
  const [all, setAll] = useState(false); // one screen first (PR 359 rule); the rest on request
  const SHOW = 50;
  const q = useQuery(pathLatencyQ({ window: win, limit: 500 }));
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Path latency{q.data && <small>{q.data.Imbalanced ? `${num(q.data.Imbalanced)} imbalanced` : q.data.Total ? `${num(q.data.Total)} slow` : q.data.Measured === 0 ? "no paths measured" : "none slow"}</small>}</h1><Purpose /></div>
        <Select label="Window" size="sm" value={win} onChange={setWin} options={[{ value: "30m", label: "30 min" }, { value: "1h", label: "1 hour" }, { value: "6h", label: "6 hours" }, { value: "24h", label: "24 hours" }]} />
      </div>
      <p className="note fz-lead">Each row is one host HBA to one array port. <b>In array</b> is the time to the array's first answer (DAL); <b>on path</b> is the rest of the I/O (transfer, fabric, host). A path much slower than the same host's other paths to that array is a path problem: check its cable, optic, switch port and array port.</p>
      {q.isPending ? <Loading what="paths" /> : q.isError ? <Failed error={q.error} /> : (
        <section className="pn">
          <div className="ph"><h2>Slow and imbalanced paths</h2><span className="note">{num(q.data.Total)} paths{q.data.Imbalanced ? `, ${num(q.data.Imbalanced)} imbalanced` : ""}</span></div>
          {q.data.Note && <p className="note">{q.data.Note}</p>}
          {(q.data.Paths?.length ?? 0) > 0 ? <div className="pb"><div className="scroll"><PathRows rows={all ? q.data.Paths! : q.data.Paths!.slice(0, SHOW)} showHost /></div>{!all && q.data.Paths!.length > SHOW && <p className="note"><button type="button" className="btn sm" onClick={() => setAll(true)}>Show {num(q.data.Paths!.length - SHOW)} more paths</button></p>}</div> : <p className="pb note">{q.data.Measured === 0 ? "No path measured in this window: no SAN Analytics numbers per host HBA and array port yet, so nothing is judged." : `No slow or imbalanced path now${q.data.Measured ? ` (${num(q.data.Measured)} measured)` : ""}.`}</p>}
        </section>
      )}
    </div>
  );
}
