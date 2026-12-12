import { api, enc, postJSON } from "./client";

// Team views (docs/views.md): a list page with its filters, saved for the whole team.

/** What the last background count of a watched view found (docs/ai-duty.md). */
export type WatchSeen = { At: string; Count: number; Prev?: number; Changed?: string; New?: string[]; Gone?: number; Err?: string };
export type TeamView = { ID: string; Name: string; Path: string; Query: string; By: string; Saved: string; Open: string; CanDelete: boolean; Watch?: boolean; Seen?: WatchSeen };
export type TeamViews = { Views: TeamView[]; Total?: number; Max?: number; Where?: string; Off?: string };

export const fetchViews = (signal?: AbortSignal) => api<TeamViews>("/api/views", signal);
export const saveView = (v: { Name: string; Path: string; Query: string; Watch?: boolean }) => postJSON<{ View: TeamView }>("/api/views", v);
export const watchView = (id: string, watch: boolean) => postJSON<{ Watch: boolean }>(`/api/views/${enc(id)}/watch`, { Watch: watch });

/** GET /api/ai/duty: AI on duty (internal/api/aiduty.go). */
export type AIDuty = {
  Model: string; BackgroundModel: string; On: boolean; BackgroundOn: boolean; Why: string;
  TokensToday: number; BgToday: number; TokensPerDay: number; BgPerDay: number;
  Investigate: string; PerHour: number; Hours: string; Denied: string[];
  Groups: { Key: string; Label: string; Tools: string[] }[];
  Recent: { ID: string; Title: string; State: string; Created: string; By: string; LeadingCause?: string; Incident?: string }[];
  Watches: TeamView[]; Replica: string;
};
export const fetchAIDuty = (signal?: AbortSignal) => api<AIDuty>("/api/ai/duty", signal);

export async function deleteView(id: string): Promise<void> {
  const r = await fetch(`/api/views/${enc(id)}`, { method: "DELETE", headers: { Accept: "application/json" } });
  if (!r.ok) {
    let msg = `HTTP ${r.status}`;
    try {
      msg = (await r.json()).Error ?? msg;
    } catch {
      /* not JSON */
    }
    throw new Error(msg);
  }
}
