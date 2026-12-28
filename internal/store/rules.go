// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Rule is one alerting rule as last read from a rules endpoint.
type Rule struct {
	Cluster        string              `json:"cluster"`
	Origin         int                 `json:"origin"` // index into the cluster's rules.urls
	Group          string              `json:"group"`
	File           string              `json:"file,omitempty"`
	Name           string              `json:"name"`
	Expr           string              `json:"expr"`
	For            time.Duration       `json:"for"` // JSON: nanoseconds; API converts
	Labels         map[string]string   `json:"labels"`
	Annotations    map[string]string   `json:"annotations"`
	State          string              `json:"state"`
	Health         string              `json:"health"`
	LastError      string              `json:"last_error,omitempty"`
	LastEvaluation time.Time           `json:"last_evaluation,omitzero"`
	ActiveCount    int                 `json:"active_count"`
	FiringCount    int                 `json:"-"` // how many of ActiveCount fire; stored, not read back
	Active         []map[string]string `json:"-"` // label sets of active alerts, the firing ones first, at most 200
}

// RuleOrigin identifies one rules endpoint of a cluster.
type RuleOrigin struct {
	Cluster string
	Origin  int
}

// RuleSource is the poll state of one rules endpoint.
type RuleSource struct {
	Cluster     string    `json:"cluster"`
	Origin      int       `json:"origin"`
	LastOKAt    time.Time `json:"last_ok_at,omitzero"`
	LastErrorAt time.Time `json:"last_error_at,omitzero"`
	LastError   string    `json:"last_error,omitempty"`
}

const maxActive = 200

// ReplaceRules swaps the rules of origin o for rules and marks o as read OK
// at readStart, in one transaction. readStart is the database time read before
// the fetch began: the rules are no newer than that, however late they are
// written, and an alert seen since is newer than they are.
func (s *Store) ReplaceRules(ctx context.Context, o RuleOrigin, readStart time.Time, rules []Rule) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The source upsert goes first: its row lock serialises replacers of one origin,
	// so a later DELETE sees the earlier commit and no duplicates remain.
	if _, err := tx.Exec(ctx, `INSERT INTO rule_sources (cluster, origin, last_ok_at) VALUES ($1,$2,$3)
		ON CONFLICT (cluster, origin) DO UPDATE SET last_ok_at = EXCLUDED.last_ok_at`, o.Cluster, o.Origin, readStart); err != nil {
		return fmt.Errorf("marking rule source ok: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM rules WHERE cluster=$1 AND origin=$2`, o.Cluster, o.Origin); err != nil {
		return fmt.Errorf("deleting rules: %w", err)
	}
	var b pgx.Batch
	for _, r := range rules {
		active := r.Active
		if len(active) > maxActive {
			active = active[:maxActive]
		}
		if active == nil {
			active = []map[string]string{}
		}
		b.Queue(`INSERT INTO rules (cluster, origin, group_name, group_file, name, expr, for_ms, labels, annotations,
				state, health, last_error, last_evaluation, active_count, firing_count, active)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
			o.Cluster, o.Origin, r.Group, r.File, r.Name, r.Expr, r.For.Milliseconds(), nonNilMap(r.Labels), nonNilMap(r.Annotations),
			r.State, r.Health, truncate(r.LastError), nullTime(r.LastEvaluation), r.ActiveCount, r.FiringCount, active)
	}
	if err := tx.SendBatch(ctx, &b).Close(); err != nil {
		return fmt.Errorf("inserting rules: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing rules: %w", err)
	}
	return nil
}

// RecordRulesError notes a failed read of o and keeps its previous rules.
func (s *Store) RecordRulesError(ctx context.Context, o RuleOrigin, errText string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO rule_sources (cluster, origin, last_error_at, last_error)
		VALUES ($1,$2,clock_timestamp(),$3)
		ON CONFLICT (cluster, origin) DO UPDATE SET last_error_at = clock_timestamp(), last_error = EXCLUDED.last_error`,
		o.Cluster, o.Origin, truncate(errText))
	if err != nil {
		return fmt.Errorf("recording rules error: %w", err)
	}
	return nil
}

// AddRuleSources records each origin of origins not known yet, as never read
// OK: until its first read succeeds, ResolveByRules closes nothing in its
// cluster.
func (s *Store) AddRuleSources(ctx context.Context, origins []RuleOrigin) error {
	clusters, idx := originArrays(origins)
	if _, err := s.pool.Exec(ctx, `INSERT INTO rule_sources (cluster, origin) SELECT * FROM unnest($1::text[], $2::int[])
		ON CONFLICT (cluster, origin) DO NOTHING`, clusters, idx); err != nil {
		return fmt.Errorf("adding rule sources: %w", err)
	}
	return nil
}

// originArrays splits rs into the cluster and origin arrays of an unnest.
func originArrays(rs []RuleOrigin) (clusters []string, origins []int32) {
	clusters = make([]string, len(rs))
	origins = make([]int32, len(rs))
	for i, o := range rs {
		clusters[i], origins[i] = o.Cluster, int32(o.Origin) //nolint:gosec // an index into a short config list
	}
	return clusters, origins
}

// PruneRules deletes rules and rule sources of every origin not in keep.
func (s *Store) PruneRules(ctx context.Context, keep []RuleOrigin) error {
	clusters, origins := originArrays(keep)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, t := range []string{"rules", "rule_sources"} {
		if _, err := tx.Exec(ctx, "DELETE FROM "+t+` WHERE (cluster, origin) NOT IN (SELECT * FROM unnest($1::text[], $2::int[]))`,
			clusters, origins); err != nil {
			return fmt.Errorf("pruning %s: %w", t, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing prune: %w", err)
	}
	return nil
}

const ruleColumns = `cluster, origin, group_name, group_file, name, expr, for_ms, labels, annotations,
	state, health, last_error, last_evaluation, active_count`

// RulesNamed returns the rules called name in cluster, with Active.
func (s *Store) RulesNamed(ctx context.Context, cluster, name string) ([]Rule, error) {
	return s.queryRules(ctx, true, `WHERE cluster=$1 AND name=$2 ORDER BY origin, group_name`, cluster, name)
}

// Rules returns the rules of cluster ("" = all) without Active, ordered by cluster, group, name.
func (s *Store) Rules(ctx context.Context, cluster string) ([]Rule, error) {
	return s.queryRules(ctx, false, `WHERE ($1='' OR cluster=$1) ORDER BY cluster, group_name, name, origin`, cluster)
}

func (s *Store) queryRules(ctx context.Context, withActive bool, tail string, args ...any) ([]Rule, error) {
	cols := ruleColumns
	if withActive {
		cols += ", active"
	}
	rows, err := s.pool.Query(ctx, "SELECT "+cols+" FROM rules "+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("querying rules: %w", err)
	}
	defer rows.Close()
	var out []Rule
	for rows.Next() {
		var r Rule
		var forMS int64
		var evaluated *time.Time
		dst := []any{
			&r.Cluster, &r.Origin, &r.Group, &r.File, &r.Name, &r.Expr, &forMS, &r.Labels, &r.Annotations,
			&r.State, &r.Health, &r.LastError, &evaluated, &r.ActiveCount,
		}
		if withActive {
			dst = append(dst, &r.Active)
		}
		if err := rows.Scan(dst...); err != nil {
			return nil, fmt.Errorf("scanning rule: %w", err)
		}
		r.For = time.Duration(forMS) * time.Millisecond
		if evaluated != nil {
			r.LastEvaluation = evaluated.UTC()
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading rules: %w", err)
	}
	return out, nil
}

// BrokenRuleCount returns how many rules of all clusters failed their last
// evaluation.
func (s *Store) BrokenRuleCount(ctx context.Context) (int, error) {
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM rules WHERE health='err' OR last_error<>''`).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting broken rules: %w", err)
	}
	return n, nil
}

// RuleSources returns the poll state of every known rules endpoint.
func (s *Store) RuleSources(ctx context.Context) ([]RuleSource, error) {
	rows, err := s.pool.Query(ctx, `SELECT cluster, origin, last_ok_at, last_error_at, last_error FROM rule_sources ORDER BY cluster, origin`)
	if err != nil {
		return nil, fmt.Errorf("querying rule sources: %w", err)
	}
	defer rows.Close()
	var out []RuleSource
	for rows.Next() {
		var r RuleSource
		var ok, bad *time.Time
		if err := rows.Scan(&r.Cluster, &r.Origin, &ok, &bad, &r.LastError); err != nil {
			return nil, fmt.Errorf("scanning rule source: %w", err)
		}
		if ok != nil {
			r.LastOKAt = ok.UTC()
		}
		if bad != nil {
			r.LastErrorAt = bad.UTC()
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading rule sources: %w", err)
	}
	return out, nil
}
