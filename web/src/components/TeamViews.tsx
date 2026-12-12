import { useEffect, useRef, useState, type FormEvent } from "react";
import { Link, useLocation } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { deleteView, fetchViews, saveView, watchView } from "../api";
import { seenText } from "./AIDuty";
import { viewQuery } from "./teamviews";
import "./views.css";

/**
 * "Views" in the list filter bar: the team's saved views of this page (any signed-in user saves the
 * page with its filters, sort and columns from the URL; the owner or an admin deletes). Personal
 * "My lists" pins on Home stay as they are (docs/views.md).
 */
export function TeamViews() {
  const loc = useLocation();
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const box = useRef<HTMLDivElement>(null);
  const q = useQuery({ queryKey: ["views"], queryFn: ({ signal }) => fetchViews(signal), staleTime: 60_000, retry: false });
  const save = useMutation({
    mutationFn: () => saveView({ Name: name.trim(), Path: loc.pathname, Query: viewQuery(loc.search) }),
    onSuccess: () => { setName(""); qc.invalidateQueries({ queryKey: ["views"] }); },
  });
  const del = useMutation({ mutationFn: deleteView, onSuccess: () => qc.invalidateQueries({ queryKey: ["views"] }) });
  const watch = useMutation({ mutationFn: (x: { id: string; on: boolean }) => watchView(x.id, x.on),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["views"] }); void qc.invalidateQueries({ queryKey: ["ai-duty"] }); } });
  const watchable = ["/vms", "/luns", "/ocp", "/reclaim"].includes(loc.pathname);

  useEffect(() => {
    if (!open) return;
    const away = (e: MouseEvent) => { if (box.current && !box.current.contains(e.target as Node)) setOpen(false); };
    const esc = (e: KeyboardEvent) => { if (e.key === "Escape") setOpen(false); };
    document.addEventListener("mousedown", away);
    document.addEventListener("keydown", esc);
    return () => { document.removeEventListener("mousedown", away); document.removeEventListener("keydown", esc); };
  }, [open]);

  if (q.data?.Off || q.isError) return null;
  const here = (q.data?.Views ?? []).filter((v) => v.Path === loc.pathname);
  const cur = viewQuery(loc.search);
  const submit = (e: FormEvent) => { e.preventDefault(); if (name.trim()) save.mutate(); };
  return (
    <div className="tv" ref={box}>
      <button type="button" className="btn sm tv-btn" aria-expanded={open} aria-haspopup="dialog" onClick={() => setOpen(!open)}
        title="Saved views of this page, shared with the team">Team views{here.length ? ` · ${here.length}` : ""}</button>
      {open && (
        <div className="tv-pop" role="dialog" aria-label="Team views">
          <h3>Team views of this page</h3>
          {here.length ? (
            <ul>
              {here.map((v) => (
                <li key={v.ID}>
                  <Link to={v.Open} aria-current={v.Query === cur ? "true" : undefined} onClick={() => setOpen(false)} title={v.Open}>{v.Name}</Link>
                  <small>{v.By}{v.Watch && <span className="tv-watch" title={seenText(v.Seen)}> · watched{v.Seen ? ` · ${v.Seen.Count}` : ""}</span>}</small>
                  {watchable && v.CanDelete && <button type="button" className="linkish tv-watch" disabled={watch.isPending} aria-pressed={!!v.Watch}
                    title={v.Watch ? "Stop counting this list in the background" : "SANset counts this list every 15 minutes and shows on Home what joined or left"}
                    onClick={() => watch.mutate({ id: v.ID, on: !v.Watch })}>{v.Watch ? "unwatch" : "watch"}</button>}
                  {v.CanDelete && <button type="button" className="linkish" aria-label={`Delete ${v.Name}`} title="Delete for everyone"
                    disabled={del.isPending} onClick={() => confirm(`Delete the team view "${v.Name}" for everyone?`) && del.mutate(v.ID)}>×</button>}
                </li>
              ))}
            </ul>
          ) : <p className="note">None yet. Save this page with its filters for the team.</p>}
          <form onSubmit={submit}>
            <input className="inp" value={name} maxLength={80} placeholder="Name this view" aria-label="View name" onChange={(e) => setName(e.target.value)} />
            <button type="submit" className="btn xs primary" disabled={!name.trim() || save.isPending}>Save view</button>
          </form>
          {(save.error || del.error || watch.error) && <p className="note tv-err">{(save.error ?? del.error ?? watch.error)?.message}</p>}
          {save.isSuccess && !save.error && <p className="note">Saved. Everyone sees it here.</p>}
        </div>
      )}
    </div>
  );
}
