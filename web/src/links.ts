// Small link helpers shared by pages, kept free of React so web/test can run them.

/**
 * The switch page tab a URL opens. Old links and bookmarks from before the tabs (PR 204) opened the
 * daily config diff with "#config" (and a day as ?cfg=); it is in the Changes tab now, so those land
 * there instead of on Ports. ?tab=config is the same tab.
 */
export function switchTab(tab: string, cfg: string, hash: string, tabs: readonly string[]): string {
  if (tab === "config") return "changes";
  if (tab && tab !== "ports" && tabs.includes(tab)) return tab;
  if (cfg || hash === "#config") return "changes";
  return tabs.includes(tab) ? tab : "ports";
}

/**
 * The filters a hub tab carries to its sibling pages: the array (Heatmap, Neighbours, Replication) and the
 * fabric and switch (Fabrics, Congestion, Optics, Switch health). Looking at one array or switch and
 * opening the next tab kept nothing, so the next page showed the whole SAN again.
 */
export function hubKeep(search: string): string {
  const from = new URLSearchParams(search);
  const to = new URLSearchParams();
  for (const k of ["array", "fabric", "sw"]) {
    const v = from.get(k);
    if (v) to.set(k, v);
  }
  const s = to.toString();
  return s ? `?${s}` : "";
}

/**
 * A compute cluster's name as a list shows it: "Cluster01", or "Cluster01 (vc-02)" when the same name is in the list
 * from another vCenter too (default names like "Cluster01" or "PROD" repeat in every vCenter). "" is "no cluster".
 */
export function clusterLabel(c: { VC?: string; Cluster: string }, all: readonly { VC?: string; Cluster: string }[]): string {
  const name = c.Cluster || "no cluster";
  const twin = c.VC && all.some((o) => o.Cluster === c.Cluster && (o.VC ?? "") !== c.VC);
  return twin ? `${name} (${c.VC})` : name;
}

/** A stable list key for a cluster: vCenter and name (names repeat across vCenters). */
export const clusterKey = (c: { VC?: string; Cluster: string }) => `${c.VC ?? ""}\u0000${c.Cluster}`;

// ---- One helper for every object's page (docs/ui-objects.md: "every object name is a link"). ----

type Keys = Record<string, string | number | null | undefined>;
const q = (p: Keys) => {
  const s = new URLSearchParams();
  for (const [k, v] of Object.entries(p)) if (v != null && v !== "") s.set(k, String(v));
  const t = s.toString();
  return t ? `?${t}` : "";
};
const e = encodeURIComponent;
const has = (v: string | number | null | undefined) => v != null && String(v).trim() !== "" && v !== "–";

/** The object kinds objectHref knows, with the keys each needs (all must be non-empty) and where it opens. */
const objKinds = {
  // PowerMax
  sg: { need: ["array", "sg"], to: (k: Keys) => `/o/pmax-sg${q({ array: k.array, sg: k.sg })}` },
  srp: { need: ["array"], to: (k: Keys) => `/o/pmax-srp${q({ array: k.array, srp: k.srp })}` },
  director: { need: ["array", "director"], to: (k: Keys) => `/o/pmax-director${q({ array: k.array, director: k.director })}` },
  "pmax-port": { need: ["array", "port"], to: (k: Keys) => `/o/pmax-port${q({ array: k.array, port: k.port })}` },
  ig: { need: ["array", "ig"], to: (k: Keys) => `/o/pmax-ig${q({ array: k.array, ig: k.ig })}` },
  mview: { need: ["array", "name"], to: (k: Keys) => `/o/pmax-mview${q({ array: k.array, name: k.name })}` },
  // NetApp
  aggr: { need: ["cluster", "aggr"], to: (k: Keys) => `/o/netapp-aggr${q({ cluster: k.cluster, aggr: k.aggr })}` },
  node: { need: ["cluster", "node"], to: (k: Keys) => `/o/netapp-node${q({ cluster: k.cluster, node: k.node })}` },
  svm: { need: ["cluster", "svm"], to: (k: Keys) => `/o/netapp-svm${q({ cluster: k.cluster, svm: k.svm })}` },
  volume: { need: ["cluster", "volume"], to: (k: Keys) => `/o/netapp-volume${q({ cluster: k.cluster, svm: k.svm, volume: k.volume })}` },
  igroup: { need: ["cluster", "svm", "igroup"], to: (k: Keys) => `/o/netapp-igroup${q({ cluster: k.cluster, svm: k.svm, igroup: k.igroup })}` },
  lif: { need: ["lif"], to: (k: Keys) => `/o/netapp-lif${q({ cluster: k.cluster, svm: k.svm, lif: k.lif })}` },
  // PowerFlex
  pfsystem: { need: ["system"], to: (k: Keys) => `/o/pflex-system${q({ system: k.system })}` },
  pool: { need: ["system", "pool"], to: (k: Keys) => `/o/pflex-pool${q({ system: k.system, pool: k.pool })}` },
  pd: { need: ["system", "pd"], to: (k: Keys) => `/o/pflex-pd${q({ system: k.system, pd: k.pd })}` },
  sds: { need: ["system", "sds"], to: (k: Keys) => `/o/pflex-sds${q({ system: k.system, sds: k.sds })}` },
  sdc: { need: ["system", "sdc"], to: (k: Keys) => `/o/pflex-sdc${q({ system: k.system, sdc: k.sdc })}` },
  pfvol: { need: ["system", "volume"], to: (k: Keys) => `/o/pflex-volume${q({ system: k.system, volume: k.volume })}` },
  // VMware
  vcenter: { need: ["name"], to: (k: Keys) => `/o/vcenter${q({ name: k.name })}` },
  cluster: { need: ["cluster"], to: (k: Keys) => `/o/vm-cluster${q({ vc: k.vc, cluster: k.cluster })}` },
  datastore: { need: ["name"], to: (k: Keys) => `/o/datastore${q({ vc: k.vc, name: k.name })}` },
  vm: { need: ["vc", "name"], to: (k: Keys) => `/vms/${e(String(k.vc))}/${e(String(k.name))}` },
  host: { need: ["vc", "name"], to: (k: Keys) => `/hosts/${e(String(k.vc))}/${e(String(k.name))}` },
  lun: { need: ["naa"], to: (k: Keys) => `/luns/${e(String(k.naa))}` },
  // Fabric
  fi: { need: ["domain", "side"], to: (k: Keys) => `/fabric/fi/${e(String(k.domain))}/${e(String(k.side))}` },
  switch: { need: ["name"], to: (k: Keys) => `/fabric/${e(String(k.name))}` },
  port: { need: ["switch", "port"], to: (k: Keys) => `/fabric/${e(String(k.switch))}${q({ port: k.port })}` },
  zone: { need: ["fabric", "vsan", "name"], to: (k: Keys) => `/o/mds-zone${q({ fabric: k.fabric, fsite: k.site, vsan: k.vsan, name: k.name })}` },
  fabric: { need: ["fabric"], to: (k: Keys) => `/fabric${q({ fabric: k.fabric })}` },
  // Arrays (PowerMax, PowerFlex system, NetApp cluster): port= opens the Front end tab on that port.
  array: {
    need: ["name"], to: (k: Keys) => {
      const pl = k.platform === "netapp" ? "ontap" : k.platform;
      return `/arrays/${e(String(k.name))}${q({ tab: k.port ? (k.tab ?? "frontend") : k.tab, platform: pl, port: k.port })}`;
    },
  },
} as const;
export type ObjKind = keyof typeof objKinds;

/**
 * The page of one object: objectHref("sg", { array, sg }) -> "/o/pmax-sg?array=…&sg=…".
 * "" when a key the page needs is empty (the page would answer 400 or "not found"), so a caller renders the
 * name as text: `href ? <Link to={href}>{name}</Link> : name`. A filtered list is a secondary link only.
 */
export function objectHref(kind: ObjKind, keys: Keys): string {
  const k = objKinds[kind];
  if (!k || !k.need.every((n) => has(keys[n]))) return "";
  return k.to(keys);
}

/** A pool by platform: PowerMax SRP, PowerFlex storage pool or NetApp aggregate ("" when not known). */
export function poolHref(platform: string, array: string, pool: string): string {
  switch ((platform || "").toLowerCase()) {
    case "powermax": return objectHref("srp", { array, srp: pool });
    case "powerflex": return objectHref("pool", { system: array, pool });
    case "ontap": case "netapp": return objectHref("aggr", { cluster: array, aggr: pool });
  }
  return "";
}

/** A storage unit by platform: PowerMax storage group, PowerFlex volume, NetApp volume ("svm/vol" or bare). */
export function unitHref(platform: string, array: string, id: string): string {
  switch ((platform || "").toLowerCase()) {
    case "powermax": return objectHref("sg", { array, sg: id });
    case "powerflex": return objectHref("pfvol", { system: array, volume: id });
    case "ontap": case "netapp": {
      const i = id.indexOf("/");
      return i > 0 ? objectHref("volume", { cluster: array, svm: id.slice(0, i), volume: id.slice(i + 1) }) : objectHref("volume", { cluster: array, volume: id });
    }
  }
  return "";
}

/** The page of an incident or failure element ("sg:000197900412/SG_ORA", "aggr:ntap-01/aggr1_03", "fi:ucs-dc19/B"), "" when none. */
export function elemHref(el: string): string {
  const i = el.indexOf(":");
  if (i < 0) return "";
  const k = el.slice(0, i);
  const v = el.slice(i + 1);
  const [a, ...rest] = v.split("/");
  const r = rest.join("/");
  switch (k) {
    case "vm": return objectHref("vm", { vc: a, name: r });
    case "host": return objectHref("host", { vc: a, name: r });
    case "cluster": return objectHref("cluster", { vc: a, cluster: r });
    case "vcenter": return objectHref("vcenter", { name: v });
    case "ds": return r ? objectHref("datastore", { vc: a, name: r }) : objectHref("datastore", { name: a });
    case "lun": return objectHref("lun", { naa: v });
    case "sg": return objectHref("sg", { array: a, sg: r });
    case "array": return objectHref("array", { name: a, platform: "powermax" });
    case "ontap": return objectHref("array", { name: a, platform: "ontap" });
    case "pfsystem": return objectHref("pfsystem", { system: a });
    case "director": return objectHref("director", { array: a, director: r });
    case "srdf": return `/replication${q({ kind: "srdf", array: a, q: r, show: "all" })}`;
    case "pfvol": return objectHref("pfvol", { system: a, volume: r });
    case "pfpool": return objectHref("pool", { system: a, pool: r });
    case "pfpd": return objectHref("pd", { system: a, pd: r });
    case "sds": return objectHref("sds", { system: a, sds: r });
    case "navol": return rest.length > 1 ? objectHref("volume", { cluster: a, svm: rest[0], volume: rest.slice(1).join("/") }) : objectHref("volume", { cluster: a, volume: r });
    case "aggr": return objectHref("aggr", { cluster: a, aggr: r });
    case "node": return objectHref("node", { cluster: a, node: r });
    case "port": return r ? objectHref("port", { switch: a, port: r }) : objectHref("switch", { name: a });
    case "switch": return objectHref("switch", { name: a });
    case "fi": return r ? objectHref("fi", { domain: a, side: r }) : "/fabric/fi";
    case "fabric": return v.includes("+") ? "/fabric" : objectHref("fabric", { fabric: v });
    case "pv": return `/o/ocp-pvc${q({ cluster: a, pv: r })}`;
    case "ocp": return `/ocp${q({ cluster: v })}`;
    case "source": return `/sources${q({ open: a })}`;
    case "check": return `/checks${q({ open: v })}`;
  }
  return "";
}

/** A shared array resource's page by platform and kind: director, port, node, aggregate or pool ("" when it has none). */
export function resourceHref(platform: string, kind: string, array: string, name: string): string {
  const pl = (platform || "").toLowerCase();
  switch (kind) {
    case "director": return pl === "powermax" ? objectHref("director", { array, director: name }) : "";
    case "port": return pl === "powermax" ? objectHref("pmax-port", { array, port: name }) : "";
    case "node": return pl === "ontap" || pl === "netapp" ? objectHref("node", { cluster: array, node: name }) : "";
    case "aggr": return objectHref("aggr", { cluster: array, aggr: name });
    case "pool": case "srp": return poolHref(pl, array, name);
  }
  return "";
}

/** A fabric interconnect named in text as "<domain>/A" or "<domain> FI-B": its page, "" when none is named. */
export function fiHrefIn(text: string): string {
  const m = /([A-Za-z0-9][\w.-]*)(?:\/| FI-)([AB])\b/.exec(text || "");
  return m ? objectHref("fi", { domain: m[1], side: m[2] }) : "";
}
