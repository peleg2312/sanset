# SANset v1.0.5 upgrade file

`sanset-bundle-v1.0.5.tar.gz`, signed with the release key, upgrades from v1.0.0 or newer.
Code: main `b90c014`. Upload it in Settings > System.

New since v1.0.4:
- MDS on NX-OS 8.2: commands with no JSON ("no JSON output for this command on this release") are read as text; "show interface counters detailed" without JSON is left out for a day instead of failing the switch.
- MDS SAN Analytics: an answer with a line before its JSON no longer fails ("invalid character 'T'").
- NetApp LUNs without a serial number now show in the LUN list (PR 252).

Split into 4 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.0.5 https://github.com/peleg2312/sanset.git sanset-v1.0.5
cd sanset-v1.0.5
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.0.5.tar.gz.part* > sanset-bundle-v1.0.5.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.0.5.tar.gz.part00+sanset-bundle-v1.0.5.tar.gz.part01+sanset-bundle-v1.0.5.tar.gz.part02+sanset-bundle-v1.0.5.tar.gz.part03 sanset-bundle-v1.0.5.tar.gz`,
then `Get-FileHash sanset-bundle-v1.0.5.tar.gz` must match `98cfaf0753e9a71ab24afc73e22be029bec895083b1771f46ef922c0ede48afc`.
