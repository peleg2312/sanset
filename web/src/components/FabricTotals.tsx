// Total charts of the fabric's aggregate objects (UX audit F131): an MDS switch, a UCS fabric interconnect, a fabric.
// Rx and Tx summed over the physical ports (a port-channel counted once, through its members), busy against the line
// rate of the ports that are up, the busiest port, TxWait and CRC errors, each with its usual range shaded
// (GET /api/obj/{mds-switch,fi,fabric}, internal/api/obj_fabrictotals.go). Same component as the array and host pages.
import { ObjTotals } from "../pages/ObjectPage";
import { RangePicker, useChartRange } from "./RangePicker";

const notes: Record<string, string> = {
  "mds-switch": "Every physical port of the switch together (a port-channel once, through its links). Shaded: the usual range of the 7 days before; busy is against the line rate of its ports that are up.",
  fi: "Its FC uplinks together, read at their MDS end. Shaded: the usual range of the 7 days before; dashed: the line rate of its uplinks that are up.",
  fabric: "Every switch of the fabric together. Shaded: the usual range of the 7 days before; busy is against the line rate of its ports that are up.",
};

export function FabricTotals({ kind, params, title = "Traffic" }: { kind: "mds-switch" | "fi" | "fabric"; params: Record<string, string>; title?: string }) {
  const [rng, setRng] = useChartRange();
  return <ObjTotals kind={kind} params={params} range={rng} title={title} note={notes[kind]} noCapacity tools={<RangePicker value={rng} onChange={setRng} />} />;
}

/** The Fabric page: fabric A and fabric B, each its switches together (of the chosen site, else every site). */
export function FabricPairTotals({ site }: { site: string }) {
  const [rng, setRng] = useChartRange();
  const at = site ? ` (${site})` : "";
  return <>
    {["A", "B"].map((f, i) => <ObjTotals key={f} kind="fabric" params={site ? { fabric: f, fsite: site } : { fabric: f }} range={rng} title={`Fabric ${f}${at} traffic`}
      note={notes.fabric} noCapacity tools={i === 0 ? <RangePicker value={rng} onChange={setRng} /> : undefined} />)}
  </>;
}
