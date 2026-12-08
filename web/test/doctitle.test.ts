// Browser tab titles (web/src/doctitle.ts): a path no route matches says Not found.
import { test } from "node:test";
import assert from "node:assert/strict";
import { docTitle } from "../src/doctitle.ts";

const labels: Record<string, string> = { "": "Home", vms: "Hosts and VMs", hosts: "Host", luns: "LUNs", fabric: "Fabrics and zones", checks: "Setup checks" };
labels.arrays = "Arrays";
const label = (f: string) => labels[f];

test("tab titles name the object on detail pages and Not found elsewhere", () => {
  const cases: [string, number, string][] = [
    ["/", 3, "(3) Home · SANset"],
    ["/vms", 0, "Hosts and VMs · SANset"],
    ["/vms/vc01/db00001", 54, "(54) db00001 · Hosts and VMs · SANset"],
    ["/vms/vc01", 54, "(54) Not found · SANset"],
    ["/vms/vc01/db1/extra", 0, "Not found · SANset"],
    ["/hosts/vc01/esx1", 0, "esx1 · Host · SANset"],
    ["/hosts", 0, "Not found · SANset"],
    ["/luns/naa.6000", 0, "naa.6000 · LUNs · SANset"],
    ["/checks/vm_path_blind", 0, "Not found · SANset"],
    ["/nothing", 0, "Not found · SANset"],
    ["/arrays/000120000001", 0, "000120000001 · Arrays · SANset"],
  ];
  for (const [path, open, want] of cases) assert.equal(docTitle(path.split("/").filter(Boolean), label, open), want, path);
});
