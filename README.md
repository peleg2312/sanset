# SANset v1.1.3 upgrade file

`sanset-bundle-v1.1.3.tar.gz`, signed with the release key (1cb2daf7376ce35e), upgrades from v1.0.0 or newer.
Code: main `c42f0a6` (PR 431). Upload it in Settings > System, or on a node: `sudo sanset-upgrade apply FILE`.
Same topology schema as v1.1.0 (26).

Fixed since v1.1.2 (site nesharim, direct vCenter sources):
- UI down: a PowerFlex disk named two ways (kuparashit's bare id and vCenter's eui. id) failed every
  topology build (vm_rdms, SQLite 1555), so the API never got a snapshot. The build keeps one copy now.
- VMFS datastores from a direct vCenter source had their ds:///vmfs/volumes/ URL as the device: the
  datastore's disks were not read. They are now, so datastore LUNs map and get per-device numbers.
- vmauth "missing route /replica/2": the replica check asks only the replicas that exist.

After the upgrade you can add the vCenter sources back in Settings > Sources.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.1.3 https://github.com/peleg2312/sanset.git sanset-v1.1.3
cd sanset-v1.1.3
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.1.3.tar.gz.part* > sanset-bundle-v1.1.3.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.1.3.tar.gz.part00+sanset-bundle-v1.1.3.tar.gz.part01+sanset-bundle-v1.1.3.tar.gz.part02+sanset-bundle-v1.1.3.tar.gz.part03+sanset-bundle-v1.1.3.tar.gz.part04 sanset-bundle-v1.1.3.tar.gz`,
then `Get-FileHash sanset-bundle-v1.1.3.tar.gz` must match `60f4897448a6ff680868240f001e8284ac131270f63e7b72706df50fb4af597b`.
