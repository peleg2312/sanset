# SANset v1.1.1 upgrade file

`sanset-bundle-v1.1.1.tar.gz`, signed with the release key (1cb2daf7376ce35e), upgrades from v1.0.0 or newer.
Code: main `36b53df` (PRs 424-429). Upload it in Settings > System, or on a node: `sudo sanset-upgrade apply FILE`.
Tested: upgrade v1.1.0 to v1.1.1 on the offline 3-node RHEL 9 rig. Same topology schema as v1.1.0 (26).

New since v1.1.0:
- Game day: pick the site and vCenter, or choose the VM yourself; NetApp, PowerMax and PowerFlex cases pick VMs on their own platform.
- Settings: type a source's password on the screen; SANset stores it in its own Kubernetes Secret.
- Settings: set up the MCP server, plus the SANset Claude Code plugin; /api/mcp answers without an MCP config.
- Narrow windows: the menu stays on the left as an icon rail, and Sign out always fits.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.1.1 https://github.com/peleg2312/sanset.git sanset-v1.1.1
cd sanset-v1.1.1
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.1.1.tar.gz.part* > sanset-bundle-v1.1.1.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.1.1.tar.gz.part00+sanset-bundle-v1.1.1.tar.gz.part01+sanset-bundle-v1.1.1.tar.gz.part02+sanset-bundle-v1.1.1.tar.gz.part03+sanset-bundle-v1.1.1.tar.gz.part04 sanset-bundle-v1.1.1.tar.gz`,
then `Get-FileHash sanset-bundle-v1.1.1.tar.gz` must match `43671f1a058669310c7699c5d7b78b08930a53452f79e32b43308a108c479081`.
