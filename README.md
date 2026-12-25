# alertdesk

alertdesk is a self-hosted web UI for on-call engineers. It collects alerts from many Alertmanagers into one place and keeps the Kubernetes context captured at the moment each alert fired.

- One feed and one dashboard for every cluster: firing alerts by app, chronic and noisy ones, and a cluster that went silent (NO DATA, NO HEARTBEAT).
- An alert card with what was there when it fired: pods, events, the owning workload and container logs, plus the rule's graph, the memory and CPU of its pods, logs from Elasticsearch, the alert's history and what else fired nearby.
- Silences from the card, with the right to silence given by an LDAP group.
- No change to Alertmanager: alertdesk polls it; a webhook is optional, for instant delivery.
- LDAP or Active Directory login, English and Russian, light and dark theme, works on a phone.
- One Go binary with the UI embedded, Postgres, two or more replicas, a Helm chart.

## Try it

Needs Docker with compose (about 2 GB of memory) and make:

    make dev-up

This starts a one-node Kubernetes with broken demo workloads, VictoriaMetrics, vmalert, Alertmanager, Samba AD, Postgres and two alertdesk replicas. Open http://127.0.0.1:8080 and log in as `oncall`, password `Onc4ll-Passw0rd!`; alerts start within about 3 minutes. `make dev-down` stops it and drops its data. See [docs/development.md](docs/development.md).

## Install

alertdesk runs in Kubernetes >= 1.30 and keeps its state in Postgres, yours or one the chart installs:

    kubectl apply -f https://github.com/cicdteam/alertdesk/releases/latest/download/rbac.yaml
    helm install alertdesk oci://ghcr.io/cicdteam/charts/alertdesk -n alertdesk -f values.yaml

What goes into `values.yaml`, and the access to other clusters, are in [docs/install.md](docs/install.md).

## Documentation

- [Install](docs/install.md), [Database](docs/database.md), [Kubernetes access](docs/kubernetes.md)
- [Connecting Alertmanager](docs/alertmanager.md), [Metrics and rules](docs/metrics-and-rules.md), [Logs](docs/logs.md)
- [Login](docs/login.md), [Silences](docs/silences.md), [Threat model](docs/threat-model.md)
- [User interface](docs/ui.md), [API and links from chat](docs/api.md)
- [Monitoring alertdesk](docs/monitoring.md), [Writing rules so alertdesk finds the object](docs/writing-rules.md)
- [Development](docs/development.md): building, tests and the dev stack

## License

Apache License 2.0, see [LICENSE](LICENSE). The embedded IBM Plex fonts are under the SIL Open Font License 1.1, see [third_party/ibm-plex](third_party/ibm-plex/OFL-Sans.txt).
