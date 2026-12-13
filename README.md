# SANset v1.1.2 upgrade file

`sanset-bundle-v1.1.2.tar.gz`, signed with the release key (1cb2daf7376ce35e), upgrades from v1.0.0 or newer.
Code: main `1fb0669` (PR 430). Upload it in Settings > System, or on a node: `sudo sanset-upgrade apply FILE`.
Tested: upgrade v1.1.1 to v1.1.2 on the offline 3-node RHEL 9 rig. Same topology schema as v1.1.0 (26).

New since v1.1.1:
- Game day: better look: compact case list, technology filter, side panel.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.1.2 https://github.com/peleg2312/sanset.git sanset-v1.1.2
cd sanset-v1.1.2
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.1.2.tar.gz.part* > sanset-bundle-v1.1.2.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.1.2.tar.gz.part00+sanset-bundle-v1.1.2.tar.gz.part01+sanset-bundle-v1.1.2.tar.gz.part02+sanset-bundle-v1.1.2.tar.gz.part03+sanset-bundle-v1.1.2.tar.gz.part04 sanset-bundle-v1.1.2.tar.gz`,
then `Get-FileHash sanset-bundle-v1.1.2.tar.gz` must match `ccc9095937c50c442411f0fa604c0b6022155df17d77918bc863f86ba0ebe3b3`.
