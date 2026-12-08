# Sign-in

People sign in with their Active Directory username and password. Only members
of one AD group get in; you choose the group in the config on site.

```yaml
api:
  auth:
    ldap_urls: [ldaps://dc1.corp.local:636, ldaps://dc2.corp.local:636]  # tried in order
    domain: corp.local          # UPN suffix: SANset binds as <user>@corp.local
    group: SANset Users         # group name (cn) or its full DN
    admin_group: SANset Admins  # optional: may change settings in the UI (docs/settings.md)
    ca_file: /etc/sanset/ca/ad-ca.pem   # CA that signed the DCs' certificates (see "No CA file")
    # base_dn: DC=corp,DC=local         # default: built from domain
    # start_tls: true                   # only for ldap:// URLs
    # session_ttl: 12h
    # max_failures: 1                   # wrong passwords per username, per api pod, 30 minutes
    # max_failures_per_ip: 20           # failures per client address, per api pod, 30 minutes
    # allow_insecure_login: false       # true: take passwords over plain HTTP (lab only)
```

`ca_file` checks the DCs' certificates: the sanset image has no system CA
roots, so ldaps:// and StartTLS need it unless you skip the check. The api does
not start when the file is set but cannot be read or holds no certificate.

### No CA file

Two ways, both on the Settings screen too:

- **Encrypted, certificate not checked** (`insecure_skip_verify: true`):
  ldaps:// or StartTLS still encrypt the password; SANset just does not check
  who answers. Add a CA file later to check it.
- **Plain LDAP** (`ldap://` URLs, `allow_plain_ldap: true`, no `start_tls`):
  no TLS at all, passwords cross the network in clear. Only if the DCs offer no
  TLS. Without `allow_plain_ldap` an `ldap://` URL without StartTLS is refused.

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

With the Helm chart, put this under `config.api.auth` in your values and the
AD CA in `credentials.caSecret` or `credentials.caConfigMap` (mounted at
`/etc/sanset/ca` in the api pods too). `session_key_file` is filled in by the
chart.

## Set it in Settings

Or set it on the Settings screen, Sign-in tab: LDAP URLs, domain, allowed
group, admin group, base DN, and for TLS a CA file or "don't check"; for
ldap:// URLs StartTLS or plain. Save needs a working "Test
sign-in" in the same form, by a member of the new admin group, so a save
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
2. SANset binds to the first DC that answers. `jdoe` and `CORP\jdoe` bind as
   `jdoe@<domain>`; `jdoe@corp.local` binds as typed (it may use another UPN
   suffix). A DC that is down, busy, unavailable or times out is skipped and
   the next one is tried; a wrong password is not retried on the next DC.
   No service account is needed and no password is stored.
3. With the same connection it checks that the account is in the group, also
   through nested groups (AD's `LDAP_MATCHING_RULE_IN_CHAIN`). It finds the
   account by `userPrincipalName` when a UPN was typed, by `sAMAccountName`
   otherwise. If `group` is a name, it is looked up first. When the name
   matches no group or more than one, sign-in shows "The SANset group in
   api.auth matches no AD group, or more than one": set its full DN.
4. SANset sets a signed cookie (HttpOnly, SameSite=Strict, Secure on HTTPS)
   valid for `session_ttl`. Every api replica accepts it: they share the key in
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

Group membership is checked at sign-in. Someone removed from the group keeps
access until their session ends (12 hours by default).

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

- `/healthz`, `/metrics` and the UI files stay open; every `/api/` call needs a
  session (a test walks every route). Every change (POST, PUT, DELETE) must
  come from SANset's own page: a request another web site's page sends
  (`Sec-Fetch-Site: same-site` or `cross-site`) is refused, and a form body
  (urlencoded, multipart, text/plain, or no type) is refused. SameSite=Strict alone does not stop a page on another intranet host
  of the same domain. The vmauth NodePort for Grafana is separate and has no sign-in.
- Without `ldap_urls` there is no sign-in until someone sets it in Settings;
  the api logs a warning at start.
