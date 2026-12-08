// Sites (data centers, docs/sites.md).
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.

/** One site and what it holds. Name "" is the row of objects with no site. */
export type SiteInfo = {
  Name: string;
  VCenters: number;
  Hosts: number;
  VMs: number;
  LUNs: number;
  Arrays: number;
  ONTAP: number;
  PowerFlex: number;
  Switches: number;
  OCP: number;
  UCS: number;
};

export type SitesResp = { Sites: SiteInfo[] };
