# SANset v1.0.12 upgrade file

`sanset-bundle-v1.0.12.tar.gz`, signed with the release key, upgrades from v1.0.0 or newer.
Code: main `556bd77`. Upload it in Settings > System (v1.0.9 or newer), or on a node: `sudo sanset-upgrade apply FILE`.

New since v1.0.11:
- PowerMax data reduction: Unisphere's own field name `data_reduction_ratio_to_one` is asked too; a refused field (400) is a note once a day per array that says nothing else is affected (only the Ransomware data-reduction signal is missing).

Everything in v1.0.11 is included (OpenShift sign-in fix, ESXi paths from Aria, VM disk peaks, SAN path per array port, NetApp Selective LUN Map, several sign-in groups).

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.0.12 https://github.com/peleg2312/sanset.git sanset-v1.0.12
cd sanset-v1.0.12
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.0.12.tar.gz.part* > sanset-bundle-v1.0.12.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.0.12.tar.gz.part00+sanset-bundle-v1.0.12.tar.gz.part01+sanset-bundle-v1.0.12.tar.gz.part02+sanset-bundle-v1.0.12.tar.gz.part03+sanset-bundle-v1.0.12.tar.gz.part04 sanset-bundle-v1.0.12.tar.gz`,
then `Get-FileHash sanset-bundle-v1.0.12.tar.gz` must match `c926993684af9c72501c13b59b25427d2da4a07f22a90cf738be0288e4c78ced`.
