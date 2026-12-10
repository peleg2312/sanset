# SANset v1.0.10 upgrade file

`sanset-bundle-v1.0.10.tar.gz`, signed with the release key, upgrades from v1.0.0 or newer.
Code: main `1868a23` (PRs 287-297). Upload it in Settings > System.

New since v1.0.9:
- PowerMax FE ports: one 404 no longer hides ports for the whole server for an hour; every Unisphere address form is tried per array (flat port list, /system directors, 9.x directors, port groups), the working one is reused, and each address tried is shown. Remote SRDF arrays say so.
- PowerMax performance 404: the line says per array what to check (System Registrations, Monitor + Performance Monitor roles) or that the array is remote / not registered. Refused optional fields are notes, not "partly working".
- NetApp: LUN numbers from every Harvest collector (ZapiPerf, RestPerf, KeyPerf, older names); the note names which perf collector owns LUNs; docs/harvest-fc-lif.md for every poller type. Settings > NetApp lists every cluster (PR 297).
- MDS/UCS: one port classification everywhere (ISL, FI, core uplink, host, array); every MDS read tolerant to per-release keys; UCS WWPNs and attributes in every form; FLOGI state; FI page shows the MDS port-channel counters.
- All sources: version-specific addresses with remembered alternatives, optional reads, slow waits; unread arrays and clusters kept; id spellings matched across sources; "login not known" instead of red; exclude lists everywhere.
- UI: no false claims on a messy estate (hidden paths, one fabric, no host, late); search anywhere; snapshots not counted as LUNs; capacity units and filters; site filter leaks; What-if math; one problem count.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.0.10 https://github.com/peleg2312/sanset.git sanset-v1.0.10
cd sanset-v1.0.10
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.0.10.tar.gz.part* > sanset-bundle-v1.0.10.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.0.10.tar.gz.part00+sanset-bundle-v1.0.10.tar.gz.part01+sanset-bundle-v1.0.10.tar.gz.part02+sanset-bundle-v1.0.10.tar.gz.part03+sanset-bundle-v1.0.10.tar.gz.part04 sanset-bundle-v1.0.10.tar.gz`,
then `Get-FileHash sanset-bundle-v1.0.10.tar.gz` must match `111951760c7129831b25cc9613ad54f58c973ac8cd459819bae6f27c7961ad26`.
