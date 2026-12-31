/*
Copyright 2017-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package execution

import (
	"testing"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
)

func TestValidateRoles(t *testing.T) {
	validRoles := []datastore.Role{
		datastore.Role{Name: "admin"},
		datastore.Role{Name: "query_select", Target: "*"},
	}

	// No such role
	candidates := []datastore.Role{datastore.Role{Name: "foo"}}
	err := validateRoles(candidates, validRoles)
	if err == nil {
		t.Fatalf("Expected failure to validate, but passed: %+v", candidates)
	}

	// Param for unparameterized.
	candidates = []datastore.Role{datastore.Role{Name: "admin", Target: "bucket1"}}
	err = validateRoles(candidates, validRoles)
	if err == nil {
		t.Fatalf("Expected failure to validate, but passed: %+v", candidates)
	}

	// No param for parameterized.
	candidates = []datastore.Role{datastore.Role{Name: "query_select"}}
	err = validateRoles(candidates, validRoles)
	if err == nil {
		t.Fatalf("Expected failure to validate, but passed: %+v", candidates)
	}

	// Works fine.
	candidates = []datastore.Role{datastore.Role{Name: "query_select", Target: "bucket2"}, datastore.Role{Name: "admin"}}
	err = validateRoles(candidates, validRoles)
	if err != nil {
		t.Fatalf("Expected to validate, but failed: %v", err)
	}
}

type roleStore struct{ datastore.Datastore }

type roleKeyspace struct {
	datastore.Keyspace
	authKey string
}

func (this *roleKeyspace) AuthKey() string { return this.authKey }

func (this *roleStore) NamespaceById(string) (datastore.Namespace, errors.Error) {
	return &roleNamespace{}, nil
}

type roleNamespace struct{ datastore.Namespace }
type roleBucket struct{ datastore.Bucket }
type roleScope struct {
	datastore.Scope
	name string
}

func (this *roleNamespace) KeyspaceByName(name string) (datastore.Keyspace, errors.Error) {
	return &roleKeyspace{authKey: name}, nil
}
func (this *roleNamespace) BucketByName(string) (datastore.Bucket, errors.Error) {
	return &roleBucket{}, nil
}
func (this *roleBucket) ScopeByName(name string) (datastore.Scope, errors.Error) {
	return &roleScope{name: name}, nil
}
func (this *roleScope) AuthKey() string { return "b:" + this.name }

// as the datastore: the privileges of the default collection are checked on the bucket
func (this *roleScope) KeyspaceByName(name string) (datastore.Keyspace, errors.Error) {
	if this.name == "_default" && name == "_default" {
		return &roleKeyspace{authKey: "b"}, nil
	}
	return &roleKeyspace{authKey: "b:" + this.name + ":" + name}, nil
}

// MB-77050: a role on the default collection is not one on the bucket
func TestRoleTargets(t *testing.T) {
	saved := datastore.GetDatastore()
	defer datastore.SetDatastore(saved)
	datastore.SetDatastore(&roleStore{})
	for _, tc := range []struct {
		path   *algebra.Path
		target string
	}{
		{algebra.NewPathShort("default", "b"), "b"},
		{algebra.NewPathScope("default", "b", "_default"), "b:_default"},
		{algebra.NewPathLong("default", "b", "_default", "_default"), "b:_default:_default"},
		{algebra.NewPathLong("default", "b", "s", "c"), "b:s:c"},
	} {
		ks := algebra.NewKeyspaceRefFromPath(tc.path, "")
		roles, err := getRoles(algebra.NewGrantRole([]string{"select"}, []*algebra.KeyspaceRef{ks}, nil, false,
			datastore.SOURCE_KEYSPACE))
		if err != nil || len(roles) != 1 || roles[0].Target != tc.target || roles[0].Name != "query_select" {
			t.Errorf("%s: got %v (%v), expected %s", tc.path.FullName(), roles, err, tc.target)
		}
	}
}
