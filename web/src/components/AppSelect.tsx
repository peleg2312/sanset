import { useEffect, useState } from "react";
import { useIsFetching, useQuery } from "@tanstack/react-query";
import { api, num, type AppRow, type Apps } from "../api";

export const appsQ = { queryKey: ["apps"], queryFn: ({ signal }: { signal: AbortSignal }) => api<Apps>("/api/apps", signal), staleTime: 60_000 };

/** The app filter of the lists: All apps, each app (with a count), No app ("-"). */
export function AppSelect({ value, onChange, count }: { value: string; onChange: (v: string) => void; count: (a: AppRow) => number }) {
  // The app list is built from the whole estate (slow when cold): ask for it only after the
  // page's own data is in, or at once when the user reaches for the picker or a filter is set.
  const [want, setWant] = useState(!!value);
  const busy = useIsFetching({ predicate: (x) => x.queryKey[0] !== "apps" }) > 0;
  useEffect(() => { if (!busy && !want) { const t = setTimeout(() => setWant(true), 300); return () => clearTimeout(t); } }, [busy, want]);
  const q = useQuery({ ...appsQ, enabled: want });
  const apps = [...(q.data?.Apps ?? [])].sort((a, b) => a.App.localeCompare(b.App));
  if (q.data && !q.data.Apps.length && !value) return null; // no rules or tags: nothing to filter on
  return (
    <select className="sel" aria-label="Application" value={value} onChange={(e) => onChange(e.target.value)} onPointerEnter={() => setWant(true)} onFocus={() => setWant(true)}>
      <option value="">All apps</option>
      {apps.map((a) => <option key={a.App} value={a.App}>{a.App} ({num(count(a))})</option>)}
      {q.data && <option value="-">No app ({num(count(q.data.None))})</option>}
      {value && value !== "-" && !apps.some((a) => a.App.toLowerCase() === value.toLowerCase()) && <option value={value}>{value}</option>}
    </select>
  );
}
