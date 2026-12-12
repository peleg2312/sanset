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
<p class="gd-tip">SANset never says yes while a source it needs did not answer. To free space in bulk, use <a href="/reclaim">Reclaim</a>.</p>`,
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
<li>Open <a href="/reclaim">Reclaim</a>: LUNs no host sees, devices in no group, released volumes, idle LUNs. Each row says if it is safe and why.</li>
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
<tr><td><b>Across the SAN</b></td><td><b>Why slow</b> (heatmap, health scores, slowly getting worse, noisy neighbours, array ports), <b>Fabric</b>, <b>Risks</b> (setup checks, replication, ransomware signals, two failures, interop, advisories), <b>QoS</b>, <b>Capacity</b>.</td></tr>
<tr><td><b>Change and maintenance</b></td><td><b>What changed</b>, <b>Plan a change</b> (check a change, what if, maintenance impact, migrations), Game days.</td></tr>
<tr><td><b>System</b></td><td>Sources, Alerts, Settings, Guide.</td></tr>
</table>`,
      },
    ],
  },
  {
    id: "inside",
    title: "How it works",
    sections: [
      {
        id: "how",
        title: "In short",
        body: `
<ul>
<li><b>Reads, never writes.</b> One reader per source with read-only accounts and a small call budget. It slows down by itself when a source is busy.</li>
<li><b>Two kinds of data.</b> Who connects to what is read hourly (vCenter every 5 minutes). Latency, IOPS and errors every 5 minutes, kept for a year.</li>
<li><b>Slow</b> means over the slow limit (5 ms by default) and well above the object's own normal for that hour of the week.</li>
<li><b>No gaps.</b> After an outage SANset fills the missed time from the sources' history.</li>
<li><b>Three nodes.</b> Any one can go down and SANset keeps working.</li>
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
        title: "Install",
        when: "you set SANset up on 3 new RHEL 8 or 9 VMs.",
        body: `
<ol class="gd-steps">
<li>Copy <code>sanset-bundle-&lt;version&gt;.tar.gz</code> from the install zip to node 1 and unpack it. Nothing is downloaded.</li>
<li>Fill in <code>cluster.env</code> (3 node IPs, the web address) and <code>site-values.yaml</code> (AD sign-in).</li>
<li>Run <code>sudo ./install.sh check</code> on each node and fix every FAIL.</li>
<li>Run <code>sudo ./install.sh cluster</code> on node 1. About 10 minutes later it prints <b>ALL GOOD</b>.</li>
</ol>
<p class="gd-tip"><code>offline-install.md</code> in the zip lists known problems and fixes. <code>sudo ./install.sh support</code> collects logs.</p>`,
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
<li>Open Settings, <b>Version and upgrades</b> and upload the signed file. Or on a node: <code>sudo sanset-upgrade apply &lt;file&gt;</code>.</li>
<li>SANset checks the signature, backs up, and upgrades one node at a time with no downtime.</li>
<li>If a health check fails it goes back by itself. To go back by hand: <code>sudo sanset-upgrade rollback</code>.</li>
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
