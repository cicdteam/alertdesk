# Database

alertdesk keeps all state in Postgres, given as `database_url`. Pool settings ride on the URL, for example `postgres://alertdesk@db.example.com:5432/alertdesk?sslmode=verify-full&pool_max_conns=10`. Use `sslmode=verify-full` (add `sslrootcert=<file>` for a private CA); with any mode that does not verify the server's certificate alertdesk logs a warning at startup. The database and its backups hold container log excerpts from the snapshots: protect them like the logs themselves. Each replica opens up to `pool_max_conns + snapshot.workers + 1` connections: the main pool, one connection per snapshot worker for its target lock, and one for leader election. Size the server's `max_connections` for every replica. A write transaction holds up to 100 advisory locks, one per alert, in the lock table the whole server shares, which has room for about `max_locks_per_transaction * max_connections` locks: keep that well above `100 * pool_max_conns * replicas`. Set `pool_max_conns` explicitly, since pgx defaults it to the larger of 4 and the node's CPU count, not the container's CPU limit.

Connect directly or through PgBouncer in session mode. alertdesk applies `idle_in_transaction_session_timeout`, `tcp_user_timeout` and `tcp_keepalives_*` with `SET` after connecting, unless the URL sets them; behind PgBouncer those TCP settings cover only the PgBouncer to Postgres hop, so a dead alertdesk client is detected by PgBouncer's own `tcp_keepalive` settings (`tcp_keepidle`, `tcp_keepintvl`, `tcp_keepcnt`, `tcp_user_timeout`).

## What is kept, and for how long

alertdesk cleans its database up by itself: the leader does it 30 seconds after it takes the lead, then every hour. No CronJob is needed.

- Deleted: alerts that resolved longer than `retention` ago, with their graph points; snapshots older than that, container logs included, once no alert uses them; expired sessions and login failures.
- Never deleted: a firing alert and its snapshot, however old.

`retention` in the configuration is one period for all of it: `720h` (30 days) by default, `24h` at least. Every run logs a line `cleanup finished` with what it deleted, and a step that fails logs `cleanup step failed`; for the metrics and alerts see [Monitoring](monitoring.md).

A typical alert takes about 28 kB on disk with its snapshot and graph, one with long logs up to four times that. An estimate from a test database:

| New alerts per day | 30 days | 90 days | 180 days |
|---|---|---|---|
| 20 | 17 MB | 50 MB | 100 MB |
| 1,000 | 0.8 GB | 2.5 GB | 5 GB |
| 10,000 | 8.4 GB | 25 GB | 50 GB |

Before you lower `retention`, take a backup (`pg_dump`): the first cleanup after the restart deletes what is older than the new period, for good. To see how many alerts that is, for 14 days:

    SELECT count(*), min(ends_at), max(ends_at) FROM alerts
    WHERE status = 'resolved' AND ends_at < now() - interval '14 days';

The files of the database do not shrink after a deletion, since Postgres keeps the space for new rows; in regular use that is fine. To give the space back once, for example after lowering `retention`, wait until the cleanup is through, scale alertdesk to 0 and run

    VACUUM FULL alerts, alert_metrics, snapshots;

It locks these tables while it runs and needs free disk space for a copy of each.

## The Postgres of the chart

`postgres.enabled: true` installs Postgres 18 next to alertdesk with the [CloudPirates chart](https://github.com/CloudPirates-io/helm-charts/tree/main/charts/postgres), whose values go under `postgres:`; the chart then sets `database_url` itself. It is one pod with one volume (`postgres.persistence.size`, 8 GiB, and `storageClass`), without a replica, backups or TLS: while it is down so is alertdesk, and without the volume the history and the snapshots are gone (what still fires is read again from the Alertmanagers). When that is not enough, use a managed Postgres or an operator such as [CloudNativePG](https://cloudnative-pg.io/), and give its address as `database_url`.

- The password is yours to set, in `postgres.auth.password` or in the key `postgres-password` of the Secret `postgres.auth.existingSecret`. It is used once, on an empty volume. Do not change it later in the values or the Secret: Postgres keeps the old one, and alertdesk cannot log in with the new one (`helm upgrade` ignores a new `postgres.auth.password`, a GitOps tool applies it).
- Choose `postgres.persistence.size` before the install: Kubernetes refuses a later change of it, and `helm upgrade` fails.
- On the first install alertdesk waits for Postgres up to 2 minutes, then restarts and waits again.
- `helm uninstall` leaves the volume (`data-<release>-postgres-0`). A new install under the same name finds the data again and needs the same password. Delete the PersistentVolumeClaim to start over.
- Do not change `postgres.image.tag` to another major version: Postgres does not start on the data of the old one. Dump and restore instead.
