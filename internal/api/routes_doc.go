package api

// The API reference's description table (apidoc.go, docs/api.md): one entry
// per registered route, Pat "METHOD /path" as passed to mux.HandleFunc. A
// new route adds one line here (TestEveryRouteDocumented fails without it);
// entries are sorted by path, only add lines.
//
//	Sum:   one plain line
//	Query: the query parameters it reads, space separated
//	Body:  the request body's type, (*T)(nil)
//	Resp:  the answer's type, (*T)(nil); none: the shape captured from the
//	       demo estate (apidoc_shapes.json, APIDOC_UPDATE=1 go test -run TestAPIDocShapes)

import (
	"encoding/json"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/fingerprint"
	"github.com/peleg2312/sanset/internal/investigate"
	"github.com/peleg2312/sanset/internal/memory"
	"github.com/peleg2312/sanset/internal/topology"
)

var routeDocList = []routeDoc{
	{Pat: "GET /api/advisories", Sum: "The advisory pack: advisories that match objects in the estate, and drafts to review.", Resp: (*advisoriesResp)(nil)},
	{Pat: "GET /api/advisories/docs/{id}", Sum: "One advisory document from the pack."},
	{Pat: "PUT /api/advisories/docs/{id}", Sum: "An admin confirms (with edits), rejects or resets an advisory draft.", Body: (*advReview)(nil)},
	{Pat: "POST /api/advisories/docs/{id}/draft", Sum: "The model drafts a matching rule from one advisory document.", Resp: (*advDraft)(nil)},
	{Pat: "DELETE /api/advisories/pack", Sum: "Remove the uploaded advisory pack (admin)."},
	{Pat: "POST /api/advisories/pack", Sum: "Upload a signed advisory pack (admin).", Query: "older"},
	{Pat: "GET /api/ai", Sum: "Whether the assistant is set up, and what it can do."},
	{Pat: "GET /api/ai/duty", Sum: "AI on duty: today's tokens and caps, the background model, what the AI may look at, auto investigations and watched lists.", Resp: (*AIDuty)(nil)},
	{Pat: "POST /api/ai/watches/check", Sum: "Count every watched list now (no model, no source call).", Resp: (*map[string]int)(nil)},
	{Pat: "POST /api/views/{id}/watch", Sum: "Watch a team view {Watch: true|false}: SANset counts it every 15 minutes and keeps what joined or left (owner or admin).", Body: (*struct{ Watch bool })(nil), Resp: (*map[string]bool)(nil)},
	{Pat: "GET /api/ai/activity", Sum: "Recent assistant calls: who asked, which feature, how long.", Query: "feature limit", Resp: (*aiActivityResp)(nil)},
	{Pat: "POST /api/ai/ask", Sum: "Ask SANset a question; the answer comes with the tables it used.", Query: "site", Body: (*askReq)(nil), Resp: (*askResp)(nil)},
	{Pat: "GET /api/alerts", Sum: "Grafana alerts received, grouped with SANset's view of each."},
	{Pat: "POST /api/alerts/draft", Sum: "Draft a Grafana alert rule for a metric and threshold.", Body: (*draftReq)(nil), Resp: (*draftResp)(nil)},
	{Pat: "POST /api/alerts/grafana", Sum: "Grafana's webhook contact point (bearer token)."},
	{Pat: "GET /api/alerts/noise", Sum: "Noisy alerts and the mutes in place.", Resp: (*noiseState)(nil)},
	{Pat: "POST /api/alerts/noise", Sum: "Mute or unmute a noisy alert.", Resp: (*noiseState)(nil)},
	{Pat: "GET /api/arrays", Sum: "Every array (PowerMax, NetApp, PowerFlex) with its load and capacity.", Query: "platform q site"},
	{Pat: "GET /api/arrays/{name}", Sum: "One array's page: load, capacity, ports, groups and problems.", Query: "platform site", Resp: (*ArrayPage)(nil)},
	{Pat: "GET /api/brain", Sum: "The team brain from GitLab: sync status and what it holds.", Resp: (*brainView)(nil)},
	{Pat: "GET /api/brain/file", Sum: "One synced brain file (skill or note).", Query: "path"},
	{Pat: "GET /api/brain/live", Sum: "Which \"Check live\" buttons can work now."},
	{Pat: "POST /api/brain/live", Sum: "Read one object live through the brain's servers.", Body: (*map[string]string)(nil)},
	{Pat: "GET /api/brain/related", Sum: "The team's notes, runbooks and past incidents that match a search.", Query: "limit q"},
	{Pat: "POST /api/brain/sync", Sum: "Sync the team brain from GitLab now.", Resp: (*map[string]string)(nil)},
	{Pat: "POST /api/brain/test", Sum: "Test the brain's GitLab settings without saving them.", Body: (*struct {
		Brain config.Brain "json:\"brain\""
		Token string       "json:\"token\""
	})(nil)},
	{Pat: "PUT /api/brain/token", Sum: "Save the brain's GitLab token (admin).", Body: (*struct{ Token string })(nil), Resp: (*map[string]string)(nil)},
	{Pat: "GET /api/mcp", Sum: "SANset's MCP server: on/off, endpoint, clients (no tokens), tools, prompts, resources, plugin skills and agents.", Resp: (*mcpView)(nil)},
	{Pat: "PUT /api/mcp/on", Sum: "Turn the MCP server on or off (admin).", Body: (*struct{ On bool })(nil), Resp: (*mcpView)(nil)},
	{Pat: "POST /api/mcp/tokens", Sum: "Make an MCP client token, shown once; only its hash is kept (admin).", Body: (*struct {
		Name string
		Days int
	})(nil), Resp: (*map[string]any)(nil)},
	{Pat: "DELETE /api/mcp/tokens/{name}", Sum: "Revoke an MCP client token (admin).", Resp: (*map[string]string)(nil)},
	{Pat: "POST /api/mcp/plugin", Sum: "The SANset Claude Code plugin as a zip, with the URL and optionally a current token filled in.", Body: (*struct{ URL, Token, Client string })(nil)},
	{Pat: "GET /api/brief", Sum: "The morning brief: what happened in the last hours.", Query: "format hours", Resp: (*Brief)(nil)},
	{Pat: "GET /api/capacity", Sum: "Capacity by array and pool, with a forecast.", Query: "site window", Resp: (*capacityResp)(nil)},
	{Pat: "GET /api/capacity/find", Sum: "Find room: pools and groups with free space for a new need.", Query: "limit offset site sort window", Resp: (*capFindResp)(nil)},
	{Pat: "GET /api/capacity/groups", Sum: "Storage groups by used capacity, paged.", Query: "limit offset sort"},
	{Pat: "GET /api/capacity/overview", Sum: "Capacity overview by platform, array and vCenter.", Query: "array platform site vc warn window", Resp: (*capOverview)(nil)},
	{Pat: "GET /api/capacity/owners", Sum: "Capacity by owner (owner rules), paged.", Query: "limit offset q sort"},
	{Pat: "GET /api/capacity/summary", Sum: "Capacity totals for the header tiles.", Resp: (*capSummary)(nil)},
	{Pat: "GET /api/capacity/history", Sum: "Capacity graphs: per pool used, size, subscribed, written by hosts, snapshots and data reduction over 1 day to 1 year, with growth.", Query: "range platform array site", Resp: (*capHistResp)(nil)},
	{Pat: "GET /api/capacity/surges", Sum: "Groups whose use grew fast lately.", Resp: (*surgesResp)(nil)},
	{Pat: "GET /api/changes", Sum: "What changed in the topology (zones, masking, devices, paths), paged."},
	{Pat: "GET /api/checks", Sum: "Every SAN health check with its open and ignored findings.", Query: "site", Resp: (*checksResp)(nil)},
	{Pat: "GET /api/checks/{id}", Sum: "One check's findings, paged.", Query: "limit offset site sort"},
	{Pat: "GET /api/clusters", Sum: "vCenter compute clusters with their host and VM counts.", Query: "site", Resp: (*[]topology.Cluster)(nil)},
	{Pat: "GET /api/config-compare", Sum: "Switch config compared with the golden rules and the other fabric.", Query: "site", Resp: (*configCompareResp)(nil)},
	{Pat: "GET /api/contention", Sum: "Who is hurting a slow object: its own load, or neighbours on a shared element.", Query: "array cluster end kind lun name sg svm system vc volume window", Resp: (*contentionResp)(nil)},
	{Pat: "GET /api/decay", Sum: "Slow creep: objects a little slower each week than they were.", Query: "kind limit offset page q size", Resp: (*DecayReport)(nil)},
	{Pat: "GET /api/dell/capacity", Sum: "PowerMax SRPs and PowerFlex pools in Dell terms: usable, used, subscribed, allocated, overcommit, data reduction, snapshot space.", Query: "array", Resp: (*dellCapResp)(nil)},
	{Pat: "GET /api/estate", Sum: "The estate now: slow groups, causes and arrays not read."},
	{Pat: "GET /api/estate/slow", Sum: "Slow VMs across the estate, with their cause.", Query: "site", Resp: (*slowResp)(nil)},
	{Pat: "GET /api/estate/slow/shared", Sum: "Slow VMs that share one cause.", Query: "site", Resp: (*sharedResp)(nil)},
	{Pat: "GET /api/events", Sum: "Syslog events from switches, arrays and hosts.", Query: "host kind limit naa port q since src switch", Resp: (*eventsResp)(nil)},
	{Pat: "GET /api/events/patterns", Sum: "Event lines grouped into patterns.", Resp: (*patternsResp)(nil)},
	{Pat: "GET /api/expiries", Sum: "Certificates, licenses and support contracts that expire soon.", Query: "all", Resp: (*expiryResp)(nil)},
	{Pat: "GET /api/export/estate.xlsx", Sum: "The whole estate as one Excel workbook.", Query: "site"},
	{Pat: "GET /api/export/estate/{sheet}", Sum: "One estate sheet as CSV (vms.csv, luns.csv, ...).", Query: "site"},
	{Pat: "GET /api/fabric", Sum: "Every MDS switch with its fabric, ports and problems.", Query: "site"},
	{Pat: "GET /api/fabric/congestion", Sum: "Congested ports: slow drain, credit loss, over-use.", Query: "switch", Resp: (*congestionResp)(nil)},
	{Pat: "GET /api/fabric/devices", Sum: "End devices logged in to the fabric (hosts and array ports), paged.", Query: "fabric kind limit notzoned offset page q site size sort switch", Resp: (*devicesResp)(nil)},
	{Pat: "GET /api/fabric/fi/{domain}/{side}", Sum: "One UCS fabric interconnect: uplinks, servers and load.", Resp: (*FIDetailPage)(nil)},
	{Pat: "GET /api/fabric/fi-load", Sum: "FI uplink load and one uplink down per FI landing on a switch (no switch: FIs with an issue).", Query: "switch", Resp: (*[]SwitchFILoad)(nil)},
	{Pat: "GET /api/fabric/health", Sum: "Fabric health: port errors and state per switch.", Query: "fabric kind limit maps site", Resp: (*FabricHealth)(nil)},
	{Pat: "GET /api/fabric/inventory", Sum: "Switch inventory: models, versions, licenses, modules.", Query: "site", Resp: (*InventoryResp)(nil)},
	{Pat: "GET /api/fabric/map", Sum: "The fabric map: switches, FIs and arrays with their links.", Query: "site", Resp: (*FabricMapResp)(nil)},
	{Pat: "GET /api/fabric/optics", Sum: "Optics (SFP) readings and those out of range.", Query: "all site switch", Resp: (*opticsResp)(nil)},
	{Pat: "GET /api/fabric/optics/forecast", Sum: "Optics whose power is trending toward the limit.", Query: "site switch", Resp: (*opticsForecastResp)(nil)},
	{Pat: "GET /api/fabric/port-history", Sum: "One switch port's counters over time.", Query: "port range switch", Resp: (*PortHistory)(nil)},
	{Pat: "GET /api/fabric/port-load", Sum: "Who drives one switch port's load.", Query: "port switch"},
	{Pat: "GET /api/fabric/portmonitor", Sum: "Port monitor policies and ports they would act on.", Query: "fabric severity site switch", Resp: (*pmonResp)(nil)},
	{Pat: "GET /api/fabric/slowdrain", Sum: "Slow-drain ports and the devices behind them, paged.", Query: "coverage fabric kind limit offset q site switch", Resp: (*slowDrainResp)(nil)},
	{Pat: "GET /api/fabric/switch-health", Sum: "Switch health: CPU, memory, fans, power, temperature.", Query: "switch", Resp: (*switchHealthResp)(nil)},
	{Pat: "GET /api/fabric/top", Sum: "Busiest switch ports, paged.", Query: "by fabric kind limit q site window", Resp: (*TopPortsResp)(nil)},
	{Pat: "GET /api/fabric/zones", Sum: "Zones with their members and flags, paged.", Query: "fabric flag limit offset page q site size sort switch vsan", Resp: (*zonesResp)(nil)},
	{Pat: "GET /api/fabric/zones/detail", Sum: "One zone with its members resolved to hosts and arrays.", Query: "fabric site vsan zone"},
	{Pat: "GET /api/fabric/{switch}", Sum: "One switch's page: ports, neighbours and problems."},
	{Pat: "GET /api/fabric/{switch}/config", Sum: "One switch's running config on a day, with the diff to the day before.", Query: "day", Resp: (*switchConfigResp)(nil)},
	{Pat: "POST /api/fabric/{switch}/config/explain", Sum: "The model explains a switch config diff.", Query: "day"},
	{Pat: "GET /api/fabric/{switch}/hardware", Sum: "One switch's hardware: modules, fans, power supplies.", Resp: (*HardwareResp)(nil)},
	{Pat: "GET /api/facets", Sum: "Options of the list filters (vCenters, arrays, clusters), each counted under the others.", Query: "array cluster site vc", Resp: (*topology.Facets)(nil)},
	{Pat: "GET /api/fingerprints", Sum: "Workload fingerprints: each object's usual I/O shape, paged.", Query: "kind limit offset q site sort type", Resp: (*fpListResp)(nil)},
	{Pat: "GET /api/fingerprints/{kind}/{system}/{id...}", Sum: "One object's workload fingerprint.", Resp: (*fingerprint.Detail)(nil)},
	{Pat: "GET /api/flows", Sum: "SAN Analytics flows (initiator to target) with their latency, paged.", Query: "fabric limit offset q range show switch", Resp: (*flowsResp)(nil)},
	{Pat: "GET /api/flows/luns", Sum: "One flow's per-LUN rows, read live from the switch.", Query: "fabric initiator port side switch vsan"},
	{Pat: "GET /api/fpin", Sum: "FPIN notices the arrays received.", Query: "limit since", Resp: (*fpinResp)(nil)},
	{Pat: "GET /api/freshness", Sum: "How fresh each source's data is.", Query: "site", Resp: (*freshnessResp)(nil)},
	{Pat: "GET /api/gameday", Sum: "Game days: scenarios and past runs."},
	{Pat: "GET /api/gameday/notes", Sum: "Lab games running now."},
	{Pat: "GET /api/gameday/plan", Sum: "The plan for a game day scenario.", Query: "fabric mode naa scenario vm"},
	{Pat: "GET /api/gameday/replay", Sum: "What SANset said about a VM over a past window.", Query: "from to vm"},
	{Pat: "POST /api/gameday/runs", Sum: "Start a game day run.", Body: (*startReq)(nil), Resp: (*gameView)(nil)},
	{Pat: "GET /api/gameday/runs/{id}", Sum: "One game day run.", Resp: (*gameView)(nil)},
	{Pat: "POST /api/gameday/runs/{id}/answer", Sum: "Answer a game day run.", Body: (*GameAnswer)(nil)},
	{Pat: "GET /api/gameday/runs/{id}/check", Sum: "Check a game day run's answer."},
	{Pat: "POST /api/gameday/runs/{id}/hint", Sum: "Ask for a hint in a game day run."},
	{Pat: "GET /api/gameday/runs/{id}/lab", Sum: "A lab run's steps and changes.", Resp: (*labView)(nil)},
	{Pat: "POST /api/gameday/runs/{id}/lab/apply", Sum: "Apply one confirmed lab change (lab systems only).", Body: (*struct {
		Step    int    "json:\"step\""
		Confirm string "json:\"confirm\""
	})(nil), Resp: (*labView)(nil)},
	{Pat: "POST /api/gameday/runs/{id}/lab/rollback", Sum: "Undo every open lab change of the run.", Resp: (*labView)(nil)},
	{Pat: "POST /api/gameday/runs/{id}/stop", Sum: "Stop a game day run.", Body: (*struct {
		Status string "json:\"status\""
	})(nil)},
	{Pat: "GET /api/groups", Sum: "Storage groups (PowerMax SGs, NetApp volumes, PowerFlex volumes) for pickers."},
	{Pat: "GET /api/groupstats", Sum: "Latency and load of PowerMax storage groups (g=array/sg, up to 200).", Query: "g slim", Resp: (*map[string]*VMStat)(nil)},
	{Pat: "GET /api/health/scores", Sum: "Health scores per object, paged.", Query: "color kind limit offset q site sort", Resp: (*healthResp)(nil)},
	{Pat: "GET /api/health/scores/{kind}/{name...}", Sum: "One object's health score with every deduction.", Resp: (*HealthScore)(nil)},
	{Pat: "GET /api/heatmap", Sum: "Latency heatmap of storage objects against their normal.", Query: "array limit min_iops offset platform range sort", Resp: (*heatmapResp)(nil)},
	{Pat: "GET /api/hosts", Sum: "ESXi hosts with their paths and VMs, paged.", Query: "cluster limit offset paths q site sort vc"},
	{Pat: "GET /api/hosts/{vc}/{name}", Sum: "One ESXi host: HBAs, paths, datastores and VMs.", Resp: (*topology.HostDetail)(nil)},
	{Pat: "GET /api/hosts/{vc}/{name}/aria-paths", Sum: "One host's path states from Aria.", Resp: (*ESXPaths)(nil)},
	{Pat: "GET /api/hosts/{vc}/{name}/ucs-links", Sum: "The UCS blade side of each HBA: VIC counters, IOM host port, the chassis' FI server ports.", Resp: (*HostBladeLinks)(nil)},
	{Pat: "GET /api/hosts/{vc}/{name}/target-ports", Sum: "The array target ports a host's paths reach, with their load.", Resp: (*PortPerf)(nil)},
	{Pat: "GET /api/hosts/{vc}/{name}/paths/io", Sum: "Per-path I/O of one ESXi host, as stored by the last cycle.", Query: "naa range"},
	{Pat: "GET /api/hosts/{vc}/{name}/paths/live", Sum: "Per-path I/O of one ESXi host, read now from vCenter.", Query: "naa"},
	{Pat: "GET /api/vsphere/vm-disks", Sum: "A VM's virtual disks: scsiX:Y, thin or thick, RDM mode, sharing (Read false: not read, needs a vCenter source).", Query: "vc vm", Resp: (*vmDisksResp)(nil)},
	{Pat: "GET /api/impact", Sum: "What breaks if an object goes down (maintenance impact).", Query: "access_offset cluster cvc kind limit redundancy_offset value"},
	{Pat: "GET /api/impact/pairs", Sum: "Two-failure sweep: pairs of objects whose loss cuts hosts off.", Query: "climit coffset kind limit nohba offset q site sort"},
	{Pat: "GET /api/incidents", Sum: "Incidents (grouped problems), paged.", Query: "limit offset q since sort state", Resp: (*incidentsResp)(nil)},
	{Pat: "GET /api/incidents/{id}", Sum: "One incident with its timeline and objects.", Resp: (*IncidentDetail)(nil)},
	{Pat: "POST /api/incidents/{id}/closeout", Sum: "Record what was confirmed and fixed on a closed incident.", Body: (*memory.CloseOut)(nil), Resp: (*memory.Record)(nil)},
	{Pat: "GET /api/incidents/{id}/layers", Sum: "Which layer of the path was at fault in an incident.", Resp: (*IncidentLayers)(nil)},
	{Pat: "GET /api/insights", Sum: "What stands out now: objects off normal, without asking about one VM.", Query: "days site", Resp: (*insightsResp)(nil)},
	{Pat: "GET /api/interop", Sum: "Interop (HCL) check of the estate's versions, paged.", Query: "cluster component limit offset page q site size verdict", Resp: (*interopResp)(nil)},
	{Pat: "POST /api/interop/docs/{id}/draft", Sum: "The model drafts interop rows from one document of the pack."},
	{Pat: "PUT /api/interop/drafts/{key}", Sum: "An admin confirms, rejects or resets an interop draft.", Body: (*iopReview)(nil)},
	{Pat: "POST /api/interop/import", Sum: "Import an interop file (CSV, JSON, Broadcom export) as a draft.", Query: "name"},
	{Pat: "DELETE /api/interop/pack", Sum: "Remove the uploaded interop pack (admin)."},
	{Pat: "POST /api/interop/pack", Sum: "Upload a signed interop pack (admin).", Query: "older"},
	{Pat: "GET /api/interop/rows", Sum: "The interop rows in use, paged.", Query: "component limit offset page q size"},
	{Pat: "GET /api/investigations", Sum: "Investigations, newest first.", Query: "incident"},
	{Pat: "POST /api/investigations", Sum: "Start an investigation.", Body: (*investigate.Request)(nil), Resp: (*map[string]string)(nil)},
	{Pat: "GET /api/investigations/{id}", Sum: "One investigation with its steps and findings.", Resp: (*investigate.Investigation)(nil)},
	{Pat: "POST /api/login", Sum: "Sign in (AD user name and password); sets the session cookie."},
	{Pat: "POST /api/logout", Sum: "Sign out."},
	{Pat: "GET /api/lunload", Sum: "Load of LUNs (l=naa, up to 200).", Query: "l", Resp: (*map[string]*VMStat)(nil)},
	{Pat: "GET /api/luns", Sum: "LUNs with their use, size and latency, paged.", Query: "array kind limit mingb offset pfvolume platform q site slow sort vc"},
	{Pat: "GET /api/luns/{naa}", Sum: "One LUN: where it lives, who uses it, can it be removed."},
	{Pat: "GET /api/luns/{naa}/device-latency", Sum: "One LUN's latency read now from its array.", Resp: (*DeviceLatency)(nil)},
	{Pat: "GET /api/luns/{naa}/netapp-qos", Sum: "A NetApp LUN's QoS policy (on the LUN or its volume), its use against the max, and misaligned writes.", Resp: (*LunQoS)(nil)},
	{Pat: "GET /api/luns/{naa}/health", Sum: "One LUN's health: group latency, paths and VMs.", Resp: (*DeviceHealth)(nil)},
	{Pat: "GET /api/luns/{naa}/latency", Sum: "One LUN's storage object latency with its normal band.", Query: "range"},
	{Pat: "GET /api/luns/{naa}/load", Sum: "One LUN's load over a range.", Query: "range", Resp: (*LunLoad)(nil)},
	{Pat: "GET /api/lunstats", Sum: "Latency of LUNs (l=naa, up to 200).", Query: "l slim", Resp: (*map[string]*VMStat)(nil)},
	{Pat: "GET /api/me", Sum: "Who is signed in, and whether they are an admin."},
	{Pat: "GET /api/memory", Sum: "Incident memory: counts, runbook candidates, recent writes.", Resp: (*memOverviewResp)(nil)},
	{Pat: "GET /api/memory/notes", Sum: "Engineers' notes on objects.", Query: "limit object q", Resp: (*notesResp)(nil)},
	{Pat: "POST /api/memory/notes", Sum: "Add a note on an object.", Body: (*memory.NoteIn)(nil), Resp: (*memory.Note)(nil)},
	{Pat: "DELETE /api/memory/notes/{id}", Sum: "Delete a note (its author or an admin).", Resp: (*map[string]bool)(nil)},
	{Pat: "GET /api/memory/runbooks", Sum: "Runbook candidates: confirmed incidents with one signature and fix."},
	{Pat: "GET /api/memory/runbooks/{key}", Sum: "One runbook draft.", Query: "draft format", Resp: (*runbookResp)(nil)},
	{Pat: "GET /api/memory/similar", Sum: "Past incidents built like this one.", Query: "case causes element incident limit vm", Resp: (*similarResp)(nil)},
	{Pat: "GET /api/neighbours", Sum: "Noisy neighbours: who shares a storage object with slow VMs.", Resp: (*neighboursResp)(nil)},
	{Pat: "GET /api/netapp/pressure", Sum: "NetApp headroom and consistency points per node.", Query: "cluster", Resp: (*naPressureResp)(nil)},
	{Pat: "GET /api/obj/{kind}", Sum: "One object page of any kind (LIF, igroup, masking view, ...).", Query: "range", Resp: (*ObjPage)(nil)},
	{Pat: "GET /api/ocp", Sum: "OpenShift summary: clusters, PVCs and backends.", Query: "site", Resp: (*topology.OCPSummary)(nil)},
	{Pat: "GET /api/ocp/pvcfull", Sum: "PVCs close to full.", Resp: (*pvcFullResp)(nil)},
	{Pat: "GET /api/ocp/pvs", Sum: "OpenShift persistent volumes, paged.", Query: "backend class cluster health limit ns offset q site sort"},
	{Pat: "GET /api/ocp/pvs/why", Sum: "Why one persistent volume is slow or unhealthy.", Query: "cluster pv", Resp: (*PVDiagnosis)(nil)},
	{Pat: "GET /api/ontap/events", Sum: "ONTAP EMS events, filtered by object.", Query: "active category cluster limit lun naa node offset q severity since sort svm volume", Resp: (*ontapEventsResp)(nil)},
	{Pat: "GET /api/ontap/volumes", Sum: "NetApp volumes for pickers.", Query: "cluster q"},
	{Pat: "GET /api/ontapstats", Sum: "Latency of Trident ontap-san volumes (v=, up to 200).", Query: "slim v", Resp: (*map[string]*OntapStat)(nil)},
	{Pat: "GET /api/openapi.json", Sum: "This API reference as OpenAPI 3.1."},
	{Pat: "GET /api/outliers", Sum: "Peer outliers: the host that sees a shared object much slower than its peers.", Resp: (*outliersResp)(nil)},
	{Pat: "GET /api/paths/latency", Sum: "Latency per path of a VM, host or LUN.", Query: "host limit lun offset vm window", Resp: (*PathLatencyResult)(nil)},
	{Pat: "GET /api/pflexstats", Sum: "Latency of PowerFlex volumes (v=system/volume, up to 200).", Query: "slim v", Resp: (*map[string]*VMStat)(nil)},
	{Pat: "POST /api/plan/check", Sum: "Check a change plan: what each step touches and what it could break.", Body: (*struct {
		Text string
		From time.Time
		To   time.Time
	})(nil), Resp: (*PlanResp)(nil)},
	{Pat: "GET /api/plans", Sum: "Saved change plans with their follow-up result."},
	{Pat: "POST /api/plans", Sum: "Save a checked change plan for the follow-up.", Body: (*struct {
		Text   string
		Ticket string
		From   time.Time
		To     time.Time
	})(nil)},
	{Pat: "DELETE /api/plans/{id}", Sum: "Delete a saved change plan.", Resp: (*map[string]bool)(nil)},
	{Pat: "GET /api/plans/{id}", Sum: "The follow-up of one saved plan: what was done, what regressed.", Resp: (*FollowReport)(nil)},
	{Pat: "GET /api/powerflex/state", Sum: "PowerFlex MDM cluster state, SDS maintenance and version, disks with an error state.", Query: "system", Resp: (*topology.DellState)(nil)},
	{Pat: "GET /api/powermax/alerts", Sum: "Open Unisphere alerts of the PowerMax arrays, worst first; says when they are not read.", Query: "array level limit", Resp: (*pmaxAlertsResp)(nil)},
	{Pat: "GET /api/powermax/slo", Sum: "Storage groups and their service level now: missed, within, no level, no target.", Query: "array desc limit offset q sort status", Resp: (*sloResp)(nil)},
	{Pat: "GET /api/powermax/slo/compliance", Sum: "Share of 5-minute intervals within the service level, per level, array and owner.", Query: "array days", Resp: (*sloCompliance)(nil)},
	{Pat: "GET /api/problems", Sum: "Critical problems for Home and the header count.", Query: "site", Resp: (*problemsResp)(nil)},
	{Pat: "GET /api/protection", Sum: "Replication and snapshot protection per object, paged.", Query: "limit offset owner platform q sort system", Resp: (*protResp)(nil)},
	{Pat: "GET /api/ransomware", Sum: "Ransomware signals from block storage (unreducible data, snapshot changes).", Query: "all", Resp: (*ransomSet)(nil)},
	{Pat: "GET /api/qos", Sum: "Every IOPS/MB/s limit in place (vCenter disks, NetApp QoS, PowerMax host I/O limits, PowerFlex, VAST), use now, VMs behind it, per vCenter and storage.", Query: "vc system platform state q site limit", Resp: (*QoSResp)(nil)},
	{Pat: "GET /api/qos/plan", Sum: "QoS tier plan: IOPS limit tiers that fit the VMs (30 days of 20 s peaks) and the VMs that need a look.", Query: "vc cluster system site tiers headroom fill days io limits tier1 tzo weekend look tier q nmin nmax sort desc offset limit", Resp: (*QoSPlanResp)(nil)},
	{Pat: "GET /api/qos/plan.csv", Sum: "The tier plan as one of the qos script's CSVs: file=tiers, vms (default) or exceptions.", Query: "file vc cluster system site tiers headroom fill days io limits tier1 tzo weekend"},
	{Pat: "GET /api/qos/plan/run", Sum: "The QoS daily analysis: when the plan in use was made, how long it took, progress of a run going now.", Resp: (*QoSRunStatus)(nil)},
	{Pat: "POST /api/qos/plan/run", Sum: "Run the QoS daily analysis again now (VictoriaMetrics reads only); answers the run's status.", Resp: (*QoSRunStatus)(nil)},
	{Pat: "GET /api/qos/plan/points", Sum: "Every VM in scope as one point for the tier editor: need, busiest sample, tier limits, in columns.", Query: "vc cluster system site tiers headroom fill days io limits tier1 tzo weekend", Resp: (*QoSPoints)(nil)},
	{Pat: "GET /api/reclaim", Sum: "Reclaim candidates (unused LUNs, stale RDMs, ...), paged.", Query: "kind limit offset q safe site sort where"},
	{Pat: "GET /api/reclaim/idle", Sum: "Idle storage: objects with no I/O for weeks, paged.", Query: "limit offset platform q site sort", Resp: (*idleResp)(nil)},
	{Pat: "GET /api/reclaim/netapp", Sum: "NetApp volumes to shrink or grow, paged.", Query: "dir limit offset q sort", Resp: (*naSizingResp)(nil)},
	{Pat: "GET /api/replication", Sum: "Replication pairs and their state, paged.", Query: "array kind limit offset q show sort", Resp: (*replResp)(nil)},
	{Pat: "GET /api/report", Sum: "The daily report (JSON or Markdown).", Query: "date format site tz", Resp: (*Report)(nil)},
	{Pat: "GET /api/rollouts", Sum: "Version rollouts by component, with fault rates before and after.", Query: "id", Resp: (*rolloutsResp)(nil)},
	{Pat: "POST /api/rollouts/note", Sum: "A three-line note about one rollout.", Body: (*struct{ ID string })(nil), Resp: (*map[string]string)(nil)},
	{Pat: "GET /api/rootcause/walk", Sum: "Root cause walk: the path layers checked in a window.", Query: "end incident site window", Resp: (*walkResp)(nil)},
	{Pat: "GET /api/search", Sum: "Search every object by name, WWN or NAA.", Query: "limit q"},
	{Pat: "GET /api/settings", Sum: "SANset's own settings, by section.", Resp: (*settingsResp)(nil)},
	{Pat: "POST /api/settings/auth/test", Sum: "Test sign-in settings without saving.", Resp: (*map[string]string)(nil)},
	{Pat: "POST /api/settings/game_lab/test", Sum: "Test a lab system's account without saving.", Body: (*struct {
		System   config.LabSystem "json:\"system\""
		Password string           "json:\"password\""
	})(nil)},
	{Pat: "GET /api/settings/metrics/stats", Sum: "The built-in VictoriaMetrics' size, free disk and ingest rate."},
	{Pat: "POST /api/settings/metrics/test", Sum: "Test a metrics section without saving.", Body: (*struct {
		Live config.MetricsLive "json:\"live\""
		typedCreds
	})(nil)},
	{Pat: "POST /api/settings/sources/test", Sum: "Sign in once to a source as the form shows it (typed password used for this test only, admin).", Body: (*struct {
		Source   SourceSetting "json:\"source\""
		Password string        "json:\"password\""
	})(nil)},
	{Pat: "GET /api/settings/netapp", Sum: "NetApp clusters found in Harvest's metrics.", Resp: (*netappFoundResp)(nil)},
	{Pat: "DELETE /api/settings/{section}", Sum: "Hand one settings section back to config.yaml (admin).", Query: "version", Body: (*struct {
		Version string          "json:\"version\""
		Value   json.RawMessage "json:\"value\""
	})(nil), Resp: (*settingsResp)(nil)},
	{Pat: "PUT /api/settings/{section}", Sum: "Save one settings section (admin).", Query: "version", Body: (*struct {
		Version string          "json:\"version\""
		Value   json.RawMessage "json:\"value\""
	})(nil), Resp: (*settingsResp)(nil)},
	{Pat: "GET /api/sites", Sum: "Sites and what belongs to each."},
	{Pat: "GET /api/sites/objects", Sum: "Every object that can carry a site, with its site now."},
	{Pat: "GET /api/sources", Sum: "Sources with their last pull, duration, calls and errors.", Resp: (*sourcesResp)(nil)},
	{Pat: "GET /api/summary", Sum: "Topology counts: VMs, hosts, LUNs, arrays, switches.", Query: "site"},
	{Pat: "GET /api/system/upgrade", Sum: "Upgrade status and history.", Resp: (*upgradeResp)(nil)},
	{Pat: "POST /api/system/upgrade", Sum: "Upload an upgrade bundle (admin).", Query: "name sample", Resp: (*upgradeStatus)(nil)},
	{Pat: "GET /api/system/upgrade/check", Sum: "Whether an upload of this size would be taken.", Query: "size"},
	{Pat: "GET /api/system/upgrade/parts/{id}", Sum: "The size held of an upload sent in parts.", Query: "name offset size"},
	{Pat: "PUT /api/system/upgrade/parts/{id}", Sum: "Send one part of an upload.", Query: "name offset size"},
	{Pat: "POST /api/system/upgrade/parts/{id}/finish", Sum: "Finish an upload sent in parts.", Query: "name offset size"},
	{Pat: "POST /api/system/upgrade/rollback", Sum: "Go back to the previous version (admin).", Resp: (*upgradeStatus)(nil)},
	{Pat: "GET /api/timemachine/{kind}/{key...}", Sum: "An object as it was at a past time.", Query: "at"},
	{Pat: "GET /api/triage", Sum: "Findings lifecycle: acknowledgements, snoozes, maintenance windows and audit.", Resp: (*triageResp)(nil)},
	{Pat: "POST /api/triage", Sum: "Acknowledge, assign or snooze a finding, or set a maintenance window.", Body: (*triageReq)(nil), Resp: (*triageResp)(nil)},
	{Pat: "GET /api/tuner", Sum: "Rule tuner: each threshold replayed over 30 days, with suggestions.", Resp: (*tunerResp)(nil)},
	{Pat: "POST /api/tuner/accept", Sum: "Accept a tuner suggestion."},
	{Pat: "POST /api/tuner/reject", Sum: "Reject a tuner suggestion."},
	{Pat: "GET /api/vaststats", Sum: "Latency of VAST volumes (v=, up to 200).", Query: "slim v", Resp: (*map[string]*VMStat)(nil)},
	{Pat: "GET /api/version", Sum: "This build's version."},
	{Pat: "GET /api/views", Sum: "Team views: saved list pages with their filters (path= one page).", Query: "path"},
	{Pat: "POST /api/views", Sum: "Save a team view {Name, Path, Query} (signed-in users).", Body: (*struct {
		Name  string
		Path  string
		Query string
		Watch bool
	})(nil)},
	{Pat: "DELETE /api/views/{id}", Sum: "Delete a team view (its owner or an admin).", Resp: (*map[string]bool)(nil)},
	{Pat: "GET /api/vms", Sum: "VMs with their latency and path state, paged.", Query: "array cluster director group host limit minlat offset problems q rdm site sort vc"},
	{Pat: "GET /api/vms/{vc}/{name}", Sum: "One VM: its disks and full SAN path."},
	{Pat: "GET /api/vms/{vc}/{name}/arrayview", Sum: "The array's view of a VM's storage over a range.", Query: "range"},
	{Pat: "GET /api/vms/{vc}/{name}/budget", Sum: "Where a VM's latency comes from, layer by layer, over time.", Query: "kind range", Resp: (*BudgetHistory)(nil)},
	{Pat: "GET /api/vms/{vc}/{name}/diagnosis", Sum: "Why a VM is slow: ranked causes with evidence.", Resp: (*Diagnosis)(nil)},
	{Pat: "GET /api/vms/{vc}/{name}/hops", Sum: "Health of each hop on a VM's path.", Resp: (*HopHealth)(nil)},
	{Pat: "GET /api/vms/{vc}/{name}/latency", Sum: "A VM's latency and IOPS series (every 20 s up to 24 h where the 20 s store has them).", Query: "range"},
	{Pat: "GET /api/vms/{vc}/{name}/live", Sum: "A VM's last 5 minutes (window=1h: last hour) from vCenter at 20 s.", Query: "check, window", Resp: (*VMLive)(nil)},
	{Pat: "GET /api/vms/{vc}/{name}/pflexlimits", Sum: "PowerFlex I/O limits each of a VM's PowerFlex disks has on its host, with the volume's last-hour peak (near limit at 90%).", Resp: (*PFLimits)(nil)},
	{Pat: "GET /api/vms/{vc}/{name}/rises", Sum: "What changed around a VM in the last hours (window 1h, 3h, 6h or 12h; default 6h).", Query: "window", Resp: (*VMRises)(nil)},
	{Pat: "GET /api/vmstats", Sum: "Latency and load of VMs (vm=vc/name, up to 200).", Query: "slim vm", Resp: (*map[string]*VMStat)(nil)},
	{Pat: "POST /api/whatif", Sum: "What if: the effect of moving or adding load.", Query: "site", Body: (*WhatIfReq)(nil), Resp: (*WhatIfResp)(nil)},
	{Pat: "GET /api/whatif/examples", Sum: "Example what-if questions for this estate.", Query: "site", Resp: (*[]WhatIfExample)(nil)},
	{Pat: "GET /api/whatif/options", Sum: "Objects a what-if can name.", Query: "limit q"},
	{Pat: "GET /healthz", Sum: "Liveness: the process answers."},
	{Pat: "GET /metrics", Sum: "SANset's own Prometheus metrics."},
	{Pat: "GET /readyz", Sum: "Readiness: a topology snapshot is loaded."},
	// Round 5 (docs/research/2026-12-10-ideas.md section F).
	{Pat: "GET /api/counts", Sum: "Every headline count (header pill, Home, menu badges) with its definition and the list it must match (docs/counts.md).", Query: "site"},
	{Pat: "GET /api/open-problems", Sum: "The open problems as Home lists them, folded into issues (docs/counts.md).", Query: "site"},
	{Pat: "GET /api/migrations", Sum: "Saved migrations from old to new arrays, with progress (docs/migration.md)."},
	{Pat: "POST /api/migrations", Sum: "Save a migration to track (old arrays, new arrays, scope)."},
	{Pat: "DELETE /api/migrations/{id}", Sum: "Delete a saved migration."},
	{Pat: "GET /api/migrations/{id}", Sum: "One migration: VMs on old, moved, split or gone; daily progress; paths and latency before vs after."},
	{Pat: "GET /api/migrations/{id}/csv", Sum: "One migration's VMs as CSV."},
	{Pat: "GET /api/powermax/telemetry", Sum: "Per Unisphere and array: poll, telemetry or fallback, and how fresh the stream is (docs/powermax-telemetry.md)."},
	{Pat: "GET /api/arrays/{name}/decommission", Sum: "What still uses an array before it can be removed: verdict and next steps by owner (docs/decommission.md).", Query: "platform"},
	{Pat: "GET /api/arrays/{name}/decommission/devices", Sum: "Every device of the decommission check, paged and filtered by I/O (busy, quiet, idle) and text; format=csv for all of them.", Query: "platform, io, q, offset, limit, format"},
	{Pat: "GET /api/capacity/headroom", Sum: "Performance headroom of directors, ports, nodes and pools: busy now, days to the limit, room for more hosts (docs/headroom.md).", Query: "kind platform array q state sort window offset limit"},
	{Pat: "GET /api/fabric/port-normals", Sum: "Switch and array ports off their hour-of-week normal (docs/port-normals.md).", Query: "kind fabric switch q offset limit"},
	{Pat: "GET /api/nvme/subsystems", Sum: "NVMe subsystems seen by the hosts, with path states (docs/nvme-paths.md).", Query: "q"},
	{Pat: "GET /api/nvme/paths", Sum: "NVMe/FC and NVMe/TCP paths per host and namespace, with ANA state.", Query: "nqn vc host naa state transport limit offset"},
	{Pat: "GET /api/nvme/hosts", Sum: "Hosts whose NVMe namespaces are on one usable controller or none, worst first.", Query: "limit offset"},
	{Pat: "GET /api/defchanges", Sum: "Upgrades seen per object and the number steps they explain; takeovers that are not upgrades (docs/definition-changes.md).", Query: "platform system status all"},
	{Pat: "POST /api/defchanges/dismiss", Sum: "An admin says a marked step was real (or marks it again)."},
	{Pat: "GET /api/triage/store", Sum: "Size and shards of the team state store (docs/triage.md)."},
	{Pat: "GET /api/sources/fields", Sum: "Expected vendor fields found or missing per source, and the pages a missing one empties (docs/field-checks.md).", Query: "source instance all"},
	{Pat: "GET /api/ticket", Sum: "An incident, check, VM verdict or investigation as a ticket: text and JSON (docs/tickets.md).", Query: "kind id object format"},
	{Pat: "GET /api/heatmap/patterns", Sum: "Rows hot at the same hour of the week in most of the last 4 weeks (docs/heatmap.md).", Query: "platform kind q limit"},
	{Pat: "GET /api/system/backups", Sum: "Settings backups the upgrade agents keep (docs/upgrades.md)."},
	{Pat: "GET /api/system/health", Sum: "SANset's own health: collector leader and its last changes, ConfigMap fill, disk free (docs/settings.md).", Resp: (*SelfHealth)(nil)},
	{Pat: "POST /api/system/backups/{id}/restore", Sum: "Restore a settings backup (admin); the state before is saved first."},
	{Pat: "GET /api/system/metrics-storage", Sum: "Metric storage per VictoriaMetrics copy: used, free, GB a day, days left, steady state at retention (docs/metrics-storage.md)."},
}
