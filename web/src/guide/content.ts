// The SANset guide: one source for the Guide page (/guide, pages/GuidePage.tsx, its own look, outside the app
// shell) and the offline guide (docs/guide/index.html, built by docs/guide/build/standalone.cjs). No imports.
//
// Gilad 2026-12-12: short and focused. What SANset does in a few lines, then HOW: one card per job, with
// "use it when", 3 to 5 steps and one tip. Keep it that way: add a job card, not long text.
//
// body: trusted HTML written here (never API data). Links to app pages are plain href="/path": the Guide page
// opens them, the offline guide shows them as bold page names.
// pages: the app paths this section explains; the ? button in the top bar opens the section for the page you are on.
// when: one line, "Use it when ...". shot: a screenshot key in docs/guide/shots (offline guide only).

export type GuideSection = { id: string; title: string; when?: string; body: string; pages?: string[]; shot?: string; caption?: string };
export type GuideGroup = { id: string; title: string; lead?: string; sections: GuideSection[] };

export const GUIDE_INTRO =
  "SANset shows every VM's full storage path, why it is slow, what a change will break and how much space is left. " +
  "Offline and read-only. This guide shows how to do each job.";

export const GUIDE_PATH = ["VM", "ESXi host", "HBA", "Fabric interconnect", "MDS switch", "Array port", "Storage group", "LUN"];

export const GUIDE: GuideGroup[] = [
  {
    id: "what",
    title: "What SANset does",
    sections: [
      {
        id: "what",
        title: "Four questions, one page each",
        body: `
<div class="gd-cards">
<div><b>Why is it slow?</b><span>One verdict per VM, host or LUN: the slow hop, who can fix it, what to do.</span></div>
<div><b>What breaks if I take this down?</b><span>Every VM that loses its last path if a switch, FI, host or array port goes down.</span></div>
<div><b>Can I remove this LUN?</b><span>Every user of it, and a yes or no with the reason.</span></div>
<div><b>How much is left?</b><span>Each pool's fill date, who uses the space, and what we can take back.</span></div>
</div>
<p>SANset reads vCenter, Aria, Unisphere, NetApp, PowerFlex, VAST, the MDS switches, UCS Central and OpenShift with read-only
accounts, and joins them into one picture. It never changes anything. Grafana keeps the alerting.</p>`,
        shot: "home",
        caption: "Home: what needs you now, worst first.",
      },
      {
        id: "around",
        title: "Getting around",
        pages: ["/"],
        body: `
<ul>
<li><b>Open SANset</b> at the address your admin set up (the cluster VIP, for example <code>http://10.10.20.10/</code>) and sign in with your AD username and password.</li>
<li><b>Search</b> (top bar, or press <kbd>/</kbd>): a VM, host, LUN or NAA, array, storage group, switch port, WWPN or PVC. Part of a name works.</li>
<li><b>Site picker</b>: narrows every page to one data center.</li>
<li><b>?</b> (top right): opens this guide at the job for the page you are on.</li>
<li><b>Red</b> is a problem, <b>grey</b> means not measured yet. SANset never shows a green tick for something it has not checked.</li>
<li>Every list filters, sorts and exports to CSV, and the address keeps your filters, so you can paste a link to a colleague.</li>
</ul>`,
      },
    ],
  },
  {
    id: "how",
    title: "How to",
    lead: "One card per job. Open the page, follow the steps.",
    sections: [
      {
        id: "job-slow",
        title: "Find why a VM is slow",
        when: "someone says an app or a VM is slow.",
        pages: ["/vms", "/incidents"],
        body: `
<ol class="gd-steps">
<li>Search the VM and open it.</li>
<li>Read the <b>verdict</b> on top: is it slow now, which hop is at fault, and who can fix it (storage, SAN network, VMware or the app owner).</li>
<li>The <b>path</b> under it shows VM, host, fabrics, array, storage group and LUNs. The red box is where the time goes. Click a box to open it.</li>
<li>Press <b>Copy as ticket</b> to hand it to the team that can fix it.</li>
</ol>
<p class="gd-tip">Many VMs slow at once? <a href="/vms">Hosts and VMs</a> groups them by cause, and <a href="/incidents">Incidents</a> shows them as one problem.</p>`,
        shot: "vm",
        caption: "A slow VM: the verdict, the path with the slow hop in red, and latency against its own normal.",
      },
      {
        id: "job-lun",
        title: "Check if a LUN can be removed",
        when: "you want to free a LUN, volume or storage group.",
        pages: ["/luns"],
        body: `
<ol class="gd-steps">
<li>Search the NAA, device id or volume name and open the LUN.</li>
<li>Read the <b>Remove?</b> answer: <b>Yes</b>, <b>Check first</b> or <b>No, in use</b>.</li>
<li>Under it, <b>Can I remove it</b> lists every user: datastore, VMs, RDMs, hosts that still see it, OpenShift volumes, replication, recent I/O.</li>
</ol>
<p class="gd-tip">SANset never says yes while a source it needs did not answer. To free space in bulk, use <a href="/reclaim">Capacity, Reclaim and risks</a>.</p>`,
        shot: "lun",
        caption: "A LUN: who uses it and the remove check.",
      },
      {
        id: "job-impact",
        title: "See what breaks before maintenance",
        when: "you plan to reboot or replace a switch, FI, host, array port or director.",
        pages: ["/impact", "/failure-pairs"],
        body: `
<ol class="gd-steps">
<li>Open <a href="/impact">Plan a change, Maintenance impact</a>. Or press <b>Impact if down</b> on the switch, FI, host or array page.</li>
<li>Pick what goes down.</li>
<li><b>VMs lose all paths</b> must be 0 before you start. Each one says why, for example a host whose other fabric is already down.</li>
<li><b>VMs on fewer paths</b> keep working with no spare. Copy the list into the change ticket.</li>
</ol>
<p class="gd-tip"><a href="/failure-pairs">Two failures</a> finds clusters that are already one failure away from an outage.</p>`,
        shot: "impact",
        caption: "Taking a switch down: VMs that would lose all paths first, then who runs on fewer paths.",
      },
      {
        id: "job-fabric",
        title: "Check the fabric and a switch",
        when: "you want to know if the SAN network is healthy, or a port is causing trouble.",
        pages: ["/fabric", "/congestion", "/optics", "/switch-health", "/fabric-map", "/zones", "/devices", "/top-ports", "/port-normals", "/switch-inventory", "/switch-config", "/flows", "/paths"],
        body: `
<ol class="gd-steps">
<li>Open <a href="/fabric">Fabric</a>. The tabs on top go from health (congestion, optics, switch health) to inventory (map, zones, devices, configs) to traffic (top ports, flows).</li>
<li>Click a switch. Its port map colours each port by problem: errors, slow drain, flapping, not zoned.</li>
<li>Click a port: who drives its load and who suffers.</li>
</ol>
<p class="gd-tip"><a href="/congestion">Congestion</a> names the slow device that causes waiting (slow drain), not only its victims.</p>`,
        shot: "switch",
        caption: "One MDS switch: the port map and every tab about it.",
      },
      {
        id: "job-fi",
        title: "Check fabric interconnect ports",
        when: "you suspect a UCS uplink, port-channel or FI.",
        pages: ["/fabric/fi"],
        body: `
<ol class="gd-steps">
<li>Open <a href="/fabric/fi">Fabric interconnects</a> and pick an FI.</li>
<li>See its FC uplinks, port-channels, which uplink each vHBA is pinned to, and open faults.</li>
<li>Each uplink shows the load, errors and slow drain on the MDS port at its other end, because UCS itself has no response time per port.</li>
</ol>
<p class="gd-tip">Before an FI reboot, press <b>What breaks if this FI reboots</b> on its page.</p>`,
        shot: "fi",
        caption: "One fabric interconnect: uplinks, pinning, faults and the MDS side of each cable.",
      },
      {
        id: "job-capacity",
        title: "See space, owners and what to take back",
        when: "you need to know when a pool fills, who uses it, or what to reclaim.",
        pages: ["/capacity", "/reclaim"],
        body: `
<ol class="gd-steps">
<li>Open <a href="/capacity">Capacity</a>: every pool with used, free and the day it fills.</li>
<li>Tab <b>Owners</b>: who uses the space (OpenShift namespace, else the vSphere cluster).</li>
<li>Open <a href="/reclaim">Capacity, Reclaim and risks</a>: LUNs no host sees, devices in no group, released volumes, idle LUNs. Each row says if it is safe and why.</li>
</ol>`,
        shot: "capacity",
        caption: "Capacity: every pool and when it fills.",
      },
      {
        id: "job-qos",
        title: "Plan or check IOPS limits",
        when: "you set QoS tiers, or wonder if a limit is holding a VM back.",
        pages: ["/qos"],
        body: `
<ol class="gd-steps">
<li>Open <a href="/qos">QoS</a>, tab <b>Tier plan</b>: each VM's need from its busiest normal day in 30 days, sorted into 4 tiers. Change the numbers and press Check.</li>
<li><b>Need a look</b> lists VMs that often go over their tier.</li>
<li>Tab <b>Limits in place</b>: every limit set today in vCenter and on the arrays, and how close each one runs. Limits holding I/O back come first.</li>
</ol>
<p class="gd-tip">SANset only reads. Set the limits in vCenter or on the array.</p>`,
      },
      {
        id: "job-changed",
        title: "See what changed, or look back in time",
        when: "something broke and you want to know what changed, or how it looked at a past hour.",
        pages: ["/history", "/events", "/rollouts", "/defchanges"],
        body: `
<ol class="gd-steps">
<li>Open <a href="/history">What changed</a>: every change SANset saw, newest first (logins, zones, masking, LUNs, VMs moving, firmware, settings).</li>
<li>On a VM, host, LUN or switch, the <b>What changed</b> tab shows only its own changes.</li>
<li>For a past hour, press <b>View as of…</b> on a VM, host or LUN page and pick a time. <b>Then vs now</b> shows what was different.</li>
</ol>`,
        shot: "history",
        caption: "What changed: every change, newest first.",
      },
      {
        id: "job-change",
        title: "Check a change ticket before it runs",
        when: "a change plan is about to go ahead.",
        pages: ["/change", "/whatif", "/migrations"],
        body: `
<ol class="gd-steps">
<li>Open <a href="/change">Check a change</a> and paste the plan as written.</li>
<li>SANset finds every object in it and says what each step touches, what the plan misses, and the quietest window.</li>
<li>After the change, the same page shows what really changed.</li>
</ol>
<p class="gd-tip"><a href="/whatif">What if</a> shows what moving or growing a workload does to pools and ports.</p>`,
        shot: "change",
        caption: "Check a change: paste a plan, see what it touches and what it misses.",
      },
      {
        id: "job-ask",
        title: "Ask a question or investigate a complaint",
        when: "you have a question in plain words, or a vague complaint like \"slow since Tuesday\".",
        pages: ["/ask", "/investigations"],
        body: `
<ol class="gd-steps">
<li>Open <a href="/ask">Ask SANset</a> and type the question, for example "what is slow right now?" or "who uses SG_ORA_RAC?".</li>
<li>For a complaint, open <a href="/investigations">Investigations</a>, describe it and the time. SANset tests every cause and gives the likely one with its confidence.</li>
</ol>
<p class="gd-tip">The answers come from SANset's own rules. The AI model only reads your words.</p>`,
        shot: "ask",
        caption: "Ask SANset: \"What is slow right now?\"",
      },
      {
        id: "job-morning",
        title: "Do the morning check",
        when: "you start the day.",
        pages: ["/report", "/wall", "/sources", "/checks"],
        body: `
<ol class="gd-steps">
<li><a href="/">Home</a>: anything in <b>Needs you now</b>?</li>
<li><a href="/sources">Sources</a>: is every source fresh?</li>
<li><a href="/checks">Setup checks</a>: new findings. Acknowledge, assign or snooze them.</li>
<li><a href="/report">Daily report</a>: one printable page for management.</li>
</ol>
<p class="gd-tip"><a href="/wall">Wall screen</a> puts open problems on the NOC wall in large type.</p>`,
        shot: "report",
        caption: "Daily report: the estate on one page.",
      },
      {
        id: "job-alert",
        title: "Make a Grafana alert",
        when: "you want to be told when something gets bad.",
        pages: ["/alerts", "/tuner"],
        body: `
<ol class="gd-steps">
<li>Open <a href="/alerts">Alerts</a> and write the alert in words, or use the form.</li>
<li>SANset replays it over the last 30 days: never, quiet, ok or noisy.</li>
<li>Copy the rule it writes into Grafana.</li>
</ol>
<p class="gd-tip"><a href="/tuner">Tune rules</a> suggests better values for alerts the team keeps snoozing.</p>`,
        shot: "alerts",
        caption: "Alert drafts: how often the rule would have fired, ready for Grafana.",
      },
      {
        id: "job-gameday",
        title: "Practise with game days",
        when: "you train the team on storage problems.",
        pages: ["/gameday"],
        body: `
<ol class="gd-steps">
<li>Open <a href="/gameday">Game days</a> and pick a problem.</li>
<li><b>Simulated</b>: only your browser tab sees the fake problem; nothing changes anywhere. <b>Real lab</b>: you make it on test gear with the commands SANset gives you.</li>
<li>Find the cause and the fix. SANset scores you on cause, place, fix and time.</li>
</ol>`,
        shot: "gameday",
        caption: "Game days: practise on real-looking problems.",
      },
    ],
  },
  {
    id: "where",
    title: "Where things are",
    sections: [
      {
        id: "menu",
        title: "The menu",
        pages: ["/luns", "/arrays", "/nvme", "/ocp", "/heatmap", "/health", "/decay", "/neighbours", "/array-ports", "/workload", "/replication", "/ransomware", "/interop", "/advisories", "/api-docs"],
        body: `
<table>
<tr><td><b>Start here</b></td><td>Home, Incidents, Investigations, Ask SANset, Daily report, Wall screen.</td></tr>
<tr><td><b>Find</b></td><td>Hosts and VMs, LUNs, Arrays, NVMe paths, OpenShift volumes. Every object has its own page with the same parts on every vendor.</td></tr>
<tr><td><b>Across the SAN</b></td><td><b>Why slow</b> (latency heatmap, health scores, slowly getting worse, noisy neighbours, array ports, workload changes), <b>Fabric</b> (fabrics and zones, congestion, optics, switch health, top ports, SAN flows, path latency, fabric map, fabric interconnects, zones, end devices, switch inventory and configs), <b>Risks</b> (setup checks, replication, ransomware signals, two failures, interop, advisories), <b>QoS</b>, <b>Capacity</b> (capacity, reclaim and risks).</td></tr>
<tr><td><b>Change and maintenance</b></td><td><b>What changed</b> (what changed, events, rollouts, definition changes), <b>Plan a change</b> (check a change, what if, maintenance impact, migrations), <b>Game days</b>.</td></tr>
<tr><td><b>System</b></td><td><b>Sources</b>, <b>Alerts</b> (alert drafts, tune rules), <b>Settings</b> (settings, API reference), <b>Guide</b>.</td></tr>
</table>`,
      },
    ],
  },
  {
    id: "inside",
    title: "How SANset works",
    lead: "What runs where, what it reads, and what happens when something fails.",
    sections: [
      {
        id: "how",
        title: "The parts",
        body: `
<svg class="gd-diagram" viewBox="0 0 860 330" role="img" aria-label="Sources are read by the collector, which writes the topology file and the numbers database; the api pods serve the web app; Grafana reads the same numbers">
<defs><marker id="gda" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto"><path d="M0 0L10 5L0 10z" fill="#736d85"/></marker></defs>
<g font-family="Inter, sans-serif" font-size="13" fill="#1e1b2e">
<text x="10" y="18" font-weight="600" fill="#736d85" font-size="12">YOUR SYSTEMS (READ-ONLY)</text>
<rect x="10" y="30" width="200" height="44" rx="8" fill="#fffdf9" stroke="#e3d8c9"/><text x="22" y="50">vCenter, Aria</text><text x="22" y="66" font-size="11.5" fill="#736d85">VMs, hosts, paths, latency</text>
<rect x="10" y="84" width="200" height="44" rx="8" fill="#fffdf9" stroke="#e3d8c9"/><text x="22" y="104">Unisphere, PowerFlex, VAST</text><text x="22" y="120" font-size="11.5" fill="#736d85">arrays, groups, LUNs</text>
<rect x="10" y="138" width="200" height="44" rx="8" fill="#fffdf9" stroke="#e3d8c9"/><text x="22" y="158">NetApp ONTAP / AIQUM</text><text x="22" y="174" font-size="11.5" fill="#736d85">clusters, volumes, LUNs</text>
<rect x="10" y="192" width="200" height="44" rx="8" fill="#fffdf9" stroke="#e3d8c9"/><text x="22" y="212">MDS switches, UCS Central</text><text x="22" y="228" font-size="11.5" fill="#736d85">ports, zones, FIs</text>
<rect x="10" y="246" width="200" height="44" rx="8" fill="#fffdf9" stroke="#e3d8c9"/><text x="22" y="266">OpenShift</text><text x="22" y="282" font-size="11.5" fill="#736d85">PVs and claims</text>
<rect x="250" y="120" width="150" height="76" rx="10" fill="#4b3a9c"/><text x="264" y="146" fill="#fff" font-weight="600">Collector</text><text x="264" y="164" fill="#e7e3f6" font-size="11.5">2 pods, 1 active</text><text x="264" y="180" fill="#e7e3f6" font-size="11.5">one reader per source</text>
<rect x="450" y="60" width="170" height="60" rx="10" fill="#efe6da" stroke="#e3d8c9"/><text x="464" y="84" font-weight="600">topology.db</text><text x="464" y="102" font-size="11.5" fill="#4a4560">who connects to what</text>
<rect x="450" y="160" width="170" height="60" rx="10" fill="#efe6da" stroke="#e3d8c9"/><text x="464" y="184" font-weight="600">VictoriaMetrics x2</text><text x="464" y="202" font-size="11.5" fill="#4a4560">numbers, kept 1 year</text>
<rect x="450" y="250" width="170" height="60" rx="10" fill="#fffdf9" stroke="#e8902a" stroke-dasharray="4 3"/><text x="464" y="274" font-weight="600">Your Harvest</text><text x="464" y="292" font-size="11.5" fill="#4a4560">NetApp numbers, read only</text>
<rect x="670" y="110" width="170" height="70" rx="10" fill="#1e1b2e"/><text x="684" y="136" fill="#fff" font-weight="600">api, 3 pods</text><text x="684" y="154" fill="#d9d4e6" font-size="11.5">web app, API, search</text><text x="684" y="170" fill="#d9d4e6" font-size="11.5">one per node</text>
<rect x="670" y="20" width="170" height="44" rx="8" fill="#fffdf9" stroke="#e3d8c9"/><text x="684" y="47">You, in a browser</text>
<rect x="670" y="236" width="170" height="44" rx="8" fill="#fffdf9" stroke="#e3d8c9"/><text x="684" y="263">Grafana (alerts)</text>
</g>
<g stroke="#736d85" stroke-width="1.6" fill="none" marker-end="url(#gda)">
<path d="M210 52 C230 52 225 140 248 145"/><path d="M210 106 C225 106 228 150 248 152"/><path d="M210 160 L248 160"/><path d="M210 214 C228 214 228 170 248 168"/><path d="M210 268 C230 268 228 180 248 176"/>
<path d="M400 145 C425 145 425 90 448 90"/><path d="M400 172 C425 172 425 190 448 190"/>
<path d="M620 90 C645 90 645 130 668 132"/><path d="M620 190 C645 190 645 160 668 158"/><path d="M620 280 C650 280 650 175 668 172"/>
<path d="M755 110 L755 66"/><path d="M620 200 C650 210 660 250 668 258"/>
</g>
</svg>
<ol class="gd-steps">
<li><b>The collector reads your systems.</b> One reader per source, with a read-only account and a small call budget. It slows down by itself when a source is busy. Two collector pods run; one is active, the other takes over if it stops.</li>
<li><b>It writes two things.</b> <b>topology.db</b>: who connects to what (VM, host, HBA, FI, switch port, array port, group, LUN), one file copied to every api pod. <b>VictoriaMetrics</b>: the numbers (latency, IOPS, busy, errors, space), two copies, kept a year.</li>
<li><b>NetApp numbers come from your Harvest.</b> SANset reads Harvest's own database, read-only, and never installs Harvest. It can also read ONTAP or Unified Manager directly.</li>
<li><b>The api pods serve the web app.</b> Three pods, one per node, behind one address. Any one node can go down and SANset keeps working.</li>
<li><b>Grafana</b> reads the same VictoriaMetrics and keeps the alerting.</li>
</ol>`,
      },
      {
        id: "how-nodes",
        title: "Three VMs, one Kubernetes cluster",
        body: `
<p>SANset runs on <b>3 RHEL 8 or 9 VMs</b>. The installer turns them into one small <b>Kubernetes</b> cluster with
<b>k3s</b> (a compact, certified Kubernetes). Every VM is both a control-plane node (k3s server, with its own copy of
the cluster database <b>etcd</b>) and a worker that runs SANset's pods. Nothing else is needed: no outside database,
load balancer or registry. Every image comes in the install file.</p>
<svg class="gd-diagram" viewBox="0 0 860 300" role="img" aria-label="Three nodes, each running k3s and etcd; the api runs on all three, the collector, VictoriaMetrics and vmagent on two, vmauth on two; the virtual IP sits on one node">
<g font-family="Inter, sans-serif" font-size="12.5" fill="#1e1b2e">
<rect x="300" y="8" width="260" height="34" rx="17" fill="#e8902a"/><text x="430" y="30" text-anchor="middle" fill="#fff" font-weight="600">Web address (VIP), kube-vip moves it</text>
<g>
<rect x="10" y="60" width="270" height="228" rx="12" fill="#fffdf9" stroke="#e3d8c9"/><text x="24" y="84" font-weight="600" font-size="14">Node 1 (VM)</text><text x="24" y="102" fill="#736d85" font-size="11.5">k3s server + etcd</text>
<rect x="24" y="114" width="242" height="26" rx="6" fill="#1e1b2e"/><text x="34" y="132" fill="#fff">api (web app)</text>
<rect x="24" y="146" width="242" height="26" rx="6" fill="#4b3a9c"/><text x="34" y="164" fill="#fff">collector (active)</text>
<rect x="24" y="178" width="242" height="26" rx="6" fill="#efe6da"/><text x="34" y="196">VictoriaMetrics copy 1</text>
<rect x="24" y="210" width="242" height="26" rx="6" fill="#efe6da"/><text x="34" y="228">vmagent 1</text>
<rect x="24" y="242" width="242" height="26" rx="6" fill="#f8f3ec" stroke="#e3d8c9"/><text x="34" y="260">vmauth</text>
</g>
<g>
<rect x="295" y="60" width="270" height="228" rx="12" fill="#fffdf9" stroke="#e3d8c9"/><text x="309" y="84" font-weight="600" font-size="14">Node 2 (VM)</text><text x="309" y="102" fill="#736d85" font-size="11.5">k3s server + etcd</text>
<rect x="309" y="114" width="242" height="26" rx="6" fill="#1e1b2e"/><text x="319" y="132" fill="#fff">api (web app)</text>
<rect x="309" y="146" width="242" height="26" rx="6" fill="#8b7fc4"/><text x="319" y="164" fill="#fff">collector (standby)</text>
<rect x="309" y="178" width="242" height="26" rx="6" fill="#efe6da"/><text x="319" y="196">VictoriaMetrics copy 2</text>
<rect x="309" y="210" width="242" height="26" rx="6" fill="#efe6da"/><text x="319" y="228">vmagent 2</text>
<rect x="309" y="242" width="242" height="26" rx="6" fill="#f8f3ec" stroke="#e3d8c9"/><text x="319" y="260">vmauth</text>
</g>
<g>
<rect x="580" y="60" width="270" height="228" rx="12" fill="#fffdf9" stroke="#e3d8c9"/><text x="594" y="84" font-weight="600" font-size="14">Node 3 (VM)</text><text x="594" y="102" fill="#736d85" font-size="11.5">k3s server + etcd</text>
<rect x="594" y="114" width="242" height="26" rx="6" fill="#1e1b2e"/><text x="604" y="132" fill="#fff">api (web app)</text>
<text x="604" y="164" fill="#736d85" font-size="11.5">room for the pods of a failed node</text>
<text x="604" y="196" fill="#736d85" font-size="11.5">upgrade agent on every node</text>
<text x="604" y="212" fill="#736d85" font-size="11.5">(systemd, outside Kubernetes)</text>
</g>
</g>
</svg>
<p>Pods of the same kind are kept on different nodes on purpose, so one VM going down never takes both copies of anything.
Where exactly the standby pods land can differ from the picture.</p>
<table>
<tr><th>Part</th><th>Copies</th><th>What it does</th><th>Storage</th></tr>
<tr><td><b>api</b></td><td>3, one per node</td><td>Serves the web app, the API, search, the MCP server for the team's AI brain. Holds a copy of topology.db and precomputes every page's first answer, so pages open fast.</td><td>Local copy of the topology</td></tr>
<tr><td><b>collector</b></td><td>2, one active</td><td>Reads every source on schedule, builds topology.db, writes numbers. The two pods agree through a Kubernetes lease which one is active; the standby takes over in about 30 seconds.</td><td>20 GB each</td></tr>
<tr><td><b>VictoriaMetrics</b></td><td>2</td><td>The numbers database. Each copy holds everything for one year.</td><td>300 GB each</td></tr>
<tr><td><b>vmagent</b></td><td>2</td><td>Writes every number to both VictoriaMetrics copies. If one copy is down it queues on disk and catches up later.</td><td>40 GB queue each</td></tr>
<tr><td><b>vmauth</b></td><td>2</td><td>The read door to VictoriaMetrics for SANset and Grafana, with sign-in; reads go to whichever copy answers.</td><td>none</td></tr>
<tr><td><b>VictoriaLogs</b> (optional)</td><td>1</td><td>Receives syslog from switches and hosts, for the Events page.</td><td>own volume</td></tr>
<tr><td><b>kube-vip</b></td><td>on each node</td><td>Holds the one web address (VIP) and moves it to a live node within seconds.</td><td>none</td></tr>
<tr><td><b>upgrade agent</b></td><td>on each node</td><td>A small root service (systemd) that applies signed upgrade files and rolls back.</td><td>backups on the node</td></tr>
</table>
<p><b>Size:</b> each VM 16 vCPU, 32 GB RAM fully reserved, 600 GB on flash, DRS anti-affinity so the 3 VMs sit on
different ESXi hosts, datastores on at least 2 arrays. SANset's 11 pods ask about 20 vCPU and 46 GB in total, so
two nodes can carry everything.</p>`,
      },
      {
        id: "how-down",
        title: "When a node goes down",
        body: `
<table>
<tr><th>What fails</th><th>What happens</th></tr>
<tr><td><b>One VM down</b></td><td>SANset keeps working. etcd still has 2 of 3, so the cluster stays healthy. The web address moves to a live node in seconds. 2 api pods keep serving. The standby collector takes over. All reads go to the surviving VictoriaMetrics copy, and vmagent queues the numbers for the missing copy until its node is back.</td></tr>
<tr><td><b>The VM comes back</b></td><td>Its pods start again by themselves; the second VictoriaMetrics copy fills the missing time from the queue.</td></tr>
<tr><td><b>A VM is lost for good</b></td><td>Build a new VM, run <code>install.sh node join</code>, and delete the old pod's volume claim: the copy restarts on the new node and fills from the other copy.</td></tr>
<tr><td><b>Two VMs down</b></td><td>etcd loses its majority. Pods still running keep serving, but nothing can move until one VM is back.</td></tr>
<tr><td><b>A source is down</b></td><td>Only that source's data goes stale; pages say so in one line. Its objects are kept as last seen, never shown as removed. When it is back, missed time is refilled where the source keeps history.</td></tr>
</table>
<p>k3s also keeps an etcd snapshot every 6 hours for 7 days on each node.</p>`,
      },
      {
        id: "how-components",
        title: "Every program SANset uses",
        body: `
<table>
<tr><th>Program</th><th>Where</th><th>Why</th></tr>
<tr><td><b>sanset</b> (one Go program)</td><td>Pods on the 3 nodes</td><td>Runs as <code>collector</code>, <code>api</code> or <code>probe</code> (a one-off read-only test of each source). The web app is built into it.</td></tr>
<tr><td><b>k3s</b> with etcd, containerd, flannel</td><td>The 3 VMs</td><td>Kubernetes: starts, places and restarts the pods.</td></tr>
<tr><td><b>Helm</b></td><td>Node 1</td><td>Installs and upgrades SANset as one package (the chart).</td></tr>
<tr><td><b>kube-vip</b></td><td>The 3 VMs</td><td>The web address that moves between nodes.</td></tr>
<tr><td><b>VictoriaMetrics, vmagent, vmauth</b></td><td>Pods</td><td>Store, write and read the numbers.</td></tr>
<tr><td><b>VictoriaLogs</b> (optional)</td><td>Pod</td><td>Syslog events.</td></tr>
<tr><td><b>Your Harvest</b></td><td>Your own VM</td><td>Polls the NetApp clusters. SANset only reads its database; it never installs or changes Harvest.</td></tr>
<tr><td><b>Your Grafana</b></td><td>Your own server</td><td>Dashboards and alerts on SANset's numbers (a ready pack comes with the install).</td></tr>
<tr><td><b>Active Directory</b></td><td>Your domain controllers</td><td>Sign-in: SANset checks the user and password with LDAP and that the user is in an allowed group.</td></tr>
<tr><td><b>AI model gateway</b> (optional)</td><td>Your on-site model</td><td>Lets Ask SANset read free text. Without it everything else works.</td></tr>
</table>`,
      },
      {
        id: "how-sources",
        title: "Every source: what it gives, versions, how often",
        body: `
<p>Give SANset an address and a read-only account; it finds the kind and version by itself. Each kind of data comes
from the best source that has it, never counted twice; the Sources page shows which source feeds what.</p>
<table>
<tr><th>Source</th><th>What SANset gets</th><th>Versions</th><th>How it reads</th><th>How often</th></tr>
<tr><td><b>vCenter</b></td><td>VMs, ESXi hosts, clusters, datastores, HBA WWNs, every path and its state, RDMs, 20-second VM and host numbers, CPU</td><td>6.5 and newer (7, 8, 9)</td><td>vSphere API, read-only role</td><td>Changes every 5 min, full read daily</td></tr>
<tr><td><b>kuparashit</b></td><td>The same inventory as exports, per vCenter (used when vCenter is not read directly)</td><td>Its JSON exports</td><td>Its API</td><td>Each new export</td></tr>
<tr><td><b>Aria Operations</b></td><td>VM, host, HBA and LUN latency and IOPS (5-minute averages and peaks), DAVG/KAVG, CPU ready</td><td>vROps/Aria 8.6 to 8.18, VCF Operations 9</td><td>Suite API</td><td>Every 5 min; missed time refilled from Aria history</td></tr>
<tr><td><b>Unisphere (PowerMax)</b></td><td>Arrays, storage groups, devices, masking views, ports, directors, SRP capacity, SRDF, per-device numbers</td><td>Unisphere 10.1 and newer (10.0 not supported)</td><td>REST, monitor role</td><td>Inventory hourly, numbers every 5 min, refilled</td></tr>
<tr><td><b>NetApp</b></td><td>Clusters, SVMs, aggregates, volumes, LUNs, igroups, FC LIFs, QoS, headroom, events, numbers</td><td>ONTAP 9.8 and newer; Harvest REST or ZAPI templates</td><td>Your Harvest's database (read-only), or ONTAP / Unified Manager REST with a read-only user</td><td>Inventory hourly, numbers every 5 min</td></tr>
<tr><td><b>PowerFlex</b></td><td>Systems, protection domains, pools, volumes, SDS, SDC mappings, rebuilds, numbers</td><td>3.6, 4.x, 5.x</td><td>Gateway REST, monitor user</td><td>Inventory hourly, numbers every 5 min</td></tr>
<tr><td><b>VAST</b></td><td>Clusters, CNodes, views, block volumes and hosts, QoS, numbers</td><td>VMS REST API</td><td>Read-only user</td><td>Inventory hourly, numbers every 5 min</td></tr>
<tr><td><b>Cisco MDS</b></td><td>Ports, logins, zones and aliases, port-channels, optics, errors, congestion (TxWait, credits), switch health, configs, SAN Analytics flows</td><td>NX-OS 8.4 to 9.4</td><td>NX-API, network-operator role</td><td>Ports every 5 min, zones hourly, configs daily</td></tr>
<tr><td><b>UCS Central</b></td><td>Fabric interconnects, FC uplinks, SAN port-channels, vHBA pinning, faults</td><td>2.0 and newer</td><td>XML API, read-only</td><td>Hourly, faults every 5 min</td></tr>
<tr><td><b>OpenShift</b></td><td>PVs, PVCs, CSI volumes (PowerMax, PowerFlex, NetApp Trident, VAST), nodes</td><td>OpenShift 4.x</td><td>Kubernetes API, read-only token</td><td>Hourly, and on change</td></tr>
<tr><td><b>Active Directory</b></td><td>Sign-in and group check</td><td>Any AD</td><td>LDAPS or StartTLS</td><td>At each sign-in</td></tr>
<tr><td><b>Syslog</b> (optional)</td><td>Switch and host log events</td><td>Any syslog</td><td>Devices send to SANset</td><td>As they arrive</td></tr>
</table>
<p>Before go-live, <code>sanset probe</code> runs one read-only pull per source and prints the time, objects, calls and any field it did not find.</p>`,
      },
      {
        id: "how-gentle",
        title: "Gentle on the sources, and no gaps",
        body: `
<ul>
<li><b>One reader per source.</b> Only the active collector talks to a source, with a fixed call budget and a deadline of 60% of the cycle. A cycle never overlaps itself.</li>
<li><b>Spread out.</b> Sources are staggered inside each 5 minutes (Aria +30 s, Unisphere +60 s, switches 25 s apart).</li>
<li><b>Slows down by itself.</b> A busy answer from a source (429 or 503) pauses it, then halves the rate, and halves again. A circuit breaker stops calling a source that keeps failing.</li>
<li><b>Live reads are capped.</b> When a page asks a source for a live value, identical asks are joined, cached 30 seconds and capped at 30 a minute per source.</li>
<li><b>Only what is used.</b> Object lists are cached hourly; 5-minute cycles fetch numbers for known objects only.</li>
<li><b>No gaps.</b> Numbers carry the source's own time. Last values are written again every 5 minutes. After an outage, missed windows are refilled from Aria and Unisphere history; NetApp, MDS and PowerFlex counters cover the gap by themselves. A checker compares expected and stored samples every 5 minutes.</li>
</ul>`,
      },
      {
        id: "how-state",
        title: "Where your data lives",
        body: `
<table>
<tr><th>What</th><th>Where</th><th>Kept</th></tr>
<tr><td><b>Numbers</b> (latency, IOPS, busy, errors, space)</td><td>VictoriaMetrics, two full copies on two nodes</td><td>1 year</td></tr>
<tr><td><b>Topology</b> (who connects to what) and change history</td><td>topology.db, built by the active collector, copied with a checksum to every api pod</td><td>90 days of changes</td></tr>
<tr><td><b>Settings</b> changed in the web app</td><td>A settings layer on top of the install config, in the cluster</td><td>Backed up before every upgrade</td></tr>
<tr><td><b>Incidents, notes, team views, plans, migrations, games</b></td><td>SANset's own state in the cluster</td><td>Backed up and restored on upgrade and rollback</td></tr>
<tr><td><b>Passwords and tokens</b></td><td>Kubernetes Secrets</td><td>Never shown in the web app or logs</td></tr>
<tr><td><b>Cluster state</b></td><td>etcd on all 3 nodes</td><td>Snapshot every 6 hours, 7 days</td></tr>
</table>
<h4>How SANset judges slow and normal</h4>
<ul>
<li><b>Slow</b> means over the slow limit (5 ms by default, Settings, Thresholds) and well above the object's own normal.</li>
<li><b>Normal</b> is the object's own last 4 weeks, for the same hour of the week once there is enough history.</li>
<li>PowerMax and NetApp measure latency inside the array. A slow array puts the cause in the array; a slow VM with a normal array puts it in the fabric or the host.</li>
<li>A verdict names one cause, its confidence and who can fix it, lists other contributors, and says what SANset cannot see.</li>
</ul>`,
      },
    ],
  },
  {
    id: "admin",
    title: "For admins",
    sections: [
      {
        id: "install",
        title: "Install and open SANset",
        when: "you set SANset up on 3 new RHEL 8 or 9 VMs and want to open it.",
        body: `
<h4>What you need first</h4>
<ul>
<li><b>3 VMs</b>, RHEL 8 or 9: 16 vCPU, 32 GB RAM fully reserved, 600 GB on flash, static IPs on one subnet, NTP, swap off, DRS anti-affinity. The <code>container-selinux</code> package from the RHEL ISO if SELinux is enforcing.</li>
<li><b>One free IP</b> on the same subnet for the web address (the VIP).</li>
<li><b>Read-only accounts</b> for each source (see the sources table), and the CA certificates of your sources and domain controllers.</li>
<li><b>Two AD groups</b>: SANset users, and SANset admins who may change settings.</li>
<li>Where your <b>Harvest</b> and <b>VictoriaMetrics</b> are, if SANset should read them.</li>
</ul>
<h4>What is in the install zip</h4>
<p><code>sanset-install-&lt;version&gt;.zip</code> holds the signed bundle <code>sanset-bundle-&lt;version&gt;.tar.gz</code>
(k3s, every container image, the Helm chart, Helm, kube-vip, the SANset program, the upgrade agent), this guide,
<code>offline-install.md</code>, the release key and checksums. Nothing is downloaded during install.</p>
<h4>Steps</h4>
<ol class="gd-steps">
<li>Copy the bundle to node 1 and unpack it: <code>tar xzf sanset-bundle-&lt;version&gt;.tar.gz &amp;&amp; cd sanset-bundle-&lt;version&gt;</code>.</li>
<li>Fill in <code>cluster.env</code> (copy from <code>cluster.env.example</code>): <code>NODES</code> (the 3 node IPs), <code>VIP</code> (the web address), <code>VIP_INTERFACE</code> (network card), and how to reach nodes 2 and 3 (<code>JOIN=ssh</code>, or <code>JOIN=manual</code> to paste one line on each). Optional: <code>CREDENTIALS_DIR</code> (one file per source password), <code>CA_DIR</code>, <code>TLS_CERT</code>/<code>TLS_KEY</code> for https.</li>
<li>Fill in <code>site-values.yaml</code> (copy from <code>site-values.example.yaml</code>): AD sign-in, and sources if you want (they can be added later in Settings).</li>
<li>Run <code>sudo ./install.sh check</code> on each node and fix every FAIL (it only reads).</li>
<li>Run <code>sudo ./install.sh cluster</code> on node 1. It prepares each node (firewall, sysctl, SELinux), installs k3s on node 1 and joins nodes 2 and 3, loads the images on every node, starts kube-vip, installs the upgrade agent, installs SANset with Helm, waits for every pod and prints <b>ALL GOOD</b> or what to look at. About 10 minutes. It is safe to run again.</li>
<li><b>Open SANset</b> in a browser at <code>http://&lt;VIP&gt;/</code> (<code>https://</code> if you gave a certificate). Sign in with your AD username and password. If the VIP is not set up, any node's IP on port 30081 works.</li>
</ol>
<h4>After install</h4>
<ul>
<li><code>sudo ./install.sh status</code>: nodes, etcd, pods, volumes and the web check.</li>
<li><code>sudo ./install.sh support</code>: one file with logs and state from all nodes, passwords cut out, to send for help.</li>
<li><code>sudo ./install.sh node join</code>: add or replace a node later.</li>
<li>Grafana: point it at vmauth on any node, port 30427, and import the Grafana pack.</li>
</ul>
<p class="gd-tip"><code>offline-install.md</code> in the zip lists every problem we know (SELinux, firewalld, clocks, certificates, NSX filters, disk) and its fix.</p>`,
      },
      {
        id: "settings",
        title: "Add sources and set it up",
        when: "SANset is installed and you connect it to the estate.",
        pages: ["/settings"],
        body: `
<ol class="gd-steps">
<li>Settings, <b>Sources</b>: add each source with address, account and password. SANset finds the kind and version. Press <b>Test connection</b>, then save.</li>
<li>Settings, <b>Sites</b>: name each data center and which sources belong to it.</li>
<li>Settings, <b>Thresholds</b>: what counts as slow or busy, if the defaults do not fit.</li>
<li>Wait about 10 minutes for the first numbers. Then look over Setup checks once.</li>
</ol>
<p class="gd-tip">Only the admin AD group can save settings. Changes apply within a minute; Settings, History shows who changed what.</p>`,
        shot: "settings",
        caption: "Settings, Sources.",
      },
      {
        id: "upgrade",
        title: "Upgrade",
        when: "a new SANset version arrives.",
        body: `
<ol class="gd-steps">
<li>Open Settings, <b>Version and upgrades</b> and upload the signed file (it goes in parts, so a big file survives a slow link). Or on any node: <code>sudo sanset-upgrade apply sanset-bundle-&lt;version&gt;.tar.gz</code>.</li>
<li>Watch the steps on the same page, or <code>sudo sanset-upgrade status</code>.</li>
<li>To go back by hand: <code>sudo sanset-upgrade rollback</code>.</li>
</ol>
<h4>What happens inside</h4>
<ol class="gd-steps">
<li><b>Verify</b>: the file's signature must match our release key, which each node trusts since install.</li>
<li><b>Preflight</b>: cluster healthy, disk free, and the new version reads our current settings without error.</li>
<li><b>Stage</b>: the new images are loaded on all 3 nodes before anything changes.</li>
<li><b>Backup</b>: etcd snapshot, Helm values, settings, and SANset's own state (incidents, notes, plans, games).</li>
<li><b>k3s</b>, if the bundle has a newer one: one node at a time, waiting for each to be Ready.</li>
<li><b>SANset</b>: Helm rolls the pods one node at a time, so the web app stays up.</li>
<li><b>Health</b>: pods ready, the web app answers, the collector reads. If anything fails it rolls back by itself and restores settings and state.</li>
</ol>`,
        shot: "settings-system",
        caption: "Settings, Version and upgrades.",
      },
    ],
  },
  {
    id: "help",
    title: "Help",
    sections: [
      {
        id: "faq",
        title: "Questions",
        pages: ["/sources"],
        body: `
<dl class="gd-faq">
<dt>A page says "not measured yet".</dt><dd>The source has not answered yet, or SANset started recently. Look at <a href="/sources">Sources</a>.</dd>
<dt>A number differs from Unisphere or vCenter.</dt><dd>SANset shows 5-minute averages with the source's own time. Peaks inside 5 minutes are on the VM page where vCenter is read directly.</dd>
<dt>Can SANset change anything by mistake?</dt><dd>No. Every account is read-only. Only lab mode in Game days, off by default, touches lab gear.</dd>
<dt>Who can sign in?</dt><dd>Members of the allowed AD groups. Only the admin group changes settings.</dd>
</dl>`,
      },
      {
        id: "glossary",
        title: "Words",
        body: `
<table>
<tr><td><b>HBA, WWPN</b></td><td>The fibre card in a server, and its address.</td></tr>
<tr><td><b>FI</b></td><td>UCS fabric interconnect. Blades leave through FI A and FI B.</td></tr>
<tr><td><b>Fabric A / B</b></td><td>Two separate switch networks, so one can fail.</td></tr>
<tr><td><b>Zoning, masking</b></td><td>Which HBA talks to which array port; which hosts see which LUN.</td></tr>
<tr><td><b>LUN, NAA</b></td><td>One disk as the host sees it, and its global id.</td></tr>
<tr><td><b>Storage group, volume</b></td><td>The container that holds LUNs and carries the I/O limit.</td></tr>
<tr><td><b>Latency, IOPS</b></td><td>Time for one I/O in ms (lower is better); I/Os per second.</td></tr>
<tr><td><b>Slow drain</b></td><td>A device that takes data too slowly and makes the switch wait, hurting others.</td></tr>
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
  if (path.startsWith("/o/")) return "menu";
  if (path.startsWith("/hosts/")) return "job-slow";
  return undefined;
}
