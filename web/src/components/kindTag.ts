// What a LUN is used for: label and tag class.
export const kindTag: Record<string, [string, string]> = {
  datastore: ["Datastore", "info"],
  rdm: ["RDM", "info"],
  unused: ["Unused", "warn"],
  conflict: ["Datastore and RDM", "crit"],
  openshift: ["OpenShift", "info"],
  no_host: ["No host", "warn"],
  no_naa: ["Users not known (no serial)", "warn"],
};
