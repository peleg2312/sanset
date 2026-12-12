import { useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, arrayLabel, hitLink, platformName, platformOf, qs, serialsShort, type Hit } from "../api";

const kindLabel: Record<string, string> = {
  vm: "VM", host: "Host", datastore: "Datastore", lun: "LUN", vcenter: "vCenter", cluster: "ESXi cluster", ocp: "OpenShift cluster", pvc: "OpenShift PVC", nqn: "NVMe subsystem",
  device: "PowerMax LUN", sg: "Storage group", array: "Array", switch: "Switch", port: "Switch port", feport: "Array port", target: "Target WWPN",
  pfvol: "PowerFlex volume", pfpool: "PowerFlex pool", sds: "PowerFlex SDS", svm: "NetApp SVM", ontap_volume: "NetApp volume", ontap_lun: "NetApp LUN", lif: "NetApp FC LIF", aggr: "NetApp aggregate", netapp_node: "NetApp node",
  igroup: "NetApp initiator group", pmax_ig: "PowerMax initiator group", mview: "PowerMax masking view",
  srp: "PowerMax SRP", director: "PowerMax director", pmax_pg: "PowerMax port group", pfpd: "Protection domain", sdc: "PowerFlex SDC", zone: "Zone",
  vast_view: "VAST view", vast_volume: "VAST block volume",
};

/** A group heading: the kind in the plural ("PowerMax LUNs", "Switch ports"). */
const kindPlural = (k: string) => { const l = kindLabel[k] ?? k; return /s$/i.test(l) ? l : `${l}s`; };

/** Hits grouped by kind, kinds in the order of their best hit, the API's rank kept inside each group:
 *  the first hit stays the first, so Enter still opens the best match. */
function groupByKind(hits: Hit[]): Hit[] {
  const order = new Map<string, number>();
  for (const h of hits) if (!order.has(h.Kind)) order.set(h.Kind, order.size);
  return hits.map((h, i) => ({ h, i })).sort((a, b) => order.get(a.h.Kind)! - order.get(b.h.Kind)! || a.i - b.i).map((x) => x.h);
}

/** Hits that open the same page, kept once (the first, which the API ranks as the owner). */
function dedupeByLink(hits: Hit[]): Hit[] {
  const seen = new Set<string>();
  return hits.filter((h) => {
    const l = hitLink(h);
    if (seen.has(l)) return false;
    seen.add(l);
    return true;
  });
}

export function useDebounced<T>(v: T, ms = 150): T {
  const [d, setD] = useState(v);
  useEffect(() => {
    const t = setTimeout(() => setD(v), ms);
    return () => clearTimeout(t);
  }, [v, ms]);
  return d;
}

export function SearchBox({ hero = false }: { hero?: boolean }) {
  const id = hero ? "qh" : "q";
  const [q, setQ] = useState("");
  const [open, setOpen] = useState(false);
  const [sel, setSel] = useState(0);
  const input = useRef<HTMLInputElement>(null);
  const nav = useNavigate();
  const dq = useDebounced(q.trim());
  const res = useQuery({
    queryKey: ["search", dq],
    queryFn: ({ signal }) => api<{ Hits: Hit[] | null; More?: boolean; TookMs: number }>(`/api/search${qs({ q: dq, limit: 12 })}`, signal),
    enabled: dq.length >= 2,
    // Keep the last hits while the next keystroke's answer is on its way: no empty flash, no list jump.
    placeholderData: (prev) => prev,
  });
  // One row per page: an array port's WWPN is also a target and a switch port, all opening the same port.
  const hits = groupByKind(dedupeByLink(res.data?.Hits ?? []));
  // The hits on screen are for what was typed: not the last answer while the next one loads.
  const fresh = res.isSuccess && !res.isPlaceholderData && dq === q.trim();
  // Enter pressed before the answer for the last keystrokes came: act on that answer when it comes,
  // never open the first hit of a shorter, earlier query.
  const [enterWait, setEnterWait] = useState(false);

  // "/" focuses search from anywhere, like the mockup.
  useEffect(() => {
    if (hero) return;
    const onKey = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement;
      if (e.key === "/" && t.tagName !== "INPUT" && t.tagName !== "TEXTAREA" && t.tagName !== "SELECT") {
        e.preventDefault();
        input.current?.focus();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [hero]);

  // Arrow keys move past the bottom of a long list: keep the highlighted row in view.
  useEffect(() => {
    if (open) document.getElementById(`${id}-hit-${sel}`)?.scrollIntoView({ block: "nearest" });
  }, [sel, open, id]);

  const go = (h: Hit) => {
    setOpen(false);
    setQ("");
    nav(hitLink(h));
  };

  // Nothing matched by name: offer the question to Ask SANset instead of a dead end.
  const askIt = () => {
    setOpen(false);
    setQ("");
    nav(`/ask${qs({ q: dq })}`);
  };

  useEffect(() => {
    if (!enterWait) return;
    if (q.trim().length < 2 || res.isError) return setEnterWait(false);
    if (!fresh) return;
    setEnterWait(false);
    if (hits[0]) go(hits[0]);
    else askIt();
  }, [enterWait, fresh, hits, q, res.isError]); // eslint-disable-line react-hooks/exhaustive-deps

  return (
    <div className={hero ? "search hero" : "search"}>
      <label htmlFor={id} className="sr">Search the estate</label>
      {!hero && <svg className="ic search-ic" viewBox="0 0 24 24" aria-hidden="true"><path d="M10.5 4a6.5 6.5 0 1 0 0 13 6.5 6.5 0 0 0 0-13z M15.5 15.5 20 20" /></svg>}
      <input
        id={id}
        ref={input}
        type="search"
        role="combobox"
        aria-autocomplete="list"
        aria-expanded={open && hits.length > 0}
        autoComplete="off"
        autoFocus={hero}
        placeholder="Search VM, host, LUN, array, port, WWN or PVC"
        title="Search a VM, host, LUN, array, storage group, switch port, WWN or PVC"
        value={q}
        onChange={(e) => {
          setQ(e.target.value);
          setEnterWait(false);
          setOpen(true);
          setSel(0);
        }}
        onFocus={() => setOpen(true)}
        onBlur={() => setTimeout(() => setOpen(false), 150)}
        onKeyDown={(e) => {
          if (e.key === "ArrowDown") { setOpen(true); setSel((s) => Math.min(s + 1, hits.length - 1)); }
          else if (e.key === "ArrowUp") setSel((s) => Math.max(s - 1, 0));
          else if (e.key === "Enter" && fresh && hits[sel]) go(hits[sel]);
          else if (e.key === "Enter" && fresh && hits.length === 0 && dq) askIt();
          else if (e.key === "Enter" && q.trim().length >= 2) setEnterWait(true);
          // Escape closes the list; a second Escape clears the box and hands the keys back to the page.
          else if (e.key === "Escape" && open && dq.length >= 2) setOpen(false);
          else if (e.key === "Escape") { setQ(""); input.current?.blur(); }
          else return;
          e.preventDefault();
        }}
        aria-controls={`${id}-results`}
        aria-activedescendant={open && hits[sel] ? `${id}-hit-${sel}` : undefined}
      />
      {!hero && <kbd aria-hidden="true">/</kbd>}
      {open && dq.length >= 2 && (
        <div className="drop" id={`${id}-results`} role="listbox">
          {hits.map((h, i) => [
            (i === 0 || hits[i - 1].Kind !== h.Kind) && (
              <div key={`g-${h.Kind}-${i}`} className="drop-g" role="presentation">{kindPlural(h.Kind)}</div>
            ),
            <a
              key={`${h.Kind}|${h.Ref}|${h.Name}|${h.Where ?? ""}|${i}`}
              id={`${id}-hit-${i}`}
              role="option"
              aria-selected={i === sel}
              href={hitLink(h)}
              onMouseDown={(e) => {
                e.preventDefault();
                go(h);
              }}
            >
              <span className="sr-only">{kindLabel[h.Kind] ?? h.Kind}: </span>
              <b className="mono">{h.Name}</b>
              <span className="muted">{h.Where ? serialsShort(h.Where) : (h.Kind === "lun" ? (h.System ? arrayLabel(h.System) : platformOf(h.Ref) ? platformName[platformOf(h.Ref)] : "") : h.Kind === "pvc" || h.Kind === "vcenter" ? "" : h.Ref.split("/")[0])}</span>
            </a>,
          ])}
          {res.data?.More && hits.length > 0 && <div className="drop-none" role="status">First {hits.length} matches shown. Type more of the name to narrow.</div>}
          {res.isPending && <div className="note" style={{ padding: "10px 14px" }} role="status">Searching…</div>}
          {res.isSuccess && !res.isPlaceholderData && hits.length === 0 && (
            <div className="drop-none">
              No name matches “{dq}”.{" "}
              <a href={`/ask${qs({ q: dq })}`} onMouseDown={(e) => { e.preventDefault(); askIt(); }}>Ask SANset instead ›</a>
              <div className="drop-try">
                Search matches the start of a name or ID. Try: a VM or host name (<span className="mono">vm0010</span>), a WWPN with or without colons,
                a NAA or its first digits (<span className="mono">naa.60000970…</span>, <span className="mono">eui.</span> for PowerFlex), a PowerMax LUN ID
                (<span className="mono">001A5</span>), a storage group, a PVC (<span className="mono">namespace/claim</span>), a switch port
                (<span className="mono">mds-a01 fc1/5</span>), a datastore or cluster.
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
