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

	"github.com/couchbase/query/value"
)

// MB-65750: a prepared statement rebuilt from its JSON (fetched from another query node,
// sent as an encoded plan, or loaded from saved plans) must keep the signature it was
// prepared with, not turn it into a string holding that JSON.
func TestPreparedSignatureRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name      string
		signature value.Value
		typ       value.Type
		json      string
	}{
		{"object", value.NewValue(map[string]interface{}{"$1": "boolean"}), value.OBJECT, `{"$1":"boolean"}`},
		{"string", value.NewValue("json"), value.STRING, `"json"`},
		{"null", value.NULL_VALUE, value.NULL, `null`},
	} {
		in := NewPrepared(NewDummyScan(-1, -1, -1, -1), tc.signature, nil, nil, nil)

		// as the JSON another query node sends, or the saved plans hold
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatalf("%s: marshal: %v", tc.name, err)
		}
		fromJSON := &Prepared{}
		if err := json.Unmarshal(body, fromJSON); err != nil {
			t.Fatalf("%s: unmarshal: %v", tc.name, err)
		}
		checkSignature(t, tc.name+" (JSON)", fromJSON, tc.typ, tc.json)

		// as the encoded plan a client sends with its request
		encoded, err := in.BuildEncodedPlan()
		if err != nil {
			t.Fatalf("%s: encode: %v", tc.name, err)
		}
		fromEncoded, _, decodeErr := NewPreparedFromEncodedPlan(encoded, false, nil)
		if decodeErr != nil {
			t.Fatalf("%s: decode: %v", tc.name, decodeErr)
		}
		checkSignature(t, tc.name+" (encoded plan)", fromEncoded, tc.typ, tc.json)
	}

	// no signature in the JSON: don't make one up
	out := &Prepared{}
	if err := json.Unmarshal([]byte(`{"operator":{"#operator":"DummyScan"}}`), out); err != nil {
		t.Fatalf("no signature: unmarshal: %v", err)
	}
	if out.Signature() != nil {
		t.Errorf("no signature: got %s, want none", out.Signature())
	}
}

func checkSignature(t *testing.T, name string, p *Prepared, typ value.Type, want string) {
	t.Helper()
	sig := p.Signature()
	if sig == nil {
		t.Errorf("%s: signature lost", name)
		return
	}
	if sig.Type() != typ {
		t.Errorf("%s: signature type %v, want %v", name, sig.Type(), typ)
	}
	if got := sig.String(); got != want {
		t.Errorf("%s: signature %s, want %s", name, got, want)
	}
}
