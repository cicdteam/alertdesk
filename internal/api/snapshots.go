// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

type snapshotBody struct {
	ID      int64           `json:"id"`
	Status  string          `json:"status"`
	TakenAt time.Time       `json:"taken_at"`
	Data    json.RawMessage `json:"data"`
}

type snapshotResponse struct {
	Status        store.SnapshotStatus `json:"status"`
	QueuePosition int                  `json:"queue_position"`
	Snapshot      *snapshotBody        `json:"snapshot,omitempty"`
}

func alertID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return 0, false
	}
	return id, true
}

// getSnapshot answers with the snapshot state; opening a pending alert
// promotes its job (done by SnapshotOf).
func getSnapshot(rd Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := alertID(w, r)
		if !ok {
			return
		}
		v, err := rd.SnapshotOf(r.Context(), id)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		if err != nil {
			internalError(w, r, err)
			return
		}
		resp := snapshotResponse{Status: v.Status, QueuePosition: v.QueuePosition}
		if s := v.Snapshot; s != nil {
			resp.Snapshot = &snapshotBody{ID: s.ID, Status: string(s.Status), TakenAt: s.TakenAt, Data: s.Data}
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func requeueSnapshot(rd Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := alertID(w, r)
		if !ok {
			return
		}
		switch err := rd.RequeueSnapshot(r.Context(), id); {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "not found")
		case errors.Is(err, store.ErrConflict):
			writeError(w, http.StatusConflict, "snapshot already pending")
		case err != nil:
			internalError(w, r, err)
		default:
			writeJSON(w, http.StatusAccepted, map[string]string{"status": "pending"})
		}
	}
}

type clusterBody struct {
	Name        string     `json:"name"`
	Kubernetes  bool       `json:"kubernetes"`
	Failures    int        `json:"failures"`
	OpenUntil   *time.Time `json:"open_until,omitempty"`
	LastOKAt    *time.Time `json:"last_ok_at,omitempty"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
}

// listClusters lists every configured cluster, with its breaker state if any.
func listClusters(cfg *config.Config, rd Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rows, err := rd.ClusterStatuses(r.Context())
		if err != nil {
			internalError(w, r, err)
			return
		}
		byName := make(map[string]store.ClusterStatus, len(rows))
		for _, c := range rows {
			byName[c.Cluster] = c
		}
		out := make([]clusterBody, 0, len(cfg.Clusters))
		for _, cl := range cfg.Clusters {
			c := byName[cl.Name]
			out = append(out, clusterBody{
				Name: cl.Name, Kubernetes: cl.Kubernetes != nil, Failures: c.Failures,
				OpenUntil: c.OpenUntil, LastOKAt: c.LastOKAt, LastErrorAt: c.LastErrorAt, LastError: c.LastError,
			})
		}
		writeJSON(w, http.StatusOK, out)
	}
}
