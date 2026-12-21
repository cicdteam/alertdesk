// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package kube

import (
	"encoding/pem"
	"net/http/httptest"
)

func pemCert(srv *httptest.Server) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}
