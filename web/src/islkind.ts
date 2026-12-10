// Which switch ports and port-channels are ISLs (to another switch) and which go to a UCS
// fabric interconnect. On site every port-channel was counted as an ISL ("ISL 19" on a switch
// with no ISL): the F/TF port-channels to the FIs carry the ESXi vHBA logins (NPV uplinks).
type Port = { Port: string; Mode: string; Logins?: unknown[] | null };
type PC = { Name: string; Members: { Port: string }[] | null };

/** An E/TE port is an ISL. A port-channel is one only when its mode says so or, with no mode,
 * when nothing logged in on it. F/TF/NP ports or any port with logins are not. */
export const isISL = (p: Port): boolean => {
  const m = (p.Mode ?? "").toUpperCase();
  if (m === "E" || m === "TE") return true;
  if (/^(F|TF|FL|NP|TNP|FX)$/.test(m) || (p.Logins ?? []).length > 0) return false;
  return /^(san-)?port-channel/i.test(p.Port);
};

/** A port-channel is an ISL by its own port row, else by its members' modes; unknown: ISL. */
export function pcIsISL<P extends Port>(pc: PC, ports: P[], is: (p: P) => boolean = isISL): boolean {
  const row = ports.find((p) => p.Port === pc.Name);
  if (row) return is(row);
  const ms = (pc.Members ?? []).map((m) => ports.find((p) => p.Port === m.Port)).filter((x): x is P => !!x);
  return ms.length ? ms.some((m) => ["E", "TE"].includes((m.Mode ?? "").toUpperCase())) : true;
}
