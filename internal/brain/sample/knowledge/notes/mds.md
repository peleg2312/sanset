# MDS notes

- `show interface counters detailed` is the read we trust for TxWait; NX-API answers it in about 2 s per switch.
- Port-channel po10 (mds-a-01 to ucs-dc1-a) has 8 members; a member down is a warning, two is a page.
- Never run `shut` on an F-port without the host owner on the call.
