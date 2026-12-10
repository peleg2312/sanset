# kuparashit API

On site SANset reads kuparashit through its HTTP API, not files.

## What we know (Gilad)

- Three downloads: esx, vm, ds. Each covers **all** vCenters (not one call per vCenter).
- Base URL: given on site. Sign-in: a token.
- Real layout (Gilad, 2026-12-08), shape a below; `url` is ignored:
  - esx: `{<vc>: {<esx>: {pwwns: [...], url, vc, luns: [naa...], cluster, fi}}}`
  - vm: `{<vc>: {<vm>: {naas: [naa...] or "not found", url, datastore: <one name>, hostname: <esx>}}}`
  - ds: `{<vc>: {<ds>: {naa, url, cluster: <ds cluster>, size}}}`
  - A VM lists one datastore, so a VM with only a second disk on a datastore is not seen: the device page and the delete check say "check first" (below).
- Other shapes are still accepted; the probe says which one came.

## Config

```yaml
sources:
  - name: kuparashit-api
    type: kuparashit
    url: https://kuparashit.example.local
    token_file: /etc/sanset/secrets/kuparashit-token   # or token_env
    ca_file: /etc/sanset/ca/internal-ca.pem            # tls_server_name, insecure_skip_verify as other sources
    interval: 1h                                       # default 1h
    kuparashit:
      token_header: Authorization   # default
      token_prefix: "Bearer "       # default with Authorization; none with any other header
      esx_path: /esx                # defaults /esx /vm /ds; a query is allowed
      vms_path: /vm
      ds_path: /ds
```

Also on Settings > Sources ("kuparashit API").

## How SANset knows there is a new snapshot

It asks. Every `interval` (default 1h, set per source in Settings > Sources) the
leader collector GETs the three downloads.

- If the API sends `ETag` or `Last-Modified`, the next GET carries
  `If-None-Match` / `If-Modified-Since`. An unchanged download answers
  `304 Not Modified`: a few hundred bytes, nothing parsed. Then a short interval
  (10-15 min) costs almost nothing. The probe row "change check" says whether
  the API does this.
- Without them, each GET downloads everything. The result is compared with the
  files on disk: identical data is not rewritten, and the topology is rebuilt
  only when a file really changed (by hash). Keep 1h then, or match kuparashit's
  own snapshot schedule.

## What it does

Every interval, on the leader collector only (and once at start when the folder has no file newer than the interval): three GETs, one at a time
(1 session, 1 call/s), gzip, stream-decoded. Read-only: GET only.

Size. Each answer is one JSON for all 14 vCenters, no paging. At the site's
worst case (2,540 hosts x 2,048 NAAs, 36,180 VMs x 60 RDMs) that is about
280 MB (20 MB gzipped). Measured (`SANSET_BIG=1 go test ./internal/sources/kupapi -run SiteScale -v`):
fetch and write about 500 MB of heap at the peak, nothing kept after the
cycle; reading the files back about 235 MB held (NAAs shared between hosts).
The collector's limit is 4 GiB. Timeouts: 5 min for the first byte, then any
length of download as long as bytes keep coming; 2 min without a byte fails
the GET and it is tried again. A cut answer never parses, so the old files stay.
The topology job checks the folder every 30 s but parses a file again only
when it changed. With `ETag`, a 304 counts only after the files were written
from that answer; when one download changed and another answered 304, the
unchanged one is fetched again in full (no download is kept in memory
between cycles).

Then one file per vCenter (`{vc, esx, vms, ds}`, the export file format) into
`collector.kuparashit_dir` (default `<inventory_dir>/kuparashit` when unset).
Writes are atomic (temp file, fsync, rename). The topology job sees the new
hashes on its next tick and rebuilds. With both a folder and an API source,
the API source writes into the folder.

Guards. Nothing is written, old files stay, and a problem is counted
(`sanset_source_problems_total{source="kuparashit"}`) when:

- any of the three downloads fails, does not parse, or is empty;
- the fewest vCenters in any download is half or less of last time
  (believed after 3 fetches in a row);
- a download announces more items or pages than it holds (`total`,
  `total_pages`, a `nextPageToken` or cursor): a first page is never taken
  for the whole estate.

Paging: a next link (`next`, `nextLink`, `@odata.nextLink`, `next_page_url`,
`links.next` or `links.next.href`) is followed to the last page, only on
the source's own host and under its URL (the token goes nowhere else). A
refused token (401/403) is asked again once after 2 s, so a token file
rotated between two pages does not fail the fetch.

Text: a UTF-8 byte order mark and UTF-16 (PowerShell 5 `Out-File`) are read,
in the API and in folder files; names keep their Hebrew. A vCenter spelled
with other case in another download is one vCenter. NAAs with `:` or `-`
between the bytes, or `0x`, are read as the same NAA. A vCenter name that
is not plain `A-Z a-z 0-9 . _ -` gets a short hash in its file name.

A vCenter missing from the downloads keeps its file for 3 fetches, then the
file is removed. A vCenter missing from ONE download while the others have it
(its vm list was not exported), or with far fewer items there than last time
(under half: an export cut short behind the API, still valid JSON with 200),
keeps its last items of that kind in its file, until the thin answer repeats 3
fetches in a row (also across a restart: the file on disk is the last good).
Logged once per fetch (`shrink_kept_last_good`, "vc04: the vm download is missing
it, last time 2,600; its last vm items are kept (fetch 1 of 3 ...)"),
`sanset_inventory_kept{source="kuparashit",object="vc04 vm"}` = 1, and the
Sources page shows the source late with that reason (sansim `kup-vc-missing`,
`kup-thin`).

Stale. The kuparashit API answering is not enough: `sanset_pull_lag_seconds`
of the source is the inventory's age, the downloads' `Last-Modified` when all
three give one (a `Last-Modified` equal to the answer's own time means "built on
request" and is ignored), else the time an export file last changed. After a
day without one change (36,000 VMs move hosts every day) the Sources page shows
the source late: "the vCenter inventory has not changed for 2d...". One vCenter
whose file has not changed for a day while others did is logged once
(`vcenter_stale`). `sanset probe` prints each download's `Last-Modified` and
warns past a day (sansim `kup-stale`).

304 answers are trusted for 6 hours; then each download is asked in full
once, so a server whose ETag does not follow its data is caught. A new ETag
with the same data (`kup-etag-churn`) rewrites no file and rebuilds nothing.

Sign-in: a token file that cannot be read fails the fetch with that reason
(no call is made). A 401/403 after the retry says "the kuparashit API refused
the sign-in ... the token is wrong, expired or lacks access" (or "no token is
configured"). With no token configured no auth header is sent. Inside a file, the Loader's own guards still apply (a file
whose hosts or VMs halve is held for an hour).

Metrics: `sanset_pull_*{source="kuparashit",instance="<name>"}` (progress per
download), `sanset_kuparashit_objects{instance,vc,kind}`.

## Shapes accepted

Per download (kind esx, vm or ds):

| shape | example |
|---|---|
| a by-vcenter | `{"vc01": {"esx-01": {...}}}`, also `{"vc01": {"esx": {...}}}` and `{"vc01": [rows]}` |
| b rows | `[{"vc": "vc01", "name": "esx-01", ...}]` |
| c by-name | `{"esx-01": {"vc": "vc01", ...}}` |
| d wrapper | any of the above in `{"data" \| "items" \| "results" \| "value" \| "result": ...}` |

vCenter keys tried: `vc, vcenter, vCenter, vc_name, vcenter_name, vcName`.
Name keys: esx `name, hostname, esx, host, esx_name`; vm `name, vm, vm_name, vmname`
(never `hostname`: on a VM that is its host); ds `name, ds, datastore, ds_name`.
Item fields as in the export files: esx `pwwns, luns, cluster, fi` (plus optional multipath and HBA
records, [multipath.md](multipath.md)); vm
`hostname, datastore, naas`; ds `naa, size, cluster`.
An unknown shape fails with the top-level keys it saw.

### A VM's datastores (roadmap #19)

A VM's datastore may come as one name or as a list. Key forms accepted:
`datastore: "ds1"` (home), `datastore: ["ds1", "ds2"]` (home first),
`datastores: [...]`, `ds: [...]` and `disks: [{"datastore": ...}]`.
These key names are guesses until the site probe. Every listed datastore gets VM paths.
The home datastore is the first one (`vms.datastore_id`; `vm_datastores.home = 1`).

Per vCenter: when no VM lists more than one datastore, the export names one per VM.
Then a VM with only a second disk on a datastore is missing. The device page and the
delete check say "VMs homed here: N. VMs with only a second disk here are not in the
export: check first." Never safe.

### A datastore's device

`naa` may be one device or a list (a VMFS spanning several extents, head
first; also read from `extents`). Every extent is a datastore LUN: it gets
VM paths, "in use" on its device page, and it is never an unused LUN. An
empty spanned datastore is one Reclaim item that says how many devices to unmask.

NFS and vSAN datastores have no device: `naa` "not found", empty, an NFS
export (`10.1.2.3:/vol/x`) or a vSAN id. They get no LUN (before, every one
became one shared fake LUN `naa.not found`, and every VM on NFS showed "host
does not see" it). On Reclaim an empty one says "not on a SAN device". The
probe note `datastores` counts both kinds. At the site NFS datastores have an
empty or missing `naa` (Gilad, 2026-12-08): such a datastore is marked "NFS",
never a "Datastore with no LUN" problem. PowerFlex datastores and RDMs carry
`eui.<system id><volume id>` in `naa` / `naas` / `luns` (docs/powerflex.md).

### Messy values (real-site hunt, 2026-12-09)

One value SANset cannot read never fails a vCenter or a download any more
(the `size` "1.65TB" did, PR 244). Each vCenter's export is read item by
item: an item that still cannot be read is left out and named in the
problems (`sanset_source_problems_total{source="kuparashit",kind="bad_items"}`)
and in `sanset probe` ("vCenter vc01: 2 vms items SANset cannot read: left out: ...").
Accepted forms (sansim modes `kup-odd-types`, `kup-placeholders`, `kup-name-drift`,
`kup-html`, `kup-gzip-raw`, docs/simulation.md):

- `pwwns`, `luns`, `naas`, `datastore`, `naa`: a list, one string, a comma-separated string,
  null, a list of objects (`{"wwpn": ...}`, `{"naa": ...}`, `{"name": ...}`), a map (`{"vmhba1": "50:..."}`).
  Items that are bools or nested lists are dropped.
- WWPN: colons or not, any case, `0x`, dashes, decimal integer, `fc.<wwnn>:<wwpn>`.
- Device ids: `naa.` or bare hex, any case, `eui.`, `t10.`, and the ESXi `vml.02...` id (read as its NAA).
  `mpx.*` (local disks) and placeholders are no LUN: left out and counted ("N device ids ... not SAN devices").
- "nothing": "", null, "not found", "Not Found", "N/A", "none", "-", "null", "unknown".
- `hostname`, `cluster`, `url`, `vc`: a string, a number, the first item of a list, or an object's name.
  `fi` as a list is joined ("fi01-a, fi01-b"). `cluster` null is a standalone host.
- A VM's `hostname` and `datastore` find their host / datastore in another case, with spaces around,
  as `[ds1] vm/vm.vmx`, or (hosts only) by the first DNS label when only one host has it.
- One vCenter spelled `vc01` in one download and `VC01.corp.local` in another is one vCenter, named
  as the esx download names it. Section keys in any case (`VMs`), `"vms": []` (empty).
- A row in a list that is not an object (null, text) is left out and counted.
- An HTML page with 200 fails the cycle with "vm download is an HTML or XML page titled ...", the last

After the parser (round 2, sansim `kup-joined-ids`, `kup-device-forms`, `kup-left-out`, `kup-boot-lun`):

- Several ids in one string are split for `naas` and datastore `naa` too (`"a, b"`, `"a;b"`, `"a | b"`,
  PowerShell's space-joined `"a b"`), not only for `luns`. Before, a VM's joined `naas` were dropped and its
  RDM LUNs read as unused ("unmask them").
- Device ids inside other text are read: `naa.X:1` (VMFS partition; before a 33-digit phantom device),
  `/vmfs/devices/disks/naa.X`, a display name `EMC Fibre Channel Disk (naa.X)`, `vml.02...:1`.
- A datastore `naa` that is neither a device id nor NFS (`host:/path`, `nfs...`), vSAN, vVol or pmem is
  "device unknown" (problem line "N datastores whose device SANset cannot read"), not "not on a SAN device".
- A vCenter read in part (items left out, or a datastore device unknown) is recorded (meta
  `vcenters_partial`, issue `vcenter_partial`). An unused LUN or stale RDM of such a vCenter says "check
  first: read in part" on its page and on Reclaim, never "unmask" or "remove the mapping".
- A LUN only one host sees with no datastore or RDM (not PowerFlex) says "check first: most likely its
  boot LUN (boot from SAN) or a local disk", never "unmask from 1 host".
  files stay. A gzipped body without `Content-Encoding` is unzipped. A BOM is dropped.

## Check on site

`sanset probe -config site.yaml -source kuparashit-api -capture /tmp/sanset-kup`:
shape per download, items per vCenter, item keys, `found`/`MISSING` per field.

Assumptions to confirm:

1. Base URL and the three paths (defaults `/esx`, `/vm`, `/ds`).
2. Token header and prefix (default `Authorization: Bearer <token>`).
3. The shape of each download, and the vCenter and name keys.
4. Item fields have today's names (pwwns, luns, cluster, fi, hostname, datastore, naas, naa, size).
5. ~~`size` is bytes.~~ Seen on site FN (2026-12-09): a string with a unit, `"1.65TB"`. The parser
   (`kuparashit.ParseSize`) takes bytes as a number or string, or a unit B/KB/MB/GB/TB/PB or KiB...PiB,
   any case, with or without a space, decimal point or comma. KB...PB count as 1024 (as vSphere shows
   them). A size it cannot read is left empty for that datastore and named in the export's problems;
   the rest of the file loads. A plain number with no unit is bytes, unless it is too small to be a
   datastore's bytes: under 1,048,576 it is read as GB (PowerCLI `CapacityGB`, `1689.75`), under 2^30 as
   MB, and the export's problems say so ("N datastore sizes are plain numbers too small to be bytes:
   read as GB (check on site)"; sansim `kup-plain-sizes`).
6. VM names are unique per vCenter (shape c needs names unique across all vCenters).
7. Each download is complete in one answer, or pages with a next link (see Paging).
8. A download of all vCenters answers in under 2 minutes to the first byte.
9. Per-LUN multipathing (path policy, IOPS limit, SATP, queue depth, path states) and HBA model, driver and
   firmware per host: present at all, and under which keys? See [multipath.md](multipath.md) for the forms
   accepted; the probe's `multipath` note says what came.
10. Does a VM row list every datastore of the VM, and under which key? The probe note
   `vm datastore keys` counts VMs per key form and VMs with more than one.
10. What `naa` holds for a VMFS on several extents (a list? the head only?) and for
    NFS / vSAN datastores. The probe note `datastores` counts both.
