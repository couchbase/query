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
	"time"

	"github.com/couchbase/query/value"
)

func TestAdjustExpirationCopy(t *testing.T) {
	obj := map[string]interface{}{"expiration": 10, "xattrs": map[string]interface{}{"a": 1}}
	scope := value.NewScopeValue(map[string]interface{}{"expiration": 10}, value.NewValue(map[string]interface{}{"b": 1}))
	for name, options := range map[string]value.Value{
		"object":    value.NewValue(obj),
		"parsed":    value.NewValue([]byte(`{"expiration": 10, "xattrs": {"a": 1}}`)),
		"annotated": value.NewAnnotatedValue(map[string]interface{}{"expiration": 10}),
		"scope":     scope,
	} {
		before := options.String()
		for i := 0; i < 2; i++ {
			now := uint32(time.Now().UTC().Unix())
			adjusted := adjustExpiration(options, true)
			exp, ok := getExpiration(adjusted)
			if !ok || exp < now+10 || exp > now+15 {
				t.Errorf("%s: run %d: expiration %v, expected about %v", name, i, exp, now+10)
			}
			if after := options.String(); after != before {
				t.Errorf("%s: run %d: options changed from %s to %s", name, i, before, after)
			}
		}
	}
}
