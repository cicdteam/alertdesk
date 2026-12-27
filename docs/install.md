# Install

alertdesk runs in Kubernetes >= 1.30 from the chart `oci://ghcr.io/cicdteam/charts/alertdesk`, with the image `ghcr.io/cicdteam/alertdesk` (amd64 and arm64) of the same version; [releases](https://github.com/cicdteam/alertdesk/releases) list the versions. To run your own build, `make image`, push it to your registry and set `image.repository` and `image.tag`. It keeps its state in Postgres: yours, or one the chart brings with `postgres.enabled` (see [Database](database.md)). Two replicas run by default, both serving the UI and the webhook; one of them is the leader that polls (see [Monitoring alertdesk](monitoring.md)).

1. In every cluster alertdesk should snapshot, apply the read-only access (see [Kubernetes access](kubernetes.md)). This also creates the namespace `alertdesk` in the cluster alertdesk itself runs in:

        kubectl apply -f https://github.com/cicdteam/alertdesk/releases/latest/download/rbac.yaml

2. To use the chart's own Postgres, skip this step unless you have other secrets. In step 4 leave out `database_url` (and `existingSecret`, without other secrets) and add, next to `config` and not in it:

        postgres:
          enabled: true
          auth:
            password: "<password>"

   Otherwise put the secrets into a Secret. Every key becomes an environment variable of alertdesk, and the configuration refers to it as `${NAME}`:

        kubectl -n alertdesk create secret generic alertdesk-env \
          --from-literal=DATABASE_URL='postgres://alertdesk:<password>@db.example.com:5432/alertdesk?sslmode=verify-full&pool_max_conns=10'

3. Put the access to the other clusters into a Secret: their kubeconfigs, or the token and CA of each one's `alertdesk-token` Secret. Whoever can read this Secret can read every cluster in it. The cluster alertdesk runs in needs nothing here: the pod reads its `alertdesk-token` Secret directly.

        kubectl -n alertdesk create secret generic alertdesk-clusters \
          --from-file=prod-2.kubeconfig

4. Write `values.yaml`. `config` is the alertdesk configuration these docs describe. Its sources are polled only (`webhook_auth: "off"`), so the Alertmanagers stay as they are; for instant delivery add the webhook (see [Connecting Alertmanager](alertmanager.md)):

        existingSecret: alertdesk-env
        extraVolumes:
          - name: home
            secret: {secretName: alertdesk-token}
          - name: clusters
            secret: {secretName: alertdesk-clusters}
        extraVolumeMounts:
          - {name: home, mountPath: /etc/alertdesk/prod-1, readOnly: true}
          - {name: clusters, mountPath: /etc/alertdesk/clusters, readOnly: true}
        config:
          database_url: ${DATABASE_URL}
          auth:
            mode: ldap
            ldap:   # see Login
              url: ldaps://ldap.example.com
              bind_dn_template: uid={user},cn=users,cn=accounts,dc=example,dc=com
              user_base_dn: cn=users,cn=accounts,dc=example,dc=com
              groups:
                - cn=oncall,cn=groups,cn=accounts,dc=example,dc=com
          poll_interval: 30s
          rules_interval: 30s
          sources:
            - name: prod-1
              cluster: prod-1
              alertmanager_urls: [http://alertmanager.monitoring.svc:9093]
              webhook_auth: "off"
            - name: prod-2
              cluster: prod-2
              alertmanager_urls: [https://alertmanager.prod-2.example.com]
              webhook_auth: "off"
          clusters:
            - name: prod-1   # the cluster alertdesk runs in
              kubernetes:
                api_url: https://kubernetes.default.svc
                token_file: /etc/alertdesk/prod-1/token
                ca_file: /etc/alertdesk/prod-1/ca.crt
              metrics: {url: http://prometheus.monitoring.svc:9090}
              rules: {urls: [http://prometheus.monitoring.svc:9090]}
            - name: prod-2
              kubernetes:
                kubeconfig_file: /etc/alertdesk/clusters/prod-2.kubeconfig
              metrics: {url: https://vm.prod-2.example.com}
              rules: {urls: [https://vm.prod-2.example.com]}

5. Install, then open it through a port-forward or the chart's ingress (`ingress.enabled`, `ingress.className`, `ingress.host`, `ingress.tls`, `ingress.annotations`). Behind an ingress set both `client_ip_header: X-Forwarded-For` and `trusted_proxies` (the pod network) under `auth:`, and add the NetworkPolicy from [Login](login.md); without the header the login limit counts every user as the ingress's one address:

        helm install alertdesk oci://ghcr.io/cicdteam/charts/alertdesk -n alertdesk -f values.yaml
        kubectl -n alertdesk port-forward svc/alertdesk 8080

A change of `config` or `secretEnv` rolls the pods on `helm upgrade`; after changing `existingSecret` run `kubectl -n alertdesk rollout restart deployment/alertdesk`. Metrics are off by default: `metrics.enabled: true` opens port `metrics` (9090) on every pod and the Service `alertdesk-metrics`, scraped through its endpoints pod by pod (its one address would reach one replica at a time). Then add the scrape object: `metrics.serviceMonitor.enabled` for prometheus-operator, `metrics.vmServiceScrape.enabled` for the VictoriaMetrics operator, one or both, each with its own `labels` (what the scraper's selector expects) and `interval`. That port has no authentication, so it is never on the Service `service.type` may expose, nor on the ingress, which serves only port `http` (8080). Other values: `image`, `replicaCount`, `topologySpread.maxSkew` (spread the replicas over nodes, off by default), `resources` (alertdesk sets its Go soft memory limit to 90% of the container's memory limit itself, so the GC works harder near it; `GOMEMLIMIT` in the environment, e.g. through `secretEnv`, overrides it. A pod that needs more than the limit is still OOM-killed: the default 512 MiB suits 5000 firing alerts of up to about 4 KiB each with up to about 20 slow browsers at a time on a replica. Every answer that waits for a slow browser is kept in memory, so raise the limit for larger alerts or more such browsers), `secretEnv` (env vars kept in a Secret the chart owns), `service.type`, `podAnnotations`, `nodeSelector`, `tolerations`, `affinity`. The pods run as non-root with a read-only root filesystem and no automatically mounted service account token (the token of step 4 is mounted on purpose), and pass the Pod Security `restricted` profile.
