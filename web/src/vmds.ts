// A VM's datastores on the VM page: a VM may have disks on several
// datastores (home first), a VMFS may span several devices, and an NFS or
// vSAN datastore has no SAN device.
import type { VMDetail } from "./api";

type DS = Pick<VMDetail, "Datastore" | "DatastoreNAA" | "Datastores">;

/** "Datastore ds02" for a datastore disk: the datastore(s) on that device. */
export function dsLabel(d: Pick<VMDetail, "Datastores">, naa: string): string {
  const names = (d.Datastores ?? []).filter((x) => x.NAAs?.includes(naa)).map((x) => x.Name);
  return names.length ? `Datastore ${names.join(", ")}` : "Datastore";
}

/** The home datastore's own device among the disks; never another datastore's (the header links it). */
export function homeDisk<T extends { naa: string; via: string }>(d: DS, disks: T[]): T | undefined {
  if (!d.DatastoreNAA) return undefined;
  return disks.find((x) => x.via === "datastore" && x.naa === d.DatastoreNAA);
}

/** The Storage tile's line: "3 datastores", "NFS or vSAN", "datastore", "no datastore". */
export function dsSummary(d: DS): string {
  const all = d.Datastores ?? [];
  const n = all.length || (d.Datastore ? 1 : 0);
  if (n > 1) return `${n} datastores`;
  if (all.length && all.every((x) => x.NotSAN)) return "NFS or vSAN";
  return n ? "datastore" : "no datastore";
}

/** Every datastore of the VM is on no SAN device (NFS, vSAN, or the export gave none) and it has no RDM: no SAN path is expected. */
export function noSANDevice(d: Pick<VMDetail, "Datastores" | "RDMs">): boolean {
  const all = d.Datastores ?? [];
  return all.length > 0 && all.every((x) => !x.NAAs?.length) && !(d.RDMs ?? []).length;
}

/** The datastore name(s) on a device, for a SAN path card; fallback when the API names none (older API). */
export function dsName(d: Pick<VMDetail, "Datastores">, naa: string, fallback: string): string {
  const names = (d.Datastores ?? []).filter((x) => x.NAAs?.includes(naa)).map((x) => x.Name);
  return names.length ? names.join(", ") : fallback;
}

/** A SAN path box holding several devices: "2 RDM + DS", "1 RDM + 2 DS", "3 RDMs", "2 DS LUNs". A VM may have several datastore devices in one group (PR 117). */
export function boxDevices(ds: { via: string }[]): string {
  const rdm = ds.filter((d) => d.via === "rdm").length;
  const dsn = ds.length - rdm;
  if (!dsn) return `${rdm} RDMs`;
  if (!rdm) return `${dsn} DS LUNs`;
  return `${rdm} RDM + ${dsn === 1 ? "" : `${dsn} `}DS`;
}

type DevLike = { naa: string; platform?: string; nvme?: string; na?: { NVMe?: boolean } };

/** An NVMe device is a namespace, not a LUN: reached over NVMe-oF, Harvest says NVMe, or ESXi lists it as
 * uuid.* (or eui.*, which is a PowerFlex volume only when the SDC reaches it). */
export function isNamespace(x: DevLike): boolean {
  const n = x.naa.toLowerCase();
  return !!x.nvme || !!x.na?.NVMe || n.startsWith("uuid.") || (n.startsWith("eui.") && x.platform !== "powerflex");
}

/** What the VM header and disk lists call a device: "namespace" for NVMe, else "LUN". */
export const devNoun = (x: DevLike): "namespace" | "LUN" => (isNamespace(x) ? "namespace" : "LUN");
