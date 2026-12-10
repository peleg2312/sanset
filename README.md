# SANset v1.0.14 upgrade file

`sanset-bundle-v1.0.14.tar.gz`, signed with the release key, upgrades from v1.0.0 or newer.
Code: main `7f51de2` (PRs 322-324). Upload it in Settings > System (v1.0.9 or newer), or on a node: `sudo sanset-upgrade apply FILE`.

New since v1.0.13:
- PowerFlex array page: its hosts are its SDCs (ESXi host, OpenShift node or other host): Hosts tile "Hosts (SDCs)" with the split, one SDC list on the Hosts tab, volume rows show the SDCs each is mapped to. Never "no ESXi host sees it".
- MDS: Smart Licensing licence usage is read (`show license usage`); an unreadable one is a note, not "partly working".
- Settings > Sources: saving a source again retries a held login at once (after a URL or password fix).
- VM page: busy LIFs in one line with a table to show; day hunt round 11 fixes.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.0.14 https://github.com/peleg2312/sanset.git sanset-v1.0.14
cd sanset-v1.0.14
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.0.14.tar.gz.part* > sanset-bundle-v1.0.14.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.0.14.tar.gz.part00+sanset-bundle-v1.0.14.tar.gz.part01+sanset-bundle-v1.0.14.tar.gz.part02+sanset-bundle-v1.0.14.tar.gz.part03+sanset-bundle-v1.0.14.tar.gz.part04 sanset-bundle-v1.0.14.tar.gz`,
then `Get-FileHash sanset-bundle-v1.0.14.tar.gz` must match `b7fbcda61c194f859d2ae2adb9b1ba9d9b9e15bb207026df9e7f446b272edc36`.
