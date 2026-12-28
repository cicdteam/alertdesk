// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Status is the lifecycle status of an alert row.
type Status string

// Alert statuses.
const (
	StatusFiring   Status = "firing"
	StatusResolved Status = "resolved"
)

// TrimmedLabel is the label, set to "true", that ingest adds to an alert
// whose labels it trimmed to the size limits. Alertmanager's copy of the
// alert does not carry it.
const TrimmedLabel = "alertdesk_labels_trimmed"

// SnapshotStatus tracks the evidence snapshot of an alert.
type SnapshotStatus string

// Snapshot statuses. The last five are also the statuses of a stored snapshot.
const (
	SnapshotPending          SnapshotStatus = "pending"
	SnapshotReceivedResolved SnapshotStatus = "received_resolved"
	SnapshotSuppressed       SnapshotStatus = "suppressed"
	SnapshotOK               SnapshotStatus = "ok"
	SnapshotPartial          SnapshotStatus = "partial"
	SnapshotFailed           SnapshotStatus = "failed"
	SnapshotNoTarget         SnapshotStatus = "no_target"
	SnapshotSkipped          SnapshotStatus = "skipped"
)

// Alert is one stored alert row.
type Alert struct {
	ID             int64             `json:"id"`
	Source         string            `json:"source"`
	Cluster        string            `json:"cluster"`
	Fingerprint    string            `json:"fingerprint"`
	Alertname      string            `json:"alertname"`
	Severity       string            `json:"severity"`
	App            string            `json:"app"`
	Node           string            `json:"node"`
	Status         Status            `json:"status"`
	State          string            `json:"state"` // active | suppressed | unprocessed
	SilencedBy     []string          `json:"silenced_by"`
	InhibitedBy    []string          `json:"inhibited_by"`
	StartsAt       time.Time         `json:"starts_at"`
	EndsAt         time.Time         `json:"ends_at,omitzero"` // zero while firing
	LastSeenAt     time.Time         `json:"last_seen_at"`
	ResolvedBy     string            `json:"resolved_by,omitempty"`
	Labels         map[string]string `json:"labels"`
	Annotations    map[string]string `json:"annotations"`
	GeneratorURL   string            `json:"generator_url"`
	SnapshotStatus SnapshotStatus    `json:"snapshot_status"`
	SnapshotID     int64             `json:"snapshot_id,omitempty"` // 0 while none
	Hint           json.RawMessage   `json:"hint,omitempty"`        // the snapshot's summary, nil while none
	ReceivedAt     time.Time         `json:"received_at"`
	UpdatedAt      time.Time         `json:"updated_at"`
	// Starts24h is how many times the alert (its source and fingerprint)
	// started in the last 24 hours, in whichever rows; set on reading.
	Starts24h int `json:"starts_24h"`

	// Deployment is the one whose silence mutes the alert; set by the API for
	// the feed.
	Deployment string `json:"deployment,omitempty"`

	// SnapshotPriority orders the snapshot job (lower first); set by ingest.
	SnapshotPriority int `json:"-"`
}

// Origin says where an upserted batch came from.
type Origin string

// Batch origins.
const (
	OriginWebhook Origin = "webhook"
	OriginPoll    Origin = "poll"
)

// UpsertOptions describe the batch passed to UpsertAlerts.
type UpsertOptions struct {
	Origin    Origin
	PollStart time.Time // OriginPoll only: the DB time taken before fetching
}

// UpsertResult identifies the row an input alert ended up in.
type UpsertResult struct {
	ID       int64
	Inserted bool
}

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// All "now" values below use clock_timestamp(), not now(): it is the later,
// more cautious bound against PollStart (a correct reopen may at worst move to
// the next poll cycle).

// alertColumns are read FROM alertFrom: the alert and its snapshot's summary.
// starts_24h alone uses now(): a volatile bound cannot use the index, and
// would have DueMetrics count the starts of every alert stored.
const alertColumns = `a.id, a.source, a.cluster, a.fingerprint, a.alertname, a.severity, a.app, a.node, a.status, a.state,
	a.silenced_by, a.inhibited_by, a.starts_at, a.ends_at, a.last_seen_at, a.resolved_by, a.labels, a.annotations,
	a.generator_url, a.snapshot_status, a.snapshot_id, s.summary, a.received_at, a.updated_at,
	(SELECT count(*) FROM alerts f WHERE f.source = a.source AND f.fingerprint = a.fingerprint
		AND f.starts_at > now() - interval '24 hours') AS starts_24h`

const alertFrom = `alerts a LEFT JOIN snapshots s ON s.id = a.snapshot_id`

// UpsertAlerts writes a batch sorted by (fingerprint, starts_at), each alert
// under pg_advisory_xact_lock for its (source, fingerprint). The sorted batch
// is committed in transactions of at most batchLimit alerts (the lock table is
// finite); locks stay ordered within each. The alerts that already fire are
// refreshed together, the others written one by one. Results are in input
// order. Deadlocks surface as errors.
func (s *Store) UpsertAlerts(ctx context.Context, alerts []Alert, o UpsertOptions) ([]UpsertResult, error) {
	order := make([]int, len(alerts))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(x, y int) int {
		a, b := &alerts[x], &alerts[y]
		return cmpChain(
			strings.Compare(a.Fingerprint, b.Fingerprint),
			strings.Compare(a.Source, b.Source),
			a.StartsAt.Compare(b.StartsAt),
		)
	})

	res := make([]UpsertResult, len(alerts))
	// ponytail: a failure after earlier chunks committed leaves them stored; a retry is idempotent.
	for chunk := range slices.Chunk(order, batchLimit) {
		if err := s.upsertChunk(ctx, alerts, chunk, res, o); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// upsertChunk upserts alerts[i] for i in idx (already lock-ordered) in one transaction.
func (s *Store) upsertChunk(ctx context.Context, alerts []Alert, idx []int, res []UpsertResult, o UpsertOptions) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockAlerts(ctx, tx, alerts, idx); err != nil {
		return err
	}
	if err := refreshKnown(ctx, tx, alerts, idx, res, o); err != nil {
		return err
	}
	for _, i := range idx {
		if res[i].ID != 0 {
			continue // refreshed
		}
		if res[i], err = upsertOne(ctx, tx, &alerts[i], o); err != nil {
			return fmt.Errorf("upserting alert %s/%s: %w", alerts[i].Source, alerts[i].Fingerprint, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing: %w", err)
	}
	return nil
}

// lockAlerts takes the advisory locks of alerts[i] for i in idx, in that order.
// The statements after it see what the holders it waited for have committed;
// one that also locked would read as of before the wait.
func lockAlerts(ctx context.Context, tx pgx.Tx, alerts []Alert, idx []int) error {
	sources, fps := make([]string, len(idx)), make([]string, len(idx))
	for n, i := range idx {
		sources[n], fps[n] = alerts[i].Source, alerts[i].Fingerprint
	}
	// Postgres calls a volatile function in the select list after the sort.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(u.source || '/' || u.fingerprint, 0))
		FROM unnest($1::text[], $2::text[]) WITH ORDINALITY u(source, fingerprint, n) ORDER BY u.n`, sources, fps); err != nil {
		return fmt.Errorf("locking alerts: %w", err)
	}
	return nil
}

// knownAlert is an incoming firing alert as refreshKnown sends it. JSON,
// because silenced_by and inhibited_by differ in length from alert to alert,
// which an array of arrays cannot hold.
type knownAlert struct {
	N            int               `json:"n"` // index in the batch
	Source       string            `json:"source"`
	Fingerprint  string            `json:"fingerprint"`
	Cluster      string            `json:"cluster"`
	StartsAt     time.Time         `json:"starts_at"`
	Annotations  map[string]string `json:"annotations"`
	GeneratorURL string            `json:"generator_url"`
	State        string            `json:"state"`
	SilencedBy   []string          `json:"silenced_by"`
	InhibitedBy  []string          `json:"inhibited_by"`
}

// refreshKnown does in one statement what refresh does for each firing
// alerts[i], i in idx, whose row is firing with the same starts_at, or with an
// earlier one and last seen at or after the alert's start, and sets its res[i].
// The rows it leaves, those a later poll has written among them, keep a zero
// res[i] and are for upsertOne. So is a fingerprint that idx has more than
// once: its alerts are written one after another.
func refreshKnown(ctx context.Context, tx pgx.Tx, alerts []Alert, idx []int, res []UpsertResult, o UpsertOptions) error {
	same := func(x, y int) bool {
		return alerts[x].Source == alerts[y].Source && alerts[x].Fingerprint == alerts[y].Fingerprint
	}
	var known []knownAlert
	for n, i := range idx {
		if n > 0 && same(idx[n-1], i) || n+1 < len(idx) && same(i, idx[n+1]) || alerts[i].Status == StatusResolved {
			continue
		}
		a := &alerts[i]
		state, silenced, inhibited := stateFields(a, o)
		known = append(known, knownAlert{
			N: i, Source: a.Source, Fingerprint: a.Fingerprint, Cluster: a.Cluster, Annotations: nonNilMap(a.Annotations),
			StartsAt:     a.StartsAt.Truncate(time.Microsecond), // as pgx does; Postgres rounds what it reads from JSON
			GeneratorURL: a.GeneratorURL, State: state, SilencedBy: silenced, InhibitedBy: inhibited,
		})
	}
	if len(known) == 0 {
		return nil
	}
	in, err := json.Marshal(known)
	if err != nil {
		return fmt.Errorf("encoding known alerts: %w", err)
	}
	rows, err := tx.Query(ctx, `UPDATE alerts a SET cluster=u.cluster, last_seen_at=clock_timestamp(), annotations=u.annotations, generator_url=u.generator_url,
		state=u.state, silenced_by=u.silenced_by, inhibited_by=u.inhibited_by,
		snapshot_status=CASE WHEN a.snapshot_status=$2 OR (a.snapshot_status=$4 AND u.state='active') THEN $3 ELSE a.snapshot_status END,
		polled_at=COALESCE($5, a.polled_at), updated_at=clock_timestamp()
		FROM json_to_recordset($1::json) u(n int, source text, fingerprint text, cluster text, starts_at timestamptz, annotations jsonb,
			generator_url text, state text, silenced_by text[], inhibited_by text[])
		WHERE a.source=u.source AND a.fingerprint=u.fingerprint AND a.status='firing'
			AND (a.starts_at=u.starts_at OR a.starts_at<u.starts_at AND u.starts_at<=a.last_seen_at AND NOT EXISTS (
				SELECT 1 FROM alerts e WHERE e.source=u.source AND e.fingerprint=u.fingerprint AND e.starts_at=u.starts_at))
			AND (a.polled_at > $5 AND a.polled_at <= clock_timestamp()) IS NOT TRUE
		RETURNING u.n, a.id`,
		in, SnapshotReceivedResolved, SnapshotPending, SnapshotSuppressed, nullTime(o.PollStart))
	if err != nil {
		return fmt.Errorf("refreshing known alerts: %w", err)
	}
	var ids []int64
	var priorities []int
	var n int
	var id int64
	if _, err := pgx.ForEachRow(rows, []any{&n, &id}, func() error {
		res[n] = UpsertResult{ID: id}
		ids, priorities = append(ids, id), append(priorities, alerts[n].SnapshotPriority)
		return nil
	}); err != nil {
		return fmt.Errorf("refreshing known alerts: %w", err)
	}
	if len(ids) == 0 {
		return nil
	}
	return enqueue(ctx, tx, ids, priorities)
}

func cmpChain(cs ...int) int {
	for _, c := range cs {
		if c != 0 {
			return c
		}
	}
	return 0
}

type existing struct {
	id         int64
	status     Status
	resolvedBy string
	updatedAt  time.Time
	lastSeen   time.Time
}

// find returns the first row of the query, or nil.
func find(ctx context.Context, tx pgx.Tx, q string, args ...any) (*existing, error) {
	var e existing
	var rb *string
	err := tx.QueryRow(ctx, q, args...).Scan(&e.id, &e.status, &rb, &e.updatedAt, &e.lastSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if rb != nil {
		e.resolvedBy = *rb
	}
	return &e, nil
}

// upsertOne writes one alert whose advisory lock the transaction holds. It
// locks the rows it reads FOR NO KEY UPDATE: it never deletes a row
// and changes a key column only when an earlier start attaches (starts_at =
// LEAST(...)). FOR UPDATE would block the KEY SHARE locks of foreign key
// checks (EnqueueMetrics inserting alert_metrics), which take alerts in scan
// order, not in the chunk's order, and deadlock with the chunk.
func upsertOne(ctx context.Context, tx pgx.Tx, a *Alert, o UpsertOptions) (UpsertResult, error) {
	const sel = `SELECT id, status, resolved_by, updated_at, last_seen_at FROM alerts `
	e, err := find(ctx, tx, sel+`WHERE source=$1 AND fingerprint=$2 AND starts_at=$3 FOR NO KEY UPDATE`, a.Source, a.Fingerprint, a.StartsAt)
	if err != nil {
		return UpsertResult{}, fmt.Errorf("reading row: %w", err)
	}
	// open is the firing row of this fingerprint with another starts_at.
	open, err := find(ctx, tx, sel+`WHERE source=$1 AND fingerprint=$2 AND status='firing' AND starts_at<>$3 FOR NO KEY UPDATE`, a.Source, a.Fingerprint, a.StartsAt)
	if err != nil {
		return UpsertResult{}, fmt.Errorf("reading open row: %w", err)
	}

	if e == nil && open == nil {
		// An HA peer may carry a starts_at that lost its key to an attach.
		// If it falls inside a resolved episode, treat that row as E.
		e, err = find(ctx, tx, sel+`WHERE source=$1 AND fingerprint=$2 AND status='resolved' AND starts_at<=$3 AND ends_at>$3
			ORDER BY starts_at DESC LIMIT 1 FOR NO KEY UPDATE`, a.Source, a.Fingerprint, a.StartsAt)
		if err != nil {
			return UpsertResult{}, fmt.Errorf("reading episode row: %w", err)
		}
	}
	if a.Status == StatusResolved {
		return resolveIncoming(ctx, tx, a, e, open)
	}
	return upsertFiring(ctx, tx, a, o, e, open)
}

func upsertFiring(ctx context.Context, tx pgx.Tx, a *Alert, o UpsertOptions, e, open *existing) (UpsertResult, error) {
	switch {
	case e != nil && e.status == StatusFiring:
		return refresh(ctx, tx, a, o, e.id)
	case e != nil:
		// At most one open row per fingerprint: never reopen beside another.
		if open == nil && reopens(e, o) {
			return refresh(ctx, tx, a, o, e.id)
		}
		return UpsertResult{ID: e.id}, nil
	case open != nil && !a.StartsAt.After(open.lastSeen):
		return refresh(ctx, tx, a, o, open.id)
	case open != nil:
		if _, err := tx.Exec(ctx, `UPDATE alerts SET status='resolved', ends_at=last_seen_at, resolved_by='superseded',
			updated_at=clock_timestamp() WHERE id=$1`, open.id); err != nil {
			return UpsertResult{}, fmt.Errorf("superseding: %w", err)
		}
	}
	return insert(ctx, tx, a, o)
}

// reopens reports whether an incoming firing alert reopens resolved row e.
// A poll that began before a close by rules may have fetched the alert before
// it left Alertmanager, so only the webhook or a later poll reopens such a row.
func reopens(e *existing, o UpsertOptions) bool {
	switch e.resolvedBy {
	case "poll", "superseded", "source_removed":
		return true
	case "rules":
		return o.Origin != OriginPoll || e.updatedAt.Before(o.PollStart)
	case "am":
		return o.Origin == OriginPoll && e.updatedAt.Before(o.PollStart)
	}
	return false
}

func resolveIncoming(ctx context.Context, tx pgx.Tx, a *Alert, e, open *existing) (UpsertResult, error) {
	target := e
	switch {
	case e != nil && e.status == StatusResolved && e.resolvedBy == "am":
		return UpsertResult{ID: e.id}, nil
	case e == nil && open != nil && !a.StartsAt.After(open.lastSeen):
		target = open
	case e == nil:
		return insert(ctx, tx, a, UpsertOptions{})
	}
	if _, err := tx.Exec(ctx, `UPDATE alerts SET status='resolved', ends_at=COALESCE($2, clock_timestamp()),
		resolved_by='am', updated_at=clock_timestamp() WHERE id=$1`, target.id, nullTime(a.EndsAt)); err != nil {
		return UpsertResult{}, fmt.Errorf("resolving: %w", err)
	}
	return UpsertResult{ID: target.id}, nil
}

// refresh updates a firing row, reopening it or attaching an earlier
// starts_at as needed (a firing row already has NULL ends_at/resolved_by).
// The cluster is that of the config now: it may have been mapped or renamed.
// It leaves a row that a poll begun later has written: a re-poll after a
// silence change may overtake a slow poll, which still has the old silences.
// A polled_at ahead of the clock is no later poll: the clock stepped back (a
// failover to another host), and obeying it would freeze the row until then.
// refreshKnown does the same for many rows: change both together.
func refresh(ctx context.Context, tx pgx.Tx, a *Alert, o UpsertOptions, id int64) (UpsertResult, error) {
	state, silenced, inhibited := stateFields(a, o)
	annotations, err := json.Marshal(nonNilMap(a.Annotations))
	if err != nil {
		return UpsertResult{}, fmt.Errorf("encoding annotations: %w", err)
	}
	_, err = tx.Exec(ctx, `UPDATE alerts SET status='firing', ends_at=NULL, resolved_by=NULL,
		starts_at=LEAST(starts_at, $2), last_seen_at=clock_timestamp(), annotations=$3, generator_url=$4,
		state=$5, silenced_by=$6, inhibited_by=$7,
		snapshot_status=CASE WHEN snapshot_status=$8 OR (snapshot_status=$10 AND $5='active') THEN $9 ELSE snapshot_status END,
		polled_at=COALESCE($11, polled_at), cluster=$12, updated_at=clock_timestamp()
		WHERE id=$1 AND (polled_at > $11 AND polled_at <= clock_timestamp()) IS NOT TRUE`,
		id, a.StartsAt, annotations, a.GeneratorURL, state, silenced, inhibited,
		SnapshotReceivedResolved, SnapshotPending, SnapshotSuppressed, nullTime(o.PollStart), a.Cluster)
	if err != nil {
		return UpsertResult{}, fmt.Errorf("refreshing: %w", err)
	}
	if err := enqueue(ctx, tx, []int64{id}, []int{a.SnapshotPriority}); err != nil {
		return UpsertResult{}, err
	}
	return UpsertResult{ID: id}, nil
}

func insert(ctx context.Context, tx pgx.Tx, a *Alert, o UpsertOptions) (UpsertResult, error) {
	state, silenced, inhibited := stateFields(a, o)
	labels, err := json.Marshal(nonNilMap(a.Labels))
	if err != nil {
		return UpsertResult{}, fmt.Errorf("encoding labels: %w", err)
	}
	annotations, err := json.Marshal(nonNilMap(a.Annotations))
	if err != nil {
		return UpsertResult{}, fmt.Errorf("encoding annotations: %w", err)
	}
	var resolvedBy *string
	if a.Status == StatusResolved {
		resolvedBy = new("am")
	}
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO alerts (source, cluster, fingerprint, alertname, severity, app, status, state,
		silenced_by, inhibited_by, starts_at, ends_at, last_seen_at, resolved_by, labels, annotations, generator_url,
		snapshot_status, received_at, updated_at, node, polled_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,
			CASE WHEN $7 = 'resolved' THEN COALESCE($12, clock_timestamp()) END,
			clock_timestamp(),$13,$14,$15,$16,
			CASE WHEN $8 <> 'active' THEN $17::text
				WHEN $7 = 'resolved' AND COALESCE($12, clock_timestamp()) <= clock_timestamp() - interval '10 minutes' THEN $18::text
				ELSE $19::text END,
			clock_timestamp(),clock_timestamp(),$20,$21)
		RETURNING id`,
		a.Source, a.Cluster, a.Fingerprint, a.Alertname, a.Severity, a.App, a.Status, state,
		silenced, inhibited, a.StartsAt, nullTime(a.EndsAt), resolvedBy, labels, annotations, a.GeneratorURL,
		SnapshotSuppressed, SnapshotReceivedResolved, SnapshotPending, a.Node, nullTime(o.PollStart),
	).Scan(&id)
	if err != nil {
		return UpsertResult{}, fmt.Errorf("inserting: %w", err)
	}
	if err := enqueue(ctx, tx, []int64{id}, []int{a.SnapshotPriority}); err != nil {
		return UpsertResult{}, err
	}
	return UpsertResult{ID: id, Inserted: true}, nil
}

// stateFields: a webhook carries no reliable suppression info, so it resets to
// active; a poll carries the full status and is stored as is.
func stateFields(a *Alert, o UpsertOptions) (string, []string, []string) {
	if o.Origin != OriginPoll {
		return "active", []string{}, []string{}
	}
	state := a.State
	if state == "" {
		state = "active"
	}
	return state, nonNilSlice(a.SilencedBy), nonNilSlice(a.InhibitedBy)
}

func nonNilSlice(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func nonNilMap(v map[string]string) map[string]string {
	if v == nil {
		return map[string]string{}
	}
	return v
}

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// Alert returns the alert with the given id, or ErrNotFound.
func (s *Store) Alert(ctx context.Context, id int64) (Alert, error) {
	a, err := scanAlert(s.pool.QueryRow(ctx, `SELECT `+alertColumns+` FROM `+alertFrom+` WHERE a.id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Alert{}, ErrNotFound
	}
	if err != nil {
		return Alert{}, fmt.Errorf("reading alert %d: %w", id, err)
	}
	return a, nil
}

func scanAlert(row pgx.Row) (Alert, error) {
	var a Alert
	var endsAt *time.Time
	var resolvedBy *string
	var snapshotID *int64
	err := row.Scan(
		&a.ID, &a.Source, &a.Cluster, &a.Fingerprint, &a.Alertname, &a.Severity, &a.App, &a.Node, &a.Status, &a.State,
		&a.SilencedBy, &a.InhibitedBy, &a.StartsAt, &endsAt, &a.LastSeenAt, &resolvedBy, &a.Labels, &a.Annotations,
		&a.GeneratorURL, &a.SnapshotStatus, &snapshotID, &a.Hint, &a.ReceivedAt, &a.UpdatedAt, &a.Starts24h)
	if err != nil {
		return Alert{}, err
	}
	if snapshotID != nil {
		a.SnapshotID = *snapshotID
	}
	if endsAt != nil {
		a.EndsAt = endsAt.UTC()
	}
	if resolvedBy != nil {
		a.ResolvedBy = *resolvedBy
	}
	a.StartsAt, a.LastSeenAt = a.StartsAt.UTC(), a.LastSeenAt.UTC()
	a.ReceivedAt, a.UpdatedAt = a.ReceivedAt.UTC(), a.UpdatedAt.UTC()
	return a, nil
}

// ErrBadCursor is returned by Alerts for a cursor it did not issue.
var ErrBadCursor = errors.New("bad cursor")

// Filter selects alerts for Alerts. Empty strings and zero times mean no bound.
type Filter struct {
	Source, Cluster, Alertname, App string
	Fingerprint                     string   // the rows of this fingerprint
	SilencedBy                      []string // firing rows that any of these silences mutes
	Status                          Status
	From, To                        time.Time // active at any point in [From, To]
	StartedFrom, StartedTo          time.Time // started in [StartedFrom, StartedTo]
	Cursor                          string    // opaque, from Page.NextCursor
	Limit                           int       // resolved rows per page: 0 -> 500, max 5000

	// Severities are severity buckets, any of which may match: a value of
	// KnownSeverities, or "?" for a severity not in KnownSeverities.
	Severities      []string
	KnownSeverities []string
	Node            string
	Labels          map[string]string // every one must equal
	Query           string            // case-insensitive substring of alertname, app, node, labels or annotations
	// IncludeInhibited keeps inhibited rows: firing, suppressed, not silenced.
	IncludeInhibited bool
	// HideSilenced drops firing rows with a non-empty silenced_by. The
	// dashboard keeps the zero value and so keeps counting them.
	HideSilenced bool
}

// Page is one page of alerts.
type Page struct {
	Items      []Alert `json:"items"`       // first page: every matching firing row (cap 5000), then resolved rows
	NextCursor string  `json:"next_cursor"` // "" when no more resolved rows
	Truncated  bool    `json:"truncated"`   // the firing rows hit the cap
	// Firing and Resolved are how many rows match, those past the cap and on
	// later pages too; on the first page only, 0 on later ones.
	Firing   int `json:"firing"`
	Resolved int `json:"resolved"`
	// SilencedHidden is how many firing silenced rows HideSilenced dropped
	// from the first page; 0 on later pages, for StatusResolved and without
	// HideSilenced.
	SilencedHidden int `json:"silenced_hidden"`
}

const (
	defaultLimit = 500
	maxLimit     = 5000
)

// firingCap caps the firing rows of the first Alerts page and each list of
// DashboardAlerts; tests lower it.
var firingCap = maxLimit

// Alerts returns a page of alerts, newest first. The first page (no cursor)
// carries every matching firing row (capped at firingCap, see Truncated)
// before the resolved rows, so firing alerts are never cut off by paging;
// later pages hold only resolved rows, keyset-paged by (starts_at, id).
func (s *Store) Alerts(ctx context.Context, f Filter) (Page, error) {
	page, err := s.rows(ctx, f)
	if err == nil && f.Cursor == "" {
		err = s.total(ctx, f, &page)
	}
	if err != nil {
		return Page{}, err
	}
	return page, nil
}

// rows returns the page of Alerts without its counts.
func (s *Store) rows(ctx context.Context, f Filter) (Page, error) {
	var curStart time.Time
	var curID int64
	if f.Cursor != "" {
		var err error
		if curStart, curID, err = decodeCursor(f.Cursor); err != nil {
			return Page{}, err
		}
	}
	limit := f.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)

	base, args := f.where()
	query := func(status Status, extra string, n int) string {
		return fmt.Sprintf(`SELECT %s FROM %s WHERE %sa.status='%s'%s ORDER BY a.starts_at DESC, a.id DESC LIMIT %d`,
			alertColumns, alertFrom, base, status, extra, n)
	}

	page := Page{Items: []Alert{}}
	if f.Cursor == "" && f.Status != StatusResolved {
		items, err := s.queryAlerts(ctx, query(StatusFiring, "", firingCap+1), args)
		if err != nil {
			return Page{}, err
		}
		if len(items) > firingCap {
			items, page.Truncated = items[:firingCap], true
		}
		page.Items = items
	}
	if f.Status == StatusFiring {
		return page, nil
	}
	extra := ""
	if f.Cursor != "" {
		args = append(args, curStart, curID)
		extra = fmt.Sprintf(" AND (a.starts_at, a.id) < ($%d, $%d)", len(args)-1, len(args))
	}
	items, err := s.queryAlerts(ctx, query(StatusResolved, extra, limit+1), args)
	if err != nil {
		return Page{}, err
	}
	if len(items) > limit {
		items = items[:limit]
		last := items[limit-1]
		page.NextCursor = encodeCursor(last.StartsAt, last.ID)
	}
	page.Items = append(page.Items, items...)
	return page, nil
}

// total fills in the counts of the first page of f. A list that is whole is
// its own count.
func (s *Store) total(ctx context.Context, f Filter, page *Page) (err error) {
	for i := range page.Items {
		if page.Items[i].Status == StatusFiring {
			page.Firing++
		}
	}
	page.Resolved = len(page.Items) - page.Firing
	if page.Truncated {
		if page.Firing, err = s.count(ctx, f, "a.status='firing'"); err != nil {
			return err
		}
	}
	hide := f.HideSilenced && f.Status != StatusResolved
	f.HideSilenced = false
	if hide {
		if page.SilencedHidden, err = s.count(ctx, f, "a.status='firing' AND cardinality(a.silenced_by)>0"); err != nil {
			return err
		}
	}
	if page.NextCursor != "" {
		// Inhibited rows are firing: their condition would only keep the
		// count from being read off an index.
		f.IncludeInhibited = true
		if page.Resolved, err = s.count(ctx, f, "a.status='resolved'"); err != nil {
			return err
		}
	}
	return nil
}

// count returns how many alerts a match f and cond.
func (s *Store) count(ctx context.Context, f Filter, cond string) (int, error) {
	base, args := f.where()
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM alerts a WHERE `+base+cond, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting alerts: %w", err)
	}
	return n, nil
}

// FiringCount is how many firing alerts share a cluster, a raw severity and
// a suppression.
type FiringCount struct {
	Cluster, Severity string
	Silenced          bool // silenced_by is not empty
	Inhibited         bool // suppressed and not silenced
	N                 int
}

// FiringCounts counts every firing alert, uncapped, by cluster, severity,
// silenced and inhibited.
func (s *Store) FiringCounts(ctx context.Context) ([]FiringCount, error) {
	rows, err := s.pool.Query(ctx, `SELECT cluster, severity, cardinality(silenced_by) > 0,
			state = 'suppressed' AND cardinality(silenced_by) = 0, count(*)
		FROM alerts WHERE status = 'firing' GROUP BY 1, 2, 3, 4`)
	if err != nil {
		return nil, fmt.Errorf("querying firing counts: %w", err)
	}
	counts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[FiringCount])
	if err != nil {
		return nil, fmt.Errorf("reading firing counts: %w", err)
	}
	return counts, nil
}

// MutedCount is how many firing alerts of a source the same silences mute.
type MutedCount struct {
	Source     string
	SilencedBy []string // ids of silences, never empty
	N          int
}

// MutedCounts counts every firing silenced alert, uncapped, once, by its
// source and all the silences that mute it.
func (s *Store) MutedCounts(ctx context.Context) ([]MutedCount, error) {
	rows, err := s.pool.Query(ctx, `SELECT source, silenced_by, count(*) FROM alerts
		WHERE status = 'firing' AND cardinality(silenced_by) > 0 GROUP BY 1, 2`)
	if err != nil {
		return nil, fmt.Errorf("querying muted counts: %w", err)
	}
	counts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[MutedCount])
	if err != nil {
		return nil, fmt.Errorf("reading muted counts: %w", err)
	}
	return counts, nil
}

// DashboardAlerts returns the firing alerts that are neither silenced nor
// inhibited in two lists: fresh (started after cutoff), newest first, and
// chronic (started at or before cutoff), oldest first. Each list is ordered
// most severe first by the position in known (unknown severities last) and
// capped at firingCap on its own, so a storm of fresh alerts never pushes out
// a chronic one. truncated says a list hit its cap.
func (s *Store) DashboardAlerts(ctx context.Context, known []string, cutoff time.Time) (fresh, chronic []Alert, truncated bool, err error) {
	list := func(started, order string) ([]Alert, error) {
		items, err := s.queryAlerts(ctx, fmt.Sprintf(`SELECT %s FROM %s
			WHERE a.status='firing' AND %s AND %s AND a.starts_at %s $2
			ORDER BY array_position($1::text[], a.severity) NULLS LAST, a.starts_at %[6]s, a.id %[6]s LIMIT %[7]d`,
			alertColumns, alertFrom, notSilenced, notInhibited, started, order, firingCap+1), []any{nonNilSlice(known), cutoff})
		if err != nil {
			return nil, err
		}
		if len(items) > firingCap {
			items, truncated = items[:firingCap], true
		}
		return items, nil
	}
	if fresh, err = list(">", "DESC"); err != nil {
		return nil, nil, false, err
	}
	if chronic, err = list("<=", "ASC"); err != nil {
		return nil, nil, false, err
	}
	return fresh, chronic, truncated, nil
}

func (s *Store) queryAlerts(ctx context.Context, q string, args []any) ([]Alert, error) {
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("querying alerts: %w", err)
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Alert, error) { return scanAlert(r) })
	if err != nil {
		return nil, fmt.Errorf("reading alerts: %w", err)
	}
	return items, nil
}

func encodeCursor(startsAt time.Time, id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%d:%d", startsAt.UnixMilli(), id)))
}

func decodeCursor(c string) (time.Time, int64, error) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, 0, ErrBadCursor
	}
	ms, id, ok := strings.Cut(string(b), ":")
	m, err1 := strconv.ParseInt(ms, 10, 64)
	i, err2 := strconv.ParseInt(id, 10, 64)
	if !ok || err1 != nil || err2 != nil {
		return time.Time{}, 0, ErrBadCursor
	}
	return time.UnixMilli(m), i, nil
}

// deleteBatch bounds the rows removed by one DELETE statement.
const deleteBatch = 5000

// DeleteResolvedBefore removes resolved alerts whose ends_at < cutoff, in
// transactions of at most batchLimit (source, fingerprint) pairs. Their
// snapshots stay for DeleteOrphanSnapshots. It returns how many it removed,
// also next to an error.
func (s *Store) DeleteResolvedBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	var total int64
	for {
		n, more, err := s.deleteResolvedBatch(ctx, cutoff)
		total += n
		if err != nil {
			return total, fmt.Errorf("deleting resolved alerts: %w", err)
		}
		if !more {
			return total, nil
		}
	}
}

// deleteResolvedBatch takes up to batchLimit candidate rows in any order,
// then deletes their pairs under the upserts' advisory locks, taken in the
// upserts' order: a multi-row DELETE would lock the rows in scan order and
// deadlock with an upsert chunk that holds old resolved rows. more reports a
// full batch.
func (s *Store) deleteResolvedBatch(ctx context.Context, cutoff time.Time) (deleted int64, more bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT source, fingerprint FROM alerts WHERE status='resolved' AND ends_at < $1 LIMIT $2`,
		cutoff, batchLimit)
	if err != nil {
		return 0, false, fmt.Errorf("selecting candidates: %w", err)
	}
	pairs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pair, error) {
		var p pair
		return p, r.Scan(&p.source, &p.fp)
	})
	if err != nil {
		return 0, false, fmt.Errorf("reading candidates: %w", err)
	}
	more = len(pairs) == batchLimit
	slices.SortFunc(pairs, func(a, b pair) int {
		return cmpChain(strings.Compare(a.fp, b.fp), strings.Compare(a.source, b.source))
	})
	for _, p := range slices.Compact(pairs) {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1 || '/' || $2, 0))`, p.source, p.fp); err != nil {
			return 0, false, fmt.Errorf("locking: %w", err)
		}
		tag, err := tx.Exec(ctx, `DELETE FROM alerts WHERE source=$1 AND fingerprint=$2 AND status='resolved' AND ends_at < $3`,
			p.source, p.fp, cutoff)
		if err != nil {
			return 0, false, fmt.Errorf("deleting: %w", err)
		}
		deleted += tag.RowsAffected()
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("committing: %w", err)
	}
	return deleted, more, nil
}

// ResolveStale resolves firing rows of source not seen since cutoff:
// ends_at = GREATEST(starts_at, last_seen_at), resolved_by = 'poll'.
func (s *Store) ResolveStale(ctx context.Context, source string, cutoff time.Time) (int64, error) {
	n, err := s.resolveLocked(ctx,
		`SELECT source, fingerprint FROM alerts WHERE source=$1 AND status='firing' AND last_seen_at < $2
		AND `+lockOrder, []any{source, cutoff},
		`UPDATE alerts SET status='resolved', ends_at=GREATEST(starts_at, last_seen_at), resolved_by='poll',
		updated_at=clock_timestamp() WHERE source=$1 AND fingerprint=$2 AND status='firing' AND last_seen_at < $3`,
		func(src, fp string) []any { return []any{src, fp, cutoff} })
	if err != nil {
		return 0, fmt.Errorf("resolving stale alerts of %q: %w", source, err)
	}
	return n, nil
}

// goneByRules selects the fingerprints that ResolveByRules closes. It is one
// statement for all of them, not one per batch, and works name by name on
// arrays: a storm that ends at once compares each of its alerts with up to 200
// label sets, and no query plan may multiply that.
//
// names have the listed and the unlisted (gone) alerts of each name that has
// unlisted ones, proven those of them whose rules are all usable and have each
// firing alert among the listed. bool_and() over no rows and a comparison with
// the array of no rows are NULL. A restarted evaluator lists every rule idle,
// with no last_evaluation until its group first runs, then with health err
// while it cannot query. firing_count is NULL until the rules are read again.
const goneByRules = `WITH names AS (
		SELECT cluster, labels->>'alertname' AS name,
			array_agg(labels) FILTER (WHERE last_seen_at >= $2) AS listed,
			array_agg(labels) FILTER (WHERE last_seen_at < $2) AS gone,
			array_agg(fingerprint) FILTER (WHERE last_seen_at < $2) AS fingerprints,
			array_agg(last_seen_at) FILTER (WHERE last_seen_at < $2) AS seen
		FROM alerts WHERE source=$1 AND status='firing' GROUP BY 1, 2 HAVING min(last_seen_at) < $2
	), proven AS MATERIALIZED (
		SELECT n.cluster, n.gone, n.fingerprints, n.seen, s.active FROM names n,
			LATERAL (SELECT bool_and(r.last_evaluation IS NOT NULL AND r.health <> 'err'
					AND r.active_count = jsonb_array_length(r.active)
					AND (r.active_count = 0 OR COALESCE(r.firing_count, 0) > 0)) AS usable
				FROM rules r WHERE r.cluster=n.cluster AND r.name=n.name) r,
			LATERAL (SELECT array_agg(e.labels) AS active, array_agg(e.labels) FILTER (WHERE e.i <= r.firing_count) AS firing
				FROM rules r, jsonb_array_elements(r.active) WITH ORDINALITY e(labels, i)
				WHERE r.cluster=n.cluster AND r.name=n.name) s
		WHERE r.usable AND NOT EXISTS (SELECT FROM unnest(s.firing) f WHERE (f <@ ANY (n.listed)) IS NOT TRUE)
	)
	SELECT a.fingerprint FROM proven p, unnest(p.gone, p.fingerprints, p.seen) a(labels, fingerprint, last_seen_at)
	WHERE (a.labels @> ANY (p.active)) IS NOT TRUE
	AND (SELECT bool_and(COALESCE(o.last_ok_at > GREATEST(a.last_seen_at, o.last_error_at), false))
		FROM rule_sources o WHERE o.cluster=p.cluster)
	ORDER BY a.fingerprint COLLATE "C"`

// ResolveByRules resolves firing rows of source that the poll started at
// pollStart did not list, when the stored rule state of their cluster says
// they are gone. Every rules origin of the cluster was last read OK after the
// row was last seen, and rules named like the alert exist, each of which
//   - has been evaluated since its evaluator started, the last time without an
//     error,
//   - has all its active label sets stored, none of them within the labels of
//     the alert (within: external labels are added on the way to Alertmanager),
//   - if it has any, has a firing one, and each firing one within the labels of
//     an alert that the poll did list (else labels may be rewritten on the way,
//     or Alertmanager has restarted and does not know its alerts yet).
//
// ends_at = GREATEST(starts_at, last_seen_at), resolved_by = 'rules'.
func (s *Store) ResolveByRules(ctx context.Context, source string, pollStart time.Time) (int64, error) {
	rows, err := s.pool.Query(ctx, goneByRules, source, pollStart)
	if err != nil {
		return 0, fmt.Errorf("selecting alerts of %q gone by rules: %w", source, err)
	}
	gone, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("reading alerts of %q gone by rules: %w", source, err)
	}
	var total int64
	for fps := range slices.Chunk(gone, batchLimit) {
		n, _, _, err := s.resolveBatch(ctx, `SELECT $1::text, unnest($2::text[])`, []any{source, fps},
			`UPDATE alerts SET status='resolved', ends_at=GREATEST(starts_at, last_seen_at), resolved_by='rules',
			updated_at=clock_timestamp() WHERE source=$1 AND fingerprint=$2 AND status='firing' AND last_seen_at < $3`,
			func(src, fp string) []any { return []any{src, fp, pollStart} })
		if err != nil {
			return total, fmt.Errorf("resolving alerts of %q by rules: %w", source, err)
		}
		total += n
	}
	return total, nil
}

// ResolveRemovedSources resolves firing rows of sources not in keep
// (resolved_by = 'source_removed').
func (s *Store) ResolveRemovedSources(ctx context.Context, keep []string, cutoff time.Time) (int64, error) {
	keep = nonNilSlice(keep)
	n, err := s.resolveLocked(ctx,
		`SELECT source, fingerprint FROM alerts WHERE status='firing' AND NOT (source = ANY($1)) AND last_seen_at < $2
		AND `+lockOrder, []any{keep, cutoff},
		`UPDATE alerts SET status='resolved', ends_at=GREATEST(starts_at, last_seen_at), resolved_by='source_removed',
		updated_at=clock_timestamp() WHERE source=$1 AND fingerprint=$2 AND status='firing' AND NOT (source = ANY($3)) AND last_seen_at < $4`,
		func(src, fp string) []any { return []any{src, fp, keep, cutoff} })
	if err != nil {
		return 0, fmt.Errorf("resolving removed sources: %w", err)
	}
	return n, nil
}

// lockOrder is the keyset condition and order of the resolvers' candidates,
// with the cursor in $3, $4. COLLATE "C" is byte order, the order upserts and
// retention sort in Go: in another collation ("aa" before "a-b" in en_US) the
// advisory locks would be taken in another order and deadlock with them.
const lockOrder = `(fingerprint COLLATE "C", source COLLATE "C") > ($3, $4)
	ORDER BY fingerprint COLLATE "C", source COLLATE "C"`

// resolveLocked works through candidate (source, fingerprint) pairs in batches
// of batchLimit, one transaction per batch. sel (ordered, without LIMIT)
// selects a batch and takes the keyset cursor (fingerprint, source) as its
// last two parameters, after selArgs. Within a batch it takes the same advisory lock as upsertChunk for
// each pair in order, then runs upd, which re-checks the condition so a row
// refreshed after the selection is left alone. The cursor advances past
// skipped rows, so the loop always terminates.
func (s *Store) resolveLocked(ctx context.Context, sel string, selArgs []any, upd string, updArgs func(source, fp string) []any) (int64, error) {
	var total int64
	cursorFP, cursorSrc := "", ""
	for {
		n, last, count, err := s.resolveBatch(ctx, sel+` LIMIT `+strconv.Itoa(batchLimit), append(slices.Clone(selArgs), cursorFP, cursorSrc), upd, updArgs)
		if err != nil {
			return total, err
		}
		total += n
		if count < batchLimit {
			return total, nil
		}
		cursorFP, cursorSrc = last.fp, last.source
	}
}

// batchLimit bounds the advisory locks held by one upsert or resolve
// transaction. The lock table is shared by every connection of every replica,
// so docs/database.md sizes max_locks_per_transaction by it.
const batchLimit = 100

type pair struct{ source, fp string }

func (s *Store) resolveBatch(ctx context.Context, sel string, selArgs []any, upd string, updArgs func(source, fp string) []any) (resolved int64, last pair, count int, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, pair{}, 0, fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, sel, selArgs...)
	if err != nil {
		return 0, pair{}, 0, fmt.Errorf("selecting candidates: %w", err)
	}
	pairs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pair, error) {
		var p pair
		return p, r.Scan(&p.source, &p.fp)
	})
	if err != nil {
		return 0, pair{}, 0, fmt.Errorf("reading candidates: %w", err)
	}
	// Sent together: with a round trip for each, 10,000 alerts that end at once
	// would take longer than a poll may.
	var b pgx.Batch
	for _, p := range pairs {
		b.Queue(`SELECT pg_advisory_xact_lock(hashtextextended($1 || '/' || $2, 0))`, p.source, p.fp)
		b.Queue(upd, updArgs(p.source, p.fp)...).Exec(func(tag pgconn.CommandTag) error {
			resolved += tag.RowsAffected()
			return nil
		})
	}
	if err := tx.SendBatch(ctx, &b).Close(); err != nil {
		return 0, pair{}, 0, fmt.Errorf("locking and updating: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, pair{}, 0, fmt.Errorf("committing: %w", err)
	}
	if len(pairs) > 0 {
		last = pairs[len(pairs)-1]
	}
	return resolved, last, len(pairs), nil
}

// where returns the filter conditions on alerts a, each followed by " AND ",
// and their args.
func (f Filter) where() (string, []any) {
	var where []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	for _, c := range []struct{ col, v string }{
		{"source", f.Source},
		{"cluster", f.Cluster},
		{"alertname", f.Alertname},
		{"app", f.App},
		{"node", f.Node},
		{"fingerprint", f.Fingerprint},
	} {
		if c.v != "" {
			add("a."+c.col+"=$%d", c.v)
		}
	}
	for _, c := range []struct {
		cond string
		t    time.Time
	}{
		{"a.starts_at <= $%d", f.To},
		{"(a.ends_at IS NULL OR a.ends_at >= $%d)", f.From},
		{"a.starts_at >= $%d", f.StartedFrom},
		{"a.starts_at <= $%d", f.StartedTo},
	} {
		if !c.t.IsZero() {
			add(c.cond, c.t)
		}
	}
	if len(f.Severities) > 0 {
		args = append(args, f.Severities, nonNilSlice(f.KnownSeverities))
		where = append(where, fmt.Sprintf(
			"(a.severity = ANY($%[1]d) OR ('?' = ANY($%[1]d) AND NOT (a.severity = ANY($%[2]d))))", len(args)-1, len(args)))
	}
	if len(f.Labels) > 0 {
		add("a.labels @> $%d", f.Labels)
	}
	if len(f.SilencedBy) > 0 {
		add("a.status='firing' AND a.silenced_by && $%d", f.SilencedBy)
	}
	if f.Query != "" {
		add(`(a.alertname ILIKE $%[1]d OR a.app ILIKE $%[1]d OR a.node ILIKE $%[1]d
			OR a.labels::text ILIKE $%[1]d OR a.annotations::text ILIKE $%[1]d)`, "%"+likeEscaper.Replace(f.Query)+"%")
	}
	if !f.IncludeInhibited {
		where = append(where, notInhibited)
	}
	if f.HideSilenced {
		where = append(where, notSilenced)
	}
	if len(where) == 0 {
		return "", nil
	}
	return strings.Join(where, " AND ") + " AND ", args
}

// notInhibited is the condition on alerts a that drops inhibited rows: firing,
// suppressed and not silenced.
const notInhibited = "NOT (a.status='firing' AND a.state='suppressed' AND cardinality(a.silenced_by)=0)"

// notSilenced is the condition on alerts a that drops firing silenced rows.
const notSilenced = "NOT (a.status='firing' AND cardinality(a.silenced_by)>0)"

// likeEscaper escapes the LIKE wildcards with \, the default escape character.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// ResolvedCounts returns how many alerts ended after since, by raw severity.
func (s *Store) ResolvedCounts(ctx context.Context, since time.Time) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT severity, count(*) FROM alerts
		WHERE status='resolved' AND ends_at > $1 GROUP BY severity`, since)
	if err != nil {
		return nil, fmt.Errorf("querying resolved counts: %w", err)
	}
	out := map[string]int{}
	var severity string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&severity, &n}, func() error {
		out[severity] = n
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading resolved counts: %w", err)
	}
	return out, nil
}

// NoisyRow is an app of a namespace, or an alertname without app, that
// fired often.
type NoisyRow struct {
	Cluster   string `json:"cluster"`
	Namespace string `json:"namespace,omitempty"` // of the app: the same name elsewhere is another app
	App       string `json:"app"`                 // "" for an alertname row
	Alertname string `json:"alertname"`           // "" for an app row
	Count     int    `json:"count"`
}

// minNoisy is the fewest alerts that make a NoisyRow.
const minNoisy = 3

// Noisy returns up to limit rows with at least minNoisy alerts started after
// since, of any status, most first.
func (s *Store) Noisy(ctx context.Context, since time.Time, limit int) ([]NoisyRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT cluster,
			CASE WHEN app = '' THEN '' ELSE coalesce(labels->>'namespace', '') END, app,
			CASE WHEN app = '' THEN alertname ELSE '' END, count(*) FROM alerts
		WHERE starts_at > $1 GROUP BY 1, 2, 3, 4 HAVING count(*) >= $2 ORDER BY 5 DESC, 1, 2, 3, 4 LIMIT $3`,
		since, minNoisy, limit)
	if err != nil {
		return nil, fmt.Errorf("querying noisy alerts: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[NoisyRow])
	if err != nil {
		return nil, fmt.Errorf("reading noisy alerts: %w", err)
	}
	return out, nil
}

// Nearby returns up to limit alerts of a's cluster, whatever their status or
// state, oldest first: those that started in [from, to] and, unless a is an
// info alert or has no namespace, the info alerts of a's namespace active when
// a started, which InfoInhibitor stops holding back once a fires.
func (s *Store) Nearby(ctx context.Context, a Alert, from, to time.Time, limit int) ([]Alert, error) {
	cond, args := `a.starts_at BETWEEN $2 AND $3`, []any{a.Cluster, from, to, limit}
	if ns := a.Labels["namespace"]; ns != "" && a.Severity != "info" {
		// The literal 'info' lets the planner use alerts_info_idx.
		cond = `(` + cond + ` OR (a.severity='info' AND a.labels->>'namespace'=$5
			AND a.starts_at <= $6 AND (a.ends_at IS NULL OR a.ends_at >= $6)))`
		args = append(args, ns, a.StartsAt)
	}
	return s.queryAlerts(ctx, `SELECT `+alertColumns+` FROM `+alertFrom+`
		WHERE a.cluster=$1 AND `+cond+` ORDER BY a.starts_at, a.id LIMIT $4`, args)
}

// StartedByCluster counts the alerts that started in [from, to], by cluster:
// in cluster all of them, elsewhere inhibited ones aside. A cluster without
// such alerts is not in the map.
func (s *Store) StartedByCluster(ctx context.Context, cluster string, from, to time.Time) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT a.cluster, count(*) FROM alerts a
		WHERE a.starts_at BETWEEN $2 AND $3 AND (a.cluster=$1 OR `+notInhibited+`) GROUP BY a.cluster`,
		cluster, from, to)
	if err != nil {
		return nil, fmt.Errorf("counting alerts started by cluster: %w", err)
	}
	out := map[string]int{}
	var name string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&name, &n}, func() error {
		out[name] = n
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading alerts started by cluster: %w", err)
	}
	return out, nil
}

// Earlier returns up to limit alerts that started before a, newest first, with
// a's cluster and alertname and a's app in a's namespace; without an app, a's
// node; without either, a's fingerprint.
func (s *Store) Earlier(ctx context.Context, a Alert, limit int) ([]Alert, error) {
	where, args := earlierWhere(a)
	args = append(args, limit)
	return s.queryAlerts(ctx, `SELECT `+alertColumns+` FROM `+alertFrom+` WHERE `+where+`
		ORDER BY a.starts_at DESC, a.id DESC LIMIT $`+strconv.Itoa(len(args)), args)
}

// EarlierStats sums up every alert Earlier matches, without its limit.
type EarlierStats struct {
	Count         int
	Resolved      int   // known to have ended: not those whose source was removed
	MedianSeconds int64 // how long the Resolved ones lasted whose end is known, 0 when none
}

// EarlierStats sums up the alerts that started before a, matched as by Earlier.
func (s *Store) EarlierStats(ctx context.Context, a Alert) (EarlierStats, error) {
	where, args := earlierWhere(a)
	var st EarlierStats
	var median float64
	const ended = `a.status='resolved' AND a.resolved_by IS DISTINCT FROM 'source_removed'`
	// Of an alert closed long after it was last seen ends_at is no end: its
	// source was silent. The UI reads it so too (endKnown in web/src/lib/feed.ts).
	const known = ended + ` AND (a.resolved_by='am' OR a.updated_at - a.ends_at <= interval '15 minutes')`
	err := s.pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE `+ended+`),
		COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM a.ends_at - a.starts_at)::float8) FILTER (WHERE `+known+`), 0)
		FROM alerts a WHERE `+where, args...).Scan(&st.Count, &st.Resolved, &median)
	if err != nil {
		return EarlierStats{}, fmt.Errorf("summing up earlier alerts: %w", err)
	}
	st.MedianSeconds = int64(median)
	return st, nil
}

// earlierWhere is the condition on alerts a, with its args, that selects the
// alerts started before a with a's cluster, alertname and app in a's
// namespace (any namespace when a has none), else node, else fingerprint.
func earlierWhere(a Alert) (string, []any) {
	col, v := "fingerprint", a.Fingerprint
	switch {
	case a.App != "":
		col, v = "app", a.App
	case a.Node != "":
		col, v = "node", a.Node
	}
	where := `a.cluster=$1 AND a.alertname=$2 AND a.` + col + `=$3 AND a.starts_at < $4`
	args := []any{a.Cluster, a.Alertname, v, a.StartsAt}
	// The same app name in another namespace is another app.
	if ns := a.Labels["namespace"]; col == "app" && ns != "" {
		where += ` AND a.labels->>'namespace'=$5`
		args = append(args, ns)
	}
	return where, args
}

// maxFirings caps the rows Firings returns.
const maxFirings = 100

// Firings returns up to maxFirings rows of fingerprint that started before
// before (zero: no bound), whatever their status or state, newest first: those
// of source, or of every source when source is "".
func (s *Store) Firings(ctx context.Context, source, fingerprint string, before time.Time) ([]Alert, error) {
	where, args := firingsWhere(source, fingerprint)
	if !before.IsZero() {
		args = append(args, before)
		where += fmt.Sprintf(` AND a.starts_at < $%d`, len(args))
	}
	return s.queryAlerts(ctx, `SELECT `+alertColumns+` FROM `+alertFrom+` WHERE `+where+`
		ORDER BY a.starts_at DESC, a.id DESC LIMIT `+strconv.Itoa(maxFirings), args)
}

// CountFirings counts every row Firings would return without its bound and cap.
func (s *Store) CountFirings(ctx context.Context, source, fingerprint string) (int, error) {
	where, args := firingsWhere(source, fingerprint)
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM alerts a WHERE `+where, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting firings: %w", err)
	}
	return n, nil
}

// firingsWhere is the condition on alerts a, with its args, that selects the
// rows of fingerprint in source, or in every source when source is "".
func firingsWhere(source, fingerprint string) (string, []any) {
	// ponytail: no index on fingerprint alone; with source "" Postgres 18 skip-scans
	// the UNIQUE (source, fingerprint, starts_at) index over the few sources. Add
	// one on (fingerprint, starts_at) if sources ever number in the hundreds.
	if source == "" {
		return `a.fingerprint=$1`, []any{fingerprint}
	}
	return `a.fingerprint=$1 AND a.source=$2`, []any{fingerprint, source}
}

var fingerprintRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ValidFingerprint reports whether fp is an Alertmanager fingerprint: 16
// lowercase hex digits.
func ValidFingerprint(fp string) bool { return fingerprintRE.MatchString(fp) }

// StartsOf returns when the alerts of cluster named alertname started in [from, to).
func (s *Store) StartsOf(ctx context.Context, cluster, alertname string, from, to time.Time) ([]time.Time, error) {
	rows, err := s.pool.Query(ctx, `SELECT starts_at FROM alerts
		WHERE cluster=$1 AND alertname=$2 AND starts_at >= $3 AND starts_at < $4`, cluster, alertname, from, to)
	if err != nil {
		return nil, fmt.Errorf("querying starts: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return nil, fmt.Errorf("reading starts: %w", err)
	}
	return out, nil
}
