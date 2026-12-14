# SANset v1.1.7 upgrade file

`sanset-bundle-v1.1.7.tar.gz`, signed with the release key (1cb2daf7376ce35e), upgrades from v1.0.0 or newer.
Code: main `e3627ac` (PRs 446-448, on top of 1.1.6). Upload it in Settings > System, or on a node: `sudo sanset-upgrade apply FILE`.

New since v1.1.6:
- vCenter's 20-second VM samples are kept 30 days in a new store (vmfine); the VM chart draws them for ranges
  up to 24 h (PRs 446, 447). No extra vCenter calls.
- Game Day simulates the whole SAN path end to end (PR 448).

Upgrade note: the new 20 s store runs 2 copies, each with a 150 GiB volume and 2 GiB RAM on its node
(about 2.5 GB/day used, ~75 GB for 30 days). It stops taking samples first when a node's disk runs short, so the
main store keeps going. Not wanted: set `vmfine.enabled=false` in the Helm values.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.1.7 https://github.com/peleg2312/sanset.git sanset-v1.1.7
cd sanset-v1.1.7
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.1.7.tar.gz.part* > sanset-bundle-v1.1.7.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.1.7.tar.gz.part00+sanset-bundle-v1.1.7.tar.gz.part01+sanset-bundle-v1.1.7.tar.gz.part02+sanset-bundle-v1.1.7.tar.gz.part03+sanset-bundle-v1.1.7.tar.gz.part04 sanset-bundle-v1.1.7.tar.gz`,
then `Get-FileHash sanset-bundle-v1.1.7.tar.gz` must match `e3c327490627ea7031a5c9b10b3f40513ceee8c4f98fdb8fd2818dfbcf1ad0e4`.
