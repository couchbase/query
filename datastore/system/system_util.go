//  Copyright 2017-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package system

import (
	"fmt"
	"sort"

	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/distributed"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/tenant"
	"github.com/couchbase/query/value"
)

// Keyspace stuff

type keyspaceBase struct {
	namespace *namespace
	name      string
	fullName  string
}

func (this *keyspaceBase) Namespace() datastore.Namespace {
	return this.namespace
}

func (this *keyspaceBase) Scope() datastore.Scope {
	// System keyspaces are not part of scopes.
	return nil
}

func (this *keyspaceBase) ScopeId() string {
	// System keyspaces are not part of scopes.
	return ""
}

func (this *keyspaceBase) MaxTTL() int64 {
	return 0
}

func (this *keyspaceBase) QualifiedName() string {
	return this.fullName
}

func (this *keyspaceBase) AuthKey() string {
	return this.name
}

func (this *keyspaceBase) Uid() string {
	return this.name
}

func (this *keyspaceBase) CreateScope(context datastore.QueryContext, name string) errors.Error {
	return errors.NewScopesNotSupportedError(this.name)
}

func (this *keyspaceBase) DropScope(context datastore.QueryContext, name string) errors.Error {
	return errors.NewScopesNotSupportedError(this.name)
}

var _ERRS_SYSTEM_NOT_SUPPORTED = errors.Errors{errors.NewSystemNotSupportedError(nil, "")}

func (b *keyspaceBase) Insert(inserts value.Pairs, context datastore.QueryContext, preserveMutations bool) (
	int, value.Pairs, errors.Errors) {

	return 0, nil, _ERRS_SYSTEM_NOT_SUPPORTED
}

func (b *keyspaceBase) Update(updates value.Pairs, context datastore.QueryContext, preserveMutations bool) (
	int, value.Pairs, errors.Errors) {

	return 0, nil, _ERRS_SYSTEM_NOT_SUPPORTED
}

func (b *keyspaceBase) Upsert(upserts value.Pairs, context datastore.QueryContext, preserveMutations bool) (
	int, value.Pairs, errors.Errors) {

	return 0, nil, _ERRS_SYSTEM_NOT_SUPPORTED
}

func (b *keyspaceBase) Delete(deletes value.Pairs, context datastore.QueryContext, preserveMutations bool) (
	int, value.Pairs, errors.Errors) {

	return 0, nil, _ERRS_SYSTEM_NOT_SUPPORTED
}

func (this *keyspaceBase) Flush(context datastore.QueryContext) errors.Error {
	return errors.NewNoFlushError(this.name)
}

func (this *keyspaceBase) IsBucket() bool {
	return true
}

func (this *keyspaceBase) IsSystemCollection() bool {
	return false
}

func (this *keyspaceBase) IsExternalCollection() bool {
	return false
}

func (this *keyspaceBase) ExternalScan(params *datastore.ExternalScanParams, context datastore.QueryContext,
	conn *datastore.IndexConnection) {
	conn.Fatal(errors.NewDatastoreExternalCollectionError(nil, "ExternalScan not supported on system keyspaces", nil))
}

func (this *keyspaceBase) Stats(context datastore.QueryContext, which []datastore.KeyspaceStats) ([]int64, errors.Error) {
	var err errors.Error

	res := make([]int64, len(which))
	ks := this.namespace.keyspaces[this.name]
	for i, f := range which {
		var val int64

		switch f {
		case datastore.KEYSPACE_COUNT:
			val, err = ks.Count(context)
		case datastore.KEYSPACE_SIZE:
			val, err = ks.Size(context)
		case datastore.KEYSPACE_MEM_SIZE:
			val = -1
		}
		if err != nil {
			return nil, err
		}
		res[i] = val
	}
	return res, err
}

func setKeyspaceBase(base *keyspaceBase, namespace *namespace, name string) {
	base.namespace = namespace
	base.name = name
	base.fullName = namespace.Name() + ":" + base.name
}

func registerKeyspace(p *namespace, k datastore.Keyspace) {
	p.keyspaces[k.Name()] = k
}

func (this *keyspaceBase) setNamespace(namespace *namespace) {
	this.namespace = namespace
}

func (this *keyspaceBase) SetSubDoc(string, value.Pairs, datastore.QueryContext) (value.Pairs, errors.Error) {
	return nil, _ERRS_SYSTEM_NOT_SUPPORTED[0]
}

// Index stuff

type indexBase struct {
	indexer datastore.Indexer
}

func (this *indexBase) Indexer() datastore.Indexer {
	return this.indexer
}

func (this *indexBase) BucketId() string {
	return ""
}

func (this *indexBase) ScopeId() string {
	return ""
}

func setIndexBase(base *indexBase, indexer datastore.Indexer) {
	base.indexer = indexer
}

type compiledSpan struct {
	low      string
	high     string
	evalLow  func(val, key string) bool
	evalHigh func(val, key string) bool

	// golang does not allow to compare functional pointers to functions...
	equality bool

	// check for missing
	isMissingTest bool
}

type compiledSpans []compiledSpan

func (this compiledSpans) isEquals() int {
	for idx, s := range this {
		if s.isEquals() {
			return idx
		}
	}
	return -1
}

func (this compiledSpans) evaluate(key string) bool {
	for _, s := range this {
		if s.evaluate(key) {
			return true
		}
	}
	return false
}

func (this compiledSpans) acceptMissing() bool {
	for _, s := range this {
		if s.acceptMissing() {
			return true
		}
	}
	return false
}

func (this compiledSpans) key(idx int) string {
	if idx < 0 || idx >= len(this) {
		return ""
	}
	return this[idx].key()
}

func compileSpan(span *datastore.Span) (compiledSpans, errors.Error) {
	var err errors.Error
	var isLowValued, isHighValued bool

	cSpans := make(compiledSpans, 0, 2)
	for _, seek := range span.Seek {
		spanEvaluator := compiledSpan{}
		val := seek.Actual()
		switch t := val.(type) {
		case string:
		default:
			return nil, errors.NewSystemDatastoreError(nil, fmt.Sprintf("Invalid seek value %v of type %T.", t, val))
		}
		spanEvaluator.low = val.(string)
		spanEvaluator.high = spanEvaluator.low
		spanEvaluator.evalLow = equals
		spanEvaluator.evalHigh = noop
		spanEvaluator.equality = true
		cSpans = append(cSpans, spanEvaluator)
	}
	spanEvaluator := compiledSpan{}
	spanEvaluator.low, spanEvaluator.evalLow, isLowValued, err = compileRange(span.Range.Low, span.Range.Inclusion, datastore.LOW)
	if err != nil {
		return nil, err
	}
	spanEvaluator.high, spanEvaluator.evalHigh, isHighValued, err = compileRange(span.Range.High, span.Range.Inclusion,
		datastore.HIGH)
	if err != nil {
		return nil, err
	}

	if spanEvaluator.high == spanEvaluator.low && isHighValued {
		spanEvaluator.evalHigh = noop

		if isLowValued {
			spanEvaluator.evalLow = equals
			spanEvaluator.equality = true
		}
	}
	cSpans = append(cSpans, spanEvaluator)
	return cSpans, nil
}

// A primary scan that timed out resumes after the last key it received, so keys have to be sent in order
func sortedKeys(m map[string]value.Value) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// No span means all keys qualify
func compileOptionalSpan(span *datastore.Span) (compiledSpans, errors.Error) {
	if span == nil {
		return compiledSpans{{evalLow: noop, evalHigh: noop}}, nil
	}
	return compileSpan(span)
}

// Send only the keys of the span, for primary indexes whose ScanEntries() lists all keys.
// The keys are not listed in order: when a primary scan resumes after a timeout all of them have to be sent again.
func setPrimaryKeyFilter(span *datastore.Span, conn *datastore.IndexConnection) errors.Error {
	if span == nil || conn.Primary() {
		return nil
	}
	spanEvaluator, err := compileSpan(span)
	if err != nil {
		return err
	}
	conn.SetKeyFilter(spanEvaluator.evaluate)
	return nil
}

func compileSpan2(spans datastore.Spans2) (compiledSpans, errors.Error) {
	var err errors.Error
	var isLowValued, isHighValued bool

	cSpans := make(compiledSpans, 0, len(spans))
	for _, span := range spans {
		for _, seek := range span.Seek {
			spanEvaluator := compiledSpan{}
			val := seek.Actual()
			switch t := val.(type) {
			case string:
			default:
				return nil, errors.NewSystemDatastoreError(nil, fmt.Sprintf("Invalid seek value %v of type %T.", t, val))
			}
			spanEvaluator.low = val.(string)
			spanEvaluator.high = spanEvaluator.low
			spanEvaluator.evalLow = equals
			spanEvaluator.evalHigh = noop
			spanEvaluator.equality = true
			cSpans = append(cSpans, spanEvaluator)
		}
		for _, rng := range span.Ranges {
			spanEvaluator := compiledSpan{}
			spanEvaluator.low, spanEvaluator.evalLow, isLowValued, err = compileRange2(rng.Low, rng.Inclusion, datastore.LOW)
			if err != nil {
				return nil, err
			}
			spanEvaluator.high, spanEvaluator.evalHigh, isHighValued, err = compileRange2(rng.High, rng.Inclusion, datastore.HIGH)
			if err != nil {
				return nil, err
			}

			if !isLowValued {
				spanEvaluator.isMissingTest = true
			}

			if spanEvaluator.high == spanEvaluator.low && isLowValued && isHighValued {
				spanEvaluator.evalLow = equals
				spanEvaluator.evalHigh = noop
				spanEvaluator.equality = true
			} else if isHighValued && spanEvaluator.evalHigh == nil {
				if !isLowValued {
					spanEvaluator.evalHigh = fail
				} else {
					spanEvaluator.evalHigh = noop
				}
			}
			cSpans = append(cSpans, spanEvaluator)
		}
	}
	return cSpans, nil
}

func (this *compiledSpan) evaluate(key string) bool {
	return this.evalHigh(this.high, key) && this.evalLow(this.low, key)
}

func (this *compiledSpan) acceptMissing() bool {
	return this.isMissingTest
}

func (this *compiledSpan) isEquals() bool {
	return this.equality
}

func (this *compiledSpan) key() string {
	return this.low
}

func compileRange(in value.Values, incl, side datastore.Inclusion) (string, func(string, string) bool, bool, errors.Error) {
	if len(in) == 0 {
		return "", noop, false, nil
	}
	return compileRange2(in[0], incl, side)
}

func compileRange2(in value.Value, incl, side datastore.Inclusion) (string, func(string, string) bool, bool, errors.Error) {
	if in == nil {
		return "", noop, false, nil
	}
	val := in.Actual()
	t := in.Type()
	switch t {
	case value.STRING:
	case value.NULL:

		// > null is a noop, < null should never occur and it's an error
		if side == datastore.LOW {
			return "", noop, false, nil
		} else if side == datastore.HIGH {

			if incl == 0 {
				return "", nil, true, nil
			} else if incl == 2 || incl == 3 {
				return "", fail, false, nil
			}
		}
		return "", nil, false, errors.NewSystemDatastoreError(nil, fmt.Sprintf("Invalid seek value %v of type %v.", val,
			t.String()))
	default:

		// all keys are strings: they are either all inside or all outside of a bound of another type
		if (t > value.STRING) == (side == datastore.HIGH) {
			return "", noop, side == datastore.LOW, nil
		}

		// a low bound counts as a value, without one the span is a test for missing
		return "", fail, side == datastore.LOW, nil
	}
	retVal := val.(string)
	op := (incl & side) > 0
	if side == datastore.HIGH {
		if op {
			return retVal, lessOrEqual, true, nil
		} else {
			return retVal, less, true, nil
		}
	} else {
		if op {
			return retVal, greaterOrEqual, true, nil
		} else {
			return retVal, greater, true, nil
		}
	}
}

func equals(val, key string) bool {
	return key == val
}

func less(top, key string) bool {
	return key < top
}

func lessOrEqual(top, key string) bool {
	return key <= top
}

func greater(bottom, key string) bool {
	return key > bottom
}

func greaterOrEqual(bottom, key string) bool {
	return key >= bottom
}

func noop(val, key string) bool {
	return true
}

func fail(val, key string) bool {
	return false
}

// Credentials

type SystemContext interface {
	Credentials() *auth.Credentials
	SetFirstCreds(string)
	FirstCreds() (string, bool)
}

// Return the user to impersonate from the context credentials, in serverless only
func credsFromContext(context SystemContext) string {
	if !tenant.IsServerless() {
		return ""
	}

	// on error, userName is restricted
	userName, _ := userFromContext(context)
	return userName
}

// Return the user to impersonate from the context credentials: "" if the user has PRIV_SYSTEM_READ
// (no restrictions), otherwise the user whose entries alone are accessible.
// If PRIV_SYSTEM_READ can't be checked, return the error with the restricted user, and don't cache it.
func userFromContext(context SystemContext) (string, errors.Error) {

	// do we have a cached full user name?
	userName, isSet := context.FirstCreds()
	if isSet {
		return userName, nil
	}
	userName, err := datastore.SystemReadUser(context.Credentials())
	if err == nil {
		context.SetFirstCreds(userName)
	}
	return userName, err
}

// In serverless encodes Node Name to NodeUUID
func encodeNodeName(node string) string {
	if node != "" {
		return tenant.EncodeNodeName(node)
	}
	return ""
}

// In serverless decodes NodeUUID to Node Name
func decodeNodeName(node string) string {
	if node != "" {
		return tenant.DecodeNodeName(node)
	}
	return ""
}

// remoteMutation sends a DELETE or PATCH for key to the remote node nodeName, and reports whether the node
// confirmed it: a mutation that failed (warned through warnFn), or was not sent, is not done.
// DoRemoteOps skips the local node without a warning: if nodeName has become the local node after the caller
// read the local node name, local is true and the caller processes the key locally instead
func remoteMutation(nodeName, endpoint, command, key, data string, creds distributed.Creds,
	warnFn func(warn errors.Error)) (done bool, local bool) {

	nodes := distributed.RemoteAccess().DoRemoteOps([]string{nodeName}, endpoint, command, key, data,
		func(warn errors.Error, node string) {
			warnFn(warn)
		}, creds, "")
	if len(nodes) > 0 {
		return true, false
	}
	return false, nodeName == distributed.RemoteAccess().WhoAmI()
}

// the result of a mutation: count pairs succeeded, mutated holds them if preserveMutations
func mutationResult(count int, mutated value.Pairs, preserveMutations bool, errs errors.Errors) (
	int, value.Pairs, errors.Errors) {

	if preserveMutations {
		return count, mutated, errs
	}
	return count, nil, errs
}

type accessCheck func(context datastore.QueryContext, ds datastore.Datastore, elems ...string) bool

// Keys to fetch do not always come from a scan, e.g. USE KEYS: fetch has to apply the access check of the scan.
// Returns a function that checks if the user has access to any level of a path, from the bucket down.
func fetchAccess(context datastore.QueryContext, store datastore.Datastore, check accessCheck) func(elems ...string) bool {
	if canAccessSystemTables(context, true) {
		return func(...string) bool { return true }
	}
	checked := make(map[string]bool)
	return func(elems ...string) bool {
		namespace, err := store.NamespaceById(elems[0])
		if err != nil {
			return false
		}
		for i := 2; i <= len(elems); i++ {
			id := makeId(elems[:i]...)
			res, ok := checked[id]
			if !ok {
				res = check(context, namespace.Datastore(), elems[:i]...)
				checked[id] = res
			}
			if res {
				return true
			}
		}
		return false
	}
}
