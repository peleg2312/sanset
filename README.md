# SANset v1.0.13 upgrade file

`sanset-bundle-v1.0.13.tar.gz`, signed with the release key, upgrades from v1.0.0 or newer.
Code: main `70094ea` (PRs 312-321). Upload it in Settings > System (v1.0.9 or newer), or on a node: `sudo sanset-upgrade apply FILE`.

New since v1.0.12:
- MDS: source URLs may be http:// (NX-API http port), with an http/https choice per source in Settings > Sources.
- MDS: zones made of fcaliases resolve to their pWWNs (`show fcalias`); unreadable zoneset rows keep the last good zones instead of "no zone" everywhere; smart-zoning device-alias members kept.
- PowerFlex array page, Hosts tab: every SDC with its ESXi host or OpenShift node (by CSI node id = SDC GUID, name or IP), IPs, state, version, mapped volumes. The OpenShift account needs get/list on nodes.
- PowerFlex: SDC matched to its ESXi host also by host name inside the SDC name and by its mapped volumes (fixes the SDC error on PowerFlex RDMs). PowerFlex 3.8 / any 3.x works.
- IOPS and MB/s show average and max within 5 minutes on VM, LUN, datastore, RDM and host pages.
- SANset tab icon.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.0.13 https://github.com/peleg2312/sanset.git sanset-v1.0.13
cd sanset-v1.0.13
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.0.13.tar.gz.part* > sanset-bundle-v1.0.13.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.0.13.tar.gz.part00+sanset-bundle-v1.0.13.tar.gz.part01+sanset-bundle-v1.0.13.tar.gz.part02+sanset-bundle-v1.0.13.tar.gz.part03+sanset-bundle-v1.0.13.tar.gz.part04 sanset-bundle-v1.0.13.tar.gz`,
then `Get-FileHash sanset-bundle-v1.0.13.tar.gz` must match `bbb5e40b4ddfca7e8683b2c9fe842b5ed746fa4e9b27380b1fbd00d8a04ef56c`.
