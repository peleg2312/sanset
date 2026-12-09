# SANset v1.0.3 upgrade file

`sanset-bundle-v1.0.3.tar.gz`, signed with the release key, upgrades from v1.0.0 or newer.
Code: main `3f1577a` (MDS reads on NX-OS 8.4 to 9.4 with text fallback, PowerMax/NetApp NAA fix).
Upload it in Settings > System. Split into 4 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b claude/project-thread-tuqrnx https://github.com/peleg2312/sanset.git sanset-release
cd sanset-release/release/v1.0.3
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.0.3.tar.gz.part* > sanset-bundle-v1.0.3.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (PowerShell): `cmd /c copy /b sanset-bundle-v1.0.3.tar.gz.part00+sanset-bundle-v1.0.3.tar.gz.part01+sanset-bundle-v1.0.3.tar.gz.part02+sanset-bundle-v1.0.3.tar.gz.part03 sanset-bundle-v1.0.3.tar.gz`,
then `Get-FileHash sanset-bundle-v1.0.3.tar.gz` must match
`6575790a9ddb35d011fe1f5f225f565b81762190fd705fe6fa9f887adee0641b`.
