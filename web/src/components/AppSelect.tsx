import { useQuery } from "@tanstack/react-query";
import { api, num, type AppRow, type Apps } from "../api";

export const appsQ = { queryKey: ["apps"], queryFn: ({ signal }: { signal: AbortSignal }) => api<Apps>("/api/apps", signal), staleTime: 60_000 };

/** The app filter of the lists: All apps, each app (with a count), No app ("-"). */
export function AppSelect({ value, onChange, count }: { value: string; onChange: (v: string) => void; count: (a: AppRow) => number }) {
  const q = useQuery(appsQ);
  const apps = [...(q.data?.Apps ?? [])].sort((a, b) => a.App.localeCompare(b.App));
  if (!q.data?.Apps.length && !value) return null; // no rules or tags: nothing to filter on
  return (
    <select className="sel" aria-label="Application" value={value} onChange={(e) => onChange(e.target.value)}>
      <option value="">All apps</option>
      {apps.map((a) => <option key={a.App} value={a.App}>{a.App} ({num(count(a))})</option>)}
      {q.data && <option value="-">No app ({num(count(q.data.None))})</option>}
      {value && value !== "-" && !apps.some((a) => a.App.toLowerCase() === value.toLowerCase()) && <option value={value}>{value}</option>}
    </select>
  );
}
