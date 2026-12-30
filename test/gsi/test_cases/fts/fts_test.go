//  Copyright 2017-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package n1qlFts

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// Basic test on cobering indexes
func TestN1qlFts(t *testing.T) {

	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" || !isFTSPresent() {
		return
	}

	qc := start_cs()

	// Also clean up when the test fails. Delete by key: that doesn't need an index, which may be what failed.
	defer func() {
		rr := runStmt(qc, `DELETE FROM product USE KEYS ["product0_n1qlfts", "product1_n1qlfts", "product10_n1qlfts",
			"product100_n1qlfts"]`)
		if rr.Err != nil {
			t.Errorf("did not expect err %s", rr.Err.Error())
		}
		runStmt(qc, "drop primary index on product")
		if err := deleteFTSIndex(); err != nil {
			t.Errorf("did not expect err %s", err.Error())
		}
	}()

	fmt.Println("\n\nInserting values into Bucket for N1QL FTS integration test \n\n ")
	runMatch("insert.json", false, false, qc, t)

	runStmt(qc, "create primary index on product")

	err := setupftsIndex()
	if err != nil {
		t.Logf("did not expect err %s", err.Error())
	}

	time.Sleep(time.Second * 1)

	runMatch("case_fts.json", false, false, qc, t)
}
