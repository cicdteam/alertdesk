# Login

`auth.mode` is `none` (the API is open, every request is the user `anonymous`, who may not silence unless `auth.none_can_silence: true`, startup logs a warning) or `ldap`.

alertdesk has no service account and keeps no directory password anywhere: the user types their own login and password, alertdesk binds to the directory as that user, reads the user's own entry and checks the groups as that user, and drops the connection. Nothing is stored, so there is nothing to leak or rotate. The price is that the directory must let an ordinary user read their own entry and the groups.

OpenLDAP or FreeIPA:

    auth:
      mode: ldap
      ldap:
        url: ldaps://ldap.example.com
        bind_dn_template: uid={user},cn=users,cn=accounts,dc=example,dc=com
        user_base_dn: cn=users,cn=accounts,dc=example,dc=com
        groups:
          - cn=oncall,cn=groups,cn=accounts,dc=example,dc=com
          - cn=sre,cn=groups,cn=accounts,dc=example,dc=com
        ca_file: /etc/alertdesk/ldap-ca.crt   # optional, system roots otherwise

`groups` lists the group DNs whose members may log in: a member of any one of them is let in, the groups are checked in order and the first that has the user ends the check. A DN holds commas, so the groups are a YAML list (one `- ` item per line, or `["cn=oncall,dc=example,dc=com"]` with quotes), never one comma-separated string. `silence_groups`, a list too, decides who may silence (see [Silences](silences.md)).

Signed in as themselves, a user needs to search `user_base_dn` (search access to the base entry's `entry` pseudo-attribute), read their own entry with `login_attribute` and `name_attribute` (`uid`, `cn`), and read the entries of the groups in `groups` and `silence_groups` and their member attribute (`member`, or `uniqueMember` or `memberUid` with `group_member_attribute`). Every user must be able to read every group listed in `groups` and `silence_groups`, because a group the user cannot read fails the login (`ldap_unavailable`). FreeIPA allows all of it by default. In OpenLDAP, rules like these grant it; adapt the DNs and attributes, and put them before any catch-all `to *` rule and after the rule that lets anonymous users `auth` on `userPassword`:

    olcAccess: to dn.base="cn=users,cn=accounts,dc=example,dc=com" attrs=entry
      by users search
    olcAccess: to dn.subtree="cn=users,cn=accounts,dc=example,dc=com" attrs=entry,uid,cn
      by self read
    olcAccess: to dn.children="cn=groups,cn=accounts,dc=example,dc=com" attrs=entry,member
      by users read

After the bind alertdesk asks the directory who it bound as (the WhoAmI extended operation, RFC 4532) and refuses the login unless that is the entry it found: the DN (OpenLDAP) or the `sAMAccountName` (Active Directory). Both answer WhoAmI to any bound user.

Active Directory:

    auth:
      mode: ldap
      ldap:
        url: ldaps://ad.example.com
        bind_dn_template: "{user}@example.com"
        user_base_dn: dc=example,dc=com
        user_filter: (sAMAccountName={user})
        login_attribute: sAMAccountName
        groups:
          - cn=oncall,ou=groups,dc=example,dc=com
        nested_groups: true

With a UPN template the bind and the search can name different people: signing in as `bob` with the password of someone whose UPN is `bob@example.com` binds as that person, while `user_filter` finds the account named `bob`. The WhoAmI check refuses such a login.

Only `ldaps://`, or `ldap://` with `start_tls: true`, is accepted; the certificate is always verified. The login must match `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$` (an e-mail style login is refused), the password is at most 1024 bytes. `groups` is required unless `allow_any_ldap_user: true` lets every directory user in.

Sessions live in Postgres (only a hash of the id) in the cookie `__Host-alertdesk_session`. `session_ttl` (default 168h, at least 2h) is the idle time: a request more than an hour after the last one that moved the expiry moves it forward again. `session_max_age` (default 720h) caps the whole session from login, however active. Group membership, for logging in and for silencing, is checked at login only and kept in the session, so removing someone from a group neither ends their sessions nor takes away their right to silence until they log in again. End their sessions at once with:

The `__Host-` cookie is kept only over https: Safari refuses it over plain http even on `127.0.0.1`, while Chrome and Firefox take it there. For a setup served over plain http, such as the dev stand, set `insecure_cookie: true` under `auth:`; the cookie is then `alertdesk_session`, without `Secure`, and alertdesk logs a warning at startup. Never set it where alertdesk is reached over a network.

    DELETE FROM sessions WHERE login = '<login>';

Login is limited to 5 attempts per login and address and 20 per address in 15 minutes; an IPv6 address counts as its whole /64, which one client can hold. Behind ingress-nginx set both `client_ip_header` and `trusted_proxies` under `auth:` so the limit sees the real address:

    auth:
      client_ip_header: X-Forwarded-For
      trusted_proxies: [10.244.0.0/16]   # your cluster's pod network

`trusted_proxies` lists CIDRs or bare IPs (a bare IP is a /32 or /128); `client_ip_header` without it is refused at startup. alertdesk reads the header only on a request whose peer address is in `trusted_proxies`, and takes the rightmost value, which is the one the ingress appended; from any other peer the header is ignored and the limit counts the peer address (logged once as a warning naming the peer: most likely `trusted_proxies` misses the ingress). A value with a port (`198.51.100.7:51234`, `[2001:db8::7]:51234`) is accepted; a header from a trusted proxy that holds no address makes the limit fall back to the peer address, and the first such request logs a `client_ip_header holds no address` warning.

In Kubernetes the ingress controller is a pod, so `trusted_proxies` is the whole pod network, and without a NetworkPolicy any pod in the cluster can forge the header and dodge the limit. Let only the ingress controller's namespace and the Alertmanagers' namespace (for the webhook) reach port `http`; Alertmanagers in other clusters come in through the ingress:

    apiVersion: networking.k8s.io/v1
    kind: NetworkPolicy
    metadata:
      name: alertdesk
      namespace: alertdesk
    spec:
      podSelector:
        matchLabels:
          app.kubernetes.io/name: alertdesk
      policyTypes: [Ingress]
      ingress:
        - from:
            - namespaceSelector:
                matchLabels: {kubernetes.io/metadata.name: ingress-nginx}
            - namespaceSelector:
                matchLabels: {kubernetes.io/metadata.name: monitoring}
          ports:
            - port: http

The policy denies every other port, so with `metrics.enabled` add a rule that lets the scraper's namespace reach port `metrics`.

Login errors (JSON `{"error": "<code>"}`):

- `invalid_credentials` (401): wrong password, unknown user, a login that does not fit the rules, more than one matching entry, or a bind that authenticated someone other than the entry found.
- `not_in_group` (403): the password is right but the user is in none of `groups` (being in `silence_groups` does not let anyone in). It counts against the per-login limit only, not against the address.
- `too_many_attempts` (429): the limit above; `Retry-After` says how many seconds to wait.
- `ldap_unavailable` (503): the directory cannot be reached, or the bind worked but the user could not read (or find) their own entry or could not read one of the groups (of `groups` or `silence_groups`), or the directory did not answer WhoAmI. The `ldap unavailable` log line has the cause; `ldap read as user failed` points at the directory's ACL (and names the group when a group was unreadable), or, with `own entry not found`, at `user_base_dn` and `user_filter` too.
- `bad_request` (400): the body is not JSON.
- `unauthenticated` (401): an API call without a live session.

Audit: `login ok` and `login failed` log lines carry `user` and `ip`; a typed login that does not fit the rules is logged as `<invalid>`, so a password typed into the login field stays out of the log.

`make ldap-up` starts a throwaway Samba AD and `make test-integration` runs the login tests against it.
