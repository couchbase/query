//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"testing"

	"github.com/couchbase/query/value"
)

// MB-77042: RETURNING META() has the new expiration only
func TestSetMetaExpiration(t *testing.T) {
	doc := func(xattrs map[string]interface{}) value.AnnotatedValue {
		av := value.NewAnnotatedValue(map[string]interface{}{"a": 1})
		av.SetMetaField(value.META_EXPIRATION, uint32(1000))
		av.SetMetaField(value.META_XATTRS, xattrs)
		return av
	}

	av := doc(map[string]interface{}{"$document.exptime": 1000})
	setMetaExpiration(av, nil, true)
	if m := av.GetMetaMap(); m["expiration"] != uint32(1000) || m["xattrs"] == nil {
		t.Errorf("preserved: got %v", m)
	}
	setMetaExpiration(av, nil, false)
	if m := av.GetMetaMap(); m["expiration"] != uint32(0) || len(m) != 1 { // no xattrs, not even null
		t.Errorf("reset: got %v", m)
	}

	xattrs := map[string]interface{}{"$document.exptime": 1000, "x": 1}
	av = doc(xattrs)
	setMetaExpiration(av, nil, false)
	if m, _ := av.GetMetaMap()["xattrs"].(map[string]interface{}); len(m) != 1 || m["x"] != 1 {
		t.Errorf("other attributes: got %v", m)
	}
	if len(xattrs) != 2 {
		t.Errorf("the attributes of the fetched document were changed: %v", xattrs)
	}
}
