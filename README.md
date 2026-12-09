# SANset v1.0.4 upgrade file

`sanset-bundle-v1.0.4.tar.gz`, signed with the release key, upgrades from v1.0.0 or newer.
Code: main `1f44ac1`. Upload it in Settings > System.

New since v1.0.3:
- MDS: answers too large for one NX-API reply (a large FLOGI database) are read as text first, so chunk mode is rarely needed; a lost chunk is asked once more.
- MDS: a slow switch that times out on a joined call gets one command per call from then on (`mds.answer_timeout`, default 150s).
- PowerFlex: volumes deleted mid-cycle are skipped instead of failing the source.
- Per-LUN numbers everywhere; optional PowerMax per-device pull (a setting).

Split into 4 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.0.4 https://github.com/peleg2312/sanset.git sanset-v1.0.4
cd sanset-v1.0.4
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.0.4.tar.gz.part* > sanset-bundle-v1.0.4.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.0.4.tar.gz.part00+sanset-bundle-v1.0.4.tar.gz.part01+sanset-bundle-v1.0.4.tar.gz.part02+sanset-bundle-v1.0.4.tar.gz.part03 sanset-bundle-v1.0.4.tar.gz`,
then `Get-FileHash sanset-bundle-v1.0.4.tar.gz` must match
`c980c57f6e3753e47d96868b6030a79a41dc1ce6379fb2beaf0aa836e82ee1ff`.
