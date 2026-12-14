import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, enc, fmtTime, type PracticeNote } from "../api";
import { practice, practiceRefused, setPractice } from "../practice";
import { caseNo, clock, parLeft } from "../gdtext";

// Game days (docs/gamedays.md): the dark practice bar while this tab shows a simulated game, and the short note every user sees
// while someone practises on real test gear.
export function GameBanner() {
  const qc = useQueryClient();
  const [p, setP] = useState(practice);
  const [refused, setRefused] = useState(practiceRefused);
  const [, tick] = useState(0);
  useEffect(() => {
    const on = () => {
      const was = practiceRefused();
      setP(practice());
      setRefused((r) => {
        if (was && was !== r) void qc.resetQueries(); // refused just now: the pages read again, without the game
        return was;
      });
    };
    window.addEventListener("sanset:practice", on);
    return () => window.removeEventListener("sanset:practice", on);
  }, []);
  useEffect(() => {
    if (!p?.start) return;
    const t = setInterval(() => tick((n) => n + 1), 1000);
    return () => clearInterval(t);
  }, [p?.start]);
  const notes = useQuery({ queryKey: ["gameday-notes"], queryFn: ({ signal }) => api<{ practice: PracticeNote[] }>("/api/gameday/notes", signal), refetchInterval: 60_000, retry: false });
  const lab = notes.data?.practice ?? [];
  const no = p ? p.no || caseNo(p.title) : "";
  const secs = p?.start && !Number.isNaN(Date.parse(p.start)) ? Math.max(0, (Date.now() - Date.parse(p.start)) / 1000) : null;
  return (
    <>
      {p && (
        <div className="gd-bar" role="status">
          <b>Practice{no ? <> · case {no}</> : p.title && p.title !== "Case" ? <> · {p.title}</> : ""}</b>
          {refused ? <span className="gd-bar-refused">{refused}. This tab shows the normal SANset, not the game.</span>
            : <span className="gd-bar-note" title={`This tab shows a simulated problem on ${p.vm}. Only you see it; nothing is changed.`}>simulated, only you see it</span>}
          {secs !== null && !refused && <span className="gd-bar-time" title="Time since the game started, and the case's par">{clock(secs)} elapsed{p.par ? ` · ${parLeft(secs, p.par)}` : ""}</span>}
          <span className="gd-bar-acts"><Link className="btn xs" to={`/gameday?run=${enc(p.id)}`}>Back to the game</Link>
          <button type="button" className="btn xs" onClick={() => { setPractice(null); void qc.resetQueries(); }}>Leave</button></span>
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
