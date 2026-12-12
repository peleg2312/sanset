// Builds the SANset overview deck: docs/guide/sanset-overview.pptx
// Needs pptxgenjs, react, react-dom, react-icons, sharp (NODE_PATH=<dir>/node_modules).
// Run docs/guide/build/crops.py first (it crops the guide screenshots for the slides).
// Optional: APPLY_THEME=<path to apply_theme.js> writes the theme colours into the file.
const path = require("node:path");
const pptxgen = require("pptxgenjs");
const React = require("react");
const { renderToStaticMarkup } = require("react-dom/server");
const sharp = require("sharp");
const Lu = require("react-icons/lu");

const here = __dirname;
const crop = (n) => path.join(here, "crops", n + ".jpg");
const OUT = process.argv[2] || path.join(here, "..", "sanset-overview.pptx");

const THEME = {
  name: "SANset",
  headFontFace: "Arial",
  bodyFontFace: "Arial",
  colors: {
    dk1: "1E1B2E", lt1: "FFFFFF", dk2: "4A4560", lt2: "F8F3EC",
    accent1: "E8902A", accent2: "4B3A9C", accent3: "CF3F1C", accent4: "2F7A4A", accent5: "8A5A00", accent6: "736D85",
    hlink: "4B3A9C", folHlink: "736D85",
  },
};
const HEX = { ink: "1E1B2E", ink2: "4A4560", mute: "736D85", sand: "F8F3EC", sand2: "EFE6DA", card: "FFFDF9", line: "E3D8C9", orange: "E8902A", purple: "4B3A9C", red: "CF3F1C", green: "2F7A4A", white: "FFFFFF" };

async function icon(Comp, color, px = 256) {
  const svg = renderToStaticMarkup(React.createElement(Comp, { size: px, color: "#" + color }));
  const buf = await sharp(Buffer.from(svg)).resize(px, px).png().toBuffer();
  return "image/png;base64," + buf.toString("base64");
}

async function logo() {
  const svg = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32" width="256" height="256"><path d="M4 20a12 12 0 0 1 24 0z" fill="#E8902A"/><rect x="2" y="22" width="28" height="3" rx="1.5" fill="#FFFFFF"/></svg>';
  return "image/png;base64," + (await sharp(Buffer.from(svg)).png().toBuffer()).toString("base64");
}

(async () => {
  const pres = new pptxgen();
  pres.layout = "LAYOUT_WIDE"; // 13.333 x 7.5
  pres.title = "SANset overview";
  pres.author = "Storage team";
  pres.company = "SANset";
  pres.theme = { headFontFace: THEME.headFontFace, bodyFontFace: THEME.bodyFontFace };
  const C = pres.SchemeColor;

  pres.defineSlideMaster({
    title: "SANset dark title",
    background: { color: HEX.ink },
    objects: [
      { placeholder: { options: { name: "title", type: "title", x: 0.8, y: 2.0, w: 11.7, h: 1.4, fontSize: 60, bold: true, color: C.background1, valign: "bottom", align: "left", margin: 0 }, text: "" } },
      { placeholder: { options: { name: "body", type: "body", x: 0.8, y: 3.55, w: 10.5, h: 1.2, fontSize: 22, color: "D9D4E6", valign: "top", align: "left", margin: 0 }, text: "" } },
    ],
  });
  pres.defineSlideMaster({
    title: "SANset content",
    background: { color: HEX.sand },
    margin: [0.5, 0.6, 0.6, 0.6],
    objects: [
      { placeholder: { options: { name: "title", type: "title", x: 0.6, y: 0.35, w: 12.1, h: 0.9, fontSize: 34, bold: true, color: C.text1, valign: "middle", align: "left", margin: 0 }, text: "" } },
      { text: { text: "SANset", options: { x: 0.6, y: 7.0, w: 3, h: 0.3, fontSize: 10, color: HEX.mute, margin: 0 } } },
    ],
    slideNumber: { x: 12.2, y: 7.0, w: 0.5, h: 0.3, fontSize: 10, color: HEX.mute, align: "right" },
  });

  const content = (section) => pres.addSlide({ masterName: "SANset content", sectionTitle: section });
  const shadow = () => ({ type: "outer", color: "1E1B2E", opacity: 0.12, blur: 8, offset: 2, angle: 90 });
  const shot = (s, file, x, y, w, h, name) => {
    s.addShape(pres.shapes.ROUNDED_RECTANGLE, { x: x - 0.04, y: y - 0.04, w: w + 0.08, h: h + 0.08, rectRadius: 0.08, fill: { color: HEX.white }, line: { color: HEX.line, width: 0.75 }, shadow: shadow(), objectName: name + " frame" });
    s.addImage({ path: crop(file), x, y, w, h, sizing: { type: "cover", w, h }, altText: name, objectName: name });
  };
  // numbered callouts on the right of a screenshot
  const callouts = (s, items, x, y, w) => {
    items.forEach(([head, body], i) => {
      const yy = y + i * 1.45;
      s.addShape(pres.shapes.OVAL, { x, y: yy, w: 0.42, h: 0.42, fill: { color: HEX.purple }, line: { type: "none" }, objectName: `callout ${i + 1} dot` });
      s.addText(String(i + 1), { x, y: yy, w: 0.42, h: 0.42, fontSize: 14, bold: true, color: HEX.white, align: "center", valign: "middle", margin: 0, isTextBox: true, objectName: `callout ${i + 1} number` });
      s.addText([{ text: head, options: { bold: true, color: HEX.ink, fontSize: 16, breakLine: true } }, { text: body, options: { color: HEX.ink2, fontSize: 14 } }],
        { x: x + 0.6, y: yy - 0.05, w: w - 0.6, h: 1.3, valign: "top", margin: 0, paraSpaceAfter: 3, isTextBox: true, objectName: `callout ${i + 1} text` });
    });
  };
  const card = (s, x, y, w, h, name, fill = HEX.card) =>
    s.addShape(pres.shapes.ROUNDED_RECTANGLE, { x, y, w, h, rectRadius: 0.12, fill: { color: fill }, line: { color: HEX.line, width: 0.75 }, objectName: name });

  // 1. Title
  pres.addSection({ title: "Why" });
  let s = pres.addSlide({ masterName: "SANset dark title", sectionTitle: "Why" });
  s.addText("SANset", { placeholder: "title" });
  s.addText("Every VM's full storage path, why it is slow, and what a change will break. Offline and read-only, for our dark site.", { placeholder: "body" });
  {
    const hops = ["VM", "ESXi", "HBA", "FI", "MDS port", "Array port", "Storage group", "Device"];
    let x = 0.8; const y = 5.35;
    hops.forEach((h, i) => {
      const w = 0.32 + h.length * 0.115;
      s.addShape(pres.shapes.ROUNDED_RECTANGLE, { x, y, w, h: 0.46, rectRadius: 0.23, fill: { color: "2E2A44" }, line: { color: "4A4560", width: 0.75 }, objectName: `hop ${h}` });
      s.addText(h, { x, y, w, h: 0.46, fontSize: 14, color: HEX.white, align: "center", valign: "middle", margin: 0, isTextBox: true, objectName: `hop ${h} label` });
      x += w;
      if (i < hops.length - 1) { s.addText("→", { x: x + 0.02, y, w: 0.3, h: 0.46, fontSize: 16, color: HEX.orange, align: "center", valign: "middle", margin: 0, isTextBox: true, objectName: `arrow ${i}` }); x += 0.34; }
    });
  }
  s.addImage({ data: await logo(), x: 11.3, y: 0.8, w: 1.2, h: 1.2, altText: "SANset logo: a sun on the horizon", objectName: "logo" });
  s.addNotes("SANset joins vCenter, Aria, the arrays, the MDS switches, UCS and OpenShift into one picture: every hop from a VM down to its array device, and how busy each hop is. It runs on 3 VMs on site, reads only, and needs no internet.");

  // 2. Problem
  s = content("Why");
  s.addText("Our tools each see one box, and DII can't run here", { placeholder: "title" });
  {
    const rows = [
      [Lu.LuCloudOff, "DII needs the internet", "NetApp's DII is a cloud service. Its collector must reach NetApp. Our site is air-gapped."],
      [Lu.LuBoxes, "Each vendor tool sees one box", "Unisphere sees the array, the MDS sees the fabric, vCenter sees the host. None sees the path."],
      [Lu.LuTimer, "Answers take an hour", "A slow VM means four consoles and matching WWNs by hand. Removing a LUN means hoping nothing was missed."],
    ];
    for (let i = 0; i < rows.length; i++) {
      const [I, h, b] = rows[i]; const y = 1.65 + i * 1.6;
      s.addShape(pres.shapes.OVAL, { x: 0.6, y, w: 0.8, h: 0.8, fill: { color: HEX.sand2 }, line: { type: "none" }, objectName: `problem ${i + 1} circle` });
      s.addImage({ data: await icon(I, HEX.red), x: 0.78, y: y + 0.18, w: 0.44, h: 0.44, altText: h, objectName: `problem ${i + 1} icon` });
      s.addText([{ text: h, options: { bold: true, fontSize: 20, color: HEX.ink, breakLine: true } }, { text: b, options: { fontSize: 15, color: HEX.ink2 } }],
        { x: 1.65, y: y - 0.08, w: 5.9, h: 1.3, valign: "top", margin: 0, paraSpaceAfter: 4, isTextBox: true, objectName: `problem ${i + 1} text` });
    }
    card(s, 8.1, 1.65, 4.6, 4.6, "time saved card", HEX.ink);
    s.addText("1 hour", { x: 8.5, y: 2.0, w: 3.8, h: 0.9, fontSize: 44, bold: true, color: "9B95B0", strike: "sngStrike", margin: 0, isTextBox: true, objectName: "before stat" });
    s.addText("1 minute", { x: 8.5, y: 2.9, w: 3.8, h: 1.1, fontSize: 60, bold: true, color: HEX.orange, margin: 0, isTextBox: true, objectName: "after stat" });
    s.addText("to find why a VM is slow: search it, read one verdict naming the slow hop and who can fix it.", { x: 8.5, y: 4.15, w: 3.8, h: 1.6, fontSize: 16, color: "D9D4E6", valign: "top", margin: 0, isTextBox: true, objectName: "stat label" });
  }
  s.addNotes("DII (Data Infrastructure Insights) is NetApp's SaaS product; its Acquisition Unit needs outbound HTTPS. On a dark site we need the same answers offline.");

  // 3. Four questions
  s = content("Why");
  s.addText("Four questions, one clear answer each", { placeholder: "title" });
  {
    const qs = [
      [Lu.LuGauge, "Why is it slow?", "One verdict per VM, LUN or host: the slow hop, who can fix it, what to do. More than 90 known causes."],
      [Lu.LuUnplug, "What breaks if I reboot this?", "Switch, port, FI, array port, director, host or PowerFlex node: every VM that loses its last path."],
      [Lu.LuTrash2, "Can I remove this LUN?", "Every user: VMs, RDMs, hosts, OpenShift volumes, copies. A yes or no, and why."],
      [Lu.LuDatabase, "How much is left?", "Each pool's fill date, who uses the space, and what nobody uses that we can take back."],
    ];
    for (let i = 0; i < 4; i++) {
      const [I, h, b] = qs[i]; const x = 0.6 + (i % 2) * 6.15; const y = 1.55 + Math.floor(i / 2) * 2.7;
      card(s, x, y, 5.95, 2.45, `question ${i + 1} card`);
      s.addShape(pres.shapes.OVAL, { x: x + 0.35, y: y + 0.4, w: 0.85, h: 0.85, fill: { color: HEX.ink }, line: { type: "none" }, objectName: `question ${i + 1} circle` });
      s.addImage({ data: await icon(I, HEX.orange), x: x + 0.55, y: y + 0.6, w: 0.45, h: 0.45, altText: h, objectName: `question ${i + 1} icon` });
      s.addText(h, { x: x + 1.45, y: y + 0.35, w: 4.3, h: 0.6, fontSize: 21, bold: true, color: HEX.ink, valign: "middle", margin: 0, isTextBox: true, objectName: `question ${i + 1} title` });
      s.addText(b, { x: x + 1.45, y: y + 1.0, w: 4.3, h: 1.25, fontSize: 15, color: HEX.ink2, valign: "top", margin: 0, isTextBox: true, objectName: `question ${i + 1} body` });
    }
  }
  s.addNotes("These are the four questions the storage team gets every day. SANset answers each on one page.");

  // 4. Scale
  s = content("Why");
  s.addText("Built and tested at our full size", { placeholder: "title" });
  {
    const st = [["36,180", "VMs on 2,540 ESXi hosts in 14 vCenters"], ["~83,000", "LUNs and devices on 24 PowerMax, 18 ONTAP, 20 PowerFlex"], ["12", "MDS switches in 2 fabrics, about 6,260 ports"], ["12,400", "OpenShift volumes on 4 clusters"]];
    st.forEach(([n, l], i) => {
      const x = 0.6 + i * 3.08;
      card(s, x, 1.7, 2.88, 2.7, `stat ${i + 1} card`);
      s.addText(n, { x: x + 0.25, y: 1.95, w: 2.4, h: 1.0, fontSize: 44, bold: true, color: i % 2 ? HEX.purple : HEX.orange, margin: 0, isTextBox: true, objectName: `stat ${i + 1} number` });
      s.addText(l, { x: x + 0.25, y: 3.0, w: 2.4, h: 1.2, fontSize: 15, color: HEX.ink2, valign: "top", margin: 0, isTextBox: true, objectName: `stat ${i + 1} label` });
    });
    s.addText([
      { text: "Every page is tested against a simulator of the whole estate before it ships: ", options: { color: HEX.ink2 } },
      { text: "any VM page under a second, search under 100 ms, a 50-row list under 150 ms.", options: { bold: true, color: HEX.ink } },
    ], { x: 0.6, y: 4.85, w: 12.1, h: 0.9, fontSize: 17, margin: 0, isTextBox: true, objectName: "scale note" });
  }
  s.addNotes("About 1 million metric series and 1.6 million topology objects. The simulator fakes all 44 sources at this size.");

  // 5. How it works
  pres.addSection({ title: "What" });
  s = content("What");
  s.addText("How it works", { placeholder: "title" });
  {
    const src = ["vCenter exports", "Aria", "Unisphere (PowerMax)", "PowerFlex", "Harvest (NetApp)", "MDS switches", "UCS Central", "OpenShift"];
    src.forEach((t, i) => {
      s.addShape(pres.shapes.ROUNDED_RECTANGLE, { x: 0.6, y: 1.45 + i * 0.58, w: 2.9, h: 0.48, rectRadius: 0.1, fill: { color: HEX.card }, line: { color: HEX.line, width: 0.75 }, objectName: `source ${t}` });
      s.addText(t, { x: 0.75, y: 1.45 + i * 0.58, w: 2.7, h: 0.48, fontSize: 14, color: HEX.ink, valign: "middle", margin: 0, isTextBox: true, objectName: `source ${t} label` });
    });
    s.addText("read-only", { x: 0.6, y: 6.15, w: 2.9, h: 0.35, fontSize: 12, italic: true, color: HEX.mute, align: "center", margin: 0, isTextBox: true, objectName: "sources note" });
    const box = (x, y, w, h, fill, title, sub, dark, name) => {
      s.addShape(pres.shapes.ROUNDED_RECTANGLE, { x, y, w, h, rectRadius: 0.12, fill: { color: fill }, line: { type: "none" }, objectName: name });
      s.addText([{ text: title, options: { bold: true, fontSize: 17, color: dark ? HEX.white : HEX.ink, breakLine: true } }, { text: sub, options: { fontSize: 13, color: dark ? "D9D4E6" : HEX.ink2 } }],
        { x: x + 0.2, y, w: w - 0.4, h, valign: "middle", margin: 0, isTextBox: true, objectName: name + " text" });
    };
    const arrow = (x1, y1, x2, y2, name) => s.addShape(pres.shapes.LINE, { x: Math.min(x1, x2), y: Math.min(y1, y2), w: Math.abs(x2 - x1) || 0.001, h: Math.abs(y2 - y1) || 0.001, flipV: y2 < y1, line: { color: HEX.mute, width: 1.5, endArrowType: "triangle" }, objectName: name });
    box(4.2, 3.0, 2.4, 1.3, HEX.ink, "Collector", "2 pods, 1 active, gentle budgets", true, "collector");
    box(7.3, 1.75, 2.6, 1.2, HEX.sand2, "Topology file", "who connects to what", false, "topology");
    box(7.3, 4.35, 2.6, 1.2, HEX.sand2, "VictoriaMetrics x2", "latency, IOPS, capacity, 1 year", false, "metrics");
    box(10.5, 3.0, 2.2, 1.3, HEX.orange, "Web app + API", "3 pods, one per node", false, "api");
    arrow(3.5, 3.65, 4.2, 3.65, "arrow sources to collector");
    arrow(6.6, 3.35, 7.3, 2.6, "arrow collector to topology");
    arrow(6.6, 3.95, 7.3, 4.8, "arrow collector to metrics");
    arrow(9.9, 2.4, 10.5, 3.3, "arrow topology to api");
    arrow(9.9, 4.95, 10.5, 4.0, "arrow metrics to api");
    s.addText("Browser · Grafana · team brain (MCP)", { x: 9.6, y: 5.75, w: 3.1, h: 0.6, fontSize: 13, color: HEX.ink2, align: "center", margin: 0, isTextBox: true, objectName: "consumers" });
    arrow(11.6, 4.3, 11.6, 5.75, "arrow api to users");
    s.addShape(pres.shapes.ROUNDED_RECTANGLE, { x: 3.95, y: 1.35, w: 8.95, h: 5.15, rectRadius: 0.15, fill: { type: "none" }, line: { color: HEX.purple, width: 1, dashType: "dash" }, objectName: "cluster outline" });
    s.addText("3 VMs, k3s", { x: 4.15, y: 1.4, w: 2.5, h: 0.35, fontSize: 12, bold: true, color: HEX.purple, margin: 0, isTextBox: true, objectName: "cluster label" });
  }
  s.addNotes("One Go program in three modes: collector, api, probe. Topology is one SQLite file copied to every api pod, so there is no database server. Numbers go to two VictoriaMetrics copies with the source's own timestamps; Grafana reads them too. After an outage, missed windows are refilled from Aria and Unisphere history.");

  // 6. Slow VM
  s = content("What");
  s.addText("Why is this VM slow?", { placeholder: "title" });
  shot(s, "vm", 0.6, 1.45, 7.6, 5.66 * 7.6 / 7.6 * 0.98, "VM page screenshot");
  callouts(s, [
    ["One verdict on top", "Slow now, about 8 times its normal. The array's front end is overloaded. The storage team can fix it."],
    ["The path, hop by hop", "VM, host, fabrics, array, storage group. Red marks where the time goes."],
    ["Proof for specialists", "Director FA-2D over 90% busy, the group behind the load, every flow the switch measured."],
  ], 8.65, 1.6, 4.1);
  s.addNotes("Demo VM ora-prod-db71. The verdict walks every hop over the last 15 minutes and its worst in 24 hours. Many slow VMs with one cause show as one row on Hosts and VMs and one incident.");

  // 7. Impact
  s = content("What");
  s.addText("What breaks if I reboot this switch?", { placeholder: "title" });
  shot(s, "impact", 0.6, 1.45, 7.6, 4.54, "Maintenance impact screenshot");
  callouts(s, [
    ["Pick what goes down", "Switch, port, FI, fabric, host, array port, director, PowerFlex node."],
    ["Lose all paths: must be 0", "VMs that would stop. Each shows why, such as a host whose other fabric is already down."],
    ["Fewer paths: copy to the ticket", "Every VM that runs with no spare while mds-a-01 is down, listed by cluster."],
  ], 8.65, 1.6, 4.1);
  s.addNotes("Also one click from any switch page (Impact if down) or host page (Reboot impact). Check a change takes a whole multi-step plan pasted from the ticket.");

  // 8. Remove + capacity
  s = content("What");
  s.addText("Can I remove it, and how much is left?", { placeholder: "title" });
  shot(s, "lun", 0.6, 1.45, 5.95, 4.27, "LUN page screenshot");
  shot(s, "capacity", 6.75, 1.45, 5.95, 4.27, "Capacity page screenshot");
  s.addText([{ text: "LUN page. ", options: { bold: true, color: HEX.ink } }, { text: "Every user and a remove check. Never says yes while a source it needs is missing.", options: { color: HEX.ink2 } }],
    { x: 0.6, y: 5.95, w: 5.95, h: 0.8, fontSize: 15, valign: "top", margin: 0, isTextBox: true, objectName: "lun caption" });
  s.addText([{ text: "Capacity and Reclaim. ", options: { bold: true, color: HEX.ink } }, { text: "Fill date per pool, who uses the space, and the space nobody uses.", options: { color: HEX.ink2 } }],
    { x: 6.75, y: 5.95, w: 5.95, h: 0.8, fontSize: 15, valign: "top", margin: 0, isTextBox: true, objectName: "capacity caption" });
  s.addNotes("Reclaim lists devices in no storage group, LUNs no host sees, released OpenShift volumes, unmapped PowerFlex volumes, LUNs idle 30 days and NetApp volumes sized wrong. Each row says if it is safe and why.");

  // 9. Fabric
  s = content("What");
  s.addText("Fabric, switches and fabric interconnects", { placeholder: "title" });
  shot(s, "fi", 0.6, 1.45, 6.6, 5.3, "Fabric interconnect page screenshot");
  {
    const pts = [
      [Lu.LuLayoutGrid, "Every port on one map", "Errors, slow drain, flapping and unzoned ports by colour."],
      [Lu.LuTrafficCone, "Congestion", "The slow device that causes it, the links that spread it, and who suffers."],
      [Lu.LuMap, "Fabric map and inventory", "Switches and ISLs per site, zones, end devices, top ports, hardware."],
      [Lu.LuNetwork, "A page per FI", "Uplinks, port-channels, pinning, faults, and the MDS-side load of each cable."],
    ];
    for (let i = 0; i < pts.length; i++) {
      const [I, h, b] = pts[i]; const y = 1.55 + i * 1.33;
      s.addShape(pres.shapes.OVAL, { x: 7.6, y, w: 0.6, h: 0.6, fill: { color: HEX.sand2 }, line: { type: "none" }, objectName: `fabric ${i + 1} circle` });
      s.addImage({ data: await icon(I, HEX.purple), x: 7.74, y: y + 0.14, w: 0.32, h: 0.32, altText: h, objectName: `fabric ${i + 1} icon` });
      s.addText([{ text: h, options: { bold: true, fontSize: 16, color: HEX.ink, breakLine: true } }, { text: b, options: { fontSize: 14, color: HEX.ink2 } }],
        { x: 8.4, y: y - 0.05, w: 4.3, h: 1.2, valign: "top", margin: 0, paraSpaceAfter: 2, isTextBox: true, objectName: `fabric ${i + 1} text` });
    }
  }
  s.addNotes("The Fabric hub has tabs in three groups, like NDFC: Health (fabrics, congestion, optics, switch health), Inventory (fabric map, zones, end devices, switch inventory, configs) and Traffic (top ports, SAN flows). Each switch and FI has its own page. UCS has no per-port response time, so the FI page reads the MDS end of each uplink: utilisation, CRC errors and TxWait.");

  // 10. Home + Ask
  s = content("What");
  s.addText("Start the day on Home, or just ask", { placeholder: "title" });
  shot(s, "home", 0.6, 1.45, 5.95, 5.2, "Home page screenshot");
  shot(s, "ask", 6.75, 1.45, 5.95, 3.25, "Ask SANset screenshot");
  s.addText([
    { text: "Home", options: { bold: true, color: HEX.ink, breakLine: true } },
    { text: "What needs someone now, worst first, grouped into incidents.", options: { color: HEX.ink2, breakLine: true } },
    { text: "Ask SANset", options: { bold: true, color: HEX.ink, breakLine: true } },
    { text: "Plain words in, tables and links out. Numbers always come from SANset's rules; the model only reads the question.", options: { color: HEX.ink2 } },
  ], { x: 6.75, y: 4.95, w: 5.95, h: 1.8, fontSize: 15, valign: "top", margin: 0, paraSpaceAfter: 4, isTextBox: true, objectName: "home ask caption" });
  s.addNotes("Also: What changed and a time machine for any past hour, a printable daily report, Investigations, game days to practise, and alert drafts replayed over 30 days.");

  // 11. Safe by design
  pres.addSection({ title: "How" });
  s = content("How");
  s.addText("Safe by design", { placeholder: "title" });
  {
    const rows = [
      [Lu.LuShieldCheck, "Read-only everywhere", "Read-only accounts. The HTTP client refuses writes. AI tools are read-only too."],
      [Lu.LuWifiOff, "Fully offline", "No internet at install or at run time. Fonts and libraries inside. Vendor phone-home off."],
      [Lu.LuFeather, "Light on the sources", "One poller per source, a call budget, slows down by itself when a source is busy."],
      [Lu.LuServer, "Survives a node", "3 nodes; any one can go down and the web app keeps working. Two copies of every number."],
      [Lu.LuHistory, "No gaps, no false greens", "Refill after outages. What is not measured yet shows grey, never a green tick."],
      [Lu.LuKeyRound, "AD sign-in", "One AD group gets in; only the admin group changes settings."],
    ];
    for (let i = 0; i < rows.length; i++) {
      const [I, h, b] = rows[i]; const x = 0.6 + (i % 2) * 6.15; const y = 1.55 + Math.floor(i / 2) * 1.75;
      card(s, x, y, 5.95, 1.55, `safe ${i + 1} card`);
      s.addShape(pres.shapes.OVAL, { x: x + 0.3, y: y + 0.4, w: 0.75, h: 0.75, fill: { color: HEX.ink }, line: { type: "none" }, objectName: `safe ${i + 1} circle` });
      s.addImage({ data: await icon(I, HEX.orange), x: x + 0.49, y: y + 0.59, w: 0.37, h: 0.37, altText: h, objectName: `safe ${i + 1} icon` });
      s.addText([{ text: h, options: { bold: true, fontSize: 17, color: HEX.ink, breakLine: true } }, { text: b, options: { fontSize: 14, color: HEX.ink2 } }],
        { x: x + 1.3, y: y + 0.15, w: 4.45, h: 1.3, valign: "middle", margin: 0, paraSpaceAfter: 3, isTextBox: true, objectName: `safe ${i + 1} text` });
    }
  }
  s.addNotes("Live reads from the web app are capped at 30 a minute per source. A 429 or 503 from a source halves SANset's rate.");

  // 12. Install and upgrade
  s = content("How");
  s.addText("One file to install, the same file to upgrade", { placeholder: "title" });
  {
    const col = (x, title, steps, name) => {
      card(s, x, 1.55, 5.95, 5.1, name + " card");
      s.addText(title, { x: x + 0.35, y: 1.75, w: 5.3, h: 0.55, fontSize: 21, bold: true, color: HEX.ink, margin: 0, isTextBox: true, objectName: name + " title" });
      steps.forEach((t, i) => {
        const y = 2.5 + i * 0.98;
        s.addShape(pres.shapes.OVAL, { x: x + 0.35, y, w: 0.42, h: 0.42, fill: { color: HEX.purple }, line: { type: "none" }, objectName: `${name} step ${i + 1} dot` });
        s.addText(String(i + 1), { x: x + 0.35, y, w: 0.42, h: 0.42, fontSize: 14, bold: true, color: HEX.white, align: "center", valign: "middle", margin: 0, isTextBox: true, objectName: `${name} step ${i + 1} number` });
        s.addText(t, { x: x + 0.95, y: y - 0.05, w: 4.75, h: 0.9, fontSize: 15, color: HEX.ink2, valign: "top", margin: 0, isTextBox: true, objectName: `${name} step ${i + 1} text` });
      });
    };
    col(0.6, "Install", [
      "3 RHEL 8 or 9 VMs. Copy the bundle from the install zip to node 1.",
      "Fill in node IPs and the UI address. One command: ./install.sh cluster.",
      "No SSH between nodes? Paste the line it prints on nodes 2 and 3.",
      "First data in about 10 minutes. ./install.sh support collects logs.",
    ], "install");
    col(6.75, "Upgrade", [
      "Upload the signed file on Settings > System, or one command.",
      "It checks the signature, the cluster and our settings first.",
      "Backup, then one node at a time, no downtime.",
      "Goes back by itself if any health check fails.",
    ], "upgrade");
  }
  s.addNotes("Proven with no network on RHEL 9: install, signed upgrade, rollback, one node stopped. The bundle holds k3s, every image, the Helm chart, Helm itself and the SANset binary. Nothing is downloaded on site. Releases are signed with ed25519; the nodes trust only our key.");

  // 13. Rollout plan
  pres.addSection({ title: "Rollout" });
  s = content("Rollout");
  s.addText("Rollout plan", { placeholder: "title" });
  {
    const ph = [
      ["Week 1", "Install and probe", "3 VMs, install, run sanset probe on every source, fix field names."],
      ["Week 2", "Pilot", "Storage team uses it daily at one site. Tune thresholds."],
      ["Weeks 3-4", "All sites", "Add every site's sources. Grafana alerts on SANset numbers."],
      ["Month 2", "Daily use", "Change tickets checked in SANset. Daily report to management."],
      ["Then", "Wider", "OpenShift and VMware teams get read access. Brain uses SANset."],
    ];
    s.addShape(pres.shapes.LINE, { x: 0.9, y: 2.55, w: 11.5, h: 0, line: { color: HEX.line, width: 2 }, objectName: "timeline line" });
    ph.forEach(([when, h, b], i) => {
      const x = 0.6 + i * 2.48;
      s.addShape(pres.shapes.OVAL, { x: x + 0.15, y: 2.35, w: 0.4, h: 0.4, fill: { color: i === 0 ? HEX.orange : HEX.purple }, line: { color: HEX.sand, width: 3 }, objectName: `phase ${i + 1} dot` });
      s.addText(when, { x, y: 1.65, w: 2.3, h: 0.5, fontSize: 15, bold: true, color: i === 0 ? HEX.orange : HEX.purple, margin: 0, isTextBox: true, objectName: `phase ${i + 1} when` });
      card(s, x, 3.05, 2.3, 3.0, `phase ${i + 1} card`);
      s.addText([{ text: h, options: { bold: true, fontSize: 18, color: HEX.ink, breakLine: true } }, { text: b, options: { fontSize: 14, color: HEX.ink2 } }],
        { x: x + 0.2, y: 3.25, w: 1.9, h: 2.65, valign: "top", margin: 0, paraSpaceAfter: 6, isTextBox: true, objectName: `phase ${i + 1} text` });
    });
    s.addText("Proposed. Dates move with the site day.", { x: 0.6, y: 6.3, w: 8, h: 0.4, fontSize: 13, italic: true, color: HEX.mute, margin: 0, isTextBox: true, objectName: "rollout note" });
  }
  s.addNotes("Grafana stays the alerting tool. SANset needs no change on any source; rolling back is just turning it off.");

  // 14. What we need
  s = content("Rollout");
  s.addText("What we need to start", { placeholder: "title" });
  {
    const needs = [
      [Lu.LuServer, "3 VMs", "16 vCPU, 32 GB reserved, 600 GB flash each, on 2+ arrays."],
      [Lu.LuKeyRound, "Read-only accounts", "vCenter, Aria, Unisphere, PowerFlex, NetApp, VAST, MDS, UCS Central, OpenShift."],
      [Lu.LuUsers, "Two AD groups", "SANset users, and SANset admins who may change settings."],
      [Lu.LuChartLine, "Our Harvest", "Harvest and VictoriaMetrics addresses, so SANset reads ours, not its own."],
      [Lu.LuBot, "Model gateway (optional)", "URL and key, for Ask SANset in free text and change-plan reading."],
      [Lu.LuCalendarCheck, "One site day", "A day on site to run the probe on the real sources."],
    ];
    for (let i = 0; i < needs.length; i++) {
      const [I, h, b] = needs[i]; const x = 0.6 + (i % 3) * 4.1; const y = 1.55 + Math.floor(i / 3) * 2.6;
      card(s, x, y, 3.9, 2.35, `need ${i + 1} card`);
      s.addImage({ data: await icon(I, HEX.purple), x: x + 0.3, y: y + 0.3, w: 0.45, h: 0.45, altText: h, objectName: `need ${i + 1} icon` });
      s.addText(h, { x: x + 0.3, y: y + 0.85, w: 3.3, h: 0.5, fontSize: 18, bold: true, color: HEX.ink, margin: 0, isTextBox: true, objectName: `need ${i + 1} title` });
      s.addText(b, { x: x + 0.3, y: y + 1.35, w: 3.3, h: 0.9, fontSize: 14, color: HEX.ink2, valign: "top", margin: 0, isTextBox: true, objectName: `need ${i + 1} body` });
    }
  }
  s.addNotes("Everything else is in the install file.");

  // 15. Close
  s = pres.addSlide({ masterName: "SANset dark title", sectionTitle: "Rollout" });
  s.addText("The whole SAN, one picture", { placeholder: "title" });
  s.addText("Full guide: Guide in the SANset menu (or the ? button), and guide/index.html offline.", { placeholder: "body" });
  s.addImage({ data: await logo(), x: 11.3, y: 0.8, w: 1.2, h: 1.2, altText: "SANset logo: a sun on the horizon", objectName: "logo" });
  s.addNotes("Questions.");

  await pres.writeFile({ fileName: OUT });
  if (process.env.APPLY_THEME) await require(process.env.APPLY_THEME).applyTheme(OUT, THEME);
  console.log("wrote", OUT);
})().catch((e) => { console.error(e); process.exit(1); });
