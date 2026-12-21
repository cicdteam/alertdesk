#!/bin/sh
# Test fixture, not a secret: installs the committed test certificate from
# internal/auth/testdata (mounted at /certs) for Samba. smblds runs
# /entrypoint.d/* before it starts samba, so LDAPS to 127.0.0.1 verifies
# against internal/auth/testdata/ca.pem.
set -e
d=/var/lib/samba/private/tls
mkdir -p "$d"
cp /certs/key.pem /certs/cert.pem /certs/ca.pem "$d/"
chmod 600 "$d/key.pem"
