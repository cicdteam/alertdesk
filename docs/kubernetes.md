# Kubernetes access

alertdesk snapshots the Kubernetes context of a firing alert with read-only access. `deploy/kubernetes/rbac.yaml` creates the `alertdesk` Namespace, a `ServiceAccount` in it, a `ClusterRole` with `get` and `list` only (`list` just for pods, events, ReplicaSets, ControllerRevisions and EndpointSlices; `get` on `pods/log`), its binding, and a token Secret. Apply it in each cluster, then give alertdesk one of two forms per cluster:

    clusters:
      - name: prod-1
        kubernetes:
          kubeconfig_file: /etc/alertdesk/prod-1.kubeconfig
      - name: prod-2
        kubernetes:
          api_url: https://prod-2.example.com:6443
          token_file: /etc/alertdesk/prod-2/token
          ca_file: /etc/alertdesk/prod-2/ca.crt

For the `api_url` form, take the token and the CA from the `alertdesk-token` Secret:

    kubectl -n alertdesk get secret alertdesk-token -o jsonpath='{.data.token}' | base64 -d > token
    kubectl -n alertdesk get secret alertdesk-token -o jsonpath='{.data.ca\.crt}' | base64 -d > ca.crt

A cluster without `kubernetes` is listed, but its snapshots end as `skipped`. A kubeconfig that cannot be loaded stops startup.

The ClusterRole reads every namespace, and alert labels choose the pod a snapshot reads (see [Threat model](threat-model.md)). `exclude_namespaces` lists the namespaces of a cluster alertdesk must never read, such as vault and other secret stores: an alert in one of them gets no snapshot (so no pod log and no fields), no graph and no pod resources, a node's snapshot leaves out its pods there, and a route's backends there are not read.

    clusters:
      - name: prod-1
        kubernetes:
          kubeconfig_file: /etc/alertdesk/prod-1.kubeconfig
        exclude_namespaces: [vault, external-secrets]

A namespace added to the list later is hidden from then on: the alerts there show neither the snapshot and summary nor the graph and pod resources taken before, and their logs are not asked for. A snapshot of another namespace leaves out the reporter pod it has there (an ingress controller, say) and its log. For what was stored under a cluster name the config no longer has, the lists of all clusters count. That pod and log are only hidden: the SQL below does not delete them, they stay in the database until `retention`. Two things taken before are neither hidden nor deleted by that SQL: the snapshot of a node goes on listing the pods the node had in that namespace, and that of a Gateway API route the services and pods of its backends there.

What was stored stays in the database until `retention` deletes it with its alert, and in the backups. To delete it at once, run this in the database (see [Database](database.md)) for the cluster and the namespace, after the restart with the new list. Rows are stored under the name the cluster had then: after a rename run it again with the earlier name.

    BEGIN;
    CREATE TEMP TABLE excluded ON COMMIT DROP AS
      SELECT a.id, a.snapshot_id FROM alerts a JOIN snapshots s ON s.id = a.snapshot_id
      WHERE s.cluster = 'prod-1' AND s.data->'target'->>'namespace' = 'vault'
      UNION ALL
      SELECT a.id, NULL FROM alerts a WHERE a.cluster = 'prod-1'
        AND coalesce(nullif(a.labels->>'exported_namespace', ''), a.labels->>'namespace') = 'vault';
    DELETE FROM alert_metrics WHERE alert_id IN (SELECT id FROM excluded);
    DELETE FROM alert_resources WHERE alert_id IN (SELECT id FROM excluded);
    UPDATE alerts SET snapshot_status = 'skipped'
      WHERE snapshot_id IN (SELECT snapshot_id FROM excluded) AND snapshot_status <> 'pending';
    DELETE FROM snapshots
      WHERE cluster = 'prod-1' AND data->'target'->>'namespace' = 'vault';
    COMMIT;

How alertdesk keeps the load low:

- Every list is scoped: pods by namespace and label selector, by node or by pod IP; events of one object; EndpointSlices of one service. A pod list by label selector asks for at most 500 pods (`limit=500`, without `resourceVersion`, as paging requires): a workload can have thousands, and the card then says "more than 500 pods", and the hint and findings say "checked the first 500 pods" where they would say "no restarts" (the summary carries `more_pods`). The pod lists by node and by IP are not capped, as a node runs at most its kubelet's max-pods: like the ReplicaSet, ControllerRevision and EndpointSlice lists they send `resourceVersion=0`, so the API server answers them from its watch cache. Events are not served from the watch cache (the API server keeps none for them by default), so a snapshot lists events of at most one pod (the alert's own, else the first problem pod), the workload and its newest ReplicaSet, at most 500 per object, and node events only when the node itself is the target.
- The only list without a selector is the pods of one namespace with `limit=21`, used when an alert names nothing but a namespace. It is paged as well.
- One snapshot has a budget: a request cap, at most 50 pods considered, details for at most 5, and a 60 s deadline. Each log read has its own 5 s deadline; logs come from kubelets, so their failures do not count against the cluster.
- At most 2 snapshot jobs of one cluster run at once, across all replicas.
- A circuit breaker shared through Postgres opens for a minute after 3 consecutive failures: the API server unavailable (transport error, timeout, 5xx, 429) or a rejected token (401). Event lists that fail do not count, since they can fail alone: the snapshot is then stored without the events.
- An answer of the API server over 32 MiB, or one that redirects elsewhere, is refused and counts as unavailable.
- No `watch`, no informers, no cache of cluster objects.
