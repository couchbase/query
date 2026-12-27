//  Copyright 2023-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package ss_functions

import (
	"os"
	"strings"
	"testing"

	"github.com/couchbase/query/test/gsi"
)

func TestSequences(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()

	runMatch("case_seq.json", false, false, qc, t)

	if err := gsi.DeleteTransactionDocs(qc, "orders"); err != nil {
		t.Errorf("did not expect err %s", err.Error())
	}
}
