//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

// Package ai_compute contains GSI integration tests for the AI window
// aggregate functions: AI_COMPUTE and AI_RERANK.
package ai_compute

import (
	"testing"

	"github.com/couchbase/query/test/gsi"
)

func runStmt(mockServer *gsi.MockServer, q string) *gsi.RunResult {
	return gsi.RunStmt(mockServer, q)
}

// AI_COMPUTE and AI_RERANK need QUERY_EXTERNAL_ACCESS, which the bucket owners
// that runStmt runs as do not have.
func runAdminStmt(mockServer *gsi.MockServer, q string) *gsi.RunResult {
	return gsi.RunAdminStmt(mockServer, q)
}

func runMatch(filename string, prepared, explain bool, qc *gsi.MockServer, t *testing.T) {
	gsi.RunMatch(filename, prepared, explain, qc, t)
}

func start_cs() *gsi.MockServer {
	return gsi.Start_cs(true)
}
