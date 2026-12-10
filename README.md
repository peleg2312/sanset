# SANset v1.0.11 upgrade file

`sanset-bundle-v1.0.11.tar.gz`, signed with the release key, upgrades from v1.0.0 or newer.
Code: main `9716028` (PRs 294-310). Upload it in Settings > System.

New since v1.0.10:
- OpenShift: sign-in from config.yaml no longer hidden by sources saved in Settings (site "403 system:anonymous"); that 403 gets its own plain reason.
- ESXi paths, HBA and DAVG/KAVG from Aria (host page, HBA hop, check esx_paths_inactive).
- VM disk chart shows inside the 5 minutes: Aria peak-within-cycle keys (no extra calls), peak band, array overlay per disk.
- SAN path: each HBA shows every zoned array port with busy state and latency; folded paths name the worst one; LIF grid for smart zoning; ISL mark on array ports; iSCSI/NVMe-TCP not drawn as FC.
- NetApp Selective LUN Map: only LIFs on the LUN's reporting nodes count as paths. Needs the optional Harvest "LUN maps" template from docs/vendor/harvest.md.
- Sign-in: several allowed/admin groups; plain username works.
- IOPS and MB/s on VM, LUN, datastore and RDM pages; unread arrays shown; Sources and Settings > Sources agree.
- Grafana pack for the VictoriaMetrics plugin data source.
- Day hunt: short array serials, same-name arrays, many array ports per zone, site-scoped report, What-if MB/s.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.0.11 https://github.com/peleg2312/sanset.git sanset-v1.0.11
cd sanset-v1.0.11
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.0.11.tar.gz.part* > sanset-bundle-v1.0.11.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.0.11.tar.gz.part00+sanset-bundle-v1.0.11.tar.gz.part01+sanset-bundle-v1.0.11.tar.gz.part02+sanset-bundle-v1.0.11.tar.gz.part03+sanset-bundle-v1.0.11.tar.gz.part04 sanset-bundle-v1.0.11.tar.gz`,
then `Get-FileHash sanset-bundle-v1.0.11.tar.gz` must match `a06d29e6fc81bbef1cff03876c2db81f0b1fa2e5d2e4394a3b8edebecc0a50cb`.
