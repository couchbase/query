//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plan

import (
	"encoding/json"
	"testing"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/parser"
)

// A plan with EXCLUDE from another node must not be used, it is prepared again: see UnmarshalJSON()
func TestProjectExclude(t *testing.T) {
	for _, test := range []struct {
		exclude string
		ok      bool
	}{
		{"", true},
		{"(`d`.`a`)", false},
		{"((`d`.`hide`) || \"\")", false},
	} {
		var exclude expression.Expressions
		if test.exclude != "" {
			expr, err := parser.Parse(test.exclude)
			if err != nil {
				t.Fatalf("%s: %v", test.exclude, err)
			}
			exclude = expression.Expressions{expr}
		}
		projection := algebra.NewProjection(false, algebra.ResultTerms{algebra.NewResultTerm(nil, true, "")}, exclude)
		b, err := json.Marshal(NewInitialProject(projection, 0, 0, 0, 0, false, nil, false))
		if err != nil {
			t.Fatalf("%s: marshal: %v", test.exclude, err)
		}
		if err = json.Unmarshal(b, &InitialProject{}); (err == nil) != test.ok {
			t.Errorf("%s: unmarshal: %v", test.exclude, err)
		}
	}
}
