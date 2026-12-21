#!/bin/sh
# Test fixtures, not secrets: a throwaway CA (ca.pem) and a server
# certificate for 127.0.0.1 and ldap (cert.pem, key.pem) for the LDAP tests,
# the Samba of make ldap-up and the dev stack. The CA key is not kept. Valid
# 10 years. Not in git: make ldap-up, dev-up and test-integration run this
# when key.pem is missing; rerun to regenerate, then restart what uses them.
set -e
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -subj "/CN=alertdesk test CA" \
	-keyout "$tmp/ca-key.pem" -out ca.pem
openssl req -newkey rsa:2048 -nodes -subj "/CN=127.0.0.1" -keyout key.pem -out "$tmp/server.csr"
printf '%s\n' 'subjectAltName=IP:127.0.0.1,DNS:ldap' 'basicConstraints=CA:FALSE' \
	'keyUsage=digitalSignature,keyEncipherment' 'extendedKeyUsage=serverAuth' >"$tmp/ext.cnf"
openssl x509 -req -days 3650 -in "$tmp/server.csr" -CA ca.pem -CAkey "$tmp/ca-key.pem" \
	-set_serial "0x$(openssl rand -hex 8)" -extfile "$tmp/ext.cnf" -out cert.pem
chmod 644 key.pem
