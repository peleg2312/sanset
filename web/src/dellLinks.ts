// Object pages of PowerMax, PowerFlex and VAST objects (pages/ObjectPage.tsx, internal/api/obj_powermax.go,
// obj_powerflex.go, obj_vast.go). "" for objects of other platforms, so a caller falls back to its own link.
import { objLink } from "./data/objects";

/** A storage group (PowerMax), volume (PowerFlex) or volume/view (VAST) of the array page's list. */
export function dellUnitHref(platform: string, array: string, id: string, isView?: boolean): string {
  switch (platform) {
    case "powermax": return objLink("pmax-sg", { array, sg: id });
    case "powerflex": return objLink("pflex-volume", { system: array, volume: id });
    case "vast": return isView ? objLink("vast-view", { cluster: array, view: id }) : objLink("vast-volume", { cluster: array, volume: id });
  }
  return "";
}

/** A pool: PowerMax SRP or PowerFlex storage pool. */
export function dellPoolHref(platform: string, array: string, pool: string): string {
  switch (platform) {
    case "powermax": return objLink("pmax-srp", { array, srp: pool });
    case "powerflex": return objLink("pflex-pool", { system: array, pool });
  }
  return "";
}

export const pmaxDirHref = (array: string, director: string) => objLink("pmax-director", { array, director });
export const pmaxPortHref = (array: string, port: string) => objLink("pmax-port", { array, port });
export const pflexSDSHref = (system: string, sds: string) => objLink("pflex-sds", { system, sds });
export const pflexSDCHref = (system: string, sdc: string) => objLink("pflex-sdc", { system, sdc });
