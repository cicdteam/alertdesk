// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// maxAlerts bounds the alerts read from one answer of an Alertmanager peer or
// from one webhook body. The size of the text alone does not bound the memory:
// a few bytes of JSON make an alert or a label of a few hundred. So each alert
// is also trimmed to its limits as soon as it is read.
const maxAlerts = 10_000

var errTooManyAlerts = fmt.Errorf("more than %d alerts", maxAlerts)

// decodeAlerts reads the JSON array of alerts dec stands at, one by one, up to
// maxAlerts; convert makes the alert of an element. With an error it returns
// the alerts read before it.
func decodeAlerts[T any](dec *json.Decoder, convert func(T) amAlert) ([]amAlert, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok == nil {
		return nil, nil // null
	}
	if tok != json.Delim('[') {
		return nil, errors.New("alerts are not a JSON array")
	}
	var out []amAlert
	for dec.More() {
		if len(out) == maxAlerts {
			return out, errTooManyAlerts
		}
		var v T
		if err := dec.Decode(&v); err != nil {
			return out, err
		}
		a := convert(v)
		a.trim()
		out = append(out, a)
	}
	_, err = dec.Token() // the closing bracket, or what cut the array short
	return out, err
}

// alertList is a JSON array of at most maxAlerts alerts.
type alertList []amAlert

func (l *alertList) UnmarshalJSON(b []byte) error {
	alerts, err := decodeAlerts(json.NewDecoder(bytes.NewReader(b)), func(a amAlert) amAlert { return a })
	*l = alerts
	return err
}
