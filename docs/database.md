# Database

alertdesk keeps all state in Postgres, version 14 or newer, given as `database_url`. Pool settings ride on the URL, for example `postgres://alertdesk@db.example.com:5432/alertdesk?sslmode=verify-full&pool_max_conns=10`. Use `sslmode=verify-full` (add `sslrootcert=<file>` for a private CA); with any mode that does not verify the server's certificate alertdesk logs a warning at startup. The database and its backups hold container log excerpts from the snapshots: protect them like the logs themselves. Each replica opens up to `pool_max_conns + snapshot.workers + 1` connections: the main pool, one connection per snapshot worker for its target lock, and one for leader election. Size the server's `max_connections` for every replica. A write transaction holds up to 100 advisory locks, one per alert, in the lock table the whole server shares, which has room for about `max_locks_per_transaction * max_connections` locks: keep that well above `100 * pool_max_conns * replicas`. Set `pool_max_conns` explicitly, since pgx defaults it to the larger of 4 and the node's CPU count, not the container's CPU limit.

Connect directly or through PgBouncer in session mode. alertdesk applies `idle_in_transaction_session_timeout`, `tcp_user_timeout` and `tcp_keepalives_*` with `SET` after connecting, unless the URL sets them; behind PgBouncer those TCP settings cover only the PgBouncer to Postgres hop, so a dead alertdesk client is detected by PgBouncer's own `tcp_keepalive` settings (`tcp_keepidle`, `tcp_keepintvl`, `tcp_keepcnt`, `tcp_user_timeout`).

alertdesk connects to a primary only, so with several hosts in the URL it finds the current one, and after a failover it moves to the new primary by itself; until there is one `/readyz` answers 503. A database host that vanishes without closing its connections is given up after 30 seconds (behind PgBouncer set its `tcp_user_timeout`, for example to 30000, since alertdesk then sees only PgBouncer). On a primary that takes no writes, such as a managed one with a nearly full disk, signed-in users still see what is stored, but no alert is added and nobody can log in.

## What is kept, and for how long

alertdesk cleans its database up by itself: the leader does it 30 seconds after it takes the lead, then every hour. No CronJob is needed.

- Deleted: alerts that resolved longer than `retention` ago, with their graph points and pod resources; snapshots older than that, container logs included, once no alert uses them; expired sessions and login failures.
- Never deleted: a firing alert and its snapshot, however old.

`retention` in the configuration is one period for alerts, snapshots, graphs and pod resources: `720h` (30 days) by default, `24h` at least, given in hours (`336h` is 14 days; `14d` is an error, and alertdesk does not start with it). Sessions and login failures go when they expire. Every run logs a line `cleanup finished` with what it deleted, and a step that fails logs `cleanup step failed`; for the metrics and alerts see [Monitoring](monitoring.md).

A typical alert takes about 28 kB on disk with its snapshot and graph, one with long logs up to four times that. The [pod resources](metrics-and-rules.md#pod-resources), stored when its card is opened, add some more: usually 1 to 4 kB, up to about 20 kB for 5 containers over 6 h. An estimate from a test database, without them:

| New alerts per day | 30 days | 90 days | 180 days |
|---|---|---|---|
| 20 | 17 MB | 50 MB | 100 MB |
| 1,000 | 0.8 GB | 2.5 GB | 5 GB |
| 10,000 | 8.4 GB | 25 GB | 50 GB |

At 30 days the 8 GiB volume of the chart suits up to about 7,000 typical alerts a day, or 1,800 with long logs. Its size cannot be changed later.

### Lower `retention`

The first cleanup after the restart deletes what is older than the new period, for good. Take a backup (`pg_dump`) first. To restore it later, set the old `retention` before, or the next cleanup deletes the same alerts again. To see how many alerts would go, here for `336h` (14 days):

    SELECT count(*), min(ends_at), max(ends_at) FROM alerts
    WHERE status = 'resolved' AND ends_at < now() - interval '336 hours';

With the Postgres of the chart, for the release and namespace `alertdesk`, the backup and a SQL prompt are:

    kubectl -n alertdesk exec alertdesk-postgres-0 -- pg_dump -U alertdesk -Fc alertdesk > alertdesk.dump
    kubectl -n alertdesk exec -it alertdesk-postgres-0 -- psql -U alertdesk alertdesk

### Restore a backup

1. Scale alertdesk to 0 before the new, empty database exists. With the chart set `replicaCount: 0` in the values: a `helm upgrade`, as for a new `postgres.image.tag`, undoes a `kubectl scale`.
2. Restore. With the Postgres of the chart:

       kubectl -n alertdesk exec -i alertdesk-postgres-0 -- pg_restore -U alertdesk -d alertdesk --clean --if-exists < alertdesk.dump

3. Scale alertdesk back up.

A running alertdesk creates its tables in an empty database within seconds and fills them from the Alertmanagers; `pg_restore` then fails on them with `duplicate key value` and goes on, and the history is missing. The dump stays good: scale alertdesk to 0 and restore again; `--clean` drops what is there.

### Give disk space back

The files of the database do not shrink after a deletion, since Postgres keeps the space for new rows; in regular use that is fine. To give the space back once, for example after lowering `retention`:

1. Check the free disk space. `VACUUM FULL` writes a new copy of each table, one after another, and the WAL grows meanwhile: have free at least the size of the largest of the four tables plus 1 GB. **With less, do not run it**: if the disk fills up, Postgres can stop and not start again until the volume is larger. Dump the database and [restore](#restore-a-backup) it into a new volume instead.

       SELECT relname, pg_size_pretty(pg_total_relation_size(oid)) FROM pg_class
       WHERE relkind = 'r' AND relname IN ('alerts', 'alert_metrics', 'alert_resources', 'snapshots');

2. Wait for a line `cleanup finished` with `"ok":true`, then scale alertdesk to 0.
3. Run `VACUUM FULL alerts, alert_metrics, alert_resources, snapshots;`. It locks each table while it rewrites it.
4. Scale alertdesk back up.

## The Postgres of the chart

`postgres.enabled: true` installs Postgres 18 next to alertdesk with the [CloudPirates chart](https://github.com/CloudPirates-io/helm-charts/tree/main/charts/postgres), whose values go under `postgres:`; the chart then sets `database_url` itself. It is one pod with one volume (`postgres.persistence.size`, 8 GiB, and `storageClass`), without a replica, backups or TLS: while it is down so is alertdesk, and without the volume the history and the snapshots are gone (alertdesk creates the tables again within seconds, and reads what still fires from the Alertmanagers). When that is not enough, use a managed Postgres or an operator such as [CloudNativePG](https://cloudnative-pg.io/), and give its address as `database_url`.

- The password is yours to set, in `postgres.auth.password` or in the key `postgres-password` of the Secret `postgres.auth.existingSecret`. It is used once, on an empty volume. Do not change it later in the values or the Secret: Postgres keeps the old one, and alertdesk cannot log in with the new one (`helm upgrade` ignores a new `postgres.auth.password`, a GitOps tool applies it).
- A NetworkPolicy lets only the alertdesk pods of the release connect to it. It has an effect only when the network plugin (CNI) of the cluster enforces NetworkPolicies; without one, every pod of the cluster reaches the port. Whatever else connects, such as your own backup job in another pod, the metrics exporter or the replicas of that chart, needs a NetworkPolicy of its own that allows it. `kubectl exec`, as in the commands above, is not affected.
- Choose `postgres.persistence.size` before the install: Kubernetes refuses a later change of it, and `helm upgrade` fails.
- On the first install alertdesk waits for Postgres up to 2 minutes, then restarts and waits again.
- `helm uninstall` leaves the volume (`data-<release>-postgres-0`). A new install under the same name finds the data again and needs the same password. Delete the PersistentVolumeClaim to start over.
- Do not change `postgres.image.tag` to another major version: Postgres does not start on the data of the old one. Dump and [restore](#restore-a-backup) instead.
