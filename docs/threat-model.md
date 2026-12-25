# Threat model

Alert labels and annotations and container logs are untrusted input. Rule authors set them, often developers in their own namespace; so does anyone who reaches the Alertmanager API, which has no authentication by default; access logs carry text from anyone on the internet. alertdesk is built around that:

- The cluster of an alert and the access to it come from the source configuration, not from a label.
- Within that cluster the labels choose the pod a snapshot reads: the `namespace` and `pod` labels, and `exported_namespace` and `exported_pod` before them, in any namespace alertdesk's RBAC can read (with `deploy/kubernetes/rbac.yaml`, every one). So anyone who writes rules or posts to the Alertmanagers can make alertdesk show the log and fields of any such pod to alertdesk's users. List the namespaces whose logs must stay out (vault, secret stores) in the cluster's `exclude_namespaces`, for example `exclude_namespaces: [vault, external-secrets]` (see [Kubernetes access](kubernetes.md)).
- The same labels choose the pods whose memory and CPU the card shows, with the names of their containers. These come from the cluster's `metrics`, so RBAC does not limit them; `exclude_namespaces` does.
- `snapshot.overrides` (off by default) governs the `alertdesk_*` labels: with it on, `alertdesk_cluster` moves the snapshot, the logs and the pod resources to another configured cluster, `alertdesk_namespace` and `alertdesk_selector` to other pods (`exclude_namespaces` still holds). Turn it on only if everyone who can write rules or post to the Alertmanagers may read what alertdesk can read in all those clusters.
- A snapshot keeps an explicit list of fields, never whole Kubernetes objects (no env, no args).
- The UI renders all of it as text, and links only http and https URLs.
- The server never fetches a URL taken from an alert.

Close the Alertmanager API to everyone but its users (`--web.config.file` or a NetworkPolicy): whoever can post alerts there can put text in front of the on-call engineer. The database and its backups hold container log excerpts. The Secret with the cluster access grants read access to every cluster in it.
