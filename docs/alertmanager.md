# Connecting Alertmanager

Alertmanager needs no change: alertdesk reads it. A source with `webhook_auth: "off"` is polled only:

    poll_interval: 30s
    rules_interval: 30s
    sources:
      - name: prod-1
        cluster: prod-1
        alertmanager_urls: [http://alertmanager.monitoring.svc:9093]
        webhook_auth: "off"
    clusters:
      - name: prod-1
        rules: {urls: [http://vmalert.monitoring.svc:8880]}

The leader reads `/api/v2/alerts` of every `alertmanager_urls` entry each `poll_interval`, and the alerting rules of every cluster's `rules.urls` each `rules_interval` (see [Metrics and rules](metrics-and-rules.md)). Both are 1 min by default; 30 s suits a source that is polled only (`rules_interval` may not go below 15 s). `webhook_auth: "off"` means the source has no webhook: its webhook URL answers 404, as for a source alertdesk does not know, `webhook_token` must be empty, and alertdesk logs `webhook is off: the source is polled only` at startup. Quote the value: Helm, like any YAML 1.1 reader, takes a bare `off` for `false`.

Polling only costs this:

- A new alert appears up to `poll_interval` late.
- Alertmanager does not list resolved alerts, so alertdesk sees an alert end by its absence. After every poll in which every `alertmanager_urls` entry answered without an error, the rule check closes at once a firing alert the poll did not list if its cluster has a rule named like its `alertname`, the alert is not among the active (pending or firing) alerts of those rules, and the latest read of every `rules.urls` entry of the cluster succeeded and began after the alert was last seen. So it closes about one rules poll after it left Alertmanager.

  With active alerts the check compares labels: an active alert whose labels are all on the absent one may be that alert (external labels, added on the way to Alertmanager, do not matter). It trusts the comparison only if each of those rules that has active alerts fires at least one, and the poll listed, for this source and cluster, every alert that they fire. When one is missing, Alertmanager may have just restarted, or labels are changed or dropped on the way (`alert_relabel_configs`, or alertdesk trimmed them, see below), or the source's `receiver` leaves it out.

  Any other alert that left waits for `poll_grace`, below: its cluster has no `rules`, no rule has its name, a rules read failed or is older than the alert's last sighting, it may still be active, an alert that its rules fire is not listed, or one of its rules has only pending alerts, has more than 200 active ones or failed its last evaluation.
- An alert that fires and resolves between two polls is never seen.

`rules.urls` must list every Prometheus and vmalert that sends alerts to the source's Alertmanager. An Alertmanager that has just restarted lists no alerts until they send theirs again, and the rule check takes an idle rule as proof that an absent alert ended: an alert from an evaluator missing from `rules.urls` is closed by such a restart if the rules of the same name in `rules.urls` are idle, or once Alertmanager lists again all that they fire, and opens again at the first poll after its evaluator sends it again. A rule of the alert's name that has not been evaluated since its evaluator started holds the rule check back, and so does one whose last evaluation failed: a restarted Prometheus or vmalert lists every rule idle until the rule's group first runs, and while it cannot query its data.

For instant delivery, add the webhook: a receiver with a webhook to the source's URL, and a route to it placed first, with `continue: true`, so alerts routed to a null receiver further down reach it too:

    route:
      routes:
        - receiver: alertdesk
          continue: true
        # ... your routes, null receivers included
    receivers:
      - name: alertdesk
        webhook_configs:
          - url: https://alertdesk.example.com/api/v1/webhook/alertmanager/prod-1
            send_resolved: true
            http_config:
              authorization:
                credentials_file: /etc/alertmanager/alertdesk-token   # the source's webhook_token

The token reaches Alertmanager as a file. Put it into a Secret next to Alertmanager and mount it there; with prometheus-operator, list that Secret in the Alertmanager's `spec.secrets`, which mounts it at `/etc/alertmanager/secrets/<secret>/<key>`, and point `credentials_file` at it. If the Alertmanager configuration itself lives in a Secret, `credentials: <token>` inline works too.

The last path element is the source `name`. `webhook_token` (at least 24 characters, in place of `webhook_auth: "off"`) authenticates the webhook: put it into the Secret of [Install](install.md) step 2, for example `--from-literal=WEBHOOK_TOKEN_PROD_1="$(openssl rand -hex 24)"`, and set `webhook_token: ${WEBHOOK_TOKEN_PROD_1}`. `webhook_auth: none` accepts the webhook without a token and is meant for a dev stack only. With the webhook an alert and its end arrive at once, and the default `poll_interval` of 1 min is enough.

With the webhook the poll is the insurance: an alert whose webhook was lost still arrives. With or without it, a firing alert that the rule check above does not close is closed once the poll has not listed it for `poll_grace`, but only once every entry has answered without an error for a whole `poll_grace` in a row (a new leader therefore closes nothing by `poll_grace` for its first `poll_grace`; the rule check does not wait for that). One ingress or Service URL per source is the usual setup: each poll reaches any healthy replica. Listing the peers of an HA group one by one works too; the poll takes their union. `poll_grace` (5 min or 2 polls by default, whichever is longer) must exceed the slowest rule-group evaluation interval of whatever sends alerts to that Alertmanager: a restarted Alertmanager lists no alerts until Prometheus or vmalert sends them again at its next evaluation, and a shorter grace closes and reopens them. `receiver` (a regex) narrows the poll to the alerts of matching receivers. With a webhook it must match the receiver that posts to alertdesk (`receiver: alertdesk` above): an alert that only the webhook brings is not in the poll and is closed after `poll_grace` while it still fires. With a single Alertmanager without HA, its outage is an outage of alerts; the dashboard shows the source as NO DATA instead of OK.

The rule check runs after the leader's scheduled polls, after the re-polls any replica makes after a silence change (see [Silences](silences.md)) and after the re-poll of a dashboard tile's refresh button, which any signed-in user may press on any replica; the `poll_grace` close runs after the leader's scheduled polls only. A closed alert's `resolved_by` says how it ended: `am` (Alertmanager reported its end through the webhook), `rules` (the rule check), `poll` (`poll_grace`), `superseded` (a new firing of the same alert began) or `source_removed` (its source left the configuration). An alert closed by `poll`, `superseded` or `source_removed` opens again when the webhook or a poll brings it firing again, one closed by `rules` when the webhook brings it or a poll that began after the close lists it, and one closed by `am` only when a poll that began after the close lists it.

An alert over the size limits is trimmed, not dropped. Its labels keep at most 64 entries and 32 KiB of names and values in all, names up to 128 bytes and values up to 2 KiB; its annotations the same, with values up to 16 KiB. Labels are dropped whole, never cut, since a silence matches them exactly: a label with a name or value over the limit, or that no longer fits in the total, is dropped. An annotation with a name over the limit is dropped; a value over the limit, or over what is left of the total, is cut on a character boundary. Entries are kept in this order: `alertname`, `severity`, `namespace`, `pod`, `container`, `node`, `cluster`, `job`, `instance`, `service` and `app`, then the labels that start with `exported_` or `alertdesk_`, then the rest by name (annotations: `summary`, `description` and `runbook_url` first). Trimmed labels carry `alertdesk_labels_trimmed: "true"`, which the silence presets leave out, since Alertmanager's copy of the alert does not carry it. `alertdesk_alerts_trimmed_total{source, part}` (`part` is `labels` or `annotations`) counts every receipt of a trimmed alert: one that stays over the limits counts again on each poll and each webhook re-send. NUL and invalid UTF-8 become U+FFFD. An alert with an unknown `status`, a fingerprint that is not 16 lowercase hex digits or no `startsAt`, or one past the year 9000, is dropped and counted in `alertdesk_alerts_rejected_total{source, reason}`; an unknown poll `state` is stored as `active` and counted with reason `state`.

At most 10,000 alerts are read from one answer of an Alertmanager. Of a longer one the first 10,000 are stored and the poll counts as failed, so it closes nothing, and the source shows the reason. Alertmanager lists its alerts in the same order each time, so the alerts past the first 10,000 do not appear, however severe, until fewer are left or the webhook brings them. A webhook with more than 10,000 alerts, or over 10 MiB, is refused with 413. The webhooks of one source in work at once may hold 20 MiB in all; one that finds no room within 5 s is answered 503, and Alertmanager sends it again.

Reading and storing one source must fit in `poll_interval`; a poll that runs out of time counts as failed, and what it stored stays. The alerts that already fire are refreshed together, up to 100 in a few statements, changed annotations and silences included. One by one, with several statements each, go only alerts that are new, ended or moved to an earlier start, and those that two peers of an HA group list with different starts. So a large outage may need a few polls until every alert is stored: each new alert costs the next poll next to nothing once it is stored, while those of such peers cost the same on every poll. With a database 1.5 ms away and `poll_interval: 30s` about 3,400 new alerts are stored in one poll, and a poll of 10,000 known ones takes about 1 second.

The leader gives up the lead after 3 of its polls in a row that reached no source at all: another replica may reach what this one does not. A source is reached when at least one of its `alertmanager_urls` listed its alerts and the database took the outcome of the poll. It logs `giving up the lead`, stops its other work (rules, graphs, cleanup) and competes again; a waiting replica takes over within seconds. The price: while no replica can reach any source, as in an outage of the only Alertmanager, the lead moves about every 3 polls, and each new leader starts its rules poll, `poll_grace` and the hourly cleanup over (the first cleanup comes 30 s into a term, so with a `poll_interval` under about 15 s there is none while no source can be reached). One reached source keeps the lead where it is, so a leader that reaches only some of the sources stays, and the others show NO DATA. So does a poll that failed though an Alertmanager answered, as when another entry of the source is down, the answer has too many alerts or storing them ran out of time: another replica would do no better.

The heartbeat is an alert that always fires, `heartbeat_alertname` (`Watchdog` by default; `-` or empty turns the check off). alertdesk does not store it; it counts it for the cluster it belongs to, found like any alert's: the value of the first of the source's `cluster_labels` it carries, mapped through `clusters`, else the source's `cluster`. A heartbeat is expected for every cluster that `clusters` maps to (by default just the source's `cluster`), not for a `cluster` that is only the fallback. So each cluster needs its own Watchdog that carries the source's cluster label, and a source that serves several clusters shows NO HEARTBEAT for a cluster whose Watchdog stopped while its other clusters stay OK. A cluster that several sources map needs a heartbeat through each of them.
