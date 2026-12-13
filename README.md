# SANset v1.1.4 upgrade file

`sanset-bundle-v1.1.4.tar.gz`, signed with the release key (1cb2daf7376ce35e), upgrades from v1.0.0 or newer.
Code: main `bcb802d` (PRs 431-433). Upload it in Settings > System, or on a node: `sudo sanset-upgrade apply FILE`.
Same topology schema as v1.1.0 (26).

Fixed since v1.1.3:
- Pages (Sources, top bar, estate, problems, counts) hung until HTTP 504 with the API idle: they waited
  without limit on a shared answer load that never finished. A page now waits at most 60 s and then
  shows the last answer or an error; a load stuck for over 3 minutes is replaced by a new one.
- Upgrades take over hand edits on SANset objects (kubectl set env / patch) instead of failing with
  "apply failed with N conflicts" (helm --force-conflicts). This applies to upgrades run by the 1.1.4
  agent, so from the next upgrade on.

Also in it (v1.1.3): topology build fix for a PowerFlex disk named two ways (UI down, vm_rdms 1555),
VMFS datastores from direct vCenter sources read correctly, no more vmauth "missing route /replica/2".

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.1.4 https://github.com/peleg2312/sanset.git sanset-v1.1.4
cd sanset-v1.1.4
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.1.4.tar.gz.part* > sanset-bundle-v1.1.4.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.1.4.tar.gz.part00+sanset-bundle-v1.1.4.tar.gz.part01+sanset-bundle-v1.1.4.tar.gz.part02+sanset-bundle-v1.1.4.tar.gz.part03+sanset-bundle-v1.1.4.tar.gz.part04 sanset-bundle-v1.1.4.tar.gz`,
then `Get-FileHash sanset-bundle-v1.1.4.tar.gz` must match `9e388e1e77f579990f98393504df0577a44fd7cce241d8aeecd0d859a99c8b4d`.
