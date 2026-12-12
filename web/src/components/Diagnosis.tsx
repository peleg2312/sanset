import { diagnosisQ } from "../queries";
import { NOW_WINDOW } from "../panelwin";
import { ErrText } from "./ErrText";
import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { ErrLine } from "./Status";
import { iopsShort, num, ratio, type DiagCheck, type DiagHop } from "../api";
import type { Diagnosis as DiagnosisData, Hypothesis, TimeSlice } from "../data/perf";
import { SeenBefore } from "./Memory";
import { Plain } from "./Term";
import { stepFolds } from "../coldstart";

// One word per step, and the mark in front of it.
const stepTag: Record<DiagHop["Status"], { cls: string; text: string; mark: string }> = {
  cause: { cls: "crit", text: "Cause", mark: "✕" },
  suspect: { cls: "warn", text: "Off normal", mark: "!" },
  confirms: { cls: "info", text: "Agrees", mark: "✓" },
  ok: { cls: "ok", text: "Fine", mark: "✓" },
  nodata: { cls: "nd", text: "No data", mark: "–" },
};

function fmt(v: number | null | undefined, unit: DiagCheck["Unit"]): string {
  if (v == null) return "–";
  switch (unit) {
    case "ms": return `${v < 10 ? v.toFixed(1) : v.toFixed(0)} ms`;
    case "%": return `${v < 10 ? v.toFixed(1) : v.toFixed(0)}%`;
    case "iops": return iopsShort(v);
    case "x": return ratio(v);
    case "MB/s": case "GB": case "KB": return `${num(Math.round(v))} ${unit}`;
    case "per s": return `${v < 10 ? v.toFixed(1) : num(Math.round(v))}/s`;
  }
  return num(Math.round(v));
}

function limit(c: DiagCheck): string {
  if (c.Unit === "count" && c.Bad === 1) return "any is bad";
  if (c.Bad > 0 && c.Warn > 0 && c.Warn !== c.Bad) return `limit ${fmt(c.Warn, c.Unit)} / ${fmt(c.Bad, c.Unit)}`;
  if (c.Bad > 0) return `limit ${fmt(c.Bad, c.Unit)}`;
  return "";
}

export function useDiagnosis(vc: string, name: string) {
  // Array numbers not in yet (first minutes after a start): ask again soon, the server keeps such an answer only briefly.
  return useQuery({ ...diagnosisQ(vc, name), refetchInterval: (q) => (q.state.data?.ArrayUnread ? 20_000 : 60_000) });
}

/** The VM's latency split into host, fabric and array parts; the part the verdict names is marked. */
// How sure the verdict is, in plain words (diagnose_rank.go rankConfidence).
const sureWord = { high: "Sure", medium: "Likely", low: "Possible" } as const;
const sureText = {
  high: "the numbers past their limits carry most of the latency, and nothing else competes",
  medium: "the numbers point here, but its share, its timing or a warning-level reading leaves room",
  low: "a broad finding or a rival of the same size: read the rest before acting",
} as const;

function shareText(h: Hypothesis) {
  return h.ShareMs > 0 ? `${h.ShareMs < 10 ? h.ShareMs.toFixed(1) : Math.round(h.ShareMs)} ms (${Math.round(h.SharePct)}%)` : "share not measured";
}

// Rigor: confidence, other causes at once, side effects, ruled out, missing.
function Rigor({ v }: { v: DiagnosisData["Verdict"] }) {
  const hs = v.Hypotheses ?? [];
  const also = hs.filter((h) => h.Role === "contributor");
  const side = hs.filter((h) => h.Role === "side-effect");
  const out = v.RuledOut ?? [];
  const miss = v.Missing ?? [];
  const title = (c: string) => hs.find((h) => h.Case === c)?.Title ?? c;
  const item = (h: Hypothesis, of: boolean) => (
    <li key={h.Case}>
      <Plain text={h.Title} />
      <span className="rg-meta">
        {of && h.Of ? <> · follows from: <Plain text={title(h.Of)} /></> : <> · {shareText(h)}</>}
        {h.Timing && h.Timing !== "no timing data" && <> · {h.Timing}</>}
      </span>
    </li>
  );
  if (!v.Confidence && hs.length === 0 && out.length === 0 && miss.length === 0) return null;
  return (
    <div className="rigor">
      {v.Confidence && (
        <p className={`rg-sure ${v.Confidence}`}>
          <b>{sureWord[v.Confidence]}</b>: {sureText[v.Confidence]}.
          {hs[0]?.Why && <> <Plain text={hs[0].Why} /></>}
        </p>
      )}
      {also.length > 0 && (
        <div className="rg-list">
          <b>Also contributing</b>
          <ul>{also.map((h) => item(h, false))}</ul>
        </div>
      )}
      {side.length > 0 && (
        <div className="rg-list rg-side">
          <b>Side effects (not the cause)</b>
          <ul>{side.map((h) => item(h, true))}</ul>
        </div>
      )}
      {out.length > 0 && (
        <details className="evid">
          <summary>Ruled out ({out.length})</summary>
          <ul>{out.map((e) => <li key={e}><Plain text={e} /></li>)}</ul>
        </details>
      )}
      {miss.length > 0 && (
        <details className="evid">
          <summary>Missing to be sure ({miss.length})</summary>
          <ul>{miss.map((e) => <li key={e}><Plain text={e} /></li>)}</ul>
        </details>
      )}
    </div>
  );
}

export function TimeBudget({ slices }: { slices: TimeSlice[] }) {
  const parts = slices.filter((s) => s.Ms > 0);
  const total = parts.reduce((a, s) => a + s.Ms, 0);
  if (parts.length < 2 || total <= 0) return null;
  const ms = (v: number) => `${v < 10 ? v.toFixed(1) : v.toFixed(0)} ms`;
  return (
    <figure className="tbud" aria-label={`Where the VM's ${ms(total)} go`}>
      <div className="tbar" role="img" aria-label={parts.map((s) => `${s.Part} ${ms(s.Ms)}`).join(", ")}>
        {parts.map((s, i) => (
          <span key={i} className={`tseg w-${s.Where}${s.Cause ? " cause" : ""}`} style={{ flexGrow: s.Ms }} title={`${s.Part}: ${ms(s.Ms)} (${s.Source})`} />
        ))}
      </div>
      <figcaption>
        {parts.map((s, i) => (
          <span key={i} className={`tleg${s.Cause ? " cause" : ""}`} title={s.Source}>
            <i className={`tdot w-${s.Where}`} aria-hidden="true" />{s.Part} <b>{ms(s.Ms)}</b> <span className="pct">{Math.round((100 * s.Ms) / total)}%</span>
          </span>
        ))}
      </figcaption>
    </figure>
  );
}

/** Short name of where the cause is, for the page's status pill. */
export function causeLabel(layer: string): string {
  if (layer.startsWith("pf-")) return "PowerFlex";
  if (layer.startsWith("na-")) return "NetApp";
  return ({
    fi: "UCS fabric interconnect",
    vm: "in the host or guest", "host-port": "fabric, host side", "array-port": "fabric, array side", flows: "between host and array",
    fe: "array front end", group: "storage group", pool: "array back end",
  } as Record<string, string>)[layer] ?? "see why below";
}

/** "N other steps fine": the step names deduped, lowercased, and same-prefix steps merged ("switch ports (host and array side)"). */
export function fineSummary(layers: string[]): string {
  const low = (s: string) => (/^[A-Z][a-z]*$/.test(s.split(" ")[0]) ? s[0].toLowerCase() + s.slice(1) : s); // "Switch" -> "switch", not "PowerMax" or "VM"
  const by = new Map<string, string[]>();
  for (const l of layers) {
    const i = l.indexOf(", ");
    const [head, tail] = i > 0 ? [l.slice(0, i), l.slice(i + 2)] : [l, ""];
    const k = low(head);
    const t = by.get(k) ?? [];
    if (tail && !t.includes(tail)) t.push(tail);
    by.set(k, t);
  }
  return [...by.entries()].map(([head, tails]) => {
    if (tails.length === 0) return head;
    if (tails.length === 1) return `${head}, ${tails[0]}`;
    // Factor a shared last word: "host side", "array side" -> "host and array side".
    const last = tails[0].split(" ").pop()!;
    const same = tails.every((t) => t.split(" ").length > 1 && t.endsWith(` ${last}`));
    const parts = same ? tails.map((t) => t.slice(0, -last.length - 1)) : tails;
    const joined = parts.length > 2 ? `${parts.slice(0, -1).join(", ")} and ${parts[parts.length - 1]}` : parts.join(" and ");
    return `${head} (${joined}${same ? ` ${last}` : ""})`;
  }).join(", ");
}

/** "QoS limit (throttle) (71%)" reads "QoS limit (throttle, 71%)": one bracket, not two in a row. */
const oneParen = (s: string) => s.replace(/\(([^()]*)\) \(([^()]*)\)/g, "($1, $2)");

/** "13 of the 13 other VMs" reads "All 13 other VMs". */
const why = (s: string) => oneParen(s.replace(/^(\d+) of the \1 /, "All $1 "));

/** A path problem the page found that the diagnosis (which is about latency) does not lead with. */
export type PathRisk = { title: string; text: string; link?: { to: string; label: string } };

/** "Why is it slow": a short verdict, the steps that matter one line each, and every fine step folded into one line. */
export function Diagnosis({ vc, name, risk }: { vc: string; name: string; risk?: PathRisk }) {
  const q = useDiagnosis(vc, name);
  const [open, setOpen] = useState<Record<string, boolean>>({});
  const [showFine, setShowFine] = useState(false);
  const [showUnread, setShowUnread] = useState(false);
  const [showOld, setShowOld] = useState(false);
  if (q.isPending) {
    return (
      <section className="pn diag" aria-labelledby="diag-h" aria-busy="true">
        <div className="ph"><h2 id="diag-h">Why is it slow</h2><span className="note">checking every step…</span></div>
        <div className="pb diag-sk" role="status" aria-label="Checking every step of the path">
          <div className="skel" style={{ height: 58, borderRadius: 10 }} />
          {[0, 1, 2, 3, 4].map((i) => <div key={i} className="skel" style={{ height: 18, width: `${70 - i * 8}%` }} />)}
        </div>
      </section>
    );
  }
  if (q.isError) return <section className="pn diag"><div className="ph"><h2>Why is it slow</h2></div><ErrLine onRetry={() => void q.refetch()}>Diagnosis not available: {(q.error as Error).message}</ErrLine></section>;
  const d = q.data;
  const v = d.Verdict;
  const next = v.Next ?? [];
  // One message, one tone: a VM that is not slow but has a path risk gets an amber box, not a green one.
  const atRisk = !!risk || d.PathsDown > 0;
  // Not slow, but its array has no numbers yet, or old ones (its Unisphere not answering): not green.
  const stale = d.Stale ?? [];
  const vcls = v.State === "cause" ? "crit" : atRisk ? "warn" : v.State === "clean" && !d.ArrayUnread && !stale.length ? "ok" : "info";
  // Steps with no numbers (no Aria, no switch, array not polled yet) are never "fine" or "fast": their own line.
  const folds = stepFolds(d.Hops, atRisk);
  const { fine, unread, old } = folds;
  const notable = d.Hops.filter((h) => !fine.includes(h) && !unread.includes(h) && !old.includes(h));
  // "Not slow now": the write and read numbers are already in the tiles above, so keep only what they do not say (a 24 h peak).
  const clean = v.State === "clean";
  const detail = clean && stale.length ? "" : clean
    ? v.Detail.replace(/^Write .*?\((?:normally [^)]*|normal not known yet)\), read .*?\((?:normally [^)]*|normal not known yet)\)\.\s*/, "").trim() || (d.ArrayUnread ? d.ArrayWhy || "Its array's latency is not measured yet: the first array pull lands within minutes of a start." : !risk && !atRisk && notable.length === 0 && unread.length === 0 ? (d.VM.WriteNormal == null ? "Nothing is slow. Its normal is not known yet: under 3 days of history." : "Every step is within its 4-week normal.") : "")
    : oneParen(v.Detail);
  const row = (h: DiagHop) => {
    const t = h.Stale && (h.Status === "ok" || h.Status === "confirms") ? { cls: "nd", text: "Old numbers", mark: "?" } : stepTag[h.Status];
    const isOpen = open[h.Key] ?? false;
    const items = h.Items ?? [];
    const toggle = () => setOpen({ ...open, [h.Key]: !isOpen });
    const cells = (
      <>
        <span className="smk" aria-hidden="true">{t.mark}</span>
        <span className="slay"><Plain text={h.Layer} /></span>
        <span className="swhy" title={h.Stale ? `${h.Stale}. ${why(h.Why)}` : why(h.Why)}>{h.Stale ? <><b>Old numbers:</b> {h.Stale}. {why(h.Why)}</> : why(h.Why)}</span>
      </>
    );
    return (
      <li key={h.Key} className={`step ${t.cls}${isOpen ? " open" : ""}`}>
        {items.length > 0 ? (
          <button type="button" className="srow fold" aria-expanded={isOpen} aria-controls={`ev-${h.Key}`} onClick={toggle}>
            {cells}
            <span className="chev" aria-hidden="true" />
          </button>
        ) : <div className="srow">{cells}<span /></div>}
        {items.length > 0 && (
          <div className={`vmp-x${isOpen ? " open" : ""}`} inert={!isOpen}>
            <div><Numbers id={`ev-${h.Key}`} hop={h} /></div>
          </div>
        )}
      </li>
    );
  };
  return (
    <section className="pn diag" aria-labelledby="diag-h" id="why">
      <div className="ph">
        <h2 id="diag-h">{d.VM.Slow ? "Why is it slow" : "Is anything off on the path"}</h2>
        <span className="note" title="The diagnosis reads the last 15 minutes: it does not follow the chart's range">{NOW_WINDOW}{d.VM.SlowRead ? ", slow on reads" : ""}</span>
      </div>
      <div className="pb">
        <div className={`verdict ${vcls}`}>
          {/* Not slow but at risk: the risk is the headline, "not slow" a short lead-in. */}
          <h3>{risk && clean ? risk.title : clean && stale.length ? "? Not known now: its storage numbers are old" : <Plain text={v.Title} />}</h3>
          {clean && stale.length > 0 && <p className="pd">{stale.join("; ")}. The steps fed by it are not ticked until it answers.</p>}
          {detail && !(risk && clean) && <p><Plain text={detail} /></p>}
          {risk ? (
            <p className="pd">
              {clean ? "Not slow now. " : ""}{risk.text}
              {risk.link && <> <Link to={risk.link.to}>{risk.link.label}</Link></>}
            </p>
          ) : d.PathsDown > 0 && <p className="pd">{d.PathsDown} of its HBA paths carry no I/O: no redundancy until they are fixed.</p>}
          {detail && risk && clean && <p>{detail}</p>}
          {v.State === "cause" && <TimeBudget slices={v.Budget ?? []} />}
          {/* Short by default (Dec 12, Gilad: the cause block was too long): the bar and the first check show;
              where the time goes, the numbers and how sure SANset is open on a click. */}
          {v.State === "cause" && (
            <details className="evid">
              <summary>Details: where the time goes, the numbers, how sure</summary>
              {v.WhereText && <p className="where"><b>Where the time goes:</b> {v.WhereText}.</p>}
              {d.Layers?.Text && <p className="where"><b>{d.Layers.Text}.</b></p>}
              {(v.Evidence ?? []).length > 0 && <ul>{(v.Evidence ?? []).map((e) => <li key={e}><Plain text={e} /></li>)}</ul>}
              <Rigor v={v} />
            </details>
          )}
          {/* The first step inline: it is what a non-expert most needs; the rest fold. */}
          {next.length > 0 && <p className="next1"><b>Check first:</b> <Plain text={next[0]} /></p>}
          {next.length > 1 && (
            <details className="next">
              <summary>{next.length - 1} more thing{next.length > 2 ? "s" : ""} to check</summary>
              <ol start={2}>{next.slice(1).map((n) => <li key={n}><Plain text={n} /></li>)}</ol>
            </details>
          )}
        </div>
        {v.State === "cause" && <SeenBefore vm={`${vc}/${name}`} dcase={v.Case} compact />}

        <ul className="steps" aria-label="Every step from the VM to the storage">
          {notable.map(row)}
          {fine.length > 0 && (
            <li className="step ok">
              <button type="button" className="srow fold" aria-expanded={showFine} onClick={() => setShowFine(!showFine)}>
                <span className="smk" aria-hidden="true">✓</span>
                <span className="slay">{folds.fineLabel}</span>
                <span className="swhy">{fineSummary(fine.map((h) => h.Layer))}</span>
                <span className="chev" aria-hidden="true" />
              </button>
            </li>
          )}
          {fine.length > 0 && (
            <li className={`vmp-x${showFine ? " open" : ""}`} inert={!showFine}>
              <div><ul className="steps">{fine.map(row)}</ul></div>
            </li>
          )}
          {old.length > 0 && (
            <li className="step nd">
              <button type="button" className="srow fold" aria-expanded={showOld} onClick={() => setShowOld(!showOld)}>
                <span className="smk" aria-hidden="true">?</span>
                <span className="slay">{folds.oldLabel}</span>
                <span className="swhy">{fineSummary(old.map((h) => h.Layer))}</span>
                <span className="chev" aria-hidden="true" />
              </button>
            </li>
          )}
          {old.length > 0 && (
            <li className={`vmp-x${showOld ? " open" : ""}`} inert={!showOld}>
              <div><ul className="steps">{old.map(row)}</ul></div>
            </li>
          )}
          {unread.length > 0 && (
            <li className="step nd">
              <button type="button" className="srow fold" aria-expanded={showUnread} onClick={() => setShowUnread(!showUnread)}>
                <span className="smk" aria-hidden="true">–</span>
                <span className="slay">{folds.unreadLabel}</span>
                <span className="swhy">{fineSummary(unread.map((h) => h.Layer))}</span>
                <span className="chev" aria-hidden="true" />
              </button>
            </li>
          )}
          {unread.length > 0 && (
            <li className={`vmp-x${showUnread ? " open" : ""}`} inert={!showUnread}>
              <div><ul className="steps">{unread.map(row)}</ul></div>
            </li>
          )}
        </ul>

        {(d.NotCollected ?? []).length > 0 && (
          <details className="nc">
            <summary>What SANset cannot see here</summary>
            <ul>{(d.NotCollected ?? []).map((n) => <li key={n}>{n}</li>)}</ul>
          </details>
        )}
        {(d.Errors ?? []).length > 0 && <p className="note">Some numbers could not be read: <ErrText list={d.Errors} /></p>}
      </div>
    </section>
  );
}

/** The numbers behind one step: one row per port, group, volume or LUN. */
export function Numbers({ id, hop }: { id: string; hop: DiagHop }) {
  const items = hop.Items ?? [];
  // Items of one step mostly share their checks; a NetApp node lists one per aggregate.
  const labels = [...new Set(items.flatMap((it) => it.Checks.map((c) => c.Label)))];
  const first = (l: string) => items.flatMap((it) => it.Checks).find((c) => c.Label === l)!;
  return (
    <div id={id} className="ev">
      <table>
        <thead>
          <tr>
            <th scope="col" />
            {labels.map((l) => <th key={l} scope="col"><Plain text={l} /><small>{limit(first(l))}</small></th>)}
          </tr>
        </thead>
        <tbody>
          {items.map((it) => (
            <tr key={it.Name + it.Sub}>
              <th scope="row">
                {it.Link ? <Link to={it.Link}>{it.Name}</Link> : it.Name}
                <small>{it.Fabric ? `Fabric ${it.Fabric}, ` : ""}{it.Sub}</small>
              </th>
              {labels.map((l) => {
                const c = it.Checks.find((x) => x.Label === l);
                if (!c) return <td key={l} />;
                return (
                  <td key={l} className={`ck ${c.State}`} title={c.Note || undefined}>
                    <b>{c.Unit === "text" ? c.Note : fmt(c.Now, c.Unit)}</b>
                    {c.Normal != null && <small>normal {fmt(c.Normal, c.Unit)}</small>}
                    {c.Peak != null && <small>24 h peak {fmt(c.Peak, c.Unit)}</small>}
                    {c.Note && c.Unit !== "text" && (c.State === "bad" || c.State === "warn") && <small className="cn">{c.Note}</small>}
                  </td>
                );
              })}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
