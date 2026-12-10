// What a switch port connects to: the same rules as topology.PortKind (internal/topology/portkind.go).
// On site every port-channel was counted as an ISL ("ISL 19" on a switch with no ISL): the F/TF
// port-channels to the UCS FIs carry the ESXi vHBA logins (NPV uplinks).
type Login = { WWPN?: string; Host?: string; Array?: string; FI?: string; ViaFI?: string };
type Port = { Port: string; Mode: string; State?: string; Logins?: Login[] | unknown[] | null };
type PC = { Name: string; Members: { Port: string }[] | null };

export type PortKind = "isl" | "fi" | "core" | "host" | "array" | "other" | "unused";

const MODES = new Set(["E", "TE", "F", "TF", "FL", "FX", "NP", "TNP", "SD", "ST", "B"]);
/** Upper-case mode; "--", "auto" and the like (no operational mode) are "". */
export const normMode = (m?: string) => { const x = (m ?? "").trim().toUpperCase(); return MODES.has(x) ? x : ""; };
export const islMode = (m?: string) => ["E", "TE"].includes(normMode(m));

/** "port-channel10", "Port-Channel 10", "san-port-channel10", "po10". */
export const isPortChannel = (name: string) => {
  const k = name.toLowerCase().replace(/\s+/g, "").replace(/^san-/, "");
  return k.startsWith("port-channel") || /^po\d/.test(k);
};

/** Up, trunking or isolated (an ISL that came up and was refused); an unknown word counts as up. */
export const portUp = (state?: string) => {
  const s = (state ?? "").trim().toLowerCase();
  if (!s || ["up", "trunking", "isolated", "online", "active"].includes(s) || s.startsWith("up")) return true;
  return !/down|notconn|not-conn|not conn|absent|fail|disabled|offline|suspend|inactive|init|nos/.test(s);
};

/** A target WWPN by vendor OUI (PowerMax/VMAX, Unity/VNX, NetApp, Pure, Hitachi). */
export const arrayWWPN = (w = "") => /^50:00:09:7|^50:06:01:6|:00:a0:98:|^52:4a:93:|^50:06:0e:8/i.test(w);

/** What the port connects to. memberModes: a port-channel's members' modes, used when it has no mode of its own. */
export function portKind(p: Port, memberModes: string[] = []): PortKind {
  let m = normMode(p.Mode);
  const pc = isPortChannel(p.Port);
  if (pc && !m) for (const mm of memberModes) { const x = normMode(mm); if (x) { m = x; if (islMode(x)) break; } }
  const ls = (p.Logins ?? []) as Login[];
  const up = portUp(p.State);
  if (!up && !ls.length) return "unused";
  if (m === "E" || m === "TE") return up ? "isl" : "unused";
  if (m === "NP" || m === "TNP") return "core";
  if (!m && pc && !ls.length) return "isl";
  if (ls.some((l) => l?.Array || arrayWWPN(l?.WWPN))) return "array";
  if (ls.length > 1 || ls.some((l) => l?.FI)) return "fi";
  if (ls.some((l) => l?.Host)) return "host";
  return up ? "other" : "unused";
}

/** A live ISL (E/TE, or a port-channel of them). F/TF/NP ports, ports with logins and down ports are not. */
export const isISL = (p: Port): boolean => portKind(p) === "isl";

/** isISL that knows each port-channel's members (for one with no mode of its own). */
export function islTester<P extends Port>(ports: P[], pcs: PC[]): (p: P) => boolean {
  const mode = new Map(ports.map((p) => [p.Port, p.Mode]));
  const mm = new Map(pcs.map((pc) => [pc.Name, (pc.Members ?? []).map((m) => mode.get(m.Port) ?? "")]));
  return (p: P) => portKind(p, mm.get(p.Port)) === "isl";
}

/** An ISL link to list on the ISLs tab: a live one, or an E port / port-channel that is down now with nothing logged in
 * (shown as a down ISL, not counted as a live one). A port-channel to a UCS FI is never one. */
export function islLinkTester<P extends Port>(ports: P[], pcs: PC[]): (p: P) => boolean {
  const live = islTester(ports, pcs);
  return (p: P) => live(p) || (portKind(p) === "unused" && (isPortChannel(p.Port) || islMode(p.Mode)));
}

/** A port-channel is an ISL by its own port row, else by its members' modes; unknown: ISL. */
export function pcIsISL<P extends Port>(pc: PC, ports: P[], is: (p: P) => boolean = isISL): boolean {
  const row = ports.find((p) => p.Port === pc.Name);
  if (row) return is(row);
  const ms = (pc.Members ?? []).map((m) => ports.find((p) => p.Port === m.Port)).filter((x): x is P => !!x);
  return ms.length ? ms.some((m) => islMode(m.Mode)) : true;
}
