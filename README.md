# SANset v1.0.1 download

This branch holds only the release files (no code). Code: main `1456f2b`, guide `d004f48`.

The install zip is split into 5 parts, because GitHub refuses files over 100 MB.

## Download and join

```sh
git clone --depth 1 -b claude/project-thread-tuqrnx https://github.com/peleg2312/sanset.git sanset-release
cd sanset-release/release
sha256sum -c PARTS.SHA256SUMS
cat sanset-install-v1.0.1.zip.part* > sanset-install-v1.0.1.zip
sha256sum -c SHA256SUMS
```

On Windows (PowerShell): `cmd /c copy /b sanset-install-v1.0.1.zip.part00+sanset-install-v1.0.1.zip.part01+sanset-install-v1.0.1.zip.part02+sanset-install-v1.0.1.zip.part03+sanset-install-v1.0.1.zip.part04 sanset-install-v1.0.1.zip`,
then `Get-FileHash sanset-install-v1.0.1.zip` must match SHA256SUMS
(`e266d5dde4495e849a5232bcb561733260a10eea6c4023384d928a7d63015b72`).

- `sanset-install-v1.0.1.zip`: open README-FIRST.html inside it.
- `sanset-guide.zip`: offline HTML guide and slide deck.
