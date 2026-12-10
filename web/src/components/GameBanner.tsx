import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, enc, fmtTime, type PracticeNote } from "../api";
import { practice, setPractice } from "../practice";

// Game days (docs/gamedays.md): the red bar while this tab shows a simulated game, and the short note every user sees
// while someone practises on real test gear.
export function GameBanner() {
  const qc = useQueryClient();
  const [p, setP] = useState(practice);
  useEffect(() => {
    const on = () => setP(practice());
    window.addEventListener("sanset:practice", on);
    return () => window.removeEventListener("sanset:practice", on);
  }, []);
  const notes = useQuery({ queryKey: ["gameday-notes"], queryFn: ({ signal }) => api<{ practice: PracticeNote[] }>("/api/gameday/notes", signal), refetchInterval: 60_000, retry: false });
  const lab = notes.data?.practice ?? [];
  return (
    <>
      {p && (
        <div className="gd-bar" role="status">
          <b>Game day practice: {p.title}.</b> This tab shows a simulated problem on {p.vm}. Only you see it; nothing is changed.
          <Link className="btn xs" to={`/gameday?run=${enc(p.id)}`}>Back to the game</Link>
          <button type="button" className="btn xs" onClick={() => { setPractice(null); void qc.resetQueries(); }}>Leave the practice view</button>
        </div>
      )}
      {lab.length > 0 && (
        <p className="gd-labnote" role="status">
          Practice in progress on test gear: {lab.map((n) => `${n.objects.slice(0, 4).join(", ")} (${n.player}, since ${fmtTime(new Date(n.start))})`).join("; ")}. Problems on these objects are a drill.
        </p>
      )}
    </>
  );
}
