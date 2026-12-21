#!/bin/sh
# Prepares the dev stack's k3s once it is up: the kubeconfig kube-state-metrics
# reads, the RBAC of deploy/kubernetes/rbac.yaml with its token and CA for
# alertdesk, and the demo workloads. Idempotent: runs on every make dev-up.
# The admin kubeconfig stays in /kube; alertdesk gets only /alertdesk (its
# read-only token and the CA).
set -e

# wait_for WHAT CMD...: retries CMD for 3 minutes, then fails with a hint.
wait_for() {
	what=$1
	shift
	i=0
	until "$@" >/dev/null 2>&1; do
		i=$((i + 1))
		if [ "$i" -ge 180 ]; then
			echo "seed: $what not ready after 3 minutes; see docker compose -p alertdesk-dev logs k3s" >&2
			exit 1
		fi
		sleep 1
	done
}

secret() {
	kubectl -n alertdesk get secret alertdesk-token -o jsonpath="{.data.$1}"
}

wait_for "the k3s kubeconfig" test -s /kube/k3s.yaml
sed 's#https://127.0.0.1:6443#https://k3s:6443#' /kube/k3s.yaml >/kube/admin.kubeconfig
export KUBECONFIG=/kube/admin.kubeconfig
wait_for "the k3s API" kubectl get --raw /readyz
kubectl apply -f /rbac.yaml
kubectl apply -f /seed/workloads.yaml
wait_for "the token of alertdesk" sh -c '[ -n "$(kubectl -n alertdesk get secret alertdesk-token -o jsonpath={.data.token})" ]'
token=$(secret token)
ca=$(secret 'ca\.crt')
if [ -z "$ca" ]; then
	echo "seed: the secret alertdesk/alertdesk-token has no ca.crt" >&2
	exit 1
fi
printf %s "$token" | base64 -d >/alertdesk/alertdesk-token
printf %s "$ca" | base64 -d >/alertdesk/ca.crt
chmod 644 /alertdesk/alertdesk-token /alertdesk/ca.crt
echo seeded
