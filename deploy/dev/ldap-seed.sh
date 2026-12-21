#!/bin/sh
# Test fixtures, not secrets: the dev stack's logins (the groups of
# alertdesk.yaml). oncall with password Onc4ll-Passw0rd!, member of
# oncall-team, may log in and silence; viewer with password V1ewer-Passw0rd!,
# member of oncall-viewers, may log in but not silence.
# smblds runs /entrypoint.d/* before it starts samba.
set -e
samba-tool user show oncall >/dev/null 2>&1 ||
  samba-tool user create oncall 'Onc4ll-Passw0rd!' --given-name=On-call --surname=Engineer
samba-tool group show oncall-team >/dev/null 2>&1 || samba-tool group add oncall-team
samba-tool group addmembers oncall-team oncall >/dev/null 2>&1 || true
samba-tool user show viewer >/dev/null 2>&1 ||
  samba-tool user create viewer 'V1ewer-Passw0rd!' --given-name=On-call --surname=Viewer
samba-tool group show oncall-viewers >/dev/null 2>&1 || samba-tool group add oncall-viewers
samba-tool group addmembers oncall-viewers viewer >/dev/null 2>&1 || true
