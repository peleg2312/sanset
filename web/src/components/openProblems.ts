// Open problems: ONE count for the header pill, Home's verdict, "Needs you now" and the brief's "open now".
// Home builds its rows from these parts; the header (Layout) shows their total. Same query keys as Home,
// so both read one cache and never disagree.
import { useQuery } from "@tanstack/react-query";
import { api, type Cause, type Estate, type ExpiryItem, type Expiries, type IncidentRow, type IncidentsResp, type Present, type Problem, type Problems, type SourceStatus, type Sources, type Summary } from "../api";
import { has, storage } from "./present";
import { ownIncidents } from "../openincidents";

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
  /** Open incidents that hold no root cause (one that does is that cause's row: openincidents.ts). */
  incidents: IncidentRow[];
  total: number;
};

export type OpenInputs = { e?: Estate; iss: Record<string, number>; src?: Sources; crit?: Problems; exp?: Expiries; incs?: IncidentsResp };

export function openParts({ e, iss, src, crit, exp, incs }: OpenInputs): OpenParts {
  const all = e?.Causes ?? [];
  const store = all.filter((c) => c.Kind !== "host");
  const muted = store.filter((c) => c.Triage?.Snoozed || c.Triage?.Maint);
  const causes = store.filter((c) => !(c.Triage?.Snoozed || c.Triage?.Maint));
  const unlisted = Math.max(0, (e?.StorageCauses ?? 0) - store.length);
  const hostSide = all.filter((c) => c.Kind === "host");
  const issues = issueProblems.filter((k) => iss[k]);
  const sources = (src?.Sources ?? []).filter((x) => x.Status === "late" || x.Status === "failing" || x.Status === "partial");
  const expiries = (exp?.Items ?? []).filter((x) => x.Level === "crit" || x.Level === "warn");
  const critP = crit?.Problems ?? [];
  const incidents = ownIncidents(incs?.Incidents ?? [], !!e);
  const hostRow = hostSide.length > 0 || (e?.HostSideHosts ?? 0) > 0 ? 1 : 0;
  const total = causes.length + unlisted + hostRow + issues.length + sources.length + expiries.length + critP.length + incidents.length;
  return { causes, muted, unlisted, hostSide, issues, sources, expiries, crit: critP, incidents, total };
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
  const parts = openParts({ e: est.data, iss: sum.data?.Summary?.Issues ?? {}, src: src.data, crit: crit.data, exp: exp.data, incs });
  return { sum, est, src, crit, exp, inc, incs, parts };
}

/** Incidents join the open problems only when the incident engine is on and the site has a source they read. */
export function incidentsFor(d: IncidentsResp | undefined, present: Present | undefined): IncidentsResp | undefined {
  return d?.Configured && has(present, ["VMware", ...storage, "MDS"]) ? d : undefined;
}
