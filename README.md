# SANset v1.1.6 upgrade file

`sanset-bundle-v1.1.6.tar.gz`, signed with the release key (1cb2daf7376ce35e), upgrades from v1.0.0 or newer.
Code: main `d7d12a2` (PRs 436-445, on top of 1.1.5). Upload it in Settings > System, or on a node: `sudo sanset-upgrade apply FILE`.

New since v1.1.5:
- Dark mode on every page, new top bar and popups (PR 436).
- Sign-in page: a moving dusk scene (soft aurora and data streams), smoother on slow PCs (PRs 442, 445).
- One MDS switch can carry fabric A and fabric B as two VSANs, detected or set in Settings > Sources (PR 438).
- Game Day: cases by platform, 4 new cases, LUN masking, fast VM pick (PRs 440, 443).
- QoS: "Run analysis now" button with progress (PR 441).
- Bug hunts like the site failures, about 36 fixes (PRs 437, 439, 444): same object from two sources, id spellings,
  stuck leader term, hosts in maintenance, a paused vCenter's file pruned, helm pending revisions cleared on
  upgrade/rollback, views and migrations kept on rollback, PowerMax on two Unisphere servers.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.1.6 https://github.com/peleg2312/sanset.git sanset-v1.1.6
cd sanset-v1.1.6
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.1.6.tar.gz.part* > sanset-bundle-v1.1.6.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.1.6.tar.gz.part00+sanset-bundle-v1.1.6.tar.gz.part01+sanset-bundle-v1.1.6.tar.gz.part02+sanset-bundle-v1.1.6.tar.gz.part03+sanset-bundle-v1.1.6.tar.gz.part04 sanset-bundle-v1.1.6.tar.gz`,
then `Get-FileHash sanset-bundle-v1.1.6.tar.gz` must match `7fd9bde52c1ce042d86de611099c13a7492760ff7b632bc6e039d673e6cdc1ba`.
