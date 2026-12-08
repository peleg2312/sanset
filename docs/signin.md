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
    ca_file: /etc/sanset/ca/ad-ca.pem   # CA that signed the DCs' certificates
    # base_dn: DC=corp,DC=local         # default: built from domain
    # start_tls: true                   # only for ldap:// URLs
    # session_ttl: 12h
```

With the Helm chart, put this under `config.api.auth` in your values and the
AD CA in `credentials.caSecret` or `credentials.caConfigMap` (mounted at
`/etc/sanset/ca` in the api pods too). `session_key_file` is filled in by the
chart.

## Set it in Settings

Or set it on the Settings screen, Sign-in tab: LDAP URLs, domain, allowed
group, admin group, base DN, CA file, StartTLS. Save needs a working "Test
sign-in" in the same form, by a member of the new admin group, so a save
cannot lock the admins out. The test password is used for one bind and never
stored or logged. Sign-in applies within a minute on every api pod, no
restart. People already signed in stay signed in until their session ends.

On a fresh install Settings shows "Anyone can use SANset until sign-in is
set", and anyone who opens it may set sign-in. After that only admins can.
Sign-in cannot be turned off from the screen. Five failed tests in 15
minutes pause testing on that pod for 15 minutes.

## How it works

1. The user types `jdoe`, `CORP\jdoe` or `jdoe@corp.local`; SANset uses `jdoe`.
2. SANset binds to the first reachable DC as `jdoe@corp.local` with that
   password. No service account is needed and no password is stored.
3. With the same connection it checks that `jdoe` is in the group, also
   through nested groups (AD's `LDAP_MATCHING_RULE_IN_CHAIN`). If `group` is
   a name, it is looked up first; if two groups share the name, set the DN.
4. SANset sets a signed cookie (HttpOnly, SameSite=Strict, Secure on HTTPS)
   valid for `session_ttl`. Every api replica accepts it: they share the key in
   the `<release>-session` Secret, which the chart generates once and keeps.
   Deleting that Secret and restarting the api pods signs everyone out.

Group membership is checked at sign-in. Someone removed from the group keeps
access until their session ends (12 hours by default).

Five wrong attempts for a username lock it out of SANset for 15 minutes (per
api replica), well below a typical AD lockout threshold. Empty passwords are
refused before any bind, because AD treats them as anonymous binds.

## Open

- `/healthz`, `/metrics` and the UI files stay open; every `/api/` call needs a
  session. The vmauth NodePort for Grafana is separate and has no sign-in.
- Without `ldap_urls` there is no sign-in until someone sets it in Settings;
  the api logs a warning at start.
