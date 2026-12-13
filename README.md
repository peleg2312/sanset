# SANset v1.1.5 upgrade file

`sanset-bundle-v1.1.5.tar.gz`, signed with the release key (1cb2daf7376ce35e), upgrades from v1.0.0 or newer.
Code: main `900a52d` (PR 435, on top of 1.1.4 + PR 434). Upload it in Settings > System, or on a node: `sudo sanset-upgrade apply FILE`.

Fixed since v1.1.4:
- The UI hung (pages 502/504, the warm pass never ended) with NetApp direct (ontap-rest) sources and a
  Harvest database set in Settings > Metrics: the NetApp direct refresh waited on itself for ever.
  After upgrading, un-pause the ontap-rest sources.
- Harvest is the main NetApp source. A direct ONTAP source only fills what Harvest lacks (LUN serials,
  LUN maps, FC LIFs, numbers or events of clusters Harvest has none for) and no longer reads numbers
  or events Harvest already has.
- After an upgrade the browser no longer sticks on a blank page (old UI files): it reloads once (PR 434).

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.1.5 https://github.com/peleg2312/sanset.git sanset-v1.1.5
cd sanset-v1.1.5
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.1.5.tar.gz.part* > sanset-bundle-v1.1.5.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.1.5.tar.gz.part00+sanset-bundle-v1.1.5.tar.gz.part01+sanset-bundle-v1.1.5.tar.gz.part02+sanset-bundle-v1.1.5.tar.gz.part03+sanset-bundle-v1.1.5.tar.gz.part04 sanset-bundle-v1.1.5.tar.gz`,
then `Get-FileHash sanset-bundle-v1.1.5.tar.gz` must match `e947e952599085cdb3553958bf1429e6f1a23cde3cd3b3dd9a70d4c5ec00b026`.
