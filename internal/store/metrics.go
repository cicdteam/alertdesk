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
	"github.com/jackc/pgx/v5/pgconn"
)

// MetricsStatus is the state of the metrics capture of one alert.
type MetricsStatus string

// Metrics statuses.
const (
	MetricsPending   MetricsStatus = "pending"
	MetricsOK        MetricsStatus = "ok"
	MetricsNoRule    MetricsStatus = "no_rule"
	MetricsNoSeries  MetricsStatus = "no_series"
	MetricsFailed    MetricsStatus = "failed"
	tailAfterResolve               = 15 * time.Minute
)

// ErrBadData is returned for a value that Postgres will never take, as a NUL in
// JSON, and not for a database that fails.
var ErrBadData = errors.New("data refused by the database")

// AlertMetrics is the stored metrics capture of one alert.
type AlertMetrics struct {
	AlertID  int64
	Status   MetricsStatus
	Rule     json.RawMessage // nil while unknown
	Fire     json.RawMessage // graph captured at fire time
	Tail     json.RawMessage // graph captured at endsAt+15m
	Reason   string
	Attempts int
	TailDone bool
}

// MetricsTask is a due capture.
type MetricsTask struct {
	Alert   Alert
	Metrics AlertMetrics
	Now     time.Time // database now, read in the same query
	// CreatedAt is when the row was enqueued, and RulesRead the number of
	// rules origins of the alert's cluster read OK since then.
	CreatedAt time.Time
	RulesRead int
}

// MetricsUpdate is the change SaveMetrics applies.
type MetricsUpdate struct {
	Status           MetricsStatus
	Rule, Fire, Tail json.RawMessage // nil keeps the stored value
	Reason           string
	TailDone         bool
	RetryAfter       time.Duration // > 0: next_at = now()+RetryAfter and attempts+1, unless Wait; 0: next_at unchanged
	Wait             bool          // with RetryAfter > 0: move next_at without attempts+1 (waiting for the rules poll)
}

const metricsColumns = `m.status, m.rule, m.fire, m.tail, m.reason, m.attempts, m.tail_done`

// EnqueueMetrics adds pending rows for active alerts that are firing or ended
// within the tail window and have none yet. It returns the number added.
// Uncaptured tells the alerts it will never add: change both together.
// status='resolved' looks redundant but lets alerts_resolved_ends_idx, a partial
// index, serve the query; without it every call reads the whole table.
func (s *Store) EnqueueMetrics(ctx context.Context) (int, error) {
	tag, err := s.pool.Exec(ctx, `INSERT INTO alert_metrics (alert_id, status)
		SELECT id, 'pending' FROM alerts
		WHERE state='active' AND (status='firing' OR (status='resolved' AND ends_at >= now() - $1::interval))
		ON CONFLICT (alert_id) DO NOTHING`, tailAfterResolve)
	if err != nil {
		return 0, fmt.Errorf("enqueueing metrics: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// Uncaptured tells why EnqueueMetrics will never add a row for a, which has
// none at now, or returns "" while it still may.
func Uncaptured(a Alert, now time.Time) string {
	switch {
	case a.Status != StatusResolved:
		return "" // a suppressed alert is enqueued once it turns active
	case a.State != "active":
		return "not captured: " + a.State + " until it resolved"
	case now.Sub(a.EndsAt) > tailAfterResolve:
		return "not captured: ended over 15m before the capture ran"
	}
	return ""
}

// DueMetrics returns up to limit captures of the alerts of cluster that are
// due, oldest next_at first.
func (s *Store) DueMetrics(ctx context.Context, cluster string, limit int) ([]MetricsTask, error) {
	return s.dueMetrics(ctx, `a.cluster = $3`, cluster, limit)
}

// DueMetricsBeside is DueMetrics of the alerts of every cluster not in clusters.
func (s *Store) DueMetricsBeside(ctx context.Context, clusters []string, limit int) ([]MetricsTask, error) {
	return s.dueMetrics(ctx, `a.cluster <> ALL($3)`, nonNilSlice(clusters), limit)
}

// dueMetrics returns the due captures that inQueue, a condition on arg as $3,
// selects. It reads them off alert_metrics_due_idx, which has a row for every
// alert that fires: about 5 ms for 5000 of them, whatever the history.
func (s *Store) dueMetrics(ctx context.Context, inQueue string, arg any, limit int) ([]MetricsTask, error) {
	rows, err := s.pool.Query(ctx, `SELECT now(), a.*, `+metricsColumns+`, m.created_at,
		  (SELECT count(*) FROM rule_sources rs WHERE rs.cluster = a.cluster AND rs.last_ok_at > m.created_at)
		FROM (SELECT `+alertColumns+` FROM `+alertFrom+`) a JOIN alert_metrics m ON m.alert_id = a.id
		WHERE m.next_at <= now() AND (m.status = 'pending'
		   OR (m.status IN ('ok','no_series','failed') AND NOT m.tail_done AND a.status = 'resolved' AND a.ends_at + $2::interval <= now()))
		  AND `+inQueue+`
		ORDER BY m.next_at LIMIT $1`, limit, tailAfterResolve, arg)
	if err != nil {
		return nil, fmt.Errorf("querying due metrics: %w", err)
	}
	defer rows.Close()
	var out []MetricsTask
	for rows.Next() {
		var t MetricsTask
		a, err := scanAlert(&metricsRow{rows: rows, task: &t})
		if err != nil {
			return nil, fmt.Errorf("scanning due metrics: %w", err)
		}
		t.Alert = a
		t.Now, t.CreatedAt = t.Now.UTC(), t.CreatedAt.UTC()
		t.Metrics.AlertID = a.ID
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading due metrics: %w", err)
	}
	return out, nil
}

// metricsRow lets scanAlert read the alert columns of a joined row: it
// prepends the now() column and appends the metrics and rules-read columns to the scan.
type metricsRow struct {
	rows pgx.Rows
	task *MetricsTask
}

func (r *metricsRow) Scan(dst ...any) error {
	m := &r.task.Metrics
	all := append([]any{&r.task.Now}, dst...)
	all = append(all, &m.Status, &m.Rule, &m.Fire, &m.Tail, &m.Reason, &m.Attempts, &m.TailDone,
		&r.task.CreatedAt, &r.task.RulesRead)
	return r.rows.Scan(all...)
}

// SaveMetrics applies u to the row of alertID, or returns ErrNotFound. Data
// that Postgres refuses is ErrBadData and changes nothing.
func (s *Store) SaveMetrics(ctx context.Context, alertID int64, u MetricsUpdate) error {
	tag, err := s.pool.Exec(ctx, `UPDATE alert_metrics SET status=$2,
			rule=COALESCE($3::jsonb, rule), fire=COALESCE($4::jsonb, fire), tail=COALESCE($5::jsonb, tail),
			reason=$6, tail_done = tail_done OR $7,
			attempts = attempts + CASE WHEN $8::float8 > 0 AND NOT $9 THEN 1 ELSE 0 END,
			next_at = CASE WHEN $8::float8 > 0 THEN clock_timestamp() + make_interval(secs => $8::float8) ELSE next_at END,
			updated_at = clock_timestamp()
		WHERE alert_id=$1`,
		alertID, u.Status, rawOrNil(u.Rule), rawOrNil(u.Fire), rawOrNil(u.Tail), truncate(u.Reason), u.TailDone,
		u.RetryAfter.Seconds(), u.Wait)
	var pg *pgconn.PgError
	// Class 22 is a data exception, 54 a program limit exceeded.
	if errors.As(err, &pg) && (strings.HasPrefix(pg.Code, "22") || strings.HasPrefix(pg.Code, "54")) {
		return fmt.Errorf("saving metrics of alert %d: %w: %w", alertID, ErrBadData, err)
	}
	if err != nil {
		return fmt.Errorf("saving metrics of alert %d: %w", alertID, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// rawOrNil maps an empty RawMessage to SQL NULL.
func rawOrNil(m json.RawMessage) any {
	if len(m) == 0 {
		return nil
	}
	return []byte(m)
}

// AlertMetricsOf returns the metrics row of alertID, or ErrNotFound.
func (s *Store) AlertMetricsOf(ctx context.Context, alertID int64) (AlertMetrics, error) {
	m := AlertMetrics{AlertID: alertID}
	err := s.pool.QueryRow(ctx, `SELECT `+metricsColumns+` FROM alert_metrics m WHERE alert_id=$1`, alertID).
		Scan(&m.Status, &m.Rule, &m.Fire, &m.Tail, &m.Reason, &m.Attempts, &m.TailDone)
	if errors.Is(err, pgx.ErrNoRows) {
		return AlertMetrics{}, ErrNotFound
	}
	if err != nil {
		return AlertMetrics{}, fmt.Errorf("reading metrics of alert %d: %w", alertID, err)
	}
	return m, nil
}
