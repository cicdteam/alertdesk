// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// RecordWebhook sets last_webhook_at to the database time for source.
func (s *Store) RecordWebhook(ctx context.Context, source string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO source_status (source, last_webhook_at)
VALUES ($1, clock_timestamp())
ON CONFLICT (source) DO UPDATE SET last_webhook_at = EXCLUDED.last_webhook_at`, source)
	if err != nil {
		return fmt.Errorf("recording webhook for %q: %w", source, err)
	}
	return nil
}

// RecordHeartbeat sets the last heartbeat of each of clusters of source to
// the database time.
func (s *Store) RecordHeartbeat(ctx context.Context, source string, clusters []string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO heartbeats (source, cluster, last_at)
SELECT $1::text, c, clock_timestamp() FROM (SELECT DISTINCT unnest($2::text[])) AS u (c)
ON CONFLICT (source, cluster) DO UPDATE SET last_at = EXCLUDED.last_at`, source, clusters)
	if err != nil {
		return fmt.Errorf("recording heartbeat for %q: %w", source, err)
	}
	return nil
}

// RecordPoll records a poll outcome for source at the database time. An empty
// pollErr is a success; the last error text is kept until the next failure.
func (s *Store) RecordPoll(ctx context.Context, source string, pollErr string) error {
	var err error
	if pollErr == "" {
		_, err = s.pool.Exec(ctx, `INSERT INTO source_status (source, last_poll_ok_at)
VALUES ($1, clock_timestamp())
ON CONFLICT (source) DO UPDATE SET last_poll_ok_at = EXCLUDED.last_poll_ok_at`, source)
	} else {
		_, err = s.pool.Exec(ctx, `INSERT INTO source_status (source, last_poll_error_at, last_poll_error)
VALUES ($1, clock_timestamp(), $2)
ON CONFLICT (source) DO UPDATE SET last_poll_error_at = EXCLUDED.last_poll_error_at,
	last_poll_error = EXCLUDED.last_poll_error`, source, pollErr)
	}
	if err != nil {
		return fmt.Errorf("recording poll for %q: %w", source, err)
	}
	return nil
}

// SourceStatus is the health record of one source.
type SourceStatus struct {
	Source          string               `json:"source"`
	LastWebhookAt   time.Time            `json:"last_webhook_at,omitzero"`
	LastPollOKAt    time.Time            `json:"last_poll_ok_at,omitzero"`
	LastPollErrorAt time.Time            `json:"last_poll_error_at,omitzero"`
	LastPollError   string               `json:"last_poll_error,omitempty"`
	Heartbeats      map[string]time.Time `json:"heartbeats,omitempty"` // cluster -> last heartbeat
}

// SourceStatuses returns every stored source status, ordered by source; a
// source with heartbeats only is listed too.
func (s *Store) SourceStatuses(ctx context.Context) ([]SourceStatus, error) {
	rows, err := s.pool.Query(ctx, `SELECT source, cluster, last_at FROM heartbeats`)
	if err != nil {
		return nil, fmt.Errorf("querying heartbeats: %w", err)
	}
	heartbeats := map[string]map[string]time.Time{}
	var source, cluster string
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&source, &cluster, &at}, func() error {
		if heartbeats[source] == nil {
			heartbeats[source] = map[string]time.Time{}
		}
		heartbeats[source][cluster] = at.UTC()
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading heartbeats: %w", err)
	}

	rows, err = s.pool.Query(ctx, `SELECT source, last_webhook_at, last_poll_ok_at, last_poll_error_at,
		COALESCE(last_poll_error, '') FROM source_status
		FULL JOIN (SELECT DISTINCT source FROM heartbeats) AS h USING (source) ORDER BY source`)
	if err != nil {
		return nil, fmt.Errorf("querying source statuses: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (SourceStatus, error) {
		var st SourceStatus
		var w, ok, e *time.Time
		if err := r.Scan(&st.Source, &w, &ok, &e, &st.LastPollError); err != nil {
			return st, err
		}
		for _, p := range []struct {
			dst *time.Time
			src *time.Time
		}{{&st.LastWebhookAt, w}, {&st.LastPollOKAt, ok}, {&st.LastPollErrorAt, e}} {
			if p.src != nil {
				*p.dst = p.src.UTC()
			}
		}
		st.Heartbeats = heartbeats[st.Source]
		return st, nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading source statuses: %w", err)
	}
	return out, nil
}
