# SANset v1.0.8 upgrade file

`sanset-bundle-v1.0.8.tar.gz`, signed with the release key, upgrades from v1.0.0 or newer.
Code: main `6b5f0f9`. Upload it in Settings > System.

New since v1.0.7:
- Settings > NetApp: leave out clusters and SVMs you don't want from Harvest (PR 265).
- Safer "can I remove this": stale vCenter export, OpenShift, array or MDS data, hosts without HBA WWPNs, and PowerFlex map-to-all volumes now say "check first" and name the stale source, never "safe" or "no VMs affected".
- AD sign-in: `group: Domain Users` now matches (primary group); only the signed-in account's groups are checked; a DC that hangs after bind is skipped; `api.auth.trusted_proxies` so one proxy can't lock out the whole site; key rotation without bounced logins.
- Israel DST: "normal for this hour" and "week before" use the local clock (were wrong for 5 weeks after the change). Estate export peak hour in site time.
- Reliability: refills no longer overwrite each other (tested with 20-min outages + collector kill: no gaps); API replicas back off instead of re-downloading a bad snapshot every few seconds; a new leader rebuilds a broken topology at once; server time limits (slow 2 GB upload still works).
- Fixes: VM list sorted by latency/IOPS lost 716 of 36,180 VMs; Hosts sort by paths returned 500; CSV ids with leading zeros stay text in Excel; empty Reclaim CSV no longer crashes.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.0.8 https://github.com/peleg2312/sanset.git sanset-v1.0.8
cd sanset-v1.0.8
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.0.8.tar.gz.part* > sanset-bundle-v1.0.8.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.0.8.tar.gz.part00+sanset-bundle-v1.0.8.tar.gz.part01+sanset-bundle-v1.0.8.tar.gz.part02+sanset-bundle-v1.0.8.tar.gz.part03+sanset-bundle-v1.0.8.tar.gz.part04 sanset-bundle-v1.0.8.tar.gz`,
then `Get-FileHash sanset-bundle-v1.0.8.tar.gz` must match `4771369a3754d928171dc1b7109edd3a41ac92bd28f47b1fdab105a6429e52da`.
