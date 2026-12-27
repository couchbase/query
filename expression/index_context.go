//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/couchbase/cbauth"
	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/functions"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/value"
)

/*
Type IndexContext is a structure containing a variable
now that is of type Time which represents an instant in
time.
*/
type IndexContext struct {
	now            time.Time
	inlistHashOn   atomic.Bool
	inlistHashLock sync.RWMutex
	inlistHashMap  map[*In]*InlistHash
}

/*
This method returns a pointer to the IndecContext
structure, after assigning its value now with the
current local time using the time package's Now
function.
*/
func NewIndexContext() Context {
	return &IndexContext{
		now: time.Now(),
	}
}

/*
This method allows us to access the value now in the
receiver of type IndexContext. It returns the now
value from the receiver.
*/
func (this *IndexContext) Now() time.Time {
	return this.now
}

// IN-list hash tables, used when the indexer evaluates an expression
// (e.g. inline filter) for every index entry. Enabled via EnableInlistHash().
// inlistHashOn avoids taking the lock when no IN-list hash is enabled, which
// is the common case (index key evaluation, partial index WHERE clause).
func (this *IndexContext) GetInlistHash(in *In) *InlistHash {
	if !this.inlistHashOn.Load() {
		return nil
	}
	this.inlistHashLock.RLock()
	ih := this.inlistHashMap[in]
	this.inlistHashLock.RUnlock()
	return ih
}

func (this *IndexContext) EnableInlistHash(in *In) {
	this.inlistHashLock.Lock()
	if this.inlistHashMap == nil {
		this.inlistHashMap = make(map[*In]*InlistHash, 4)
	}
	ih := this.inlistHashMap[in]
	if ih == nil {
		ih = NewInlistHash()
		this.inlistHashMap[in] = ih
	}
	// increment the instance count while holding the lock, such that it's
	// consistent with RemoveInlistHash(), which removes the entry when the
	// count drops to 0
	ih.EnableHash()
	this.inlistHashOn.Store(true)
	this.inlistHashLock.Unlock()
}

func (this *IndexContext) RemoveInlistHash(in *In) {
	this.inlistHashLock.Lock()
	// the hash table is shared among parallel instances of an operator,
	// only remove it when the last instance is done
	if ih := this.inlistHashMap[in]; ih != nil && ih.DropHashTab() {
		delete(this.inlistHashMap, in)
		if len(this.inlistHashMap) == 0 {
			this.inlistHashOn.Store(false)
		}
	}
	this.inlistHashLock.Unlock()
}

// next methods are unused and only for expression Context compatibility
func (this *IndexContext) GetTimeout() time.Duration {
	return time.Duration(0)
}

func (this *IndexContext) Credentials() *auth.Credentials {
	return nil
}

func (this *IndexContext) ExternalCredential(credId string) (*cbauth.Credential, error) {
	return nil, nil
}

func (this *IndexContext) Credential() cbauth.Creds {
	return nil
}

func (this *IndexContext) DatastoreVersion() string {
	return "BOGUS_VERSION"
}

func (this *IndexContext) EvaluateStatement(statement string, namedArgs map[string]value.Value, positionalArgs value.Values,
	subquery, readonly bool, profileUdfExecTrees bool, funcKey string) (value.Value, uint64, error) {

	return nil, 0, nil
}

func (this *IndexContext) OpenStatement(statement string, namedArgs map[string]value.Value, positionalArgs value.Values,
	subquery, readonly bool, profileUdfExecTrees bool, funcKey string) (functions.Handle, error) {

	return nil, nil
}

func (this *IndexContext) ParkableEvaluateStatement(statement string, namedArgs map[string]value.Value,
	positionalArgs value.Values, subquery, readonly bool, profileUdfExecTrees bool, funcKey string) (value.Value, uint64, error) {

	return nil, 0, nil
}

func (this *IndexContext) ParkableOpenStatement(statement string, namedArgs map[string]value.Value, positionalArgs value.Values,
	subquery, readonly bool, profileUdfExecTrees bool, funcKey string) (functions.Handle, error) {

	return nil, nil
}

func (this *IndexContext) Parse(s string) (any, error) {
	return nil, nil
}

func (this *IndexContext) Infer(value.Value, value.Value) (value.Value, error) {
	return nil, nil
}

func (this *IndexContext) InferKeyspace(ks any, with value.Value) (value.Value, error) {
	return nil, nil
}

func (this *IndexContext) SanitizeStatement(stmt string) (string, value.Value, error) {
	return "", nil, nil
}

func (this *IndexContext) Readonly() bool {
	return true
}

func (this *IndexContext) NewQueryContext(queryContext string, readonly bool) any {
	return nil
}

func (this *IndexContext) AdminContext() (any, error) {
	return nil, nil
}

func (this *IndexContext) QueryContext() string {
	return ""
}

func (this *IndexContext) QueryContextParts() []string {
	return nil
}

func (this *IndexContext) GetTxContext() any {
	return nil
}

func (this *IndexContext) SetTxContext(c any) {
	// no-op
}

func (this *IndexContext) IsAdmin() bool {
	return false
}

func (this *IndexContext) SetAdvisor() {
	// no-op
}

func (this *IndexContext) IncRecursionCount(inc int) int {
	return 0
}

func (this *IndexContext) RecursionCount() int {
	return 0
}

func (this *IndexContext) IncInlineUdfDepth(inc int) int {
	return 0
}

func (this *IndexContext) StopInlineUdfs() {
	// no-op
}

func (this *IndexContext) InlineUdfsStopped() bool {
	return false
}

func (this *IndexContext) StoreValue(key string, val any) {
	// no-op
}

func (this *IndexContext) RetrieveValue(key string) any {
	return nil
}

func (this *IndexContext) ReleaseValue(key string) {
	// no-op
}

func (this *IndexContext) SetTracked(t bool) {
	// no-op
}

func (this *IndexContext) IsTracked() bool {
	return false
}

func (this *IndexContext) RecordJsCU(d time.Duration, m uint64) {
}

func (this *IndexContext) SetPreserveProjectionOrder(on bool) bool {
	return false
}

func (this *IndexContext) Park(stop func(stop bool), changeCallerState bool) {
	// no-op
}

func (this *IndexContext) Resume(changeCallerState bool) {
	// no-op
}

func (this *IndexContext) Loga(level logging.Level, f func() string)       {}
func (this *IndexContext) Debuga(f func() string)                          {}
func (this *IndexContext) Tracea(f func() string)                          {}
func (this *IndexContext) Infoa(f func() string)                           {}
func (this *IndexContext) Warna(f func() string)                           {}
func (this *IndexContext) Errora(f func() string)                          {}
func (this *IndexContext) Severea(f func() string)                         {}
func (this *IndexContext) Fatala(f func() string)                          {}
func (this *IndexContext) Logf(level logging.Level, f string, args ...any) {}
func (this *IndexContext) Debugf(f string, args ...any)                    {}
func (this *IndexContext) Tracef(f string, args ...any)                    {}
func (this *IndexContext) Infof(f string, args ...any)                     {}
func (this *IndexContext) Warnf(f string, args ...any)                     {}
func (this *IndexContext) Errorf(f string, args ...any)                    {}
func (this *IndexContext) Severef(f string, args ...any)                   {}
func (this *IndexContext) Fatalf(f string, args ...any)                    {}

func (this *IndexContext) IsPrepared() bool {
	return false
}

func (this *IndexContext) Release() {
}
