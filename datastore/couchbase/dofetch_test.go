//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"fmt"
	"testing"

	"github.com/couchbase/gomemcached"
	"github.com/couchbase/query/value"
)

func fetchProjected(doc string, dataType uint8, projection []string) value.AnnotatedValue {
	res := &gomemcached.MCResponse{Body: []byte(doc), DataType: dataType}
	return doFetch("k", "default:b", res, nil, projection, false)
}

// checks that val holds exactly the projected fields of doc, as a full parse of it has them
func checkProjected(t *testing.T, what string, val value.AnnotatedValue, doc string, projection []string) {
	t.Helper()
	full := value.NewValue([]byte(doc))
	want := 0
	for _, p := range projection {
		w, wok := full.Field(p)
		g, gok := val.Field(p)
		if wok != gok {
			t.Fatalf("%s: %s, field %q: present %v, expected %v", what, doc, p, gok, wok)
		}
		if wok {
			want++
			if !g.EquivalentTo(w) {
				t.Fatalf("%s: %s, field %q: %v, expected %v", what, doc, p, g, w)
			}
		}
	}
	if n := len(val.Fields()); n != want {
		t.Fatalf("%s: %s: %d fields %v, expected %d", what, doc, n, val.Fields(), want)
	}
}

// doFetch gives the projected fields of a document whether json.FindKeys reads it or the ScanState loop does
func TestDoFetchProjection(t *testing.T) {
	many := make([]string, _MAX_FIND_KEYS+1)
	for i := range many {
		many[i] = fmt.Sprintf("f%d", i)
	}
	cases := []struct {
		doc        string
		projection []string
	}{
		// what FindKeys reads: fields skipped over, missing ones, nested and string values that look like JSON
		{`{"a":1,"big":{"x":[1,2,{"y":"}"}]},"c":"s","d":null}`, []string{"a", "c", "e"}},
		{`{"a":{"b":[true,false]},"c":"x\u00e9\"y","d":-1.5e3}`, []string{"d", "a", "c"}},
		{`{}`, []string{"a"}},
		{`{"a":[],"b":{}}`, []string{"b"}},

		// what FindKeys can't be sure of, and leaves to ScanState: an escaped key
		{`{"n\u0061me":1,"b":2,"c":3}`, []string{"name", "c"}},

		// more fields than FindKeys looks for
		{`{"f0":0,"f3":3,"x":{"f1":1},"f16":16}`, many},
	}
	for _, c := range cases {
		checkProjected(t, "JSON", fetchProjected(c.doc, gomemcached.DatatypeFlagJSON, c.projection), c.doc, c.projection)

		// not flagged JSON by KV: always the ScanState loop
		checkProjected(t, "not JSON", fetchProjected(c.doc, 0, c.projection), c.doc, c.projection)
	}
}

// in the ScanState loop a repeated field counts once, so the loop doesn't stop before reaching the other fields. Which
// value of a repeated field a document gives isn't settled (KV sub-doc and a lazily parsed value's Field give the first,
// a full parse the last), so this only checks that it is one of them
func TestDoFetchRepeatedField(t *testing.T) {
	// FindKeys leaves a document with any escaped key to the ScanState loop; it reads the other when flagged JSON
	for _, doc := range []string{`{"n\u0061me":0,"a":1,"a":3,"b":2}`, `{"x":0,"a":1,"a":3,"b":2}`} {
		for _, dataType := range []uint8{gomemcached.DatatypeFlagJSON, 0} {
			val := fetchProjected(doc, dataType, []string{"a", "b"})
			if a, _ := val.Field("a"); !a.EquivalentTo(value.NewValue(1)) && !a.EquivalentTo(value.NewValue(3)) {
				t.Fatalf("%s, data type %d: a is %v, expected 1 or 3", doc, dataType, a)
			}
			if b, ok := val.Field("b"); !ok || !b.EquivalentTo(value.NewValue(2)) {
				t.Fatalf("%s, data type %d: b is %v (present %v), expected 2", doc, dataType, b, ok)
			}
		}
	}
}

// with no projection, the whole document
func TestDoFetchWholeDocument(t *testing.T) {
	doc := `{"a":1,"b":{"c":[1,2]}}`
	val := fetchProjected(doc, gomemcached.DatatypeFlagJSON, nil)
	if !val.EquivalentTo(value.NewValue([]byte(doc))) {
		t.Fatalf("got %v, expected %s", val, doc)
	}
	if id, _ := val.GetId().(string); id != "k" {
		t.Fatalf("id %v", val.GetId())
	}
}
