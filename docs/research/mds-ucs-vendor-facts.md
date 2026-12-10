# r1-research: Cisco MDS NX-API / UCS Central vs SANset assumptions

Method: Cisco web docs reachable through fetch (many Cisco guide pages failed or were intro-only), release-note pages for 8.4(2f), 8.5(1), 9.2(2), 9.3(2a), 9.4(2a), open-source client code (cisco.nxos httpapi, pynxos, ucsmsdk), a Dell KB, Cisco whitepapers. Things I could NOT verify are marked UNVERIFIED. The full MDS Programmability Guide chapter "Using NX-API" (cisco.com .../mds9000/sw/9x/programmability/...) returned a client error, so the exact error-code table and the "max sessions" figure were not read from Cisco; the 501 text, chunk, sid, max-10, 1 MB and cookie facts below come from a Cisco-derived NX-API chapter (manualmachine copy of the Nexus 5000 programmability guide, same NX-API engine) and developer.cisco.com.

## MISMATCHES (top) and suggested fixes

| # | Severity | Where | What | Suggested fix |
|---|---|---|---|---|
| M1 | wrong data / wrong expectation | docs/mds.md:52 (`_rxwait_total (NX-OS 8.5+)`), internal/sources/mds/parse.go:459 comment, docs/congestion.md:14 ("NX-OS 8.5 and later") | Cisco's RxWait white paper says RxWait is "enabled by default on Cisco MDS 64G switches since NX-OS release 9.3(2)" and only for 64G-capable ports (F64 ASIC: 9700 48-port 64G module, 9396V/9124V/9148V/9396T-class). 8.5(1) release notes list TxWait port-monitor (preview) but NO RxWait. So on the site's 8.2/8.4/9.2 switches RxWait will never exist, and on 9.4 it exists only on 64G ports. | Reword docs/comment to "NX-OS 9.3(2)+, 64G ports only". Make the congestion page and probe say "RxWait not available on this switch/release (needs 9.3(2)+ and 64G port)" instead of treating a missing series as zero. Verify no code path divides or classifies "victim" using absent rxwait as 0. |
| M2 | degraded (violates "every failure must LOG") | internal/sources/ucs/ucs.go:205 `_, _ = s.c.call(ctx, "aaaLogout", ...)` | Logout result is dropped silently. If logout fails (timeout, ctx cancelled, Central busy) the session stays until Central's own timeout, and Central caps sessions per user (32 per the field-reported UCS per-user default; UNVERIFIED for Central itself). Repeated silent failures end in "User Reached maximum session limit" on the next login with no earlier clue. | Log slog.Warn with source and error on logout failure, count a `ucs_logout_failed` source problem, and expose a counter of open sessions (logins minus successful logouts) in Sources status. ucsmsdk treats code 555 on logout as success (session already gone): do the same so that is not reported as a failure. |
| M3 | degraded | docs/mds.md "NX-API has no sample time" + internal/sources/mds/client.go:210 | 401 is retried only when a cookie was held (`c.jar.has()`). A switch whose AAA (TACACS/LDAP) is slow or rejecting would be hit with a Basic-auth login on every call for 12+ switches; a wrong/rotated password repeats 401 every cycle (AAA lockout risk). Cisco: cookie expiry is fixed 600 s, not configurable (developer.cisco.com/docs/nx-os/nx-api-cli-security). | Make a 401 with Basic auth (no cookie) open the per-source circuit breaker quickly and log "NX-API login refused (HTTP 401): check the account/password; not retrying until <time>" in Sources status, so a bad password cannot lock the account. Check httpx treats 401 as non-retryable (UNVERIFIED, I did not read httpx retry rules). |
| M4 | cosmetic / unknown | docs/ucs.md "classes used here exist since Central 1.1" | No Cisco source found; UNVERIFIED. | Keep, but probe already prints per-class results; fine. |

No hard mismatch found in: 10-command limit, ` ;` separator, chunk XML-only, one-command chunking, 1 MB XML switch-over, 501 "Structured output unsupported", cli_show_ascii for everything, nxapi_auth 600 s, Central 2.0 has no statistics.

## 1. NX-API enablement and transport

| Fact | Release | Source | SANset |
|---|---|---|---|
| `feature nxapi` enables it; `show nxapi` prints `nxapi_status`, `sandbox_status`, `http_port`, `https_port` | all MDS | https://developer.cisco.com/docs/mds-9000-nx-api-reference/getting-started-with-cisco-mds-9000-series-nx-api ; https://www.dell.com/support/kbdoc/000224000/connectrix-mds-how-to-enable-rest-api-nxapi-on-cisco-mds-switch | matches (user configures URL) |
| `nxapi http port N` / `nxapi https port N`; Dell KB only shows 8080/8443 as examples and states NO defaults. Nexus 9000 (not MDS) defaults: HTTP -1 (off), HTTPS 443 (https://developer.cisco.com/docs/cisco-nexus-3000-and-9000-series-nx-api-rest-sdk-user-guide-and-api-reference/latest/configuring-nx-api-management). MDS default ports: UNVERIFIED | all | same | unknown: docs say nothing about port or http/https; probe should name the URL it tried when "connection refused" ("feature nxapi off or wrong port") |
| Sandbox (web UI) at `https://<switch>`; URL for API is `/ins` | all | https://developer.cisco.com/docs/nx-os/working-with-nx-api-cli/ | matches (`/ins`) |
| `nxapi certificate <cert> key <key> [password <p>]`, `nxapi trustpoint <label>` (trustpoint and certificate password added in 8.5(1)) | trustpoint 8.5(1)+ | https://www.cisco.com/c/en/us/td/docs/dcn/mds9000/sw/8x/release-notes/cisco-mds-9000-nx-os-release-notes-851.html | n/a. Note: 8.2/8.4 switches with the self-signed default cert need `insecure_skip_verify` or CA file; failure shows as TLS x509 error: make sure it logs "tls: certificate" distinctly from refused/timeouts (UNVERIFIED in code) |
| Telemetry events need `nxapi http port 80` on 8.1-8.3 (CSCvk61450, resolved) | 8.1-8.3 | 8.5(1) RN | n/a |
| Platforms supporting NX-API: 9700 directors, 9250i, 9396T/S, 9148T/S, 9132T, 9124V, 9148V; only non-interactive show/config commands | 9.4(x) ref | https://developer.cisco.com/docs/cisco-mds-9000-series-nx-api-reference-release-9-4-x/ | matches |

## 2. Session, cookie, limits

| Fact | Source | SANset |
|---|---|---|
| `nxapi_auth` cookie issued on first authenticated request; later requests skip AAA while it is sent; expires 600 s after issue, fixed, not configurable | https://developer.cisco.com/docs/nx-os/nx-api-cli-security | matches (client.go:46-68, 93). Cookie only replaced when name == nxapi_auth. |
| Max concurrent NX-API sessions / rate limit: not in anything I could read. The "<3 pollers per switch" figure in the brief is not confirmed by Cisco text. | n/a | UNVERIFIED |
| Max 10 show commands per request; the 11th and later are IGNORED silently (no error) | NX-API chapter text (Nexus programmability guide, https://manualmachine.com/cisco/nexus5000series/21776452-reference-manual) | matches: client.go:203 refuses >10 locally; `len(outs) != len(cmds)` check (errOutputCount) covers a switch that returns fewer outputs |
| Commands joined with `" ;"` in `input` | cisco.nxos httpapi does `" ;".join(commands)` (https://github.com/ansible-collections/cisco.nxos/blob/main/plugins/httpapi/nxos.py) | matches |
| Output over 1 MB is returned as XML even when JSON asked | NX-API chapter text (same) | matches (docs/mds.md "answers XML above 1 MB"; client reads either) |
| `chunk=1`: only SHOW commands; if several commands are sent only the FIRST is chunked and returned; chunking forces XML (JSON not supported); `sid` = sid of previous response to fetch the next; final sid `eoc` | NX-API chapter text (same) | matches (ShowChunked one command, xml, eoc). The "switch keeps at most two sessions" and "10 MB per piece, 200 MB total" comments in client.go:298-304 are UNVERIFIED (no Cisco text found). If that limit is real, parallel chunk readers on one switch (e.g. UI on-demand plus collector) can evict each other: the single per-source queue must cover chunk mode too. |
| `cli_show_ascii`: whole output in one `<body>`, works for any command including ones with no structured output | same | matches (client.go:157) |
| `| json` / `| json-pretty` suffix: `| json` is used by cisco.nxos to force JSON of a text-returning command; json-pretty not in Cisco text I read | cisco.nxos httpapi | SANset does not use pipes (SafeShow forbids `|`): fine, and means "501" must be answered by cli_show_ascii as done. UNVERIFIED whether MDS accepts `| json` |
| pynxos default timeout 30 s; cisco.nxos plugin never reads cookies (sends Basic each call) | https://raw.githubusercontent.com/networktocode/pynxos/master/pynxos/device.py | SANset reuses cookie (better for AAA load); 150 s wait fits the "slow switch" experience |

## 3. Error answers

| HTTP / code | Meaning | Source | SANset |
|---|---|---|---|
| per-output `code`:"200" "Success" | ok | getting-started page | matches (client.go:248 requires "200") |
| 501 `msg:"Structured output unsupported"` for cli_show on a command without structured output | all | NX-API chapter text | matches (errNoJSON, client.go:253) |
| 413 "Response size too large" (UNVERIFIED wording; code from the brief and SANset doc) | all | not found in Cisco text | matches the 413/501-large handling (client.go:251, 295) |
| 400 "Input CLI command error" (command invalid on this release/feature off, e.g. analytics on a switch without `feature analytics`) and 500 "backend error" | all | NOT verified in readable Cisco text; NX-API chapter says "standard HTTP error codes" | generic path (code != 200 -> Err with code, msg, clierror). Fine; make sure Sources page shows the `clierror` text (it does in the error string). |
| cisco.nxos treats any `code != "200"` as an error and raises `ConnectionError(input, msg, clierror, code)` | https://github.com/ansible-collections/cisco.nxos/blob/main/plugins/httpapi/nxos.py | matches |
| pynxos: no `data` in error -> "Invalid command." | pynxos | n/a |

## 4. Release notes: NX-API, analytics, creditmon caveats (read: 8.4(2f), 8.5(1), 9.2(2), 9.3(2a), 9.4(2a); 8.2, 9.3(1), 9.4(1)/(3)+ not read)

| Bug / fact | Releases | Source | SANset impact |
|---|---|---|---|
| No NX-API / JSON / cli_show / "memory leak" / "chunk" caveat appears in any of the five release notes. | 8.4(2f), 8.5(1), 9.2(2), 9.3(2a), 9.4(2a) | release notes URLs under https://www.cisco.com/c/en/us/td/docs/dcn/mds9000/sw/{8x,9x}/release-notes/ | so the on-site NX-API oddities (9.4 other keys, 501, 8.2 no JSON) are undocumented behaviour: keep tolerant parsing and the probe capture |
| CSCwi81679: analytics_client crash on bulk disable (Resolved) | 9.3(1), 9.3(2), 9.3(2a), 9.4(1), 9.4(1a), 9.4(2) | 9.4(2a) RN | none directly; analytics pull queries still fine |
| CSCwo00133: `analytics` service crashes (Open, sev 3) | 9.3(2a), 8.4(2c) | 9.3(2a) RN | analytics queries could start failing after a crash, returning text/empty. Code already treats no-JSON answers as "no rows"; add a log line + Sources status "analytics query failed N times in a row" so a crashed service is not read as "no flows" (UNVERIFIED in code) |
| CSCwa69209: analytics GPB streaming fails | 9.2(2) | 9.2(2) RN | none (we do not stream) |
| CSCvw91665: switch crash, out-of-memory kill (sev 1) | 9.2(1), 9.2(2), 8.4(2), 8.4(2a), 8.4(2b) | 9.2(2) RN | not NX-API-specific; keep call volume low |
| CSCvx47078 (open): `creditmon` "Port mode not valid" event-history flood | 8.4(2c), 8.4(2d), 8.5(1) | 8.4(2f) and 8.5(1) RNs | relevant to `show process creditmon credit-loss-events`; keep that command at health cadence (6 h), not 5 min |
| CSCwc29600: credit monitoring disabled on a port after TrustSec exception | 8.4(2c) | 8.4(2f) RN | credit loss counters can silently stop on a port: a flat credit_loss series is not proof of health |
| Upgrade note: with SAN Analytics on, `no feature analytics` before upgrading 8.2/8.3 -> 9.2+ (8.4(1)+ exempt) | 9.2 | 8.4(2f), 9.2(2) RNs | after an upgrade analytics may be off: probe should say "analytics: feature not enabled" |
| 9.2(2): analytics adds 48-port 64G module and new flow metrics | 9.2(2) | 9.2(2) RN | flow counters list may be larger on 9.2(2)+; parser picks columns by name: fine |
| 8.5(1): `ShowAnalytics` `--outfile/--appendfile`, `ShowAnalyticsConsistency`, VMID analytics | 8.5(1) | 8.5(1) RN | no impact |

## 5. Counters per release

| Counter | Fact | Source | SANset |
|---|---|---|---|
| TxWait | count of 2.5 us intervals with zero Tx B2B credits (NDFC doc). Cisco's congestion doc says the raw hardware counter is ASIC clock cycles per ASIC (F16 2.353 ns, F32 1.175 ns, F64 0.909 ns) and the CLI/SNMP `fcIfTxWaitCount` is the 2.5 us form. | https://www.cisco.com/c/en/us/td/docs/dcn/whitepapers/monitoring-and-alerting-in-san-fabric-with-mds9000-and-ndfc.html ; https://www.cisco.com/c/en/us/support/docs/storage-networking/mds-9000-nx-os-san-os-software/226524-understanding-mds-congestion-counters.html | matches (2.5 us); unit risk only if JSON key turns out to be raw clock cycles: check from capture |
| RxWait | 2.5 us intervals without frame receive; since 9.3(2); 64G only | https://www.cisco.com/c/en/us/td/docs/dcn/whitepapers/identifying-san-congestion-victims-with-cisco-mds-rxwait-counter.html | MISMATCH M1 |
| Credit loss recovery | time based; threshold 1 s F port, 1.5 s E port | 226524 doc | n/a |
| "transmit/receive B2B credit transitions to zero" | appear in `show interface counters` text | 226524 doc | SANset has `txb2bcredittransitionstozero` fuzzy key (parse.go:462): matches |
| Interface JSON keys for `show interface`: rx_frames, rx_bytes, rx_discard_frames, rx_error_frames, rx_invalid_crc, tx_*, rx_rate_bytes_ps, tx_rate_bytes_ps, oper_speed, oper_port_state, port_wwn, port_vsan, oper_txbbcredit, oper_rxbbcredit, rx/tx_b2b_credit_remain (no TxWait/RxWait key there) | https://developer.cisco.com/docs/mds-9000-nx-api-reference/interface (9.x reference; page truncated at 100k chars) | matches exactBy names in parse.go:444-456. Note TxWait/RxWait are NOT in `show interface`; they need `show interface counters detailed` (UNVERIFIED key names), already a known open item |
| Port monitor TxWait congestion-signals (preview) | 8.5(1) | 8.5(1) RN | n/a |

## 6. SAN Analytics (UNVERIFIED mostly: Cisco SAN Analytics config guide pages did not open)

| Fact | Source | SANset |
|---|---|---|
| Streaming telemetry for I/O flow and interface metrics from 9.2(1) | NDFC monitoring white paper | n/a (we pull) |
| `show analytics query "..."` exists with `clear` and `differential` options (my knowledge, not read in a fetched doc) | UNVERIFIED | SafeShow blocks both: good |
| Supported only on 32G/64G modules and certain fixed switches; `feature analytics` and `analytics type fc-scsi` per port | docs/flows.md claim; Cisco overview https://www.cisco.com/c/en/us/products/collateral/storage-networking/mds-9700-series-multilayer-directors/solution-overview-c22-740197.html | matches claim; query-syntax changes 8.3 -> 9.x NOT confirmed: UNVERIFIED. docs/flows.md already falls back to `total_{read,write}_io_count` on older NX-OS |
| Analytics output printed before JSON (a text line) | site experience | handled |

## 7. UCS Central (XML API)

| Fact | Release | Source | SANset |
|---|---|---|---|
| Statistics management deprecated and no longer supported in UCS Central 2.0 | 2.0 | https://www.cisco.com/c/ja_jp/td/docs/unified_computing/ucs/release/notes/RN-CiscoUCSCentral_2_0.html | matches (docs/ucs.md: fcStats probably not; probe prints NOT available) |
| Central 2.0 supports managing UCSM 2.1 to 4.1; 2.0 renames: vNIC/vHBA placement -> interface placement, registration policy -> domain group qualification policy (policy names, not classes; Cisco notes list no removed class names) | 2.0(1a)-2.0(1k) | same | n/a. Class renames 1.x -> 2.x UNVERIFIED |
| aaaLogin -> outCookie, outRefreshPeriod; aaaRefresh renews the cookie before the period ends; ucsmsdk refreshes at period-60 s; logout code 555 treated as ok | UCSM-family XML API | https://ciscoucs.github.io/ucsmsdk_docs/_modules/ucsmsdk/ucssession.html | SANset logs in and out inside each cycle (<=1 h session) and never refreshes: fine for short sessions as long as no cycle exceeds the refresh period (default 600 s per ucsmsdk comments; UNVERIFIED value). The hourly read of ~10k vHBAs (MBs of XML, 11 calls) must stay below it: log time per call in probe; mid-read 552 is already handled by one relogin |
| "Failed login info: User Reached maximum session limit." per-user limit default 32 (UCSM; changed with `set per-user`; DCNM polling exhausted it); no numeric error code in the post | UCSM 2.0(2q) era | https://community.cisco.com/t5/unified-computing-system/failed-login-info-user-reached-maximum-session-limit-ucsm-2-0-2q/m-p/1928900 | matches the "never relogin on maximum" logic (ucs.go:76). Brief's "32 for Central" is consistent but not confirmed for Central. See M2 |
| Error code 552 "Authorization required" for stale cookie | UCS XML API | ucs.go comment (I could not open the programmer's guide) | UNVERIFIED code; the code also matches on text, good |

## 8. Open-source client behaviour worth copying

| Tool | Behaviour | SANset |
|---|---|---|
| cisco.nxos httpapi | Basic auth every call, no cookie; chunk always "0"; error = any code != 200; text via cli_show_ascii | SANset better (cookie) |
| pynxos | 30 s timeout, `cli_ascii` for raw text | SANset answer wait 150 s |
| paregupt/mds_traffic_monitor (Telegraf exec) | NX-API, read-only account, 30 s interval with 28 s timeout; no release or counter caveats documented | SANset 5 min is far gentler |
| ucsmsdk | logout 555 = success; refresh at period-60 s; refresh failure -> clear cookie and relogin | see M2 |
| Ansible cisco.mds httpapi | page could not be fetched | not reviewed |
| Telegraf cisco_telemetry_mdt, collectd, ucscsdk | not reviewed | - |

## Not verified / needs a capture on site
- Exact JSON keys of `show interface counters detailed` (TxWait, RxWait, credit-zero), per release.
- Whether MDS emits 413 vs 501 for oversize and exact msg strings (client matches both on code and text, tolerant).
- Concurrent NX-API session limit; the sid session limit ("at most two") comment in client.go.
- UCS Central session limit, refresh period, class names between 1.x and 2.x.
- SAN Analytics query syntax differences 8.3 -> 9.x.

NEXT: (1) read the MDS Programmability Guide chapter via a different mirror for the error table and session limits; (2) capture `sanset probe -capture` from one 8.2, 8.4, 9.2, 9.4 switch and diff the counters-detailed keys; (3) review httpx retry/401/403 behaviour and the circuit breaker for NX-API login failures (M3); (4) test chunk mode with two concurrent readers on one switch in sansim.
