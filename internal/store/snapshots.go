// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrConflict is returned when the requested change clashes with current state.
var ErrConflict = errors.New("conflict")

// ErrLeaseLost is returned by CompleteSnapshotJob and RetrySnapshotJob when the
// job's lease expired and another worker reclaimed or finished it.
var ErrLeaseLost = errors.New("snapshot job lease lost")

// SnapshotJob is a claimed unit of snapshot work.
type SnapshotJob struct {
	ID, AlertID int64
	Cluster     string
	Attempts    int
	Reclaims    int // claims after an expired lease: its worker died
	Deadline    time.Time
	Expired     bool   // Deadline had passed when claimed (DB clock)
	LastError   string // error of the previous attempt, empty on the first
}

// SnapshotRecord is a stored snapshot.
type SnapshotRecord struct {
	ID        int64 // set to reuse an existing snapshot (dedup)
	Cluster   string
	TargetKey string
	Status    SnapshotStatus // ok | partial | failed | no_target | skipped
	App       string
	TakenAt   time.Time // zero means the database now
	Data      json.RawMessage
	Summary   []byte // the document's hint (snapshot.Summary), stored with a new snapshot
	Node      string // the alert's node, stored on the alert when it has none
}

// ClaimOptions bound a claim.
type ClaimOptions struct {
	ClusterLimit int // in-flight jobs per cluster, all replicas
	Lease        time.Duration
}

// SnapshotView is the snapshot state of one alert.
type SnapshotView struct {
	Status        SnapshotStatus
	QueuePosition int             // unclaimed jobs ahead of this one, while pending
	Snapshot      *SnapshotRecord // nil while none
}

// ClusterStatus is the shared circuit-breaker state of one cluster.
type ClusterStatus struct {
	Cluster     string
	Failures    int
	OpenUntil   *time.Time
	LastOKAt    *time.Time
	LastErrorAt *time.Time
	LastError   string
}

// maxErrorText bounds stored error text.
const maxErrorText = 512

// truncate cuts error text to maxErrorText bytes and drops what Postgres
// rejects in TEXT (invalid UTF-8 and NUL), whatever the length.
func truncate(s string) string {
	if len(s) > maxErrorText {
		s = s[:maxErrorText]
	}
	return strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
}

// enqueue adds the snapshot jobs of the active, pending alerts among alertIDs,
// each with its priority; a no-op for the others.
func enqueue(ctx context.Context, tx pgx.Tx, alertIDs []int64, priorities []int) error {
	_, err := tx.Exec(ctx, `INSERT INTO snapshot_jobs (alert_id, cluster, priority)
		SELECT a.id, a.cluster, u.priority FROM unnest($1::bigint[], $2::int[]) u(id, priority) JOIN alerts a ON a.id=u.id
		WHERE a.snapshot_status='pending' AND a.state='active'
		ON CONFLICT (alert_id) DO NOTHING`, alertIDs, priorities)
	if err != nil {
		return fmt.Errorf("enqueueing snapshot: %w", err)
	}
	return nil
}

// ClaimSnapshotJob leases the most urgent runnable job, or reports false.
// Claims are serialized by one advisory lock so ClusterLimit is exact across
// replicas. ponytail: one global claim lock, per-cluster locks if claim latency ever matters.
func (s *Store) ClaimSnapshotJob(ctx context.Context, o ClaimOptions) (SnapshotJob, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SnapshotJob{}, false, fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(current_schema() || '/snapshot-claim', 0))`); err != nil {
		return SnapshotJob{}, false, fmt.Errorf("locking claim: %w", err)
	}
	var j SnapshotJob
	// clock_timestamp(), not now(): the transaction may have waited for the lock.
	// SET reads the old row. A lease still set there ran out (completing
	// deletes the job, retrying and moving it clear the lease): its worker
	// died, so this claim is a reclaim.
	err = tx.QueryRow(ctx, `WITH busy AS (
			SELECT cluster FROM snapshot_jobs WHERE locked_until >= clock_timestamp()
			GROUP BY cluster HAVING count(*) >= $1)
		UPDATE snapshot_jobs SET locked_until = clock_timestamp() + make_interval(secs => $2), attempts = attempts + 1,
			reclaims = reclaims + (locked_until IS NOT NULL)::int
		WHERE id = (
			SELECT j.id FROM snapshot_jobs j
			WHERE j.not_before <= clock_timestamp()
			  AND (j.locked_until IS NULL OR j.locked_until < clock_timestamp())
			  AND NOT EXISTS (SELECT 1 FROM cluster_status c WHERE c.cluster = j.cluster AND c.open_until > clock_timestamp())
			  AND j.cluster NOT IN (SELECT cluster FROM busy)
			ORDER BY j.priority, j.id LIMIT 1)
		RETURNING id, alert_id, cluster, attempts, reclaims, deadline, deadline < clock_timestamp(), last_error`,
		o.ClusterLimit, o.Lease.Seconds()).Scan(&j.ID, &j.AlertID, &j.Cluster, &j.Attempts, &j.Reclaims, &j.Deadline, &j.Expired, &j.LastError)
	if errors.Is(err, pgx.ErrNoRows) {
		return SnapshotJob{}, false, nil
	}
	if err != nil {
		return SnapshotJob{}, false, fmt.Errorf("claiming snapshot job: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return SnapshotJob{}, false, fmt.Errorf("committing claim: %w", err)
	}
	j.Deadline = j.Deadline.UTC()
	return j, true, nil
}

// CompleteSnapshotJob stores rec (or reuses rec.ID, keeping its summary),
// links it to the alert and deletes the job. A failed or no_target rec does
// not take the place of an ok or partial snapshot the alert has: that one
// stays, with its status, and rec is dropped. It returns the id of the snapshot
// the alert has now, or ErrNotFound when the snapshot to reuse is gone (the job
// stays for a retry).
func (s *Store) CompleteSnapshotJob(ctx context.Context, job SnapshotJob, rec SnapshotRecord) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Lock the alert before the job, the order of upserts (refresh, then
	// enqueue) and RequeueSnapshot; the other order deadlocks with them.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM alerts WHERE id=$1 FOR NO KEY UPDATE`, job.AlertID); err != nil {
		return 0, fmt.Errorf("locking alert: %w", err)
	}
	// The attempts fence goes first among the writes: a stale holder must change nothing.
	tag, err := tx.Exec(ctx, `DELETE FROM snapshot_jobs WHERE id=$1 AND attempts=$2`, job.ID, job.Attempts)
	if err != nil {
		return 0, fmt.Errorf("deleting job: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return 0, ErrLeaseLost
	}
	if rec.Status == SnapshotFailed || rec.Status == SnapshotNoTarget {
		kept, err := keepSnapshot(ctx, tx, job.AlertID)
		if err != nil {
			return 0, err
		}
		if kept != 0 {
			if err := tx.Commit(ctx); err != nil {
				return 0, fmt.Errorf("committing: %w", err)
			}
			return kept, nil
		}
	}
	id, err := storeSnapshot(ctx, tx, rec)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE alerts SET snapshot_id=$2, snapshot_status=$3,
		app = CASE WHEN $4 <> '' THEN $4 ELSE app END,
		node = CASE WHEN node = '' THEN $5 ELSE node END WHERE id=$1`,
		job.AlertID, id, rec.Status, rec.App, rec.Node); err != nil {
		return 0, fmt.Errorf("linking snapshot: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("committing: %w", err)
	}
	return id, nil
}

// keepSnapshot gives the alert the status of the ok or partial snapshot it has
// and returns its id, or 0 when it has none.
func keepSnapshot(ctx context.Context, tx pgx.Tx, alertID int64) (id int64, err error) {
	err = tx.QueryRow(ctx, `UPDATE alerts a SET snapshot_status=s.status FROM snapshots s
		WHERE a.id=$1 AND s.id=a.snapshot_id AND s.status IN ('ok','partial') RETURNING s.id`, alertID).Scan(&id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("keeping the snapshot before: %w", err)
	}
	return id, nil
}

// storeSnapshot inserts rec, or locks the snapshot it reuses, and returns the id.
func storeSnapshot(ctx context.Context, tx pgx.Tx, rec SnapshotRecord) (id int64, err error) {
	if rec.ID != 0 {
		// The orphan sweep re-checks a snapshot under its row lock, so a
		// locked one keeps the link; one it already took is gone.
		err := tx.QueryRow(ctx, `SELECT id FROM snapshots WHERE id=$1 FOR KEY SHARE`, rec.ID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, fmt.Errorf("snapshot %d to share: %w", rec.ID, ErrNotFound)
		}
		if err != nil {
			return 0, fmt.Errorf("locking snapshot to share: %w", err)
		}
		return id, nil
	}
	err = tx.QueryRow(ctx, `INSERT INTO snapshots (cluster, target_key, status, app, taken_at, data, summary)
		VALUES ($1,$2,$3,$4,COALESCE($5, clock_timestamp()),$6,$7) RETURNING id`,
		rec.Cluster, rec.TargetKey, rec.Status, rec.App, nullTime(rec.TakenAt), rec.Data, rawOrNil(rec.Summary)).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("inserting snapshot: %w", err)
	}
	return id, nil
}

// RetrySnapshotJob releases the job's lease and delays it by after.
func (s *Store) RetrySnapshotJob(ctx context.Context, job SnapshotJob, after time.Duration, errText string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE snapshot_jobs SET not_before = clock_timestamp() + make_interval(secs => $2),
		locked_until = NULL, last_error = $3 WHERE id = $1 AND attempts = $4`,
		job.ID, after.Seconds(), truncate(errText), job.Attempts)
	if err != nil {
		return fmt.Errorf("retrying snapshot job: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

const snapshotColumns = `id, cluster, target_key, status, app, taken_at, data`

func scanSnapshot(row pgx.Row) (SnapshotRecord, error) {
	var r SnapshotRecord
	var data []byte
	if err := row.Scan(&r.ID, &r.Cluster, &r.TargetKey, &r.Status, &r.App, &r.TakenAt, &data); err != nil {
		return SnapshotRecord{}, err
	}
	r.TakenAt, r.Data = r.TakenAt.UTC(), data
	return r, nil
}

// RecentSnapshot returns the newest ok, partial or no_target snapshot of the
// target taken within the given duration. A failed one is never shared.
func (s *Store) RecentSnapshot(ctx context.Context, cluster, key string, within time.Duration) (SnapshotRecord, bool, error) {
	r, err := scanSnapshot(s.pool.QueryRow(ctx, `SELECT `+snapshotColumns+` FROM snapshots
		WHERE cluster=$1 AND target_key=$2 AND status IN ('ok','partial','no_target')
		  AND taken_at > clock_timestamp() - make_interval(secs => $3)
		ORDER BY taken_at DESC, id DESC LIMIT 1`, cluster, key, within.Seconds()))
	if errors.Is(err, pgx.ErrNoRows) {
		return SnapshotRecord{}, false, nil
	}
	if err != nil {
		return SnapshotRecord{}, false, fmt.Errorf("reading recent snapshot: %w", err)
	}
	return r, true, nil
}

// RecordClusterResult feeds the shared breaker: an empty failure is a success,
// otherwise the failure count grows and the breaker opens for cooldown once it
// reaches threshold.
func (s *Store) RecordClusterResult(ctx context.Context, cluster, failure string, threshold int, cooldown time.Duration) error {
	var err error
	if failure == "" {
		_, err = s.pool.Exec(ctx, `INSERT INTO cluster_status (cluster, last_ok_at) VALUES ($1, clock_timestamp())
			ON CONFLICT (cluster) DO UPDATE SET failures=0, open_until=NULL, last_ok_at=clock_timestamp()`, cluster)
	} else {
		_, err = s.pool.Exec(ctx, `INSERT INTO cluster_status (cluster, failures, last_error_at, last_error, open_until)
			VALUES ($1, 1, clock_timestamp(), $2, CASE WHEN 1 >= $3 THEN clock_timestamp() + make_interval(secs => $4) END)
			ON CONFLICT (cluster) DO UPDATE SET failures = cluster_status.failures + 1,
				last_error_at = clock_timestamp(), last_error = $2,
				open_until = CASE WHEN cluster_status.failures + 1 >= $3
					THEN clock_timestamp() + make_interval(secs => $4) ELSE cluster_status.open_until END`,
			cluster, truncate(failure), threshold, cooldown.Seconds())
	}
	if err != nil {
		return fmt.Errorf("recording cluster result: %w", err)
	}
	return nil
}

// ClusterStatuses returns the breaker state of every cluster seen so far.
func (s *Store) ClusterStatuses(ctx context.Context) ([]ClusterStatus, error) {
	rows, err := s.pool.Query(ctx, `SELECT cluster, failures, open_until, last_ok_at, last_error_at, last_error
		FROM cluster_status ORDER BY cluster`)
	if err != nil {
		return nil, fmt.Errorf("querying cluster status: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ClusterStatus, error) {
		var c ClusterStatus
		err := r.Scan(&c.Cluster, &c.Failures, &c.OpenUntil, &c.LastOKAt, &c.LastErrorAt, &c.LastError)
		for _, p := range []**time.Time{&c.OpenUntil, &c.LastOKAt, &c.LastErrorAt} {
			if *p != nil {
				*p = new((*p).UTC())
			}
		}
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("reading cluster status: %w", err)
	}
	return out, nil
}

// SnapshotOf returns the snapshot state of an alert. Asking for a pending
// alert promotes its job to the front of the queue.
func (s *Store) SnapshotOf(ctx context.Context, alertID int64) (SnapshotView, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SnapshotView{}, fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var v SnapshotView
	var snapshotID *int64
	err = tx.QueryRow(ctx, `SELECT snapshot_status, snapshot_id FROM alerts WHERE id=$1`, alertID).Scan(&v.Status, &snapshotID)
	if errors.Is(err, pgx.ErrNoRows) {
		return SnapshotView{}, ErrNotFound
	}
	if err != nil {
		return SnapshotView{}, fmt.Errorf("reading alert %d: %w", alertID, err)
	}
	if v.Status == SnapshotPending {
		// Count before promoting: the position is where the job stood in the queue.
		err = tx.QueryRow(ctx, `WITH me AS (SELECT id, priority FROM snapshot_jobs WHERE alert_id=$1 FOR UPDATE)
			SELECT count(*) FROM snapshot_jobs k, me
			WHERE (k.priority, k.id) < (me.priority, me.id)
			  AND (k.locked_until IS NULL OR k.locked_until < clock_timestamp())`, alertID).Scan(&v.QueuePosition)
		if err != nil {
			return SnapshotView{}, fmt.Errorf("counting queue position: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE snapshot_jobs SET priority=-1 WHERE alert_id=$1 AND priority > -1`, alertID); err != nil {
			return SnapshotView{}, fmt.Errorf("promoting job: %w", err)
		}
	}
	if snapshotID != nil {
		r, err := scanSnapshot(tx.QueryRow(ctx, `SELECT `+snapshotColumns+` FROM snapshots WHERE id=$1`, *snapshotID))
		if err != nil {
			return SnapshotView{}, fmt.Errorf("reading snapshot %d: %w", *snapshotID, err)
		}
		v.Snapshot = &r
	}
	if err := tx.Commit(ctx); err != nil {
		return SnapshotView{}, fmt.Errorf("committing: %w", err)
	}
	return v, nil
}

// RequeueSnapshot queues a fresh high-priority job for the alert. It returns
// ErrConflict while a job exists and ErrNotFound for a missing alert.
func (s *Store) RequeueSnapshot(ctx context.Context, alertID int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var cluster string
	err = tx.QueryRow(ctx, `SELECT cluster FROM alerts WHERE id=$1 FOR UPDATE`, alertID).Scan(&cluster)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("reading alert %d: %w", alertID, err)
	}
	tag, err := tx.Exec(ctx, `INSERT INTO snapshot_jobs (alert_id, cluster, priority) VALUES ($1,$2,-1)
		ON CONFLICT (alert_id) DO NOTHING`, alertID, cluster)
	if err != nil {
		return fmt.Errorf("inserting job: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	if _, err := tx.Exec(ctx, `UPDATE alerts SET snapshot_status='pending' WHERE id=$1`, alertID); err != nil {
		return fmt.Errorf("resetting status: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing: %w", err)
	}
	return nil
}

// SnapshotQueueLength counts jobs waiting for a worker (not currently leased).
func (s *Store) SnapshotQueueLength(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM snapshot_jobs
		WHERE locked_until IS NULL OR locked_until < clock_timestamp()`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("counting snapshot queue: %w", err)
	}
	return n, nil
}

// DeleteOrphanSnapshots removes snapshots taken before cutoff that no alert
// references. It returns how many it removed, also next to an error.
func (s *Store) DeleteOrphanSnapshots(ctx context.Context, cutoff time.Time) (int64, error) {
	var total int64
	for {
		locked, n, err := s.deleteOrphanBatch(ctx, cutoff)
		total += n
		if err != nil {
			return total, fmt.Errorf("deleting orphan snapshots: %w", err)
		}
		if locked < deleteBatch {
			return total, nil
		}
	}
}

// deleteOrphanBatch locks up to deleteBatch orphans, then deletes those still
// unreferenced. The second statement reads a fresh snapshot: a
// CompleteSnapshotJob that shared one after the first read either committed
// its link before the lock (seen here) or waits for this transaction and
// finds the snapshot gone. One statement would delete on its first read and
// null the new link.
func (s *Store) deleteOrphanBatch(ctx context.Context, cutoff time.Time) (locked int, deleted int64, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const orphan = `NOT EXISTS (SELECT 1 FROM alerts a WHERE a.snapshot_id = x.id)`
	rows, err := tx.Query(ctx, `SELECT id FROM snapshots x WHERE taken_at < $1 AND `+orphan+`
		ORDER BY id LIMIT $2 FOR UPDATE`, cutoff, deleteBatch)
	if err != nil {
		return 0, 0, fmt.Errorf("locking: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, 0, fmt.Errorf("reading: %w", err)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM snapshots x WHERE id = ANY($1) AND `+orphan, ids)
	if err != nil {
		return 0, 0, fmt.Errorf("deleting: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("committing: %w", err)
	}
	return len(ids), tag.RowsAffected(), nil
}

// MoveSnapshotJob re-files a claimed job under another cluster and releases its
// lease, so that the next claim applies that cluster's breaker and in-flight
// limit. It returns ErrLeaseLost for a stale holder.
func (s *Store) MoveSnapshotJob(ctx context.Context, job SnapshotJob, cluster string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE snapshot_jobs SET cluster=$2, not_before=clock_timestamp(), locked_until=NULL
		WHERE id=$1 AND attempts=$3`, job.ID, cluster, job.Attempts)
	if err != nil {
		return fmt.Errorf("moving snapshot job: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// LockTarget takes a session advisory lock on one snapshot target so that
// concurrent workers, on any replica, do not collect it twice. It reports
// false when another holder has it. The lock lives on a pooled connection, so
// it dies with the replica; call unlock exactly once when ok. Locks use their
// own pool (see WithLockConns), so holders never starve the main one.
func (s *Store) LockTarget(ctx context.Context, cluster, key string) (unlock func(), ok bool, err error) {
	conn, err := s.locks.Acquire(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("acquiring connection: %w", err)
	}
	const lockID = `hashtextextended(current_schema() || '/snapshot-target/' || $1::text || '/' || $2::text, 0)`
	err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+lockID+`)`, cluster, key).Scan(&ok)
	if err != nil || !ok {
		conn.Release()
		if err != nil {
			return nil, false, fmt.Errorf("locking target: %w", err)
		}
		return nil, false, nil
	}
	return func() {
		// Not the caller's ctx: the lock must go even while shutting down.
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var released bool
		if err := conn.QueryRow(uctx, `SELECT pg_advisory_unlock(`+lockID+`)`, cluster, key).Scan(&released); err != nil || !released {
			// Closing the session drops the lock; the pool discards the connection.
			_ = conn.Conn().Close(uctx)
		}
		conn.Release()
	}, true, nil
}
