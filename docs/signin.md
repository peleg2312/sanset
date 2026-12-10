# Sign-in

People sign in with their Active Directory username and password (just `jdoe`
is enough). Only members of the allowed AD groups get in; you choose the groups
in the config on site or on the Settings screen. A member of any one of them,
directly or through nested groups, gets in.

```yaml
api:
  auth:
    ldap_urls: [ldaps://dc1.corp.local:636, ldaps://dc2.corp.local:636]  # tried in order
    domain: corp.local          # UPN suffix: SANset binds as <user>@corp.local
    group: SANset Users         # group name (cn) or its full DN
    groups: [Storage Team, "CN=DBA,OU=Groups,DC=corp,DC=local"]  # optional: more allowed groups
    admin_group: SANset Admins  # optional: may change settings in the UI (docs/settings.md)
    # admin_groups: [Storage Leads]     # optional: more admin groups
    # netbios_domain: CORP              # short domain name: a plain "jdoe" binds as CORP\jdoe
                                        #   (empty: read from AD at the first sign-in on each pod)
    ca_file: /etc/sanset/ca/ad-ca.pem   # CA that signed the DCs' certificates (see "No CA file")
    # base_dn: DC=corp,DC=local         # default: built from domain
    # start_tls: true                   # only for ldap:// URLs
    # session_ttl: 12h
    # max_failures: 1                   # wrong passwords per username, per api pod, 30 minutes
    # max_failures_per_ip: 20           # failures per client address, per api pod, 30 minutes
    # trusted_proxies: [10.0.0.0/8]    # load balancer / ingress in front: only these may tell the client address (X-Forwarded-For)
    # allow_insecure_login: false       # true: take passwords over plain HTTP (lab only)
```

`ca_file` checks the DCs' certificates: the sanset image has no system CA
roots, so ldaps:// and StartTLS need it unless you skip the check. The api does
not start when the file is set but cannot be read or holds no certificate.
The file may be PEM (several certificates allowed: put the intermediate CA
there too if the DCs do not send it) or one DER `.cer` as Windows exports it.

### No CA file

Two ways, both on the Settings screen too:

- **Encrypted, certificate not checked** (`insecure_skip_verify: true`):
  ldaps:// or StartTLS still encrypt the password; SANset just does not check
  who answers. Add a CA file later to check it.
- **Plain LDAP** (`ldap://` URLs, `allow_plain_ldap: true`, no `start_tls`):
  no TLS at all, passwords cross the network in clear. Only if the DCs offer no
  TLS. Without `allow_plain_ldap` an `ldap://` URL without StartTLS is refused.

Behind a load balancer or ingress every request comes from the proxy's address,
so the 20 names per address are shared by everyone. List the proxy in
`trusted_proxies` and SANset reads the client address from its
`X-Forwarded-For` (from the right, only when the request comes from a listed
proxy; from anyone else the header is ignored). A listed proxy that sends no
usable header gets no per-address count at all (the per-username limit still
applies), so it cannot lock the whole site out. Names are counted case- and
form-blind: `jdoe`, `JDOE`, `CORP\jdoe` and `jdoe@corp.local` are one account.

Changing the session key (the Secret) ends sessions only after about 6 minutes:
pods that have not yet seen the new key keep working meanwhile.

## HTTPS

Sign-in needs HTTPS. `/api/login` answers 403 over plain HTTP unless
`allow_insecure_login: true`. Two ways:

- **In the api pods**: a `kubernetes.io/tls` Secret with the UI's certificate
  (`kubectl -n sanset create secret tls sanset-api-tls --cert=ui.crt --key=ui.key`),
  then `api.tls.secret: sanset-api-tls` in the values. The pods serve HTTPS on
  the same NodePort (`https://<node>:30081`) and the Service port becomes 443.
  A renewed certificate needs `kubectl -n sanset rollout restart deploy/sanset-api`.
- **An ingress with TLS** in front (`api.ingress.tlsSecret`). It must set
  `X-Forwarded-Proto: https` (Traefik and ingress-nginx do).

The header check is a guard against a wrong setup, not against an attacker:
whoever controls the client can set the header anyway.

Every answer also carries browser security headers: a Content-Security-Policy
that loads script, styles, fonts and data only from SANset itself (no inline script or style, no
other host), `frame-ancestors 'none'` and `X-Frame-Options: DENY` (SANset cannot
be framed by another page), `X-Content-Type-Options: nosniff` and
`Referrer-Policy: same-origin`. A proxy in front must not strip them.

With the Helm chart, put this under `config.api.auth` in your values and the
AD CA in `credentials.caSecret` or `credentials.caConfigMap` (mounted at
`/etc/sanset/ca` in the api pods too). `session_key_file` is filled in by the
chart.

## Set it in Settings

Or set it on the Settings screen, Sign-in tab: LDAP URLs, domain, short domain
name, allowed groups and admin groups (one per line), base DN, and for TLS a CA file or "don't check"; for
ldap:// URLs StartTLS or plain. Save needs a working "Test
sign-in" in the same form, by a member of one of the new admin groups, so a save
cannot lock the admins out. The test password is used for one bind and never
stored or logged. Sign-in applies within a minute on every api pod, no
restart. People already signed in stay signed in until their session ends.

On a fresh install Settings shows "Anyone can use SANset until sign-in is
set", and anyone who opens it may set sign-in. After that only admins can.
Sign-in cannot be turned off from the screen. One wrong-password test pauses
testing on that pod for 30 minutes (the site's AD locks an account after 5).
A test with an empty username or password sends nothing to AD.

## How it works

1. The user types `jdoe`, `CORP\jdoe` or `jdoe@corp.local`.
2. SANset binds to the first DC that answers. `jdoe` binds as `CORP\jdoe`
   when the domain's short name is known (`netbios_domain`, or read from AD
   at an earlier sign-in on that api pod), else as `jdoe@<domain>`.
   `CORP\jdoe` binds as typed when CORP is that short name, else as
   `jdoe@<domain>` when CORP is the first label of `domain`; `jdoe@corp.local`
   binds as typed (it may use another UPN suffix). If a plain `jdoe` is refused
   but `CORP\jdoe` works, `domain` is not the domain's real DNS name or UPN
   suffix: set `netbios_domain: CORP` (or fix `domain`). A DC that cannot be reached (down, refused, TLS handshake) or
   answers busy/unavailable is skipped and the next one is tried; a wrong
   password is not retried on the next DC. A DC that took the bind but did
   not answer in time is NOT retried on another DC in the same sign-in (the
   password may have reached AD, and a second DC would count a wrong one
   twice towards the lockout of 5): the person sees "try again", and that DC
   is tried last for 5 minutes, so the next sign-in starts at another DC.
   No service account is needed and no password is stored.
   When AD refuses the bind for the account's state (AD's "data 775" locked,
   532 password expired, 773 must change password, 533 disabled, 701 account
   expired, 530/531 time or workstation limits), sign-in says so instead of
   "wrong password", and it does not count towards SANset's lockout.
3. With the same connection it checks that the account is in one of the
   allowed groups (`group` and `groups`, in order, first yes wins), also
   through nested groups (AD's `LDAP_MATCHING_RULE_IN_CHAIN`). It finds the
   account by `userPrincipalName` when a UPN was typed, by `sAMAccountName`
   otherwise. `jdoe@<domain>` is also AD's implicit UPN of `jdoe`, which binds
   even when the account's own UPN has another suffix (`jdoe@corp.com`), so
   that form is found by either attribute. If a group is a name, it is looked up first. A name that
   matches no group or more than one is skipped (logged) while another group
   could be checked; when none could, sign-in shows "The SANset group in
   api.auth matches no AD group, or more than one": set its full DN.
   Admin rights: a member of any of `admin_group` and `admin_groups`.
4. SANset sets a signed cookie (HttpOnly, SameSite=Strict, Secure on HTTPS)
   valid for `session_ttl`, with a random session id (see "Sign-out"). Every api replica accepts it: they share the key in
   the `<release>-session` Secret, which the chart generates once and keeps.

## Session key

The key file is mounted as a directory, so a changed Secret reaches the pods
within about a minute, and sanset reads the file again when it changes (no
restart). Rotating the key signs everyone out:

```
kubectl -n sanset create secret generic sanset-session \
  --from-literal=session-key="$(head -c 36 /dev/urandom | base64)" \
  --dry-run=client -o yaml | kubectl apply -f -
```

The chart makes the Secret with Helm's `lookup`, which only works against a
live cluster (`helm install/upgrade`). With `helm template`, Argo CD or Flux,
`lookup` returns nothing and a new random key comes out on every render, so
everyone is signed out at every sync. There, create the Secret yourself (key
`session-key`, 48+ random characters) and set `api.session.existingSecret`.

## Sign-out

Each session cookie carries a random session id. Sign out puts that id on a
sign-out list, so the cookie stops working everywhere, also a copy of it:

- The api pod that answered the sign-out refuses the cookie at once.
- The list is shared in the `<release>-signouts` ConfigMap (the chart makes
  it, empty; the api's Role may get and patch only it). Every api pod reads it
  every 5 seconds, so the other pods refuse the cookie within 5 seconds.
- Each entry is one key (session id -> session expiry), added and removed with
  merge patches, so pods never overwrite each other. An entry is dropped when
  its session would have ended anyway, so the list stays small (about 40 bytes
  per sign-out in the last `session_ttl`; a ConfigMap holds 1 MiB).

When the list cannot be read (Kubernetes API down):

- Nobody is signed out because of it: SANset is read-only and people need it
  most when something is broken. A pod keeps the entries it already read, and
  its own sign-outs hold at once and are written when the API is back.
- After 2 minutes without a good read, settings rights stop on that pod
  ("cannot read the sign-out list"), so a copied cookie whose sign-out this
  pod has not seen cannot change anything. They come back with the next good
  read. Saving settings needs the Kubernetes API anyway.

Without the chart (`SANSET_SIGNOUT_CONFIGMAP` not set, or
`api.settings.enabled: false`) the list is kept per pod only: with one pod
that is the same; with several, a sign-out holds on the pod that answered it.

Sessions signed before this change have no id and end at their expiry.

## Group changes

Group membership is checked at sign-in only: there is no service account,
and SANset sends no extra password binds (the site's AD locks an account after
5 wrong ones). So:

- Admin rights last the whole session (12 hours by default, `session_ttl`).
  Until v1.0.1 they ended 15 minutes after sign-in; Gilad asked for no limit.
  Someone removed from the admin group keeps settings rights until their
  session ends; sign them out sooner by rotating the session key (below).
- Someone removed from the SANset group keeps read access until their
  session ends (12 hours by default). Sign them out sooner by rotating the
  session key (signs everyone out).

## Lockout

Each attempt is counted as failed before AD is asked, so parallel guesses
cannot pass the limit; it is taken back when the password was right. After
`max_failures` (default 1) wrong password for a username in 30 minutes,
SANset refuses that name for 30 minutes, even with the right password. The
count is per api pod: with 3 pods, at most 3 wrong passwords reach AD in 30
minutes, below the site's AD lockout of 5. A failed bind is never retried. A right password for someone not in the group, and
"AD not reachable", do not count. The Settings screen's "Test sign-in" uses
the same per-pod count, so a wrong password at sign-in and another in the
test do not both reach AD from one pod.

A pod's count is lost when it restarts (a rolling upgrade starts 3 fresh
ones). So the browser also keeps its own count in a small cookie
(`sanset_tries`, only sent to `/api/login`): at most 3 wrong passwords per
username in 30 minutes from one browser, whichever pod answers. The cookie
can only refuse its own browser; someone who deletes it still meets the
per-pod count.

A client address is refused after `max_failures_per_ip` (default 20) failures
in 30 minutes, across all names. The pod sees the address after Kubernetes
NAT: through a NodePort or kube-vip with the default traffic policy that may
be a node address, shared by everyone. Raise the limit if people are refused
together.

Empty passwords are refused before any bind, because AD treats them as
anonymous binds. They, and names SANset cannot read (with `( ) * , = + < > ; "`),
are not sent to AD and do not count. A space inside a name (`j doe`) is
allowed, as AD allows it.

## Open

- `/healthz`, `/readyz` (pod readiness, says only ok or warming), `/metrics` and the UI files stay open; every `/api/` call needs a
  session (a test walks every route). Every change (POST, PUT, DELETE) must
  come from SANset's own page: a request another web site's page sends
  (`Sec-Fetch-Site: same-site` or `cross-site`) is refused, and a form body
  (urlencoded, multipart, text/plain, or no type) is refused. SameSite=Strict alone does not stop a page on another intranet host
  of the same domain. The vmauth NodePort for Grafana is separate and has no sign-in.
- Without `ldap_urls` there is no sign-in until someone sets it in Settings;
  the api logs a warning at start.

## More than one AD domain, and DC certificates

- One domain (the usual case): nothing to set, and no extra call on a sign-in
  that works. A user who is not under `base_dn` (another domain's UPN suffix,
  `CORP2\bob`, or a group in another domain) makes SANset find the Global
  Catalog by itself: it reads the DC's rootDSE (`rootDomainNamingContext`,
  `dnsHostName`, `isGlobalCatalogReady`) and tries the same DC hosts on 3269
  (`ldaps://` URLs) or 3268 (`ldap://`, with StartTLS as for `ldap_urls`; never
  weaker). The answer is remembered for an hour (5 minutes when none answered);
  the log says which Global Catalog was used. No Global Catalog: "not in the
  group", as before. When `base_dn` is an OU, a plain name outside it is not
  sent to the Global Catalog (the OU may be a gate); another UPN suffix or
  `DOMAIN\` always is.
- `api.auth.gc_urls` (optional override): Global Catalog servers
  (`ldaps://dc1.corp.local:3269`) used instead of finding them. Membership
  is read from the user's token groups (works for universal groups across
  domains). Guesses until tested on a real forest: that the Global Catalog
  returns `tokenGroups` for users of other domains, and that NetBIOS `CORP2`
  equals the first `DC=` label of that domain.
- A DC certificate with a common name (CN) and no SAN: Go refuses it, so
  SANset checks it itself. The chain is always verified against `ca_file`
  (system roots when unset); then, only when the certificate has no SAN at all,
  its CN must equal the host (a leftmost `*.` wildcard allowed). A certificate
  with a SAN is checked by its SANs only. If the CN differs from the URL's
  host, the error says to set `api.auth.tls_server_name` to that CN.
  Checking is never switched off (`insecure_skip_verify` is the lab switch).
- Behind an ingress or load balancer that is not in `trusted_proxies`: the
  per-address limit counts distinct usernames that failed from the address (20
  by default), not failures, so a few people mistyping cannot lock out
  everyone; a spray of many names from one address still stops. The
  per-username limit is unchanged. The log says once when requests arrive
  through a private proxy: list it in `trusted_proxies` for real client addresses.
  (Private ingress addresses are not trusted on their own: any LAN host could
  write the forwarding header.)
