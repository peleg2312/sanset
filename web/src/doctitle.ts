// Browser tab titles: "(open problems) object · page · SANset". Detail pages (/vms/vc/name, /luns/naa,
// /fabric/switch, /incidents/id, /hosts/vc/name) lead with the object's name; a path that matches no route
// (/vms/vc01, a half-pasted link) says "Not found" like the page does, never "vc01 · Hosts and VMs".

// Path depth of each detail route (main.tsx). Hosts have no list page of their own.
const DETAIL: Record<string, number> = { vms: 3, hosts: 3, luns: 2, fabric: 2, incidents: 2 };
DETAIL.arrays = 2; // /arrays/<serial or name>

export function docTitle(segs: string[], label: (first: string) => string | undefined, open: number): string {
  const [first = "", ...rest] = segs;
  const known = label(first);
  const fits = rest.length === 0 ? first !== "hosts" : DETAIL[first] === segs.length;
  const page = known && fits ? known : "Not found";
  const obj = known && fits && rest.length ? rest[rest.length - 1] : "";
  return `${open ? `(${open}) ` : ""}${obj ? `${obj} · ` : ""}${page} · SANset`;
}
