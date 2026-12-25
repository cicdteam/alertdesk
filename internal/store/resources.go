// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// AlertResources is the stored memory, CPU and throttling of an alert's pods.
type AlertResources struct {
	Until time.Time       // the data is complete up to here
	Data  json.RawMessage // series.Resources
}

// AlertResourcesOf returns the resources stored for alertID, or ErrNotFound.
func (s *Store) AlertResourcesOf(ctx context.Context, alertID int64) (AlertResources, error) {
	var r AlertResources
	err := s.pool.QueryRow(ctx, `SELECT until, data FROM alert_resources WHERE alert_id=$1`, alertID).
		Scan(&r.Until, &r.Data)
	if errors.Is(err, pgx.ErrNoRows) {
		return AlertResources{}, ErrNotFound
	}
	if err != nil {
		return AlertResources{}, fmt.Errorf("reading resources of alert %d: %w", alertID, err)
	}
	r.Until = r.Until.UTC()
	return r, nil
}

// SaveAlertResources stores r for alertID, unless what is there reaches as far.
func (s *Store) SaveAlertResources(ctx context.Context, alertID int64, r AlertResources) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO alert_resources (alert_id, until, data) VALUES ($1, $2, $3)
		ON CONFLICT (alert_id) DO UPDATE SET until = EXCLUDED.until, data = EXCLUDED.data
		WHERE alert_resources.until < EXCLUDED.until`, alertID, r.Until, rawOrNil(r.Data))
	if err != nil {
		return fmt.Errorf("saving resources of alert %d: %w", alertID, err)
	}
	return nil
}
