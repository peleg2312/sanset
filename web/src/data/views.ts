import { api, enc, postJSON } from "./client";

// Team views (docs/views.md): a list page with its filters, saved for the whole team.

export type TeamView = { ID: string; Name: string; Path: string; Query: string; By: string; Saved: string; Open: string; CanDelete: boolean };
export type TeamViews = { Views: TeamView[]; Total?: number; Max?: number; Where?: string; Off?: string };

export const fetchViews = (signal?: AbortSignal) => api<TeamViews>("/api/views", signal);
export const saveView = (v: { Name: string; Path: string; Query: string }) => postJSON<{ View: TeamView }>("/api/views", v);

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
