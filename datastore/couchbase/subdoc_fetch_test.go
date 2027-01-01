//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"encoding/binary"
	"testing"

	"github.com/couchbase/gomemcached"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/value"
)

type subDocResult struct {
	status gomemcached.Status
	value  string
}

// a sub-doc multi-lookup response body: for each lookup, a 2 byte status, a 4 byte value length and the value
func subDocResponse(results ...subDocResult) *gomemcached.MCResponse {
	var body []byte
	for _, r := range results {
		var hdr [6]byte
		binary.BigEndian.PutUint16(hdr[0:], uint16(r.status))
		binary.BigEndian.PutUint32(hdr[2:], uint32(len(r.value)))
		body = append(body, hdr[:]...)
		body = append(body, r.value...)
	}
	return &gomemcached.MCResponse{Body: body, Cas: 1}
}

func TestGetSubDocFetchResults(t *testing.T) {
	projection := []string{"name", "street"}
	doc := `{"name":"n1","street":"s1","body":"b1"}`
	text := "plain text, not JSON"

	// KV statuses of lookups that fail although the field may exist
	pathInvalid := gomemcached.Status(0xc2) // SubdocPathEinval
	pathTooBig := gomemcached.Status(0xc3)  // SubdocPathE2big
	docTooDeep := gomemcached.Status(0xc4)  // SubdocDocE2deep

	tests := []struct {
		name     string
		response *gomemcached.MCResponse
		fullGet  bool              // whether the whole document must be got instead
		expected map[string]string // field -> expected JSON; fields not listed must be missing
	}{
		{"all found", subDocResponse(
			subDocResult{gomemcached.SUCCESS, `"n1"`},
			subDocResult{gomemcached.SUCCESS, `"s1"`}),
			false, map[string]string{"name": `"n1"`, "street": `"s1"`}},
		{"all found, then whole document", subDocResponse(
			subDocResult{gomemcached.SUCCESS, `"n1"`},
			subDocResult{gomemcached.SUCCESS, `"s1"`},
			subDocResult{gomemcached.SUCCESS, doc}),
			false, map[string]string{"name": `"n1"`, "street": `"s1"`}},
		{"first not found", subDocResponse(
			subDocResult{gomemcached.SUBDOC_PATH_NOT_FOUND, ""},
			subDocResult{gomemcached.SUCCESS, `"s1"`}),
			false, map[string]string{"street": `"s1"`}},
		{"last not found", subDocResponse(
			subDocResult{gomemcached.SUCCESS, `"n1"`},
			subDocResult{gomemcached.SUBDOC_PATH_NOT_FOUND, ""}),
			false, map[string]string{"name": `"n1"`}},
		{"path mismatch", subDocResponse(
			subDocResult{gomemcached.SUBDOC_PATH_MISMATCH, ""},
			subDocResult{gomemcached.SUBDOC_PATH_MISMATCH, ""}),
			false, map[string]string{}},
		{"not JSON", subDocResponse(
			subDocResult{gomemcached.SUBDOC_DOC_NOT_JSON, ""},
			subDocResult{gomemcached.SUBDOC_DOC_NOT_JSON, ""}),
			false, map[string]string{}},
		{"not JSON, then whole document", subDocResponse(
			subDocResult{gomemcached.SUBDOC_DOC_NOT_JSON, ""},
			subDocResult{gomemcached.SUBDOC_DOC_NOT_JSON, ""},
			subDocResult{gomemcached.SUCCESS, text}),
			false, map[string]string{}},
		{"document too deep", subDocResponse(
			subDocResult{gomemcached.SUCCESS, `"n1"`},
			subDocResult{docTooDeep, ""}),
			true, nil},
		{"path invalid", subDocResponse(
			subDocResult{pathInvalid, ""},
			subDocResult{gomemcached.SUCCESS, `"s1"`}),
			true, nil},
		{"path too big", subDocResponse(
			subDocResult{gomemcached.SUCCESS, `"n1"`},
			subDocResult{pathTooBig, ""}),
			true, nil},
		{"fewer results than lookups", subDocResponse(
			subDocResult{gomemcached.SUCCESS, `"n1"`}),
			true, nil},
		{"no results", subDocResponse(),
			true, nil},
		{"result header cut short", &gomemcached.MCResponse{Body: []byte{0, 0, 0, 0}},
			true, nil},
		{"value past the end", &gomemcached.MCResponse{Body: []byte{0, 0, 0, 0, 0, 100, 'a', 'b', 'c'}},
			true, nil},
	}

	for _, test := range tests {
		val, ok := getSubDocFetchResults("k1", "default:b1", test.response, projection, datastore.NULL_QUERY_CONTEXT)
		if test.fullGet {
			if ok || val != nil {
				t.Errorf("%s: expected the whole document to be got, got %v", test.name, val)
			}
			continue
		}
		if !ok || val == nil {
			t.Errorf("%s: expected a value, got the whole document to be got", test.name)
			continue
		}
		for _, f := range projection {
			fv, ok := val.Field(f)
			exp, want := test.expected[f]
			if !want {
				if ok && fv.Type() != value.MISSING {
					t.Errorf("%s: field %s expected missing, got %v", test.name, f, fv)
				}
				continue
			}
			if !ok || fv.Type() == value.MISSING {
				t.Errorf("%s: field %s expected %s, got missing", test.name, f, exp)
			} else if got := fv.String(); got != exp {
				t.Errorf("%s: field %s expected %s, got %s", test.name, f, exp, got)
			}
		}
		if val.GetId() != "k1" {
			t.Errorf("%s: expected id k1, got %v", test.name, val.GetId())
		}
	}
}

// MB-77042: a mutation writes the flags of the fetched document, so they are needed with the expiration
func TestXattrFetchFlags(t *testing.T) {
	docAttr := subDocResult{gomemcached.SUCCESS, `{"CAS":"0x1","exptime":1924992000,"flags":33554432,"deleted":false}`}
	doc := subDocResult{gomemcached.SUCCESS, `{"a":1}`}
	sync := subDocResult{gomemcached.SUCCESS, `{"r":1}`}
	none := subDocResult{gomemcached.SUBDOC_PATH_NOT_FOUND, ""}
	deleted := subDocResponse(docAttr, none)
	deleted.Status = gomemcached.SUBDOC_MULTI_PATH_FAILURE_DELETED
	for _, tc := range []struct {
		name                                  string
		paths                                 []string
		notAsked, exptimeAttr, expirationOnly bool
		response                              *gomemcached.MCResponse
		xattrs                                string
	}{
		{"expiration", []string{"$document"}, false, true, true, subDocResponse(docAttr, doc), `{"$document.exptime":1924992000}`},
		{"deleted", []string{"$document"}, false, true, true, deleted, ""},
		{"empty", []string{"$document"}, false, true, true, subDocResponse(docAttr, none), `{"$document.exptime":1924992000}`},
		{"xattr", []string{"$document", "_sync"}, true, false, false, subDocResponse(docAttr, sync, doc), `{"_sync":{"r":1}}`},
		{"both", []string{"$document", "_sync"}, false, true, false, subDocResponse(docAttr, sync, doc),
			`{"$document.exptime":1924992000,"_sync":{"r":1}}`},
	} {
		av := getSubDocXattrFetchResults("k", "default:b", tc.response, tc.paths, tc.notAsked, tc.exptimeAttr, tc.expirationOnly,
			datastore.NULL_QUERY_CONTEXT)
		if av == nil || tc.xattrs == "" {
			if av != nil || tc.xattrs != "" {
				t.Errorf("%s: got %v", tc.name, av)
			}
			continue
		}
		meta := av.GetMetaMap()
		if meta["flags"] != uint32(33554432) || meta["expiration"] != uint32(1924992000) {
			t.Errorf("%s: flags %v, expiration %v", tc.name, meta["flags"], meta["expiration"])
		}
		if x := value.NewValue(meta["xattrs"]).String(); x != tc.xattrs {
			t.Errorf("%s: xattrs %s, expected %s", tc.name, x, tc.xattrs)
		}
	}
}

func TestSubDocPathsSafe(t *testing.T) {
	tests := []struct {
		projection []string
		safe       bool
	}{
		{[]string{"name"}, true},
		{[]string{"name", "street", "first name", "_id-2", "café", "名前"}, true},
		{[]string{"a.b"}, false},
		{[]string{"x[0]"}, false},
		{[]string{"a]"}, false},
		{[]string{"a`b"}, false},
		{[]string{`a"b`}, false},
		{[]string{`a\b`}, false},
		{[]string{"a/b"}, false},
		{[]string{"a\tb"}, false},
		{[]string{"a\nb"}, false},
		{[]string{""}, false},
		{[]string{"name", "a.b"}, false},
	}

	for _, test := range tests {
		if safe := subDocPathsSafe(test.projection); safe != test.safe {
			t.Errorf("%q: expected safe %v, got %v", test.projection, test.safe, safe)
		}
	}
}
