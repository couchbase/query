//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression_test

import (
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/value"
)

func parseFusion(t *testing.T, text string) expression.Expression {
	expr, err := parser.Parse(text)
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return expr
}

func evalFusion(expr expression.Expression, item interface{}) (value.Value, error) {
	return expr.Evaluate(value.NewValue(item), expression.NewIndexContext())
}

// "id" or "score" of each result
func fusionFields(rv value.Value, name string) []interface{} {
	var res []interface{}
	for i := 0; ; i++ {
		v, ok := rv.Index(i)
		if !ok {
			return res
		}
		f, _ := v.Field(name)
		res = append(res, f.Actual())
	}
}

func fusionIds(prefix string, n int) []interface{} {
	rv := make([]interface{}, n)
	for i := range rv {
		rv[i] = map[string]interface{}{"id": fmt.Sprintf("%s%d", prefix, i)}
	}
	return rv
}

// the function is shared by concurrent executions of the plan
func TestReciprocalFusionConcurrent(t *testing.T) {
	expr := parseFusion(t, "RECIPROCAL_FUSION({'limit': l}, a, a)")
	var wg sync.WaitGroup
	for c := 1; c <= 8; c++ {
		wg.Add(1)
		go func(c int) {
			defer wg.Done()
			prefix := fmt.Sprintf("c%d_", c)
			item := map[string]interface{}{"a": fusionIds(prefix, 10), "l": c}
			for i := 0; i < 2000; i++ {
				rv, err := evalFusion(expr, item)
				if err != nil {
					t.Errorf("client %d: %v", c, err)
					return
				}
				ids := fusionFields(rv, "id")
				if len(ids) != c {
					t.Errorf("client %d: %d results", c, len(ids))
					return
				}
				for j, id := range ids {
					if id != fmt.Sprintf("%s%d", prefix, j) {
						t.Errorf("client %d: result %d is %v", c, j, id)
						return
					}
				}
			}
		}(c)
	}
	wg.Wait()
}

// an error must not be returned by later evaluations
func TestReciprocalFusionAfterError(t *testing.T) {
	expr := parseFusion(t, "RECIPROCAL_FUSION({}, a, b)")
	good := map[string]interface{}{"a": fusionIds("a", 1), "b": fusionIds("b", 1)}
	bad := map[string]interface{}{"a": array(map[string]interface{}{"x": 1}), "b": 5}
	for i := 0; i < 3; i++ {
		// the error of the first argument, whichever is evaluated first
		_, err := evalFusion(expr, bad)
		if e, ok := err.(errors.Error); !ok || !e.ContainsText("'1' results") {
			t.Fatalf("unexpected error: %v", err)
		}
		if rv, err := evalFusion(expr, good); err != nil || len(fusionFields(rv, "id")) != 2 {
			t.Fatalf("got %v, %v", rv, err)
		}
	}
}

type panicExpr struct {
	expression.Expression
}

func (this *panicExpr) Evaluate(item value.Value, context expression.Context) (value.Value, error) {
	panic("test")
}

// results of an argument must not be left out silently
func TestReciprocalFusionArgPanic(t *testing.T) {
	ids := expression.NewConstant(fusionIds("a", 1))
	expr := expression.NewReciprocalFusion(expression.NewConstant(map[string]interface{}{}), ids,
		&panicExpr{expression.NewIdentifier("x")})
	rv, err := evalFusion(expr, map[string]interface{}{})
	if e, ok := err.(errors.Error); !ok || e.Code() != errors.E_EXECUTION_PANIC {
		t.Fatalf("got %v, %v", rv, err)
	}
}

func TestReciprocalFusionArgsOptions(t *testing.T) {
	item := map[string]interface{}{"a": fusionIds("a", 1), "b": fusionIds("b", 1)}
	for _, args := range []string{"[]", "[{'weight': 1}]", "[{'weight': 1}, {'weight': 2}]"} {
		rv, err := evalFusion(parseFusion(t, "RECIPROCAL_FUSION({'args': "+args+"}, a, b)"), item)
		if err != nil || len(fusionFields(rv, "id")) != 2 {
			t.Errorf("%s: got %v, %v", args, rv, err)
		}
	}
	for _, args := range []string{"[{'weight': 1}, {'weight': 2}, {'weight': 3}]", "[{}, {}, {}]"} {
		rv, err := evalFusion(parseFusion(t, "RECIPROCAL_FUSION({'args': "+args+"}, a, b)"), item)
		if e, ok := err.(errors.Error); !ok || !e.ContainsText("'args' must not have more than 2 entries") {
			t.Errorf("%s: got %v, %v", args, rv, err)
		}
	}
}

// limit is only an upper bound, memory must depend on the number of results
func TestReciprocalFusionLimit(t *testing.T) {
	item := map[string]interface{}{"a": fusionIds("a", 2), "b": fusionIds("a", 3)}
	for limit, expected := range map[int]int{1: 1, 3: 3, 4: 3, 1000000000000000000: 3} {
		rv, err := evalFusion(parseFusion(t, fmt.Sprintf("RECIPROCAL_FUSION({'limit': %d}, a, b)", limit)), item)
		if err != nil || len(fusionFields(rv, "id")) != expected {
			t.Errorf("limit %d: got %v, %v", limit, rv, err)
		}
	}
}

func TestReciprocalFusionScores(t *testing.T) {
	sigmoid := func(v float64) float64 { return 1.0 / (1.0 + math.Exp(-v)) }
	tests := []struct {
		scorer, arg string
		scores      []interface{} // of a, b, c, ...
		expected    []float64     // in the order of the result
		ids         string
	}{
		{"max", "", array(-5, -1, -3), []float64{-1, -3, -5}, "bca"},
		{"max", "", array(0, -1), []float64{0, -1}, "ab"},
		{"max", "", array(1, 5, -3), []float64{5, 1, -3}, "bac"},
		{"min", "", array(-5, -1, -3), []float64{-1, -3, -5}, "bca"},
		{"sum", "'normalization': 'minMaxScaler'", array(-1, -3, -5), []float64{1, 0.5, 0}, "abc"},
		{"sum", "'normalization': 'minMaxScaler'", array(5, 3, 1), []float64{1, 0.5, 0}, "abc"},
		{"sum", "'normalization': 'minMaxScaler'", array(1, 0, -1), []float64{1, 0.5, 0}, "abc"},
		{"sum", "'normalization': 'minMaxScaler'", array(-3, -3), []float64{0, 0}, ""},
		{"sum", "'normalization': 'minMaxScaler'", array(0, 0), []float64{0, 0}, ""},
		{"sum", "'normalization': 'minMaxScaler'", array(3, 3), []float64{0, 0}, ""},
		{"sum", "'normalization': 'sigmoid'", array(-4, -1), []float64{sigmoid(-0.25), sigmoid(-1)}, "ba"},
		{"sum", "'normalization': 'sigmoid'", array(1, -4), []float64{sigmoid(0.25), sigmoid(-1)}, "ab"},
		// no jump when the largest score changes sign
		{"sum", "'normalization': 'sigmoid'", array(0, -5), []float64{0.5, sigmoid(-1)}, "ab"},
		{"sum", "'normalization': 'sigmoid'", array(1e-12, -5), []float64{0.5, sigmoid(-1)}, "ab"},
		{"sum", "'normalization': 'sigmoid'", array(4, 2), []float64{sigmoid(1), sigmoid(0.5)}, "ab"},
		{"sum", "'normalization': 'sigmoid'", array(0, 0), []float64{0.5, 0.5}, ""},
	}
	for _, test := range tests {
		rows := make([]interface{}, len(test.scores))
		for i, s := range test.scores {
			rows[i] = map[string]interface{}{"id": string(rune('a' + i)), "score": s}
		}
		arg := "{'isScore': true, " + test.arg + "}"
		if test.arg == "" {
			arg = "{'isScore': true}"
		}
		text := fmt.Sprintf("RECIPROCAL_FUSION({'scorer': '%s', 'score': true, 'args': [%s]}, a, [])", test.scorer, arg)
		rv, err := evalFusion(parseFusion(t, text), map[string]interface{}{"a": rows})
		if err != nil {
			t.Errorf("%s %v: %v", text, test.scores, err)
			continue
		}
		scores := fusionFields(rv, "score")
		ids := fmt.Sprint(fusionFields(rv, "id")...)
		if len(scores) != len(test.expected) || (test.ids != "" && ids != test.ids) {
			t.Errorf("%s %v: got %v", text, test.scores, rv)
			continue
		}
		for i, s := range scores {
			if math.Abs(value.AsNumberValue(value.NewValue(s)).Float64()-test.expected[i]) > 1e-9 {
				t.Errorf("%s %v: got %v, expected %v", text, test.scores, scores, test.expected)
				break
			}
		}
	}

	// aggregator: same id more than once in a result
	expr := parseFusion(t, "RECIPROCAL_FUSION({'scorer': 'sum', 'score': true, "+
		"'args': [{'isScore': true, 'aggregator': 'max'}]}, a, [])")
	rv, err := evalFusion(expr, map[string]interface{}{"a": array(map[string]interface{}{"id": "a", "score": -4},
		map[string]interface{}{"id": "a", "score": -2})})
	if err != nil || fmt.Sprint(fusionFields(rv, "score")...) != "-2" {
		t.Errorf("aggregator: got %v, %v", rv, err)
	}
}

// the order must not depend on the evaluation, e.g. with limit the ids would change
func TestReciprocalFusionTies(t *testing.T) {
	// all have the same score
	expr := parseFusion(t, "RECIPROCAL_FUSION({'scorer': 'sum', 'limit': 3}, a, [])")
	rows := make([]interface{}, 0, 10)
	for i := 9; i >= 0; i-- {
		rows = append(rows, map[string]interface{}{"id": fmt.Sprintf("a%d", i), "score": 1})
	}
	for i := 0; i < 50; i++ {
		rv, err := evalFusion(expr, map[string]interface{}{"a": rows})
		if err != nil {
			t.Fatalf("%v", err)
		}
		if ids := fusionFields(rv, "id"); fmt.Sprint(ids) != "[a0 a1 a2]" {
			t.Fatalf("got %v", ids)
		}
	}
}

// lower distance is better, dot is negative for similar vectors
func TestReciprocalFusionDistances(t *testing.T) {
	expr := parseFusion(t, "RECIPROCAL_FUSION({'scorer': 'sum', 'score': true}, a, [])")
	for _, test := range []struct{ distances, scores []interface{} }{
		{array(0, 1, 4), array(1, 0.75, 0)},
		{array(0, 0), array(1, 1)},
		{array(-4, -2, -1), array(1, 0.5, 0.25)},
		{array(-4, 0), array(1, 0)},
		{array(-1, 0, 4), array(0.25, 0, -1)},
		{array(-4, 1, 2), array(1, -0.25, -0.5)},
	} {
		rows := make([]interface{}, len(test.distances))
		for i, d := range test.distances {
			rows[i] = map[string]interface{}{"id": string(rune('a' + i)), "score": d}
		}
		rv, err := evalFusion(expr, map[string]interface{}{"a": rows})
		if err != nil || fmt.Sprint(fusionFields(rv, "score")) != fmt.Sprint(test.scores) ||
			fmt.Sprint(fusionFields(rv, "id")...) != "abc"[:len(rows)] {
			t.Errorf("%v: got %v, %v", test.distances, rv, err)
		}
	}
}
