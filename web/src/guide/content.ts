// The SANset guide: one source for the in-app Guide page (/guide, pages/GuidePage.tsx) and the standalone
// offline guide (docs/guide/index.html, built by docs/guide/build/standalone.cjs). No imports: the build
// script transpiles this file on its own.
//
// body: trusted HTML written here (never data from an API). Links to app pages are plain href="/path";
// the Guide page routes them, the standalone guide turns them into bold text.
// pages: the app paths this section explains; the header's ? button opens the section of the page you are on.
// shot: a screenshot key in docs/guide/shots (standalone guide only).

export type GuideSection = { id: string; title: string; body: string; pages?: string[]; shot?: string; caption?: string };
export type GuideGroup = { title: string; sections: GuideSection[] };

export const GUIDE_INTRO =
  "Everything you need to know to use SANset: what it is, the everyday jobs, every page, how it reads and judges the SAN, " +
  "and how to install, upgrade and look after it.";

export const GUIDE: GuideGroup[] = [
  {
    title: "Start",
    sections: [
      {
        id: "what",
        title: "What SANset is",
        body: `
<p>SANset reads the systems we already have and joins them into one picture. For every VM it knows every hop down to the
array device, and for every hop how busy and how fast it is:</p>
<p class="gd-path"><span>VM</span><span>ESXi host</span><span>HBA</span><span>Fabric interconnect</span><span>MDS switch port</span><span>Array port</span><span>Storage group or volume</span><span>LUN</span></p>
<p>It answers four questions on one page each: <b>why is it slow</b>, <b>what breaks if I take this down</b>,
<b>can I remove this LUN</b>, and <b>how much space is left</b>.</p>
<ul>
<li><b>Read-only everywhere.</b> Read-only or monitor accounts on every source. SANset never changes a vCenter, array or switch.
The one exception you must switch on yourself is lab mode in Game days, for lab systems only.</li>
<li><b>Offline.</b> No internet at install or at run time. Fonts, libraries and this guide are inside the program.</li>
<li><b>Grafana stays.</b> SANset keeps its numbers in VictoriaMetrics; Grafana reads them and alerts on them.</li>
</ul>
<p>Sources it reads: vCenter (directly, or kuparashit exports), Aria, Unisphere (PowerMax), PowerFlex, NetApp ONTAP
(directly, Unified Manager or Harvest), VAST, Cisco MDS switches, UCS Central and OpenShift.</p>`,
        shot: "home",
        caption: "Home: what needs you now, across the whole SAN.",
      },
      {
        id: "why",
        title: "Why we built it",
        body: `
<p>NetApp DII (Data Infrastructure Insights) does this job elsewhere, but it is a cloud service: its collector must reach
NetApp over the internet. Our site is air-gapped. Vendor tools each see one box: Unisphere the array, the MDS the fabric,
vCenter the host. None can say "this VM is slow because director FA-2D on that array is busy".</p>
<table>
<tr><th></th><th>Before</th><th>With SANset</th></tr>
<tr><td>A VM is slow</td><td>vCenter, Aria, Unisphere, the MDS CLI; match WWNs by hand. About an hour.</td><td>Open the VM. One verdict names the slow hop and who can fix it.</td></tr>
<tr><td>Remove a LUN</td><td>Check masking, every vCenter, RDMs, OpenShift, replication.</td><td>Open the LUN. Every user listed with a yes or no and why.</td></tr>
<tr><td>Reboot a switch or FI</td><td>Ask around, read zoning, guess.</td><td>Maintenance impact lists every VM that would lose its last path.</td></tr>
<tr><td>Capacity</td><td>A spreadsheet per array.</td><td>Every pool with its fill date, who uses it, and what to take back.</td></tr>
</table>`,
      },
      {
        id: "san101",
        title: "The SAN in two minutes",
        body: `
<p>For anyone new to storage networks. A VM's disk lives on an array in another room. Every read and write travels:</p>
<ol class="gd-steps">
<li><b>VM and ESXi host.</b> The host sends the I/O out through an <b>HBA</b> (a fibre card, address: WWPN). Each host has at least two.</li>
<li><b>Fabric interconnect (FI).</b> Blades in UCS chassis leave through FI A and FI B, over FC uplinks or SAN port-channels.</li>
<li><b>Fabrics A and B.</b> Two separate networks of Cisco MDS switches. Every host is on both, so one can fail. <b>Zoning</b> says which HBA may talk to which array port.</li>
<li><b>Array port.</b> PowerMax front-end ports (grouped into directors), NetApp FC LIFs on a node. When a director or node is too busy, everyone on it waits.</li>
<li><b>Container and LUN.</b> PowerMax storage groups, NetApp volumes, PowerFlex volumes, VAST views hold the LUNs. <b>Masking</b> (or an igroup) says which hosts see which LUN.</li>
</ol>
<p>A <b>path</b> is one route: one HBA, one fabric, one array port. A healthy LUN has 4 or more. <b>Latency</b> is how long one
write or read takes, in milliseconds; lower is better. NVMe/TCP and PowerFlex go over IP instead, with no HBA or switch port.</p>`,
      },
      {
        id: "first",
        shot: "guide",
        caption: "The Guide inside SANset. The ? button opens it at the page you are on.",
        title: "First five minutes",
        pages: ["/"],
        body: `
<ol class="gd-steps">
<li><b>Sign in</b> with your AD username (plain or user@domain) and password. Only the SANset groups get in.</li>
<li><a href="/">Home</a> shows what needs someone now, worst first, the morning brief, and a box per area.</li>
<li><b>Search</b> in the top bar (or press <kbd>/</kbd>): a VM, host, LUN or NAA, array, storage group, volume, switch port, WWPN, cluster or PVC. Part of a name works.</li>
<li>The <b>site picker</b> narrows every page to one data center. "All sites" shows everything.</li>
<li>Top right: <b>Read-only · inventory hh:mm</b> is the time of the topology, a <b>stale</b> badge names a late source, and the red count opens the open problems.</li>
<li>The <b>?</b> button opens this guide at the page you are on. The sun icon picks light, dark or automatic look.</li>
</ol>
<div class="gd-note"><b>Grey means not measured yet.</b> Right after a start, or when a source has not answered, SANset shows "not measured yet"
in grey. It never shows a green tick for something it has not checked.</div>
<div class="gd-note">Pages update on their own about once a minute while open. Every list filters, sorts and exports to CSV,
and the address keeps your filters, so you can paste a link to a colleague. <b>Team views</b> save a list's filters under a name for the whole team.</div>`,
      },
    ],
  },
  {
    title: "Everyday jobs",
    sections: [
      {
        id: "job-slow",
        title: "A VM is slow",
        pages: ["/vms"],
        body: `
<ol class="gd-steps">
<li>Search the VM and open it.</li>
<li>Read the <b>verdict</b> on top: slow now or not, how much slower than its own normal, the hop at fault, who can fix it, what to do.</li>
<li>The <b>SAN path</b> strip shows VM, host, FI, fabrics, array, container and LUNs, with the load on every hop. Red is where the time goes. Every box opens its own page.</li>
<li>Under the disk chart, <b>Where the latency comes from</b> splits the time into layers (VM and host, fabric, array) and names the layer that holds most of it.</li>
<li><b>Why it is slow</b> weighs every possible cause on every step, over the last 15 minutes and the worst of 24 hours, with confidence and side effects. It knows more than 90 causes across PowerMax, NetApp, PowerFlex, VAST, fabric, FI and host.</li>
<li><b>Copy report</b> or <b>Copy as ticket</b> to hand it over; <b>Investigate</b> to test every cause over a time window.</li>
</ol>
<p>Many slow at once? <a href="/vms">Hosts and VMs</a> groups the slow VMs by cause, so you fix one cause, not hundreds of tickets,
and an outbreak is one row on <a href="/incidents">Incidents</a>. "Likely causes" ranks the shared parts the slow VMs have in common.</p>`,
        shot: "vm",
        caption: "A slow VM: one verdict, the path with the slow hop, and the chart against its own normal.",
      },
      {
        id: "job-lun",
        title: "Can I remove this LUN?",
        pages: ["/luns"],
        body: `
<ol class="gd-steps">
<li>Search the NAA, device id, volume or storage group and open the LUN.</li>
<li>The <b>Remove?</b> chip answers it; <b>Can I remove it</b> says why: datastore, VMs, RDMs, hosts that still see it, OpenShift volumes, SRDF or SnapMirror, snapshots, recent I/O.</li>
<li>"No, in use": something reads it. "Check first": a copy or snapshot depends on it, or a source is missing. Only "Yes" is safe, and SANset never says yes while a source it needs did not answer.</li>
</ol>
<p>Freeing space in bulk: <a href="/reclaim">Reclaim and risks</a>. Retiring a whole array: the <b>Decommission check</b> on its array page.</p>`,
        shot: "lun",
        caption: "A LUN: who uses it, how fast it is, and the remove check.",
      },
      {
        id: "job-impact",
        title: "What breaks if I take this down?",
        pages: ["/impact", "/failure-pairs"],
        body: `
<ol class="gd-steps">
<li>Open <a href="/impact">Plan a change → Maintenance impact</a>, or press <b>Impact if down</b> / <b>Reboot impact</b> on a switch, FI, host or array page.</li>
<li>Pick what goes down: switch, switch port, FI, fabric, ESXi host, array, array port, director, or a PowerFlex SDS, pool or gateway.</li>
<li><b>VMs lose all paths</b> must be 0 before you go. <b>VMs on fewer paths</b> keep working with no spare until it is back. Copy the list into the change ticket.</li>
</ol>
<p>SANset follows masking and port groups, not just zoning, and checks routes through ISLs. What it cannot judge it says in one "Not counted" line.
<a href="/failure-pairs">Two failures</a> tries every pair of parts at once and lists clusters that are already one failure from an outage.</p>`,
        shot: "impact",
        caption: "Taking switch mds-a-01 down: the VMs that would lose all paths come first, each with the reason, then who runs on fewer paths.",
      },
      {
        id: "job-fabric",
        title: "Is the fabric healthy?",
        pages: ["/fabric", "/congestion", "/optics", "/switch-health", "/fabric-map", "/zones", "/devices", "/top-ports", "/port-normals", "/switch-inventory", "/switch-config"],
        body: `
<ol class="gd-steps">
<li>Open <a href="/fabric">Fabric</a>. Tabs in three groups. <b>Health</b>: fabrics and zones, congestion, optics, switch health. <b>Inventory</b>: fabric map, fabric interconnects, zones, end devices, switch inventory, switch configs. <b>Traffic</b>: top ports, ports off normal, SAN flows, path latency.</li>
<li>Click a switch. Its page has every port on one map, then tabs: ports, ISLs, optics, congestion, flows, health, log, config, changes. A port card says who drives its load and who suffers.</li>
<li><a href="/congestion">Congestion</a> splits waiting ports into the slow device that causes it (slow drain), the links that spread it, and the victims.</li>
<li><a href="/optics">Optics</a> finds weak light on an SFP before it drops frames. <a href="/port-normals">Ports off normal</a> compares every port with its own usual for this hour of the week.</li>
</ol>`,
        shot: "switch",
        caption: "One MDS switch: the port map coloured by problem, and every tab about it.",
      },
      {
        id: "job-fi",
        title: "Fabric interconnect ports",
        pages: ["/fabric/fi"],
        body: `
<p>SANset reads UCS Central (read-only) for each FI's FC uplinks, SAN port-channels, which uplink each vHBA is pinned to, and open faults.</p>
<ol class="gd-steps">
<li><a href="/fabric/fi">Fabric interconnects</a> lists every FI by domain; open one for its uplinks (state, speed, SFP), port-channels, pinning and faults.</li>
<li>UCS has no response time per port, so SANset reads the other end of each cable: the MDS port. The FI page shows that port's load, CRC errors and TxWait (slow drain on the FI side).</li>
<li>The FI is a step on every VM's path and in Why it is slow: a down uplink, an uneven port-channel, a busy MDS port behind it.</li>
<li>Before an FI reboot: <b>What breaks if this FI reboots</b> on its page.</li>
</ol>`,
        shot: "fi",
        caption: "One fabric interconnect: uplinks, port-channels, pinning, faults and the MDS side of each cable.",
      },
      {
        id: "job-capacity",
        title: "Capacity and reclaim",
        pages: ["/capacity", "/reclaim"],
        body: `
<ol class="gd-steps">
<li><a href="/capacity">Capacity</a>: every PowerMax SRP, PowerFlex pool, NetApp aggregate and VAST cluster: used, free, and the day it fills at its trend, with a range. Pools that grew suddenly are marked.</li>
<li>Tabs <b>Pools</b>, <b>Owners</b>, <b>Storage groups</b> and <b>Performance headroom</b> (how much more work each director, node and pool can take).</li>
<li>The owner of a storage group is who uses it: the OpenShift cluster and namespace on it, else the vSphere cluster whose hosts see it. Optional owner rules on Settings can name owners by group name instead.</li>
<li><a href="/reclaim">Reclaim and risks</a>: devices in no group, LUNs no host sees, released OpenShift volumes still holding space, unmapped PowerFlex volumes, LUNs with no I/O for 30 days, NetApp volumes too big or too small. Each row says if it is safe and why.</li>
</ol>`,
        shot: "capacity",
        caption: "Capacity: every pool and when it fills.",
      },
      {
        id: "job-qos",
        title: "QoS: IOPS limit tiers and limits in place",
        pages: ["/qos"],
        body: `
<ol class="gd-steps">
<li><a href="/qos">QoS</a>, tab <b>Tier plan</b>: each VM's need is its highest normal day of 20-second IOPS (Aria's peaks) in the last 30 days, plus 50%. The VMs fall into 4 tiers of IOPS limits (change the number, the headroom, the days, or type your own limits and press Check).</li>
<li><b>Need a look</b> lists VMs that went over their tier on many days, whose load changed for good, with one-off peaks, or whose vCenter disk limit is already below what they normally use. Download CSV gives every VM with its tier.</li>
<li>Tab <b>Limits in place</b>: every vCenter disk IOPS limit, NetApp QoS policy group, PowerMax host I/O limit, PowerFlex per-host volume limit and VAST view QoS, how close each runs to it now, and the VMs behind it. Limits holding I/O back come first.</li>
<li>Tabs <b>By vCenter</b> and <b>By storage</b>: the same per vCenter, cluster and array; "Limits ÷ usual" says how far the planned limits oversubscribe each system. SANset only reads: set limits in vCenter or on the array.</li>
</ol>`,
      },
      {
        id: "job-changed",
        title: "What changed?",
        pages: ["/history", "/events", "/rollouts", "/defchanges"],
        body: `
<p><a href="/history">What changed</a> lists every change SANset saw, newest first: logins, ports, zones, masking, storage groups,
devices, RDMs, datastores, VMs moving, hosts, PowerFlex mappings, OpenShift volumes, UCS, ONTAP events, versions, daily
switch configs, problems that appeared or cleared, and settings someone changed (QoS policy, PowerMax host I/O limit, queue depth, path policy).</p>
<ul>
<li>Every VM, host, LUN and switch page has its own <b>What changed</b> tab, and slow VMs show what changed on their path just before.</li>
<li>Rises are marked "usual at this hour" or "new rise", so a nightly backup is not a surprise.</li>
<li><a href="/events">Events</a>: what hosts and switches logged (QUEUE FULL, dead paths, port-monitor trips). <a href="/rollouts">Rollouts</a>: is a new firmware or ESXi build bringing more faults? <a href="/defchanges">Definition changes</a>: steps that come from a source upgrade, not the workload.</li>
</ul>`,
        shot: "history",
      },
      {
        id: "job-timemachine",
        title: "Look back: the time machine",
        body: `
<p>For a post-mortem ("what did this VM's path look like at 03:12 on Tuesday?"), the VM, ESXi host and LUN pages have
<b>View as of…</b>. Pick a time: a yellow banner shows you are in the past, with <b>Back to now</b>.</p>
<ul>
<li><b>Then vs now</b>: every field of the path that differs from today.</li>
<li><b>Storage path then</b>: the host it ran on, each LUN, field by field.</li>
<li><b>Latency around then</b>: 2 hours either side, with a line at the chosen time, and <b>who was hurting it</b>.</li>
</ul>
<p>It reads the change history and stored numbers; nothing is asked of a source.</p>`,
      },
      {
        id: "job-change",
        title: "Check a change ticket",
        pages: ["/change", "/whatif", "/migrations"],
        body: `
<ol class="gd-steps">
<li><a href="/change">Check a change</a>: paste the plan as written and the ticket number. SANset finds every object in it, says what each step touches, what the plan misses (a host losing its last path, steps in the wrong order) and the quietest window.</li>
<li>After the change, the same page shows what really changed on those objects.</li>
<li><a href="/whatif">What if</a>: move, clone or grow a workload and see what it does to pools, ports and ISLs, line by line.</li>
<li><a href="/migrations">Migrations</a>: moving off old arrays: what moved, what is left, and what got slower after the move.</li>
</ol>`,
        shot: "change",
      },
      {
        id: "job-ask",
        title: "Ask and investigate",
        pages: ["/ask", "/investigations", "/incidents"],
        body: `
<p><a href="/ask">Ask SANset</a> takes a question in plain words ("what is slow right now?", "who uses SG_ORA_RAC?") and answers
from SANset's data with tables and links. With the site's model gateway it understands free text; without it, it still answers the common questions.</p>
<p><a href="/investigations">Investigations</a> takes a complaint ("payroll slow since Tuesday, worst at 02:00") or an incident, gathers the
evidence, tests each cause (array, fabric, host, workload, change) and gives the likely one, its confidence, and what SANset cannot see.</p>
<p><a href="/incidents">Incidents</a> groups problems that started together on one part of the SAN, with what fixed similar ones.</p>
<div class="gd-note">The numbers always come from SANset's own rules. A model only reads your words; it cannot change a verdict. Every model call is on Settings → AI activity.</div>`,
        shot: "ask",
      },
      {
        id: "job-morning",
        title: "The morning check",
        pages: ["/report", "/wall", "/sources"],
        body: `
<ol class="gd-steps">
<li><a href="/">Home</a>: anything red? The brief lists what is new since yesterday.</li>
<li><a href="/report">Daily report</a>: one printable page (slow storage, new findings, changes, capacity). Print to PDF; <b>Estate export</b> gives the whole estate as an Excel workbook.</li>
<li><a href="/sources">Sources</a>: is every source fresh? A late source makes pages that need it say so.</li>
<li><a href="/checks">Setup checks</a>: new findings. Acknowledge, assign, snooze, or set a maintenance window.</li>
</ol>
<p><a href="/wall">Wall screen</a> is one full-screen page for the NOC wall: open problems and incidents in large type, updating on its own.</p>`,
        shot: "report",
      },
      {
        id: "job-alert",
        shot: "alerts",
        caption: "Alert drafts: a rule in plain words, how often it would have fired, ready for Grafana.",
        title: "Make or tune a Grafana alert",
        pages: ["/alerts", "/tuner"],
        body: `
<ol class="gd-steps">
<li><a href="/alerts">Alert drafts</a>: write the alert in words or use the form. SANset replays it over 30 days and says how often it would have fired: never, quiet, ok or noisy.</li>
<li>Copy the Grafana rule it writes into Grafana. Alerting stays in Grafana.</li>
<li><a href="/tuner">Tune rules</a>: thresholds the team keeps snoozing get a backtested new value that still catches every confirmed incident. An admin accepts or rejects.</li>
</ol>
<p>A ready Grafana pack (dashboards and alert rules for SANset's numbers) ships with the install.</p>`,
      },
      {
        id: "job-gameday",
        title: "Practise: game days",
        pages: ["/gameday"],
        body: `
<p><a href="/gameday">Game days</a> train the team on real-looking storage problems and score the answer (cause, where, fix, time).</p>
<ul>
<li><b>Simulated.</b> SANset lays a made-up problem over its real numbers for one VM's path. Only your browser tab sees it (a red bar says so); everyone else sees the normal SANset, and nothing is written anywhere. <b>Detective</b> hides the verdict for extra points.</li>
<li><b>Real lab.</b> You (or a colleague as game master) make the problem on test gear with commands SANset fills in, each with Copy and an Undo. Other users see "practice in progress", and incidents on those objects are tagged practice.</li>
<li><b>Lab mode</b> (off by default, Settings → Game lab): SANset makes the change itself on lab systems only, with lab-only accounts, after a person confirms, and undoes it on its own.</li>
</ul>
<p>After each game, SANset's own scorecard shows whether and when its diagnosis named the cause.</p>`,
        shot: "gameday",
      },
    ],
  },
  {
    title: "Every page",
    sections: [
      {
        id: "pages-menu",
        title: "The menu",
        body: `
<p>Five parts. Pages about one thing share one menu entry and show each other as tabs; every page keeps its own address.</p>
<table>
<tr><th>Menu</th><th>What is there</th></tr>
<tr><td>Start here</td><td>Home, Incidents, Investigations, Ask SANset, Daily report, Wall screen.</td></tr>
<tr><td>Find</td><td>Hosts and VMs, LUNs, Arrays, NVMe paths, OpenShift volumes.</td></tr>
<tr><td>Across the SAN</td><td><b>Why slow</b> (heatmap, health scores, slowly getting worse, noisy neighbours, array ports, workload changes), <b>Fabric</b>, <b>Risks</b> (setup checks, replication, ransomware signals, two failures, interop, advisories), <b>Capacity</b> (capacity, reclaim).</td></tr>
<tr><td>Change and maintenance</td><td><b>What changed</b> (changes, events, rollouts, definition changes), <b>Plan a change</b> (check a change, what if, maintenance impact, migrations), Game days.</td></tr>
<tr><td>System</td><td>Sources, <b>Alerts</b> (alert drafts, tune rules), <b>Settings</b> (settings, API reference), Guide.</td></tr>
</table>`,
      },
      {
        id: "pages-find",
        title: "Find: VMs, hosts, LUNs, arrays",
        pages: ["/arrays", "/nvme", "/ocp"],
        body: `
<ul>
<li><a href="/vms">Hosts and VMs</a>: every VM and ESXi host with latency, IOPS, datastores, RDMs and fabrics; slow VMs grouped by cause. The VM page has the verdict, the SAN path, disk and CPU charts (vCenter's 20-second numbers for the last hour where vCenter is read directly), disks, HBAs and changes. The host page has its HBAs per fabric, FI, VMs and paths.</li>
<li><a href="/luns">LUNs</a>: every LUN with its own latency and IOPS, who uses it, and the remove check.</li>
<li><a href="/arrays">Arrays</a>: every PowerMax, PowerFlex, NetApp and VAST system: groups or volumes, capacity, front end, replication, hosts, changes, and the decommission check.</li>
<li><a href="/nvme">NVMe paths</a>: NVMe/FC and NVMe/TCP subsystems the hosts connect to, their namespaces and each path's state.</li>
<li><a href="/ocp">OpenShift volumes</a>: every PVC on every cluster, the storage behind it (PowerMax, PowerFlex, NetApp, VAST), and claims nearly full or barely used.</li>
</ul>`,
        shot: "vms",
      },
      {
        id: "pages-objects",
        shot: "array",
        caption: "One array page: health line, tiles and the same tabs on every platform.",
        title: "Object pages",
        body: `
<p>Every storage object has its own page, in the same shape for every vendor: where it sits, a plain verdict, its numbers with charts
(now, average, peak and its own normal, against its limit), problems, facts, what sits in it (busiest first, ending with the VMs on it), and what SANset cannot see.</p>
<table>
<tr><th>Idea</th><th>NetApp</th><th>PowerMax</th><th>PowerFlex</th><th>VAST</th></tr>
<tr><td>Array</td><td>cluster</td><td>array</td><td>system</td><td>cluster</td></tr>
<tr><td>Tenant</td><td>SVM</td><td>-</td><td>protection domain</td><td>tenant</td></tr>
<tr><td>Pool</td><td>aggregate</td><td>SRP</td><td>storage pool</td><td>cluster</td></tr>
<tr><td>Controller</td><td>node</td><td>director</td><td>SDS</td><td>CNode</td></tr>
<tr><td>Array port</td><td>FC LIF</td><td>front-end port</td><td>(IP)</td><td>(IP)</td></tr>
<tr><td>Container (carries QoS or I/O limit)</td><td>volume</td><td>storage group</td><td>-</td><td>view</td></tr>
<tr><td>LUN</td><td>LUN</td><td>device</td><td>volume</td><td>block volume</td></tr>
<tr><td>Host connection</td><td>igroup and LUN map</td><td>initiator group, masking view</td><td>SDC</td><td>host</td></tr>
</table>
<p>Click any of these names on a path, list or chart to open its page.</p>`,
      },
      {
        id: "pages-whyslow",
        title: "Why slow",
        pages: ["/heatmap", "/health", "/decay", "/neighbours", "/array-ports", "/workload"],
        body: `
<ul>
<li><a href="/heatmap">Latency heatmap</a>: which arrays and groups were slow, and when.</li>
<li><a href="/health">Health scores</a>: one score per array, switch and host, worst first.</li>
<li><a href="/decay">Slowly getting worse</a>: what crept worse over 5 weeks against its own past, which alerts never catch.</li>
<li><a href="/neighbours">Noisy neighbours</a>: who uses too much of a shared port or pool, and who suffers.</li>
<li><a href="/array-ports">Array ports</a>: how busy every NetApp FC port and LIF, PowerMax front-end port and director is, now and hour by hour.</li>
<li><a href="/workload">Workload changes</a>: objects whose I/O pattern changed ("writes went from 30% to 85%, now busy 01:00-04:00"), and which look alike.</li>
</ul>`,
        shot: "heatmap",
      },
      {
        id: "pages-fabric",
        title: "Fabric",
        pages: ["/flows", "/paths"],
        body: `
<ul>
<li><b>Health:</b> <a href="/fabric">Fabrics and zones</a> (problem ports and A/B symmetry), <a href="/congestion">Congestion</a>, <a href="/optics">Optics</a>, <a href="/switch-health">Switch health</a> (CPU, memory, crashes, locks).</li>
<li><b>Inventory:</b> <a href="/fabric-map">Fabric map</a> (switches and ISLs per site), <a href="/fabric/fi">Fabric interconnects</a>, <a href="/zones">Zones</a>, <a href="/devices">End devices</a> (who is logged in, who is in no zone), <a href="/switch-inventory">Switch inventory</a> (model, serial, release, modules, licences, free ports), <a href="/switch-config">Switch configs</a> (daily backup, what changed, where switches differ that should match).</li>
<li><b>Traffic:</b> <a href="/top-ports">Top ports</a>, <a href="/port-normals">Ports off normal</a>, <a href="/flows">SAN flows</a> (latency the switch measures per host-to-array flow, where SAN Analytics is on), <a href="/paths">Path latency</a> (slow or uneven paths: in the array, or on the path).</li>
</ul>`,
        shot: "fabric-map",
        caption: "Fabric map: switches and ISLs per site and fabric.",
      },
      {
        id: "pages-risks",
        title: "Risks",
        pages: ["/checks", "/replication", "/ransomware", "/interop", "/advisories"],
        body: `
<ul>
<li><a href="/checks">Setup checks</a>: hosts on one fabric, single HBAs, zones with no login, multipathing not Round Robin, vHBAs all on one FI, and more. Acknowledge, assign, snooze, ignore with a reason, or set maintenance windows.</li>
<li><a href="/replication">Replication</a>: SRDF and SnapMirror in sync, snapshots piling up, and what has no copy at all.</li>
<li><a href="/ransomware">Ransomware signals</a>: groups whose data suddenly stopped compressing, and NetApp ransomware protection.</li>
<li><a href="/failure-pairs">Two failures</a>: pairs of parts that together cut VMs off.</li>
<li><a href="/interop">Interop</a>: is each host's HBA driver, firmware, ESXi build and UCS release on the vendors' lists for the arrays and switches it uses? <a href="/advisories">Advisories</a>: vendor bugs and end-of-support dates for the versions we run. Both come from signed packs carried in from the connected side.</li>
</ul>`,
        shot: "checks",
      },
      {
        id: "pages-system",
        title: "System pages",
        pages: ["/api-docs"],
        body: `
<ul>
<li><a href="/sources">Sources</a>: every source's last success, lag, calls and problems; an answer that changed shape; certificates and contracts that end soon.</li>
<li><a href="/settings">Settings</a>: below. <a href="/api-docs">API reference</a>: every API route for scripts and Grafana.</li>
<li>The team's Claude Code brain can use SANset through its MCP server (read-only tools); team notes from the brain show beside problems.</li>
</ul>`,
        shot: "sources",
      },
    ],
  },
  {
    title: "How it works",
    sections: [
      {
        id: "how",
        title: "The parts",
        body: `
<ul>
<li><b>One program, three jobs.</b> <code>sanset collector</code> reads the sources; <code>sanset api</code> serves the web app, the API and the MCP server; <code>sanset probe</code> tests one read-only pull per source.</li>
<li><b>Topology</b> (who connects to what) is one SQLite file built by the collector after each inventory read, and copied to every api pod with a checksum. No database server.</li>
<li><b>Numbers</b> (latency, IOPS, busy %, errors, capacity) go to two copies of VictoriaMetrics, each kept a year. Grafana reads the same store.</li>
<li><b>Three nodes.</b> Two collectors (one active, the other takes over), three api pods (one per node). Any one node can go down; the web app keeps working.</li>
</ul>
<table>
<tr><th>What</th><th>How often</th></tr>
<tr><td>VMs, hosts, datastores, paths</td><td>vCenter: changes every 5 minutes, full read daily. kuparashit: every new export.</td></tr>
<tr><td>Storage groups, masking, zones, logins, capacity</td><td>Hourly, or Refresh now</td></tr>
<tr><td>Latency, IOPS, MB/s, port errors, faults</td><td>Every 5 minutes (vCenter: 20-second samples)</td></tr>
<tr><td>Versions, firmware, licences, switch configs</td><td>Daily</td></tr>
<tr><td>One device, one path, a live check</td><td>When you open it</td></tr>
</table>`,
      },
      {
        id: "how-sources",
        title: "Sources and what each gives",
        body: `
<table>
<tr><th>Source</th><th>Gives</th></tr>
<tr><td>vCenter (direct, read-only role)</td><td>VMs, hosts, datastores, HBA WWNs, every path and its state, 20-second VM and host numbers, CPU.</td></tr>
<tr><td>kuparashit exports</td><td>VMs, hosts, datastores and LUNs per vCenter, when vCenter is not read directly.</td></tr>
<tr><td>Aria</td><td>VM, host, HBA and LUN latency and IOPS (5-minute averages and peaks), DAVG/KAVG.</td></tr>
<tr><td>Unisphere 10.1+</td><td>PowerMax arrays, storage groups, devices, masking, front-end ports and directors, SRDF, capacity, performance.</td></tr>
<tr><td>NetApp ONTAP</td><td>Read directly, through Unified Manager, or from Harvest (found on its own): clusters, SVMs, volumes, LUNs, LIFs, igroups, QoS, headroom, events.</td></tr>
<tr><td>PowerFlex</td><td>Systems, pools, volumes, SDS, SDCs, rebuilds, performance.</td></tr>
<tr><td>VAST (VMS)</td><td>Clusters, CNodes, views, block volumes and hosts, for OpenShift volumes on VAST.</td></tr>
<tr><td>Cisco MDS (NX-API)</td><td>Ports, logins, zones, ISLs, optics, congestion counters, health, configs, SAN Analytics flows.</td></tr>
<tr><td>UCS Central</td><td>FIs, uplinks, port-channels, vHBA pinning, faults.</td></tr>
<tr><td>OpenShift</td><td>PVs and PVCs, their CSI volumes, nodes.</td></tr>
</table>
<p>Any source can be missing: pages that need it say so in one line and show the rest.</p>`,
      },
      {
        id: "how-judges",
        title: "How SANset judges slow and normal",
        body: `
<ul>
<li><b>Slow</b> means over the slow limit (Settings → Thresholds, 5 ms by default) and well above its own normal.</li>
<li><b>Normal</b> is the object's own 4 weeks, for the same hour of the week once it has enough history; under 3 days it says "normal not known yet".</li>
<li>PowerMax and NetApp measure latency inside the array, so fabric delay never shows there: a slow array puts the cause in the array, a slow VM with a normal array puts it in the fabric or host.</li>
<li>A verdict names one cause and its confidence, lists other contributors and side effects, and says what SANset cannot see. It is the same rule on the VM page, Home, Ask and the brain.</li>
</ul>`,
      },
      {
        id: "how-safe",
        title: "Gentle and gap-free",
        body: `
<ul>
<li><b>One reader per source</b>, a fixed call budget, a deadline per cycle, and sources staggered across the 5 minutes.</li>
<li><b>Slows down by itself</b> when a source says it is busy (half rate, then half again), with a circuit breaker. Live reads from the web app are capped at 30 a minute per source and shared.</li>
<li><b>No gaps.</b> Numbers carry the source's own time. After an outage SANset refills from Aria and Unisphere history; ONTAP, MDS and PowerFlex counters cover the gap on their own. A checker compares expected and stored samples every 5 minutes.</li>
<li><b>No false alarms from a failed read.</b> Objects of a source that did not answer are kept as last seen and not counted as removed; changes are compared only where both reads were whole.</li>
</ul>`,
      },
      {
        id: "how-state",
        title: "Where SANset keeps things",
        body: `
<table>
<tr><th>What</th><th>Where</th></tr>
<tr><td>Numbers</td><td>VictoriaMetrics, two copies, one year.</td></tr>
<tr><td>Topology and 90 days of change history</td><td>topology.db, rebuilt by the collector, copied to every api pod.</td></tr>
<tr><td>Settings changed in the UI</td><td>A settings overlay on top of config.yaml, kept in the cluster and in every upgrade backup.</td></tr>
<tr><td>Incidents, notes, team views, plans, migrations, games</td><td>SANset's own state in the cluster, saved before and restored after an upgrade or rollback.</td></tr>
<tr><td>Passwords and tokens</td><td>Kubernetes Secrets. Never shown in the UI or logs.</td></tr>
</table>`,
      },
    ],
  },
  {
    title: "Run it",
    sections: [
      {
        id: "install",
        title: "Install",
        body: `
<p><b>You need:</b> 3 RHEL 8 or 9 VMs (16 vCPU, 32 GB fully reserved, 600 GB on flash, DRS anti-affinity, static IPs on one subnet, NTP, swap off),
one free IP for the web app, read-only accounts per source, and AD groups for SANset users and admins.</p>
<p>The install zip <code>sanset-install-&lt;version&gt;.zip</code> holds everything: k3s, images, the Helm chart, Helm, the SELinux policy, this guide.
Nothing is downloaded. Open it on a desk, copy <code>sanset-bundle-&lt;version&gt;.tar.gz</code> to node 1 (the nodes only need <code>tar</code>).</p>
<pre><code>tar xzf sanset-bundle-&lt;version&gt;.tar.gz &amp;&amp; cd sanset-bundle-&lt;version&gt;
cp cluster.env.example cluster.env           # 3 node IPs, the UI address, network card
cp site-values.example.yaml site-values.yaml # AD sign-in, sources (can be done later in Settings)
sudo ./install.sh check                      # on each node: fix every FAIL
sudo ./install.sh cluster                    # on node 1; safe to run again</code></pre>
<p><code>cluster</code> checks every node, installs k3s on node 1 and joins nodes 2 and 3 (over SSH, or prints one line to paste on each with <code>JOIN=manual</code>),
loads the images, installs SANset and prints <b>ALL GOOD</b> or what to look at. About 10 minutes to the first page.
Passwords: one file each in <code>CREDENTIALS_DIR</code>; CA certificates in <code>CA_DIR</code>; the web app's certificate in <code>TLS_CERT</code>/<code>TLS_KEY</code>.
<code>offline-install.md</code> in the zip lists every problem we know (SELinux, firewalld, clocks, certificates, disk) and its fix.</p>`,
      },
      {
        id: "firstrun",
        shot: "settings-sites",
        caption: "Settings, Sites: each data center, its name patterns, and what lands where.",
        title: "First run on site",
        body: `
<ol class="gd-steps">
<li><b>Probe</b> each source: <code>sanset probe -config config.yaml -format markdown</code>. One read-only pull per source: time, objects, calls, and any field SANset expects but did not find.</li>
<li><b>Add the sources</b> on Settings → Sources. Address, account and password are enough: SANset finds the version, kind and the rest on its own. <b>Test connection</b> before saving.</li>
<li><b>Set the sites</b> on Settings → Sites: name patterns per data center and each source's site. The preview shows where everything lands.</li>
<li>Wait a few minutes for the topology and about 10 for numbers. Until then pages say "not measured yet". A source with a wrong address does not hold up the rest.</li>
<li>Look over Setup checks and Reclaim once: the first findings are the estate as found.</li>
</ol>`,
      },
      {
        id: "settings",
        title: "Settings",
        pages: ["/settings"],
        body: `
<p>Settings change only what SANset reads and how it judges it, never a source. Members of the admin AD groups can save; changes apply within a minute, without a restart.
Settings → History lists the last 30 changes and who made them.</p>
<table>
<tr><th>Group</th><th>Sections</th></tr>
<tr><td>Sources</td><td><b>Sources</b> (add, edit, pause, remove; test connection), <b>Sites</b>, <b>NetApp</b> (which clusters and SVMs to watch or leave out), <b>Metrics</b> (built-in or our existing VictoriaMetrics, where Harvest is).</td></tr>
<tr><td>Rules and thresholds</td><td><b>Thresholds</b> (what is slow or busy), <b>Golden rules</b> (switch config sections that must match), <b>End dates</b> (licences and contracts).</td></tr>
<tr><td>People and owners</td><td><b>Owners</b> (optional owner rules), <b>Tickets</b> (how Copy as ticket words a ticket), <b>Sign-in</b> (AD servers, allowed and admin groups; saving needs a test sign-in).</td></tr>
<tr><td>AI</td><td><b>AI gateway</b> (the on-site model), <b>AI activity</b> (every model call), <b>Brain</b> (the team's GitLab brain and its MCP servers).</td></tr>
<tr><td>System</td><td><b>Version and upgrades</b>, <b>Game lab</b> (may lab games change lab systems), <b>History</b>.</td></tr>
</table>`,
        shot: "settings",
      },
      {
        id: "upgrade",
        shot: "settings-system",
        caption: "Settings, System: the installed version and the upgrade upload.",
        title: "Upgrades",
        body: `
<p>One signed file per release, the same file used to install. Upload it on <b>Settings → Version and upgrades</b>, or on any node:</p>
<pre><code>sudo sanset-upgrade apply sanset-bundle-v1.5.0.tar.gz
sudo sanset-upgrade status
sudo sanset-upgrade rollback        # back to the version before</code></pre>
<p>It checks the signature, the cluster, and that the new version can read our settings; loads the images on all 3 nodes; backs up etcd,
Helm values, settings and SANset's own state; rolls the pods one node at a time with no downtime; checks health; and goes back by itself if anything fails.
Any newer version can be installed straight away.</p>`,
      },
      {
        id: "ops",
        title: "Keeping it healthy",
        body: `
<ul>
<li><a href="/sources">Sources</a> shows each source's last success and lag. Grafana alert: <code>sanset_source_last_success_timestamp</code> older than 15 minutes (in the Grafana pack).</li>
<li><code>sudo ./install.sh status</code> prints nodes, etcd, pods, volumes and the web app check. <code>sudo ./install.sh support</code> collects logs from all nodes into one file, with secrets cut out.</li>
<li>k3s keeps an etcd snapshot every 6 hours for 7 days. One node down: everything keeps working. Two down: the cluster waits until one is back.</li>
<li>Disk filling: lower VictoriaMetrics retention in the values, or move <code>/var/lib/rancher</code> to a larger volume.</li>
</ul>`,
      },
    ],
  },
  {
    title: "Help",
    sections: [
      {
        id: "faq",
        title: "FAQ",
        body: `
<dl class="gd-faq">
<dt>Can SANset change anything on an array, switch or vCenter?</dt>
<dd>No. Its accounts are read-only and its clients refuse writes. Only Game days lab mode, which you switch on for lab systems, makes a change, confirmed by a person and undone by SANset.</dd>
<dt>Does it need the internet?</dt>
<dd>No. Nothing at install, nothing at run time. A model gateway, if set, is the site's own.</dd>
<dt>How fresh is the data?</dt>
<dd>Numbers every 5 minutes (vCenter 20 seconds), topology hourly or on change. The top bar shows the inventory time and any late source.</dd>
<dt>A source is down. What happens?</dt>
<dd>Pages that need it say so and keep the rest. Its objects stay as last seen. When it is back SANset refills the gap where the source keeps history.</dd>
<dt>Why "fewer paths" on a VM?</dt>
<dd>An HBA is not logged in, a zone or masking entry is missing, or a path is dead. The SAN path on the host or VM page shows which.</dd>
<dt>Why does the remove check say "No" for a LUN I know is free?</dt>
<dd>Something still sees it: a host in masking, a stale RDM, an OpenShift volume, a copy. The reason is on the LUN page.</dd>
<dt>Does it slow down Unisphere, vCenter or the switches?</dt>
<dd>No. One reader per source, a call budget, and it halves its rate when a source is busy. vCenter is asked only the counters SANset uses, a few calls per 5 minutes.</dd>
<dt>Same VM name in two vCenters, same LUN name on two arrays?</dt>
<dd>SANset always keys by vCenter plus name, and array plus name, so both show.</dd>
<dt>Who can sign in and change settings?</dt>
<dd>Members of the allowed AD groups sign in; members of the admin groups change settings.</dd>
</dl>`,
      },
      {
        id: "glossary",
        title: "Words",
        body: `
<table>
<tr><td><b>HBA, WWPN</b></td><td>The fibre card in a server, and its address.</td></tr>
<tr><td><b>FI</b></td><td>UCS fabric interconnect. Blades' vHBAs leave through FI A and FI B.</td></tr>
<tr><td><b>Fabric A / B</b></td><td>Two separate switch networks, so one can fail.</td></tr>
<tr><td><b>Zoning, masking, igroup</b></td><td>Switch rule (which HBA talks to which array port); array rules (which hosts see which LUNs).</td></tr>
<tr><td><b>LUN, device, NAA</b></td><td>One disk as the host sees it, as the array names it, and its global id.</td></tr>
<tr><td><b>Storage group, volume, view</b></td><td>The container that holds LUNs and carries QoS or an I/O limit (PowerMax, NetApp, VAST).</td></tr>
<tr><td><b>Director, node, LIF</b></td><td>The array's front end: what serves the ports.</td></tr>
<tr><td><b>SRP, aggregate, pool</b></td><td>Where the space and disk work come from.</td></tr>
<tr><td><b>RDM</b></td><td>An array LUN given straight to a VM.</td></tr>
<tr><td><b>Latency, IOPS</b></td><td>Time for one I/O in ms (lower is better); I/Os per second.</td></tr>
<tr><td><b>Slow drain, TxWait</b></td><td>A device that takes frames too slowly makes the switch wait for credits, hurting others.</td></tr>
<tr><td><b>Optic, SFP</b></td><td>The light module in a port. Low light means a dirty or failing link.</td></tr>
<tr><td><b>PVC</b></td><td>An OpenShift volume claim: a container's disk.</td></tr>
<tr><td><b>Topology</b></td><td>Who is connected to what, at one moment.</td></tr>
</table>`,
      },
    ],
  },
];

/** The section that explains an app path: the longest page prefix that matches. */
export function guideFor(path: string): string | undefined {
  let best: { id: string; len: number } | undefined;
  for (const g of GUIDE) for (const s of g.sections) for (const p of s.pages ?? []) {
    const hit = p === "/" ? path === "/" : path === p || path.startsWith(p + "/");
    if (hit && (!best || p.length > best.len)) best = { id: s.id, len: p.length };
  }
  if (best) return best.id;
  if (path.startsWith("/o/")) return "pages-objects";
  if (path.startsWith("/hosts/")) return "pages-find";
  return undefined;
}
