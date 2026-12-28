# Metrics and rules

Per cluster, `metrics` gives the graph and the [pod resources](#pod-resources) on an alert card and `rules` finds the rule that fired:

    clusters:
      - name: prod-1
        metrics:
          url: https://vm.example.com
          extra_labels: ["cluster=prod-1"]
          http_config:
            authorization:
              credentials_file: /etc/alertdesk/vm-token
        rules:
          urls: [https://vmalert.example.com]
          ignore_labels: [prometheus, cluster]

A cluster without `metrics` has no live graph and no pod resources; without `rules` it has no rule lookup. Both replicas of an HA pair may be listed in `urls`: a rule they both serve counts once. A VictoriaMetrics single started with `-vmalert.proxyURL` (the victoria-metrics-k8s-stack chart sets it) answers `/api/v1/rules` for its vmalert, so `metrics.url` and `rules.urls` can both point at one vmauth or vmsingle address. A VictoriaMetrics cluster serves the same APIs under a tenant path: add it to both URLs, e.g. `https://vmauth.example.com/select/0/prometheus` for tenant 0. Without it vmauth answers 400 `missing route`. URLs must not carry credentials (use `http_config`), and the server never fetches a `generatorURL` from an alert.

`grafana_url` puts a Grafana link on the alert card:

    clusters:
      - name: prod-1
        grafana_url: "https://grafana.example.com/d/pods?var-namespace={namespace}&var-pod={pod}&var-team={label.team}&from={from}&to={to}"

The placeholders are `{cluster}`, `{namespace}`, `{app}`, `{node}`, `{pod}`, `{label.<name>}` for any alert label, and `{from}` and `{to}` in Unix milliseconds: 30 minutes before the condition start (`startsAt` minus the rule's `for`) to 15 minutes after the end, or after now while the alert fires. Every value is query-escaped; a missing one is empty. With every placeholder replaced by `x` the template must be an absolute http(s) URL without userinfo. The card's runbook (`runbook_url` annotation), generator and Grafana links are returned only when they are absolute http(s) URLs without userinfo.

A central VictoriaMetrics can serve many clusters: `extra_labels` sends `extra_label=name=value` with every query so each cluster sees only its own series. Prometheus ignores `extra_label`, so pointing several clusters at one central Prometheus would mix their series in every graph, and in the pod resources pods of the same name and namespace would become one line. Use it only with one Prometheus per cluster.

With `snapshot.overrides` on, an `alertdesk_cluster` label moves the snapshot, the logs and the pod resources to that cluster; the graph and the rules still use the cluster of the alert's source.

`ignore_labels` lists labels the rule evaluator adds to alerts (external labels such as `prometheus` or `cluster`) that the stored series do not have, so alert labels still match series. `alertname`, vmalert's `alertgroup` and the rule's own labels are left out of the series filter without being listed.

The graph draws the value that the rule compares, not the condition: for `a / b > 0.5` the series of `a / b`, with the threshold as a dashed line and the side of it where the condition holds tinted.

- Of conditions joined by `and` or `unless` it draws the first one, and says that there are others.
- The threshold may be an expression, as in `kube_deployment_spec_replicas > kube_deployment_status_replicas_available`: it is a line of its own points, from a second query for each window. When it is not one series that the rule compares with every line of the graph, the rule is drawn whole.
- A rule without such a comparison (`or`, `absent(...)`, a comparison inside of a function, `bool`), or with names that need quotes in PromQL next to more than a comparison with a number, is drawn whole, without a threshold.

How alertdesk keeps the load on the TSDB low:

- Only `GET /api/v1/query_range` and `GET /api/v1/rules`: no instant queries, no subqueries, no `series` or `labels` endpoints.
- A range over 7 h, a step below 10 s, a step below range/1100 or a step over the range is refused before any request (a window-less rollup reads one step, so this bounds it too).
- What the graph draws of the rule's expression is checked before any request: one that does not parse, has a subquery (also an implicit one such as `rate(sum(x))` or `sum(x) offset 1d`) or reads a range window over 24 h (for example `increase(x[30d])`) or below zero gets no graph, only the rule and the reason. A range window over 1 h raises the step to at least a tenth of that window, so `increase(x[6h])` is queried with a step of 36 m or more; a window shorter than that step is widened back to one step. A window given in steps (MetricsQL `[Ni]`) is measured again at the step actually sent, so one that the raised step would push over 24 h gets no graph either.
- Windows are `[startsAt-30m, now]` while firing and `[startsAt-30m, endsAt+15m]` after; a span over 6 h becomes two windows (`[startsAt-30m, startsAt+1h]` and `[end-1h, end]`). The step is `max(10s, span/500)`, and at least 30 s for the pod resources.
- The pod resources take three queries for each window, one after another, only when someone opens the card, and none once the [stored charts](#pod-resources) are complete. A query that fails is not sent for the second window, and an answer without failures that the TSDB does not mark as partial is reused for 30 s. A query that runs into its timeout before any was answered is the last one: the others would hang too. After 45 s no more are sent: the card shows what has arrived and says which metrics failed.
- At most 2 concurrent queries per cluster per replica (`concurrency`), 15 s timeout, 16 MiB response cap (64 MiB for rules), 5 series kept per window.
- "Before" and "repeats daily" come from Postgres, never from the TSDB.

NUL in the answers of the TSDB and the rules endpoints becomes U+FFFD, as in alerts. Rules that were read but could not be stored count as a failed read: the ones before stay, and the Rules page and the dashboard name the endpoint with the reason.

Points are captured when the alert fires and again after it resolves, and stored with the alert. The leader does it every 15 s, up to 50 alerts of each cluster. Each cluster has a queue of its own with as many queries at a time as its `concurrency` (default 2), but at most 4, and all queues together send at most 4 at a time to one host and port of `metrics.url`, whatever the path; waiting for a turn does not count towards the timeout. So while the metrics backend of one cluster is slow or does not answer, the graphs of clusters with another host or port come as usual. Clusters that share one, as the tenants of a central VictoriaMetrics, share its fate: when it hangs, the graphs of all of them wait. Separate TSDBs behind one ingress host share the 4 as well: one that hangs slows down the graphs of the others there. A query that fails or times out costs its alert one of 10 attempts, and the next one comes after a minute. Once the TSDB retention has passed, the card shows the stored points (marked as a snapshot) instead of a live graph. Points that the database refuses are not tried again: the card says so, the log of alertdesk has the reason.

## Pod resources

Under the graph the card draws the memory, CPU and CPU throttling of the alert's pods, in the same windows, from the `metrics` of the cluster the snapshot is of:

    max by (pod, container) (container_memory_working_set_bytes{...})
    max by (pod, container) (rate(container_cpu_usage_seconds_total{...}[5m]))
    sum by (pod, container) (increase(container_cpu_cfs_throttled_periods_total{...}[5m]))
      / sum by (pod, container) (increase(container_cpu_cfs_periods_total{...}[5m]))

These four metrics come from cAdvisor in the kubelet (`/metrics/cadvisor`) and must keep their labels `namespace`, `pod` and `container`, by which the queries select, as in `{namespace="shop",pod=~"api-1|api-2",container=~"app"}`. Without them the section says that there are no metrics. Throttling is the share of CPU periods in which the container was held back; a container without a CPU limit has no such value, and the chart is left out when none of them has.

cAdvisor sends its own timestamps, for which Prometheus writes no staleness marker unless the scrape has `track_timestamps_staleness: true`. Without it the lines of a container that dies often can run on for 5 minutes after each death and so hide a restart.

- At most 5 containers are drawn: when the labels name a pod, those of that pod alone, without its neighbors; else those of the snapshot's pods with problems, then of its other pods, all in one namespace. When the labels name a container of that pod too, it is the only one; otherwise the containers of a pod that were not ready stand first, then those that had restarted.
- The limits are those in the latest snapshot: after "Retry snapshot" a pod that is not in it has none. A pod that only the labels name, as in a cluster without `kubernetes`, is drawn without limits.
- An upright dashed line under a wedge marks when a drawn container last died and was restarted, with the reason and the time in the legend. One that ended well is not marked, one that was `OOMKilled` is, whatever its exit code; nor is one that ended and stays so, as that of a Job. The mark comes from the latest snapshot, which knows only the last death of each container, so earlier ones are not marked. A death after the snapshot is marked only when the snapshot was taken again, which "Retry snapshot" offers for an incomplete one alone, and the card was then reloaded: the charts of an open card keep their time.
- Memory can reach the limit and the container be killed between two samples, which no metric shows. When the last value of the killed run, at most 5 minutes before an `OOMKilled`, and the point after it are both under 90% of the limit, a line under the legend tells that value and that a jump may have been shorter than the interval between samples.
- There is no such section for an alert without pods, such as one about a node, for a namespace in `exclude_namespaces`, and for a Gateway API route whose backends are in another namespace (it has no pod logs either).
- The charts are stored with the alert when someone opens its card, unless a query failed or none has data. An answer that the TSDB marks as partial, as a VictoriaMetrics cluster does when a storage node is down, is shown but not stored. A card that nobody opened has none stored; for one opened only while the alert fired they end at that time.
- Stored charts are complete when the card was opened 16 minutes or more after the alert resolved: 15 minutes that they show after its end, and one for the last points to arrive. From then on they are shown without a query, unless the alert fires again, and are not refreshed: points that reach the TSDB later than that minute, as after an outage of remote write, stay missing in them. When the card was opened after more than 5.5 h of firing and the end was then set back in time, as after an outage of its Alertmanager, they may lack the time around that end. Then the TSDB is asked each time the card is opened, and once it has dropped that time the charts are shown without it.
- Stored charts that are not complete are shown, with a note that tells up to when their data goes, only when the TSDB fails or has no data for this time, as once its retention has passed.
