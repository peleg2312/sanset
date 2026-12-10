# Interop (HCL) check

Is each ESXi host's HBA (or Cisco VIC) driver and firmware, on its ESXi build and UCS release, on the vendors'
compatibility lists, for the arrays and switches it uses? The lists (Broadcom Compatibility Guide, Cisco UCS HCL,
Dell E-Lab, NetApp IMT) never reach the dark site, so someone on the connected side carries the rows in as a
**signed interop pack**, the same way as the advisory pack (docs/advisories.md). SANset matches them against what it
already reads; it makes no new call to any source.

Page: **Interop** (Change and maintenance, next to Advisories). API: `GET /api/interop`. MCP tool: `interop_check`.
Health check: `hba_mixed_ucs` (and `hba_mixed_cluster`, docs/multipath.md).

## What a host gets

Each host is judged in parts: its HBA (one check per distinct model, driver and firmware) and each array and switch
it uses together with its host side. The host's verdict is the worst of its parts:

| Verdict | Means |
|---|---|
| known bad | a row marked `bad` matches (a known issue, a withdrawn driver) |
| off-list | no row lists this combination. The page shows the rows listed for the same model: what to move to |
| unknown | a row could match, but a field it needs is not read for this host (no firmware in the export, UCS release not read, array version missing). SANset never guesses: it names the field |
| listed | a supported row matches. Fields SANset never reads (UCS server model) show as "check by hand" |
| not checked | the loaded rows have nothing for this part (for example no PowerFlex rows) |

**Mixed versions** need no pack: inside one ESXi cluster (HBA driver and firmware per HBA model, ESXi build) and
inside one UCS domain (driver and firmware per VIC model), the page lists every group with more than one value, the
host count per value and the odd hosts (not on the most common value). A host with no value is counted as unknown,
never as a different value. The health checks `hba_mixed_cluster` and `hba_mixed_ucs` raise the same finding on
Health checks.

## Where each field comes from

| Field | Source | When missing |
|---|---|---|
| HBA model, firmware | kuparashit esx export, per HBA (`hbas`/`adapters`/`hba_info`, or host fields `hba_model`, `hba_firmware`; docs/multipath.md) | unknown |
| HBA driver | the same, per HBA; else the host's `hba_driver` field (docs/rollouts.md) | unknown |
| ESXi build | kuparashit esx export `build` ("8.0U3b", "8.0.3-24022510") | unknown |
| UCS domain and server | UCS (the host's WWPNs among the domain's vHBAs) | the host is not a UCS server SANset knows: rows with a UCS release do not apply |
| UCS release | the domain's UCS Manager version, only when SANset reads the domain directly. Read through UCS Central, the version SANset has is Central's own, so the release is **unknown** | unknown, with the reason |
| UCS server model, HBA PCI id | not read by any source | rows that need them say "check by hand"; a row that names a device by PCI id only cannot match |
| PowerMaxOS | Unisphere array details (`sanset_powermax_array_info{ucode}`), as on the Advisories page | unknown |
| ONTAP | Harvest `node_labels{version}`, every node version of the cluster | unknown |
| PowerFlex | the gateway's version, for every system behind it | unknown |
| NX-OS | `show version` (`sanset_source_info`) per switch | unknown |
| Arrays a host uses | arrays whose LUNs the host sees (PowerMax devices, ONTAP LUNs, PowerFlex volumes), PowerMax initiator groups and ONTAP igroups with its WWPNs, PowerFlex SDCs on it | |
| Switches a host uses | MDS logins of its HBAs | |

Aria gives none of these fields. The page's "What SANset can match" table counts known and unknown per field.

## The pack

A `.tar.gz` or `.zip` signed exactly like the advisory pack (`pack.json` with the sha256 of every file, `pack.sig`,
the same trusted keys `api.advisories.keys_file`), with kind `sanset-interop-pack`:

| File | What |
|---|---|
| `interop.json`, `interop/*.json` | rows in our JSON form (an array of rows) |
| `interop/*.csv` | rows in our CSV form (below) |
| `vcg/*.csv`, `vcg/*.json` | Broadcom Compatibility Guide IO-device exports, converted when the pack is read |
| `docs.json` + `docs/*.txt` | matrices carried as text (a PDF turned to text): the model drafts rows, an admin confirms |

The signature and file checks are strict (a changed or extra file refuses the whole pack). The rows are tolerant: a
row that does not parse or validate is left out and listed (file and line) under the pack panel; the rest load. A
pack with no usable row and no text doc is refused.

```
sanset release keygen -out release              # once; the same key as advisory packs and upgrades
sanset interop-pack sample -dir pack             # an example folder
sanset interop-pack convert export.csv > pack/interop/site.json   # see what SANset reads from a file
sanset interop-pack build -key release.key -dir pack -version 2026-12-10 -by gilad -out interop-2026-12-10.tar.gz
sanset interop-pack verify -keys release.pub interop-2026-12-10.tar.gz
```

Carry the file in, then **Interop > Load a pack** (admins: the people who may change Settings). A newer version
replaces the older one; imported files and model drafts stay.

### A row (JSON)

```json
{"id": "BCM-VIC1440-80U3-50043", "source": "broadcom", "component": "hba", "status": "supported",
 "models": ["Cisco UCS VIC 1440"], "pci": ["1137:0045:1137:02a2"],
 "driver": "nfnic", "driver_versions": [{"from": "5.0.0.43", "to": "5.0.0.43"}],
 "firmware": [{"from": "5.2(3c)", "to": "5.2(3c)"}], "esxi": [{"prefix": "8.0U3"}], "ucs": [{"prefix": "4.3"}],
 "server_models": ["UCSB-B200-M6"], "title": "...", "note": "...", "link": "https://..."}
{"id": "DELL-ELAB-PMAX10-80U3", "source": "dell", "component": "powermax", "os": [{"prefix": "6079"}],
 "esxi": [{"prefix": "8.0U3"}], "driver": "nfnic", "driver_versions": [{"from": "5.0.0.41"}]}
```

- `component`: `hba` (an HBA/VIC with driver and firmware on an ESXi release), or `powermax`, `ontap`, `powerflex`,
  `mds`: that system's OS (`os`) together with the host side. An `hba` row needs `models` or `pci`; the others need `os`.
- `status`: `supported` (default) or `bad`. `source`: broadcom, cisco, dell, netapp, other.
- Every field left out means "any". A host part matches a row when every field the row sets matches.
- `models`: matched by whole words, either way round: "VIC 1440" matches "Cisco UCS VIC 1440 mLOM", not "VIC 14400".
- `driver`: the ESXi driver name only (nfnic, lpfc, qlnativefc); the host's "nfnic 5.0.0.43" is split into name and version.
- Version ranges are the advisory pack's: `from`/`to` (both included; `to` also takes its own builds, 5.2(3c) takes
  5.2(3c).1), `below` (not included), `prefix` (a whole train). Versions are compared part by part as on the
  Advisories page: 9.14.1P3 < 9.14.1P10, 8.4(2) < 8.4(2b) < 8.4(2c), 8.0U3 < 8.0U3b.
- ESXi: `{"prefix": "8.0U3"}` is 8.0 Update 3 and its patches (8.0U3b, 8.0.3-24022510). Plain 8.0 with no update is
  `{"from": "8.0", "below": "8.0.1"}` (CSV: `8.0 GA`).

### Our CSV

One row per line, header names matched loosely (case, spaces and `_` ignored; columns we do not know are listed and
ignored). `,` or `;` separated. List cells (models, pci, server models, and versions) take several values split by
`;` or `|`.

| Column | Also read as | Cell |
|---|---|---|
| id | | empty: `<file>-<line>` |
| source | list | broadcom, cisco, dell, netapp, other (or a vendor name) |
| component | kind | hba, powermax, ontap, powerflex, mds |
| status | | supported (empty) or bad |
| models | model, hba model | |
| pci | pci id | vid:did[:svid:ssid] |
| driver | driver name | |
| driver_versions | driver version | versions (below) |
| firmware | firmware version | versions |
| esxi | esxi release | versions |
| ucs | ucs release | versions |
| server_models | server model | |
| os | os version, array os | versions |
| title, note, link | notes, url | |

A version cell: `9.14.1P3` (that version), `9.14.*` or `9.14.x` (the train), `9.14.1..9.14.1P6` (from, to),
`>=9.14.1 <9.15` (from, below; also `<=`), `8.0 GA` (ESXi with no update). `>` alone is refused (use `>=` with the
next version).

### Broadcom Compatibility Guide export

`vcg/*.csv` and `vcg/*.json` (or a file imported on the page that has a model column and a release or VID/DID
column but no `component` column) are read as the Compatibility Guide's IO-device export, one row per device and
release:

| Read from (loosely) | Becomes |
|---|---|
| Brand Name, Partner, Vendor + Model | `models` ("Cisco UCS VIC 1440") |
| VID, DID, SVID, SSID | `pci` |
| Release, Supported Releases ("ESXi 8.0 U3, ESXi 8.0 U2") | `esxi` (ESXi 8.0 with no update: 8.0 only) |
| Device Driver(s) ("nfnic version 5.0.0.45") | `driver` nfnic, `driver_versions` 5.0.0.45 |
| Firmware Version | `firmware` (each value exactly) |
| Device Type | `title` |
| URL, Footnotes | `link`, `note` |

JSON: a list of objects, or one under `data`, `results`, `rows`, `items`, `list` or `devices`; a nested list of
objects (for example `releases`) gives one row per entry with the parent's fields.

## Importing without a signature

**Import a CSV or export** on the page takes one `.csv` or `.json` (our rows, our CSV, or a Broadcom export) from an
admin. Its rows are a draft: shown with the lines left out and the columns not used, and **never matched** until an
admin confirms them (as they are, or edited as JSON). Reject keeps the record; Remove drops it.

## Text matrices: model drafts, admin confirms

For each doc in the pack's `docs.json`, **Draft rows** sends the text to the site's model (`api.ai`) with a forced
`interop_rows` tool and a strict schema (`internal/interop/draft.go`). Every row must quote the line it comes from;
the page shows whether the quote is in the text. Drafts are never matched until an admin confirms; confirm
re-validates every row and leaves out rows that do not validate. Without a model, write the rows by hand on the same
screen, or import them as CSV. The matching is always SANset's own code.

## API

- `GET /api/interop?verdict=&component=&cluster=vc/cluster&q=&site=&offset=&limit=`: counts per verdict, the page of
  hosts (worst first) with every check, clusters with counts (worst first), mixed groups, drafts, coverage, pack.
- `GET /api/interop/rows?component=&q=&offset=&limit=`: the rows in use.
- Admins: `POST /api/interop/pack` (octet-stream, signed pack), `DELETE /api/interop/pack`,
  `POST /api/interop/import?name=FILE` (octet-stream), `POST /api/interop/docs/{id}/draft`,
  `PUT /api/interop/drafts/{key}` `{"Action": "confirm"|"reject"|"reset", "Rows": [...]}`.

The state (pack, imports, drafts) is kept in the `<release>-interop` ConfigMap (`api.interop.configmap`; one api:
`api.interop.file`), at most 900 KiB: keep only the site's models and releases, not a whole export.

## Cost

No source is called. The host stacks are read from the topology once per snapshot (one query over the LUNs each host
sees: about 1.3M `host_luns` rows at full scale) and kept until the next snapshot; the matching is redone every
5 minutes. Hosts that share a stack are judged once: at full scale a few hundred distinct combinations, not 2,540
hosts times the rows. A page of 50 hosts is cut from that.

## Demo

The demo loads a sample pack (made-up rows shaped like the vendors', `internal/interop/sample.go`): the cluster with
an older nfnic driver and VIC firmware has its odd hosts off-list and mixed; the WEB-PROD hosts already on ESXi
8.0U3c match a known-bad row (the bad rollout on the Rollouts page); hosts logged in to the NX-OS 8.4(2c) switches
are off-list for MDS (the sample lists 9.3 and 9.4 only); UCS domains are read through UCS Central, so the UCS release shows as unknown. One text matrix has a model
draft waiting for review.

## Assumptions to check on site

- **Broadcom export format.** The column names above are what the Compatibility Guide's IO-device search showed when
  last seen (Brand Name, Model, Device Type, VID/DID/SVID/SSID, Release, Device Driver(s), Firmware Version); the
  new compatibilityguide.broadcom.com site may name them differently or export another shape. The reader matches
  names loosely and reports what it did not use; check with `sanset interop-pack convert FILE` on the connected side
  before building the pack. If it reads nothing useful, write the rows as our CSV.
- **Cisco UCS HCL, Dell E-Lab, NetApp IMT** have no export SANset reads directly: copy their lines into our CSV, or
  carry the matrix as text and let the model draft rows (admin confirms).
- **kuparashit HBA fields.** HBA model, driver and firmware per HBA, and the ESXi build, are optional fields of the
  esx export (docs/multipath.md, docs/rollouts.md); their key names are not confirmed on site. Without them every host
  is "unknown" for HBA rows and the mixed check says no data.
- **UCS release.** Only domains read directly from UCS Manager give their own release. Through UCS Central the release
  is unknown (Central's `computeSystem` firmware version is not read yet).
- **Model words.** A vendor list and the ESXi export may name one card differently ("Cisco VIC 1440" vs "UCS VIC
  1440 mLOM" match; "LPe32002-M2" vs "Emulex LightPulse LPe32002" do not, since neither name's words are all in the
  other). Add the export's own model name to `models` when an HBA shows as off-list for that reason.
- **"b" in versions.** NX-OS 8.4(2b) and ESXi 8.0U3b are patch letters, later than 8.4(2) and 8.0U3. The version
  order used to read a lone "b" as beta; it no longer does (advisory rules use the same order).
- Who builds the interop pack on the connected side, and how often (with the advisory pack, monthly, is enough).
