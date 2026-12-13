# SANset v1.1.0 upgrade file

`sanset-bundle-v1.1.0.tar.gz`, signed with the release key (1cb2daf7376ce35e), upgrades from v1.0.0 or newer.
Code: main `babe4f4` (PRs 373-423). Upload it in Settings > System (v1.0.9 or newer), or on a node: `sudo sanset-upgrade apply FILE`.

Tested before publishing: upgrade v1.0.14 to v1.1.0 on an offline 3-node RHEL 9 rig (verify, stage, backup, rolling apply, health).
Source safety checked: a full-scale run of every source type made only read calls, one at a time per source, within the caps in docs/source-load.md.
The topology schema changes (25 to 26): the api pods wait for the new snapshot, so the upgrade can take up to about 15 minutes
when kuparashit does not answer during it. Two api pods keep serving meanwhile.

New since v1.0.14:
- Sign-in: new light sunrise look and a short way into the app after a correct password.
- Game days: SANset picks the best matching VM itself; agent team answer check, named culprits, what changed, 6 new cases.
- AI on duty: background investigations, watched lists, AI controls (AI reads SANset's own data only, never a source).
- QoS page: IOPS tier plan like the qos script, every VM as a dot with draggable tier lines, routine jobs, CSVs.
- Capacity > Graphs: pick system and pools, 1 day to 1 year, growth and compare.
- Why is it slow: 14 new causes from vendor KB research, OpenShift node, MDS link/FEC/DIRL, PowerFlex and Metro risks, no false link resets.
- Core SAN manager gaps: datastore space, smart zoning, array alerts, vendor capacity, FI uplink load, VSAN trunk check.
- vCenter direct: far fewer calls (one query at a time, 250 VMs a call), vCenter 7/8/9.
- 25 real-site fixes across all sources; faster pages (QoS, lists, VM page, switch impact); guide inside the app (/guide).
- Upgrade: api rollout deadline 25 minutes, so a schema-change upgrade is not rolled back while the new topology builds.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.1.0 https://github.com/peleg2312/sanset.git sanset-v1.1.0
cd sanset-v1.1.0
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.1.0.tar.gz.part* > sanset-bundle-v1.1.0.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.1.0.tar.gz.part00+sanset-bundle-v1.1.0.tar.gz.part01+sanset-bundle-v1.1.0.tar.gz.part02+sanset-bundle-v1.1.0.tar.gz.part03+sanset-bundle-v1.1.0.tar.gz.part04 sanset-bundle-v1.1.0.tar.gz`,
then `Get-FileHash sanset-bundle-v1.1.0.tar.gz` must match `53cd3088ffb8723d907adeec3a6eea3e3f9453a75f41daabfd260a95c17da372`.
