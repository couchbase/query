//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package http

import (
	"net/http"
	"path/filepath"
	"testing"
)

func TestQueryLogFilePath(t *testing.T) {
	logDir := filepath.Clean("/opt/couchbase/var/lib/couchbase/logs")

	served := map[string]string{
		"":                                 "query.log",
		"query.log":                        "query.log",
		"query.log.1":                      "query.log.1",
		"./query.log":                      "query.log",
		"query_ffdc_manual_x_1234_2026.gz": "query_ffdc_manual_x_1234_2026.gz",
		"query.log.1/../query.log":         "query.log",
		"sub/../query_ffdc_sig_a_1_2.gz":   "query_ffdc_sig_a_1_2.gz",
	}
	for param, want := range served {
		got, status, err := queryLogFilePath(logDir, param)
		if err != nil || status != http.StatusOK {
			t.Errorf("%q: unexpected error: %v (status %d)", param, err, status)
		} else if got != filepath.Join(logDir, want) {
			t.Errorf("%q: got %q, want %q", param, got, filepath.Join(logDir, want))
		}
	}

	rejected := map[string]int{
		"memcached.log.000000.txt":           http.StatusForbidden,
		"debug.log":                          http.StatusForbidden,
		"query.log/../memcached.log":         http.StatusForbidden,
		"query_ffdc":                         http.StatusForbidden,
		"query_ffdcx_a":                      http.StatusForbidden,
		"QUERY.LOG":                          http.StatusForbidden,
		"query.logx":                         http.StatusForbidden,
		"../../config/config.dat":            http.StatusBadRequest,
		"query.log.1/../../../../etc/passwd": http.StatusBadRequest,
		"sub/query.log":                      http.StatusBadRequest,
		"/etc/passwd":                        http.StatusBadRequest,
		"..":                                 http.StatusBadRequest,
		".":                                  http.StatusBadRequest,
	}
	for param, want := range rejected {
		if got, status, err := queryLogFilePath(logDir, param); err == nil {
			t.Errorf("%q: expected rejection, got %q", param, got)
		} else if status != want {
			t.Errorf("%q: got status %d, want %d", param, status, want)
		}
	}
}
