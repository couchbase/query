//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package functions

import (
	"fmt"
	"testing"

	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/util"
)

type brokenName struct {
	MockName
	err     errors.Error
	deleted bool
}

func (this *brokenName) Load() (FunctionBody, errors.Error) { return nil, this.err }
func (this *brokenName) Delete() errors.Error               { this.deleted = true; return nil }

type dropContext struct {
	Context
}

func (this *dropContext) Credentials() *auth.Credentials { return nil }

// MB-77079: a function with a definition that can't be decoded can be dropped, by a user who can drop any kind of function
func TestDropBrokenFunction(t *testing.T) {
	saved := Authorize
	defer func() { Authorize = saved }()
	if functions.cache == nil {
		functions.cache = util.NewGenCache(_LIMIT)
	}

	encoding := errors.NewFunctionEncodingError("decode body", "f", fmt.Errorf("syntax error"))
	denied := errors.NewDatastoreAuthorizationError(fmt.Errorf("denied"))
	for _, c := range []struct {
		load, auth errors.Error
		code       errors.ErrorCode // of DROP FUNCTION
	}{
		{encoding, nil, 0},
		{errors.NewInternalFunctionError(fmt.Errorf("parameters"), "f"), nil, 0},
		{encoding, denied, denied.Code()},
		{nil, nil, errors.E_MISSING_FUNCTION},
		{errors.NewMetaKVError("f", fmt.Errorf("timeout")), nil, errors.E_MISSING_FUNCTION},
	} {
		privs := 0
		Authorize = func(p *auth.Privileges, _ *auth.Credentials) errors.Error {
			privs = len(p.List)
			return c.auth
		}
		if err := CheckDelete(&brokenName{MockName: MockName{"f", "default"}, err: c.load}, &dropContext{}); err != nil {
			t.Errorf("load %v, auth %v: CREATE OR REPLACE got %v", c.load, c.auth, err)
		}
		name := &brokenName{MockName: MockName{"f", "default"}, err: c.load}
		var code errors.ErrorCode
		if err := DeleteFunction(name, &dropContext{}); err != nil {
			code = err.Code()
		}
		if code != c.code || name.deleted != (c.code == 0) || (c.code == 0 && privs != 2) {
			t.Errorf("load %v, auth %v: got %v, deleted %v, %d privileges", c.load, c.auth, code, name.deleted, privs)
		}
	}
}
