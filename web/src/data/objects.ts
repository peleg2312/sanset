// Object pages (GET /api/obj/{kind}, internal/api/obj.go): one shape for every kind.
export type ObjLink = { Kind: string; Name: string; Href?: string };
export type ObjLine = { Tone?: string; Text: string; Href?: string; LinkText?: string };
export type ObjVerdict = { Tone: string; Title: string; Lines?: ObjLine[] };
export type ObjFact = { Label: string; Value: string; Href?: string; Tone?: string; Title?: string };
export type ObjMetric = {
  Key: string; Label: string; Unit: string; Group: string;
  Now?: number | null; Avg?: number | null; Peak?: number | null; PeakAt?: number; Normal?: number | null;
  Limit?: number | null; LimitLabel?: string; Tone?: string; Note?: string; Points?: [number, number][]; Lower?: boolean;
};
export type ObjCol = { Key: string; Label: string; Unit?: string; Title?: string };
export type ObjCell = { Text?: string; Num?: number | null; Href?: string; Tone?: string; Hint?: string };
export type ObjRow = { Cells: ObjCell[]; Tone?: string };
export type ObjTable = { Key: string; Title: string; Note?: string; Cols: ObjCol[]; Rows: ObjRow[] | null; Total: number; Open: boolean; More?: string };
export type ObjPageResp = {
  Kind: string; KindLabel: string; Concept?: string; ConceptOf?: string; Name: string; Sub?: string; Up?: ObjLink[]; Verdict: ObjVerdict;
  Facts?: ObjFact[]; Metrics?: ObjMetric[]; Problems?: ObjLine[]; Tables?: ObjTable[]; Actions?: ObjLink[]; Notes?: string[]; Range: string;
};

/** The UI address of an object page: /o/<kind>?k=v... (empty values left out). */
export function objLink(kind: string, params: Record<string, string | undefined | null>): string {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) if (v) p.set(k, v);
  return `/o/${kind}?${p.toString()}`;
}
