# Apps and owner teams

SANset can tag VMs, ESXi hosts, datastores, LUNs and storage groups with an
application and the team that owns it. Apps filter the VM list, the LUN list and
the Capacity storage groups, and add up on the **Apps** page (`/apps`): VMs,
hosts, LUNs, storage groups, given and written capacity, and VMs slow now per app.

Apps live in SANset's own config (`api.apps` in config.yaml). The Settings
screen has no Apps tab. Nothing is written to vCenter, Unisphere or any source.

## Rules and tags

    api:
      apps:
        rules:                      # tried in order, the first match wins
          - {kind: vm, match: '^sap-prd-', app: SAP, owner: SAP Basis}
          - {kind: sg, match: '^SG_ORA', app: Oracle, owner: DBA}
          - {kind: vm, match: '^([a-z]+)-prd-', app: '$1'}   # $1, ${name} as in owner rules
        tags: |                     # CSV: name,kind,app,owner
          name,kind,app,owner
          vcsa-dr-01/sap-prd-01,vm,SAP DR,BC team
          EXCH,cluster,Exchange,Messaging

Kinds: `vm`, `cluster` (vSphere cluster), `host`, `datastore`, `lun` (NAA),
`sg` (PowerMax storage group), `ocp` (OpenShift cluster). A CSV may also say
`storage group`, `esxi` or `openshift`. A VM, host or datastore name may carry
its vCenter (`vcenter/name`), a storage group its array (`array/SG_NAME`);
without it the tag applies to every object of that name.

Import a CSV with **Import CSV file** (or paste it); **Download CSV** gives the
stored list back. Tags are stored as CSV text in the settings ConfigMap: at most
20,000 tags and 600 KB, and the whole overlay must stay under 900 KB (a
ConfigMap holds 1 MiB). Rules: at most 200. For more, tag clusters or use rules.

## How an object gets its app

1. An explicit tag on the object (CSV) beats everything.
2. The first rule of its kind that matches its name.
3. Else from what it belongs to or who uses it ("used by"):
   - VM, host: its cluster's app (a `cluster` tag or rule).
   - LUN: its datastore's own app, else its storage group's own app, else the
     app most of its VMs have (datastore VMs and RDM VMs), else its OpenShift
     cluster's.
   - Datastore: the app most of its VMs have, else its LUN's.
   - Storage group: the app most of its devices have.
   - Host: the app most of its VMs have.

Ties go to the first app by name. An app's owner team is the most common owner
its rules and tags name.

The result is worked out once per topology snapshot and settings change
(about 0.3 s at full scale) and cached; list filters use it through one bound
id list, so a filtered 50-row page costs the same as an unfiltered one. An
unfiltered list never waits for it: until it is ready (first request after a new
snapshot or settings change) rows come without their app.

## Showback

- **VMs**: VMs with the app; "by cluster" counts those that got it from their cluster.
- **Slow now**: VMs on the home page's slow list (the slowest 500 over the
  latency floor are checked; "+" when there were more).
- **Given**: PowerMax devices and PowerFlex volumes (by device, so a device in
  two groups counts once), plus other devices ESXi sees (NetApp) by size.
  A device shared by several apps counts for the app most of its VMs have.
- **Written**: PowerMax allocated (Unisphere), shared out per device as on the
  Capacity page; **Last 30 days** its change.

## API and MCP

- `GET /api/apps`: every app with the counts above, plus `None` (no app).
- `GET /api/vms?app=SAP`, `GET /api/luns?app=SAP`, `GET /api/capacity/groups?app=SAP`;
  `app=-` lists objects with no app. VM and LUN rows carry `App`.
- MCP: the `apps` tool, and an `app` argument on `list_vms`, `list_luns` and
  `capacity_by_owner` (view=groups).

## Who can change them

As every Settings section: `api.settings.editors` (admins by default). Each
save is logged and shows in Settings > History ("Apps: 9 rules, 2 tags").
