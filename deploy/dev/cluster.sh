#!/usr/bin/env bash
# Points an alertdesk of the dev stack (alertdesk-clusters, no login) at real
# clusters. See "Real clusters" in docs/development.md. Works with the bash 3.2
# of macOS; needs Docker with compose and kubectl.
set -euo pipefail

start=$PWD
cd "$(dirname "$0")"
umask 077
port=${ALERTDESK_CLUSTERS_PORT:-8083}
CLUSTERS_USER="$(id -u):$(id -g)" # reads the 0600 tokens in clusters/
export CLUSTERS_USER

usage() {
  cat <<'USAGE'
Usage:
  cluster.sh add NAME --alertmanager URL --rules URL --metrics URL
                 [--context CTX] [--ca-file PEM] [--api-url URL]
  cluster.sh rbac          print the read-only access to apply in a cluster, once:
                           cluster.sh rbac | kubectl apply -f -
  cluster.sh list
  cluster.sh remove NAME
  cluster.sh up            start alertdesk-clusters again (make dev-up does it)

  --context       kubectl context, used once to read the Secret alertdesk-token;
                  the current one by default
  --alertmanager  base URL; repeat it for every peer of an HA pair
  --rules         base URL of vmalert, vmauth or Prometheus (/api/v1/rules)
  --metrics       base URL of VictoriaMetrics or Prometheus (/api/v1/query)
  --ca-file       CA that signed the certificates of these three URLs, if not a
                  public one (the Kubernetes CA comes from the kubeconfig)
  --api-url       Kubernetes API as seen from a container, if not the context's

Adding a NAME again replaces it.
USAGE
}

die() { echo "cluster.sh: $*" >&2; exit 1; }
compose() { docker compose -f compose.yaml "$@"; }

check_name() {
  [[ $1 =~ ^[a-z0-9][a-z0-9-]*$ ]] || die "bad cluster name '$1': use a-z, 0-9 and -"
}
check_url() {
  [[ $2 =~ ^https?://[^[:space:]\"\\\$]+$ ]] || die "$1: '$2' is not an http(s) URL"
}

# probe WHAT MARKER CURL_ARGS...: a GET from a container, where alertdesk runs
# too; the answer must contain MARKER.
probe() {
  local what=$1 marker=$2 body
  shift 2
  if ! body=$(compose --progress quiet run --rm -T --no-deps --user "$CLUSTERS_USER" \
    probe -fsS --max-time 20 "$@" 2>&1); then
    echo "  $what: FAILED: $(tail -n 1 <<<"$body")" >&2
    return 1
  fi
  if ! grep -qF -- "$marker" <<<"$body"; then
    echo "  $what: FAILED: answers, but not as this API does" >&2
    return 1
  fi
  echo "  $what: ok"
}

# rbac is deploy/kubernetes/rbac.yaml moved to the namespace default: alertdesk
# does not run in these clusters, so they need no namespace of its own. The
# first document is that Namespace. The role and its binding get another name, so
# that the original manifest can be applied next to this one, and deleted.
rbac() {
  sed -e '1,/^---$/d' -e 's/namespace: alertdesk$/namespace: default/' \
    -e 's/name: alertdesk-read$/name: alertdesk-read-default/' \
    ../kubernetes/rbac.yaml
}

names() {
  local d
  for d in clusters/*/; do
    [ -d "$d" ] && basename "$d"
  done
  return 0
}

# up renders the config from the clusters' fragments and (re)starts alertdesk.
up() {
  local all n db
  all=$(names)
  if [ -z "$all" ]; then
    compose rm -sf alertdesk-clusters >/dev/null 2>&1
    return
  fi
  {
    cat alertdesk-clusters.yaml
    echo "sources:"
    for n in $all; do cat "clusters/$n/source.yaml"; done
    echo "clusters:"
    for n in $all; do cat "clusters/$n/cluster.yaml"; done
  } >clusters/alertdesk.yaml

  compose up -d --wait postgres
  db=$(compose exec -T postgres psql -U postgres -tAc \
    "SELECT 1 FROM pg_database WHERE datname = 'alertdesk_clusters'")
  [ "$db" = 1 ] || compose exec -T postgres createdb -U postgres alertdesk_clusters
  echo "building alertdesk (the first time takes a few minutes)"
  compose build --build-arg "VERSION=$(git describe --tags --always --dirty 2>/dev/null || echo dev)" alertdesk-clusters
  compose up -d --no-deps --force-recreate alertdesk-clusters
  for _ in $(seq 30); do
    if curl -fs -o /dev/null "http://127.0.0.1:$port/readyz"; then
      echo "real clusters: http://127.0.0.1:$port, no login: ${all//$'\n'/, }"
      return
    fi
    sleep 1
  done
  compose logs --tail 20 alertdesk-clusters >&2
  die "alertdesk-clusters is not ready after 30 s"
}

add() {
  [ $# -ge 1 ] || { usage >&2; exit 2; }
  local name=$1 ctx='' rules='' metrics='' ca='' api='' ams=() u
  shift
  check_name "$name"
  while [ $# -gt 0 ]; do
    [ $# -ge 2 ] || die "$1 needs a value"
    case $1 in
      --context) ctx=$2 ;;
      --alertmanager) check_url "$1" "$2"; ams+=("${2%/}") ;;
      --rules) check_url "$1" "$2"; rules=${2%/} ;;
      --metrics) check_url "$1" "$2"; metrics=${2%/} ;;
      --ca-file) ca=$(cd "$start" && realpath "$2") || die "no CA file $2" ;;
      --api-url) check_url "$1" "$2"; api=${2%/} ;;
      *) die "unknown option $1" ;;
    esac
    shift 2
  done
  [ ${#ams[@]} -gt 0 ] || die "--alertmanager is required"
  [ -n "$rules" ] || die "--rules is required"
  [ -n "$metrics" ] || die "--metrics is required"
  # The probes would pass, but alertdesk refuses such a config as a whole: the
  # clusters added before would stop too.
  [[ $rules$metrics != *@* ]] || die "--rules and --metrics take no user or password in the URL"

  # Said out loud: the wrong context would give this cluster another's snapshots.
  [ -n "$ctx" ] || ctx=$(kubectl config current-context) || die "no current context: pass --context"
  echo "$name: kubectl context $ctx"

  if [ -z "$api" ]; then
    api=$(kubectl config view --minify --context "$ctx" -o jsonpath='{.clusters[0].cluster.server}')
    api=${api%/}
    check_url "the context's server" "$api"
    if [[ $api =~ ^https?://(127\.|localhost|\[::1\]) ]]; then
      die "context $ctx points at $api, which a container cannot reach: pass --api-url"
    fi
  fi

  # Built in a hidden directory and moved into place once every probe passed.
  # Not local: the EXIT trap reads it.
  tmp=clusters/.$name
  rm -rf "$tmp"
  mkdir -p "$tmp"
  trap 'rm -rf "$tmp"' EXIT

  local secret=(kubectl --context "$ctx" -n default get secret alertdesk-token)
  if ! "${secret[@]}" -o go-template='{{.data.token | base64decode}}' >"$tmp/token" ||
    ! "${secret[@]}" -o go-template='{{index .data "ca.crt" | base64decode}}' >"$tmp/ca.crt"; then
    die "no read-only token in this cluster. Create it once (get and list only), then run add again:
  $PWD/cluster.sh rbac | kubectl --context $ctx apply -f -"
  fi
  # The CA embedded in the kubeconfig belongs to its server's address, which may
  # be a load balancer with a certificate of its own: it wins over the Secret's.
  kubectl config view --raw --flatten --minify --context "$ctx" \
    -o go-template='{{with index (index .clusters 0).cluster "certificate-authority-data"}}{{. | base64decode}}{{end}}' \
    >"$tmp/kubeconfig-ca.crt"
  if [ -s "$tmp/kubeconfig-ca.crt" ]; then
    mv "$tmp/kubeconfig-ca.crt" "$tmp/ca.crt"
  else
    rm "$tmp/kubeconfig-ca.crt"
  fi
  # A header file keeps the token out of the process list.
  printf 'Authorization: Bearer %s\n' "$(cat "$tmp/token")" >"$tmp/header"

  local tls=() http=''
  if [ -n "$ca" ]; then
    cp "$ca" "$tmp/http-ca.pem"
    tls=(--cacert "/$tmp/http-ca.pem")
    http=", http_config: {tls_config: {ca_file: /clusters/$name/http-ca.pem}}"
  fi

  echo "checking $name from a container:"
  local ok=1
  for u in "${ams[@]}"; do
    probe "alertmanager $u" '"versionInfo"' ${tls[@]+"${tls[@]}"} "$u/api/v2/status" || ok=0
  done
  probe "rules $rules" '"groups"' ${tls[@]+"${tls[@]}"} "$rules/api/v1/rules?type=alert" || ok=0
  probe "metrics $metrics" '"success"' ${tls[@]+"${tls[@]}"} "$metrics/api/v1/query?query=1" || ok=0
  probe "kubernetes $api" '"PodList"' --cacert "/$tmp/ca.crt" -H "@/$tmp/header" \
    -H 'Accept: application/json' "$api/api/v1/pods?limit=1" || ok=0
  [ "$ok" = 1 ] || die "$name is not added"
  rm "$tmp/header"

  {
    echo "  - name: $name"
    echo "    cluster: $name"
    echo '    webhook_auth: "off"'
    echo "    alertmanager_urls:"
    for u in "${ams[@]}"; do echo "      - \"$u\""; done
    if [ -n "$ca" ]; then
      echo "    http_config: {tls_config: {ca_file: /clusters/$name/http-ca.pem}}"
    fi
  } >"$tmp/source.yaml"
  cat >"$tmp/cluster.yaml" <<YAML
  - name: $name
    kubernetes:
      api_url: "$api"
      token_file: /clusters/$name/token
      ca_file: /clusters/$name/ca.crt
    metrics: {url: "$metrics"$http}
    rules: {urls: ["$rules"]$http}
YAML
  rm -rf "clusters/$name"
  mv "$tmp" "clusters/$name"
  up
}

case ${1:-} in
  add) shift; add "$@" ;;
  rbac) rbac ;;
  list) names ;;
  remove)
    [ $# = 2 ] || { usage >&2; exit 2; }
    check_name "$2"
    [ -d "clusters/$2" ] || die "no cluster $2"
    rm -rf "clusters/$2"
    up
    ;;
  up) up ;;
  *) usage >&2; exit 2 ;;
esac
