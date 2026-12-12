// Object pages (GET /api/obj/{kind}, internal/api/obj.go): one shape for every kind.
export type ObjLink = { Kind: string; Name: string; Href?: string };
export type ObjLine = { Tone?: string; Text: string; Href?: string; LinkText?: string };
export type ObjVerdict = { Tone: string; Title: string; Lines?: ObjLine[] };
export type ObjFact = { Label: string; Value: string; Href?: string; Tone?: string; Title?: string };
export type ObjMetric = {
  Key: string; Label: string; Unit: string; Group: string;
  Now?: number | null; Avg?: number | null; Peak?: number | null; PeakAt?: number; Normal?: number | null;
  Limit?: number | null; LimitLabel?: string; Tone?: string; Note?: string; Points?: [number, number][]; Lower?: boolean;
  /** The object's own number (its IOPS, MB/s, rate-weighted latency): drawn in the Totals row. */
  Total?: boolean;
  /** The usual range: 10th and 90th percentile of the 7 days before (a band on the Totals charts). */
  NormalLo?: number | null; NormalHi?: number | null;
};
/** A pool's space at a glance (internal/api/obj.go ObjCapacity): used of size, growth and days to full. */
export type ObjCapacity = {
  Used: number; Size: number; Free: number; Pct: number; Subscribed?: number; PerDay?: number | null; DaysLeft?: number | null;
  New?: boolean; Window: string; Points?: [number, number][]; Tone?: string; Note?: string; Href?: string;
};
export type ObjCol = { Key: string; Label: string; Unit?: string; Title?: string; Agg?: "sum" | "max" | "none" };
export type ObjCell = { Text?: string; Num?: number | null; Href?: string; Tone?: string; Hint?: string };
export type ObjRow = { Cells: ObjCell[]; Tone?: string;
  /** Rows nested under this one (a NetApp FC port's LIFs), drawn indented below it. */
  Sub?: ObjRow[] };
export type ObjTable = { Key: string; Title: string; Note?: string; Cols: ObjCol[]; Rows: ObjRow[] | null; Total: number; Open: boolean; More?: string; Tab?: string; Totals?: ObjCell[] };
/** A line per member (LUN, volume, device, port, VM) of one metric (internal/api/obj_members.go). */
export type ObjSeriesLine = { Name: string; Href?: string; Points: [number, number][]; Now: number; Avg: number; Peak: number };
export type ObjSeriesSet = { Key: string; Title: string; Unit: string; Tab?: string; Note?: string; Lines: ObjSeriesLine[] | null; Others?: number };
export type ObjPageResp = {
  Kind: string; KindLabel: string; Concept?: string; ConceptOf?: string; Name: string; Sub?: string; Up?: ObjLink[]; Verdict: ObjVerdict;
  Facts?: ObjFact[]; Metrics?: ObjMetric[]; Problems?: ObjLine[]; Tables?: ObjTable[]; Actions?: ObjLink[]; Notes?: string[]; Series?: ObjSeriesSet[];
  /** The range read ("6h0m0s"), or "fixed": the page reads fixed windows whatever the range (no range picker). */
  Range: string;
  Capacity?: ObjCapacity;
  /** Its numbers come from a source past its stale limit (its array's Unisphere, its PowerFlex gateway). */
  Stale?: { Type: string; Source: string; Object: string; AgeSeconds?: number | null; Note: string; Reason?: string };
};

/** The UI address of an object page: /o/<kind>?k=v... (empty values left out). */
export function objLink(kind: string, params: Record<string, string | undefined | null>): string {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) if (v) p.set(k, v);
  return `/o/${kind}?${p.toString()}`;
}

/** A NetApp FC LIF page, by WWPN (every path, port and login row has it) or by cluster, SVM and name. */
export const naLIFHref = (wwpn: string) => objLink("netapp-lif", { wwpn });
export const naLIFByName = (cluster: string, svm: string, lif: string) => objLink("netapp-lif", { cluster, svm, lif });
/** A NetApp initiator group page. */
export const naIgroupHref = (cluster: string, svm: string, igroup: string) => objLink("netapp-igroup", { cluster, svm, igroup });
/** PowerMax initiator group and masking view pages. */
export const pmaxIGHref = (array: string, ig: string) => objLink("pmax-ig", { array, ig });
export const pmaxMViewHref = (array: string, name: string) => objLink("pmax-mview", { array, name });
/** An array port's page from a zone member: NetApp "svm/lif" opens the LIF, a PowerMax "FA-1D:4" its port page. */
export function arrayPortHref(array: string, port: string, platform?: string): string {
  if (platform === "ontap") {
    const i = port.indexOf("/");
    return i > 0 ? naLIFByName(array, port.slice(0, i), port.slice(i + 1)) : objLink("netapp-lif", { cluster: array, lif: port });
  }
  return objLink("pmax-port", { array, port });
}
