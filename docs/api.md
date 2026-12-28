# API

The API serves:

- `GET /api/v1/alerts`: the feed (below).
- `GET /api/v1/dashboard`: the main page, the state and firing counts of every cluster, firing alerts by app, infrastructure and chronic (firing over 24 h), the most severe and then the newest first, resolved in 12 h, the noisiest in 24 h, how many rules failed their last evaluation (`broken_rules`) and the rules endpoints whose last read failed (`broken_rule_sources`). A cluster's `burst` is its latest run of alerts that started close together: `since` and `until` are the starts of its first and last alert, usable as the feed's `started_from` and `started_to`, which are both inclusive; `count` is how many alerts it chains. When a list hit its cap (`truncated`), no cluster has a `burst`: the capped list may miss its alerts.
- `GET /api/v1/alerts/{id}/snapshot` and `POST /api/v1/alerts/{id}/snapshot` (take a fresh one). A fresh one that failed or found no target does not replace an `ok` or `partial` one: that stays, with its status.
- `GET /api/v1/clusters` (breaker state).
- `GET /api/v1/sources`: every configured source in config order with `last_webhook_at`, `last_poll_ok_at`, `last_poll_error_at`, `last_poll_error` and `heartbeats`, the last heartbeat of each of its clusters (`{"prod-1": "<time>"}`); what never happened is left out. `clusters` are the clusters its alerts may belong to: its `cluster`, then those its `clusters` map to. `stale` is true for a source without a good poll for three `poll_interval`: its clusters are `no_data` on the dashboard. `silent` lists the clusters of a source that is not stale whose heartbeat came before and stopped, older than three `poll_interval`: they are `no_heartbeat` on the dashboard. A cluster that never had a heartbeat is not among them.
- `GET /api/v1/alerts/{id}/graph` and `GET /api/v1/alerts/{id}/logs`.
- `GET /api/v1/alerts/{id}/resources`: the memory, CPU and CPU throttling of the alert's pods (below).
- `GET /api/v1/alerts/{id}/context`: what surrounds an alert on its card, the nearby and earlier alerts and the links (below).
- `GET /api/v1/rules`.
- `GET /api/v1/resolve`: what a link from chat opens (see [Links from chat](#links-from-chat)).
- `GET /api/v1/settings`: `{"severity_order": [...], "unstored_alertnames": [...], "reporter_containers": [...], "app_labels": [...], "max_silence": "168h", "version": "0.3.1"}` from the config, and the version of the server. `severity_order` buckets and ranks severities; any other value, empty included, is the bucket `?` and ranks as `warning` (last when the order has no `warning`). `unstored_alertnames` are the alertnames ingest never stores (`ignore_alertnames` and the heartbeat alertname), whose rules have no feed to link to; `[]` when there are none. `reporter_containers` is `snapshot.reporter_containers`: the exporters, as `container` or `namespace/container`; the `pod` and `container` labels of an alert with such a `container` name the exporter, not what the alert is about. `app_labels` are the labels that name an app, the first that is set winning. `max_silence` is `silences.max_duration`, the longest silence.

A replica builds at most 2 answers of `alerts`, `dashboard` and, for a link by labels, `resolve` at a time, since each may read every firing alert; further requests wait for their turn. `alerts` and `dashboard` are gzipped when `Accept-Encoding` allows it.

`alerts` answers `{"items": [...], "next_cursor": "...", "truncated": false, "silenced_hidden": 0, "firing": 0, "resolved": 0}`, newest first. The first page holds every matching firing alert, then the resolved ones; a later page (`cursor` set to the last `next_cursor`, which is `""` when there is no more) holds resolved alerts only. `truncated` is true when the firing alerts hit the cap of 5000 and some were left out. An alert's `starts_24h` is how many times the same alert (its source and fingerprint) started in the last 24 hours, whatever the parameters list. `silenced_hidden` is, on the first page without `silenced=include`, how many firing silenced alerts matched the other parameters and were left out; 0 otherwise. `firing` and `resolved` are, on the first page, how many alerts match in all, past the cap and on later pages too, without those that `silenced_hidden` counts; 0 on later pages. An item's `deployment` is the one its deployment preset silences (see [Silences](silences.md)), left out when it has no such preset; a dashboard row has that of its `alert_id`. The parameters are optional, and all given ones must match:

- `status`: `firing` or `resolved`; both when absent.
- `source`, `cluster`, `alertname`, `app`, `node`: exact values.
- `fingerprint`: the firings of one alert, 16 lowercase hex digits.
- `silence`, repeatable, at most two: the firing alerts that any of these silences (Alertmanager ids) mutes, inhibited ones too; `silenced=include` is not needed. Resolved alerts are not listed with it.
- `severity`, repeatable, any one matching: a value of `severity_order`, or `?` (sent as `%3F`) for an empty or unknown severity.
- `label.<name>=<value>`: the alert has that label value; up to 64, each name once, names `[a-zA-Z_][a-zA-Z0-9_]*`.
- `q`: up to 200 bytes, found case-insensitively in the alertname, app or node, or anywhere in the labels and annotations (names and values); `%`, `_` and `\` match themselves.
- `inhibited=include`: also list inhibited alerts (firing, suppressed and not silenced), which are hidden otherwise.
- `silenced=include`: also list firing silenced alerts, which are hidden otherwise; resolved alerts are listed whether they were silenced or not.
- `from` and `to` (RFC 3339): active at some point in between; `started_from` and `started_to`: started in between. Without any of the four, alerts of any time are listed.
- `limit`: resolved alerts per page, 500 by default, at most 5000.

`context` is read from Postgres only: `nearby`, the alerts of the same cluster that started within 15 minutes of the condition start and, for an alert that is not `info` and has a `namespace` label, the `info` alerts of that namespace active when it started (InfoInhibitor releases them once it fires), at most 50, oldest first, each with its `state` and `silenced`; the window itself as `nearby_from` and `nearby_to`; `started_here`, how many alerts of the cluster started in the window, in any state, the alert itself among them when it did; `other_clusters`, the same count for every other cluster as a list `[{"cluster": "...", "count": 0}]`, most first; the earlier firings of the same cluster and alertname with the same app (else node, else fingerprint) over the retention, with how many of them are known to have ended (`resolved`: all resolved ones but those whose source left the config), the median duration of these (without the ones closed over 15 minutes after they were last seen: their source was silent, and when they ended is not known), the last 5 and `started_to`, the alert's start less a microsecond (as the feed's `started_to` it means "before the alert"); `daily_at` when it also started within 30 minutes of the same time of day on at least 3 of the 7 UTC days before its own; and the links.

`resources` is read from the TSDB and stored with the alert; once what is stored is complete, nothing is asked of the TSDB (see [Pod resources](metrics-and-rules.md#pod-resources)). Its `status` is:

- `ok`: at least one container has data, in the TSDB or stored. `failed` lists the metrics whose query failed (`memory`, `cpu`, `throttling`), left out when none did.
- `no_data`: every query was answered, none with data, and nothing is stored.
- `error`: every query failed, or one timed out before any was answered, or some failed and the others have no data, and nothing is stored; `reason` says why.
- `pending`: the snapshot, which names the pods, is still being taken; ask again.
- `no_target`: no pods, or their namespace is in `exclude_namespaces`.
- `not_configured`: the cluster has no `metrics`.

With `ok`, `lines` are the containers with data, of the pod the labels name alone, else of the pods of the snapshot, at most 5, as `{"pod": "...", "container": "..."}`; `total` is how many containers there were before the cut to 5, with data or without. `limits` has for each line its `memory` in bytes and `cpu` in cores, each left out when the snapshot knows no such limit. `firing` is the `start` and, once resolved, the `end` of the alert. `source` is `live` for an answer of the TSDB, else `stored`: then `until` (RFC 3339) is up to when the data is complete, and `reason` says why the TSDB was of no use, left out when it was not asked. Each of `windows` has `start` and `end` in Unix seconds, `step` in seconds, and `memory` (bytes), `cpu` (cores) and `throttling` (0 to 1): for each line a list of values at `start`, `start + step` and so on to `end`, `null` where there is none.

Alerts about one target within the resnapshot interval share one snapshot, and its `target` describes the alert that took it. In particular `target.focus` (that alert's pod) and `target.why` (the labels it used) belong to that alert, not necessarily to the one being viewed: a client takes its own focus from the viewed alert's labels. `target.container`, `target.workload_kind` and `target.route_rule` come from the same plan.

## Links from chat

Alertmanager notifications can link into alertdesk. In the receiver's notification template, replace `<source>` with the source name from the alertdesk config. One link per alert, inside `range .Alerts`:

    {{ range .Alerts }}https://alertdesk.example.com/f/<source>/{{ .Fingerprint }}?at={{ .StartsAt.Unix }}
    {{ end }}

One link for the whole group:

    https://alertdesk.example.com/f/<source>?{{ range .GroupLabels.SortedPairs }}label.{{ .Name }}={{ .Value | urlquery }}&{{ end }}

A route without `group_by` sends empty `GroupLabels`, so its link carries no labels and opens the feed of that source. Up to 64 labels are accepted. A link with neither labels nor a fingerprint needs a source alertdesk knows; otherwise it answers 400.

The web UI serves `/f/...` and asks `GET /api/v1/resolve` (`source`, `fingerprint`, `at` in Unix seconds, `label.<name>=<value>`) what to open. A source alertdesk does not know searches every source. The answer's `kind` is:

- `alert` with `id`, `source` and `more` (other firings of the same fingerprint): the alert card. An alert link opens the firing that started in the `at` second, else the one active at `at`; without `at`, the firing one, else the newest. A group link opens the card when exactly one firing alert (inhibited ones aside) has those labels.
- `feed` with `source`: a group link that matches none or several firing alerts, or that has no labels, opens the feed with those labels. `source` is the source to show, `""` for every source when the link's source is unknown.
- `not_yet`: alertdesk has not received the alert yet.
- `expired`: nothing found and `at` is older than `retention`.

A link with no fingerprint, no labels and no known source, a fingerprint that is not 16 lowercase hex digits, a bad `at` or more than 64 labels answer 400.
