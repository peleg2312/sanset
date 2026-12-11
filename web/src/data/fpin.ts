// FPIN notices the PowerMax arrays logged (Unisphere 10.5 REST, docs/powermax-105.md).
import { api, enc } from "./client";
import type { FPINRow } from "../fpincell";
export { fpinCell, fpinTypeText, type FPINRow } from "../fpincell";

export type FPINResp = { Since: string; Read: number; Help?: string; Error?: string; Totals: Record<string, number>; Rows: FPINRow[]; RowsN: number };

/** FPIN notices about one host's HBAs (24 h). */
export const hostFPINQ = (vc: string, host: string) => ({
  queryKey: ["fpin", vc, host],
  queryFn: ({ signal }: { signal: AbortSignal }) => api<FPINResp>(`/api/fpin?vc=${enc(vc)}&host=${enc(host)}`, signal),
  staleTime: 60_000,
  retry: false,
});
