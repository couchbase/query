//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"strings"
	"testing"

	"github.com/couchbase/query/value"
)

type ddlContext struct {
	Context
	results map[string]string // start of the statement -> result
	run     []string
}

func (this *ddlContext) EvaluateStatement(statement string, _ map[string]value.Value, _ value.Values, _, _, _ bool, _ string) (
	value.Value, uint64, error) {

	this.run = append(this.run, statement)
	for start, result := range this.results {
		if strings.HasPrefix(statement, start) {
			return value.NewValue([]byte(result)), 0, nil
		}
	}
	return value.EMPTY_ARRAY_VALUE, 0, nil
}

// MB-77040 MB-77041: the statements can be run
func TestExtractDDL(t *testing.T) {
	context := &ddlContext{results: map[string]string{
		"SELECT DISTINCT RAW name": `["b"]`,
		"SELECT RAW name FROM":     `["s"]`,
		"SELECT name, maxTTL":      `[{"name":"c1"},{"name":"c2","maxTTL":3600},{"name":"c3","maxTTL":-1}]`,
	}}
	with := value.NewValue(map[string]interface{}{"flags": _COLLECTION_INFO | _INDEX_INFO})
	res, err := NewExtractDDL(NewConstant("b"), NewConstant(with)).Evaluate(nil, context)
	expected := "[\"CREATE COLLECTION `b`.`s`.`c1`;\",\"CREATE COLLECTION `b`.`s`.`c2` WITH {'maxTTL':3600};\"," +
		"\"CREATE COLLECTION `b`.`s`.`c3` WITH {'maxTTL':-1};\"]"
	if err != nil || res.String() != expected {
		t.Errorf("got %v (%v), expected %s", res, err, expected)
	}
	for _, statement := range context.run {
		if strings.Contains(statement, "system:indexes") {
			if !strings.Contains(statement, "PRIMARY") || strings.Contains(statement, "REPLACE(") {
				t.Errorf("no PRIMARY, or changed quotes in the condition: %s", statement)
			}
			return
		}
	}
	t.Errorf("no statement for the indexes: %v", context.run)
}
