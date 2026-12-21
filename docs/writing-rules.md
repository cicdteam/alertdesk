# Writing rules so alertdesk finds the object

alertdesk finds what an alert is about from its labels. Rules that aggregate the object away leave the card with "no target":

- Keep `namespace`, `pod`, `container` and `node` in `by (...)`: `sum by (cluster)`, `by (job)` and `absent()` drop them.
- For a rule that has no object in its series, set the target in the rule's labels: `alertdesk_namespace` and `alertdesk_selector` (a label selector, both needed) snapshot the pods they select, `alertdesk_cluster` the cluster. They count only with `snapshot.overrides: true`.
- Alert on OOM per pod from kube-state-metrics, not only with node-problem-detector's `OOMKilling`, which knows just the node and the process name:

        - alert: KubePodOOMKilled
          expr: |
            (
              increase(kube_pod_container_status_restarts_total[10m]) >= 1
              and on (namespace, pod, container)
              kube_pod_container_status_last_terminated_reason{reason="OOMKilled"} == 1
            )
            * on (namespace, pod) group_left (node)
              max by (namespace, pod, node) (kube_pod_info)

  Keep `OOMKilling` for OOM kills without a container restart (child processes, node daemons), and inhibit it while the pod alert fires:

        inhibit_rules:
          - source_matchers: [alertname="KubePodOOMKilled"]
            target_matchers: [alertname="OOMKilling"]
            equal: [node]

Where rules are not changed, an alert that names a node (as `OOMKilling` does) still gets a card listing what died on that node within 5 minutes of the alert's start.
