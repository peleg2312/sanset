// Open problems: ONE count for the header pill, Home's verdict and "Needs you now". Which rows there are is
// decided in Go (/api/counts, internal/api/counts.go buildOpenProblems, docs/counts.md); Home draws each row
// with the detail these answers give, and the header shows the same total. Same query keys as Home.
import { useQuery } from "@tanstack/react-query";
import { api, type CountsResp, type OpenProblems, type Cause, type Estate, type ExpiryItem, type Expiries, type IncidentRow, type IncidentsResp, type Present, type Problem, type Problems, type SourceStatus, type Sources, type Summary } from "../api";
import { has, storage } from "./present";

// Topology issues that are open problems (one row per kind); the rest are inventory risks.
export const issueProblems = ["hba_not_logged_in", "single_fabric", "hba_not_zoned"] as const;

export type OpenParts = {
  /** Root causes on storage or fabric (not host side), not snoozed or in maintenance. */
  causes: Cause[];
  /** Snoozed or in a maintenance window: listed apart, not counted. */
  muted: Cause[];
  /** Storage causes the estate counted but did not send (it sends the biggest 300). */
  unlisted: number;
  /** Host-side causes: one row for all of them. */
  hostSide: Cause[];
  issues: string[];
  sources: SourceStatus[];
  expiries: ExpiryItem[];
  crit: Problem[];
  /** Open incidents that hold no root cause (one that does is that cause's row: counts.go ownIncident). */
  incidents: IncidentRow[];
  /** The server's rows (rows Home has no detail for are drawn from these). */
  open?: OpenProblems;
  total: number;
};

export type OpenInputs = { e?: Estate; iss: Record<string, number>; src?: Sources; crit?: Problems; exp?: Expiries; incs?: IncidentsResp; open?: OpenProblems };

/** Home's row key of a topology issue kind (the same keys as the server's rows). */
export const issueKey: Record<string, string> = { hba_not_logged_in: "hba-login", single_fabric: "single", hba_not_zoned: "hba-zone" };

export function openParts({ e, iss, src, crit, exp, incs, open }: OpenInputs): OpenParts {
  // The server's rows decide: no answer yet, no rows (never a client-side count of its own).
  const keys = new Set((open?.Rows ?? []).map((r) => r.Key));
  const on = (k: string) => keys.has(k);
  const all = e?.Causes ?? [];
  const store = all.filter((c) => c.Kind !== "host");
  // Snoozed or in a maintenance window: listed apart (the server counts them in Open.Muted, not in the total).
  const muted = store.filter((c) => c.Triage?.Snoozed || c.Triage?.Maint);
  const unlisted = Math.max(0, (e?.StorageCauses ?? 0) - store.length);
  const hostSide = all.filter((c) => c.Kind === "host");
  return {
    causes: store.filter((c) => on(c.Key)), muted, unlisted: on("unlisted") ? unlisted : 0, hostSide: on("host-side") ? hostSide : [],
    issues: issueProblems.filter((k) => iss[k] && on(issueKey[k])), sources: (src?.Sources ?? []).filter((x) => on(`src-${x.Name}`)),
    expiries: (exp?.Items ?? []).filter((x) => on(`exp-${x.Kind}-${x.Name}`)), crit: (crit?.Problems ?? []).filter((x) => on(`crit-${x.Rule}-${x.Title}`)),
    incidents: (incs?.Incidents ?? []).filter((r) => on(`inc-${r.ID}`)), open, total: open?.Total ?? 0,
  };
}

/** The queries behind the count (the same keys Home uses). Incidents count only where the site has what they read. */
export function useOpenProblems(present: Present | undefined) {
  const sum = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal), refetchInterval: 60_000 });
  const est = useQuery({ queryKey: ["estate"], queryFn: ({ signal }) => api<Estate>("/api/estate", signal), refetchInterval: 60_000, retry: false });
  const src = useQuery({ queryKey: ["sources"], queryFn: ({ signal }) => api<Sources>("/api/sources", signal), refetchInterval: 60_000, retry: false });
  const crit = useQuery({ queryKey: ["problems"], queryFn: ({ signal }) => api<Problems>("/api/problems", signal), refetchInterval: 60_000, retry: false });
  const exp = useQuery({ queryKey: ["expiries"], queryFn: ({ signal }) => api<Expiries>("/api/expiries", signal), retry: false, refetchInterval: 600_000 });
  // Open first, then newest: 20 left out the older open ones (a zone incident of 68 signals on a bad day).
  const inc = useQuery({ queryKey: ["incidents", "home"], queryFn: ({ signal }) => api<IncidentsResp>("/api/incidents?since=24h&limit=100", signal), retry: false, refetchInterval: 60_000 });
  const incs = incidentsFor(inc.data, present);
  const counts = useCounts();
  const parts = openParts({ e: est.data, iss: sum.data?.Summary?.Issues ?? {}, src: src.data, crit: crit.data, exp: exp.data, incs, open: counts.data?.Open });
  return { sum, est, src, crit, exp, inc, incs, parts, counts };
}

/** Every headline count (one definition each, internal/api/counts.go). */
export function useCounts() {
  return useQuery({ queryKey: ["counts"], queryFn: ({ signal }) => api<CountsResp>("/api/counts", signal), refetchInterval: 60_000, retry: false });
}

/** Incidents join the open problems only when the incident engine is on and the site has a source they read. */
export function incidentsFor(d: IncidentsResp | undefined, present: Present | undefined): IncidentsResp | undefined {
  return d?.Configured && has(present, ["VMware", ...storage, "MDS"]) ? d : undefined;
}
