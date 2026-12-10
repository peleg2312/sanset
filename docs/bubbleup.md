# What the slow VMs share (BubbleUp)

A section on the slow VM list (Hosts and VMs > Slow now, without filters), `GET /api/estate/slow/shared`,
MCP tool `slow_vms_share`. Code: `internal/analysis/bubbleup.go`, `internal/topology/pathattrs.go`,
`internal/api/bubbleup.go`.

The slow VMs now (the same set as Home and the slow list) against all VMs, over every attribute of their path:
vCenter, cluster, ESXi host, HBA driver and HBA firmware (with the model; from the kuparashit esx export when it has
them, docs/multipath.md), datastore, FI (UCS domain and side, else the export's FI), MDS switch, ISLs of
the host's switch (when its targets log in on another switch), PowerMax array, director and front-end port
(only those the host is zoned to on the VM's own arrays), storage group, PowerFlex system and pool, ONTAP
cluster, node and aggregate.

For each value: share of slow VMs with it, share of all VMs with it, lift (the ratio). Ranked by the difference
in share (points), as BubbleUp tools do, so "82% of slow VMs, 3% of all" leads over "2% of slow, 0.01% of all".
Floors: at least 3 slow VMs, 20% of the slow VMs and lift 2. At most 3 values per kind, 10 in all. Values
with exactly the same VMs (fabric A and B of every host, a cluster and its only group) fold into one row
("same VMs: ...").

Shared is where to look, not proof: in the demo the database clusters all sit in one UCS domain, so the
domain ranks with them. The page says so.

## Speed

`topology.PathAttrs` builds every VM's attributes once per snapshot (about 0.5 s at 36k VMs) and keeps them as
small integer lists; each answer is a count over them (a few ms for 3,000 slow VMs; the test holds it under
300 ms). Cached one minute, warmed.

## Not covered

ESXi build: not in the vCenter exports. OpenShift nodes: PVs are not tied to
VMs in the topology.

## Second opinion

The graph walk (docs/graph-rca.md, `rank_causes`) ranks the same slow VMs' path elements by how off each is and how much
its metric moves with their latency, and says whether it agrees with the first row here.
