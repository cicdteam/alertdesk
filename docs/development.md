# Development

    make web     # the web UI into web/dist (needs Node 26)
    make build   # bin/alertdesk with the UI embedded
    make image   # the container image alertdesk:<version>, UI included

Run `make web` before `make build`: the binary embeds whatever `web/dist` holds, and without the UI it answers `UI is not built: run make web`. `make web-test` and `make web-lint` check the UI. `make image` builds everything inside Docker from the root `Dockerfile` (the dev stack uses it too); the version is `git describe`, printed by `alertdesk -version`; the image tag drops its leading `v` (`v0.1.0` gives `alertdesk:0.1.0`), as the chart's `appVersion` does.

## Tests and the dev stack

    make db-up       # Postgres for unit tests on 127.0.0.1:55432
    make test
    make ldap-up && make test-integration   # opt-in: LDAP login against a throwaway Samba AD
    make dev-up      # the whole dev stack, see below
    make e2e         # browser tests (Chromium) against the dev stack's alertdesk-e2e
    make dev-down    # stop it and drop its data

`make dev-up` needs only Docker with compose (Docker Desktop, OrbStack or colima on a Mac; give it about 2 GB of memory) and make: the UI and the binary are built inside Docker. The first start pulls the images and builds alertdesk; after that the stack is up in seconds. It runs, from `deploy/dev`:

- k3s, a one-node Kubernetes (cluster `dev`, in a privileged container), with demo workloads in namespace `shop`: `checkout` crash-looping, `payments` OOM-killed, `frontend` stuck on an image that does not exist, `api` healthy. A one-shot `seed` container applies them and `deploy/kubernetes/rbac.yaml`, whose token alertdesk uses.
- kube-state-metrics, VictoriaMetrics and vmalert with the rules of `rules.yml`, notifying two Alertmanagers (am-a, am-b): real alerts, graphs on the card and the rules page. The alerts start within about 3 minutes.
- Samba AD with two logins, and two alertdesk replicas on one Postgres. Their source `dev` is polled only, every 30 s: am-a and am-b send alertdesk nothing (see [Connecting Alertmanager](alertmanager.md)).
- alertdesk-e2e, the browser tests' own alertdesk on 8082, with its own database `alertdesk_e2e` in the same Postgres (it also polls am-a, so the demo's cluster `dev` is its second cluster), and am-e2e, their own Alertmanager (source and cluster `e2e`, with a vmalert that sends it only the Watchdog and has one broken rule), so `make e2e` leaves the demo alone.

Open http://127.0.0.1:8080 (or the other replica on 8081) and log in as `oncall`, password `Onc4ll-Passw0rd!`, who may silence, or as `viewer`, password `V1ewer-Passw0rd!`, who sees alerts and silences but may not silence (only `oncall-team` is in `silence_groups`, see [Silences](silences.md)). Both are test fixtures, in Samba AD over LDAPS with the test certificate of `internal/auth/testdata`. Also on 127.0.0.1: alertdesk-e2e on 8082, vmui on http://127.0.0.1:8428/vmui, vmalert on 8880, Alertmanager am-a on 9093, am-e2e on 9095. A port taken on the host moves with its variable, for `make dev-up` and `make e2e` alike: `ALERTDESK_PORT` (8080), `ALERTDESK_B_PORT` (8081), `ALERTDESK_E2E_PORT` (8082), `AM_PORT` (9093), `AM_E2E_PORT` (9095), `VM_PORT` (8428), `VMALERT_PORT` (8880), e.g. `VM_PORT=18428 make dev-up`. `docker compose -f deploy/dev/compose.yaml exec k3s kubectl get pods -A` looks into the cluster. The card's container logs come from k3s; there is no log backend (`logs:` is unset).

`make e2e` drives the UI in Chromium through alertdesk-e2e, so it runs under the real CSP, API and LDAP login: it logs in once as `oncall` and reuses the session; `web/e2e/rights.spec.ts` logs in once as `viewer` and checks that the UI offers no silence action and the API refuses one. Before each run it recreates the database `alertdesk_e2e` empty and restarts alertdesk-e2e on it; the demo's database is never touched. Each run posts its own alerts to am-e2e (cluster `e2e`) under a fresh `e2e_run` label, looks only at those and resolves them at the end. The image embeds the UI: after changing it, run `make dev-up` again before `make e2e`. `make e2e-all`, which CI runs, does the same in the Playwright image and adds the login in WebKit, the engine of Safari.

### Real clusters

To try alertdesk on your own clusters before installing it anywhere, add them to the dev stack:

    deploy/dev/cluster.sh rbac | kubectl apply -f -   # once per cluster
    deploy/dev/cluster.sh add prod-1 \
      --alertmanager https://alertmanager.prod-1.example.com \
      --rules https://vm.prod-1.example.com \
      --metrics https://vm.prod-1.example.com

They get an alertdesk of their own, alertdesk-clusters on http://127.0.0.1:8083 (`ALERTDESK_CLUSTERS_PORT`), with its own database `alertdesk_clusters`, so the demo and the browser tests stay apart from them. It has no login, as the port is published on 127.0.0.1 only. **Silences made there are real**: they go to the cluster's own Alertmanager.

Both commands use the current kubectl context, which must be the cluster you name; `add` prints it, and `--context` picks another.

`rbac` prints the read-only access of `deploy/kubernetes/rbac.yaml` for the namespace `default`; the snapshots use its token, not your kubeconfig. `add` checks every address with a GET from a container, where alertdesk runs too, and changes nothing if one fails. Give `--ca-file` when the three URLs have certificates of an internal CA, and `--api-url` when the context's server is an address only the host can reach, such as a tunnel on 127.0.0.1. If rules and metrics fail with 400 while Alertmanager is ok, the cluster probably runs the cluster version of VictoriaMetrics: add `/select/0/prometheus` to both URLs (see [Metrics and rules](metrics-and-rules.md)). Each cluster needs an Alertmanager of its own: from one that serves several, the alerts of the others would show as this cluster's, and a silence would mute them too. `cluster.sh list` and `cluster.sh remove prod-1` do the rest.

The clusters, with their tokens, are kept in `deploy/dev/clusters/`, which git ignores. `make dev-down` drops the database, which holds the snapshots with pod logs and events, but keeps the clusters: the next `make dev-up` starts them again. To take the access back, `deploy/dev/cluster.sh rbac | kubectl delete -f -`.
