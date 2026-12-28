# Logs

`logs` reads pod logs from Elasticsearch, only when someone opens an alert; logs are never stored. Field names are configurable, ECS shown here:

    logs:
      elasticsearch:
        url: https://es.example.com:9200
        http_config:
          basic_auth: {username: alertdesk, password_file: /etc/alertdesk/es-password}
        index: logs-*
        fields:
          time: "@timestamp"
          message: message
          level: log.level
          namespace: kubernetes.namespace
          pod: kubernetes.pod.name
          container: kubernetes.container.name
          cluster: orchestrator.cluster.name
        cluster_values: {prod-1: prod-1}
        kibana_url: "https://kibana.example.com/app/discover#/?_g=(time:(from:{from},to:{to}))&_a=(query:(language:kuery,query:{query}))"
      access:
        - reporter: ingress-nginx/controller
          index: nginx-access-*
          fields: {time: "@timestamp", status: http.response.status_code, cluster: orchestrator.cluster.name, namespace: nginx.namespace, service: nginx.service, upstream_status: nginx.upstream_status, upstream_addr: nginx.upstream_addr, request: url.original}
        - reporter: envoy-gateway-system/envoy
          index: envoy-access-*
          fields: {time: "@timestamp", status: http.response.status_code, cluster: orchestrator.cluster.name, route: envoy.route_name}

Without Elasticsearch the snapshot still carries logs: the previous logs of restarted containers, or, when none restarted, the current log of one target pod from 10 minutes before `startsAt`.

Give alertdesk a read-only Elasticsearch role with `read` and `view_index_metadata` on the log indices only, nothing else. It sends only `POST /<index>/_search` with `term`, `terms`, `range` and `prefix` filters, no scripts.

The logs are read of the cluster the snapshot is of. When the config no longer has a cluster of that name, as after a rename, they are read of the alert's cluster; so are the [pod resources](metrics-and-rules.md#pod-resources). Not so when the alert's `alertdesk_cluster` label gave the gone name: the alert's cluster is another one then, and until a new snapshot there are no pod resources, and no logs unless Elasticsearch still has them under the old name.

The window is 10 minutes before to 5 minutes after `startsAt`, only levels from `levels` unless the request has `?levels=all`. At most 10 pods are read (the snapshot's focus pod first, then problem pods) and at most 500 lines (default `limit` is 100). When long lines (stack traces) push the answer over 8 MiB, a tenth of `limit` is read instead and the answer is marked `truncated`. When Elasticsearch could not search everything (a shard failed or has no node, the search timed out, a remote cluster was skipped) the answer, also that of the access logs, is marked `partial`, and the card says that there may be more lines. An `index` that matches nothing, or nothing that the role may read, is an error, not an empty window. An alert with no pod target answers only a Kibana link; the link also comes while the snapshot is pending and when Elasticsearch fails. When the alert's reporter (for example ingress-nginx or an Envoy Gateway) has an `access` entry, its 5xx access log lines for the target services (ingress-nginx) or route rule (Envoy Gateway) come with the answer. When `elasticsearch.fields.cluster` is set, every `access` entry needs `fields.cluster` too (matched through the same `cluster_values`), so the lines of one cluster do not mix with another's. `kibana_url` is a template: `{from}`, `{to}` and `{query}` are filled with escaped values.
