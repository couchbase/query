//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package sequences

import (
	"encoding/json"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

// The parts of a datastore that are used for sequences: a system collection in memory
type testStore struct {
	docs   map[string]map[string]interface{}
	writes int
	sync.Mutex
	uid      string // of the scope
	fetchErr errors.Error
	inserted func()
	deleted  func()
}

type testKeyspace struct {
	datastore.Keyspace
	store *testStore
}

type testBucket struct {
	datastore.Bucket
	store *testStore
}

type testNamespace struct {
	datastore.Namespace
	store *testStore
}

type testScope struct {
	datastore.Scope
	store *testStore
}

type testDatastore struct {
	datastore.Datastore
	store *testStore
}

func (this *testDatastore) NamespaceById(string) (datastore.Namespace, errors.Error) {
	return &testNamespace{store: this.store}, nil
}

func (this *testDatastore) NamespaceByName(string) (datastore.Namespace, errors.Error) {
	return &testNamespace{store: this.store}, nil
}

func (this *testDatastore) GetSystemCollection(string) (datastore.Keyspace, errors.Error) {
	return &testKeyspace{store: this.store}, nil
}

func (this *testNamespace) BucketByName(string) (datastore.Bucket, errors.Error) {
	return &testBucket{store: this.store}, nil
}

func (this *testBucket) ScopeByName(string) (datastore.Scope, errors.Error) {
	return &testScope{store: this.store}, nil
}

func (this *testScope) Uid() string              { return this.store.uid }
func (this *testScope) Bucket() datastore.Bucket { return &testBucket{store: this.store} }

func (this *testKeyspace) Scope() datastore.Scope { return &testScope{store: this.store} }
func (this *testKeyspace) ScopeId() string        { return "_system" }

func (this *testKeyspace) Fetch(keys []string, res map[string]value.AnnotatedValue, context datastore.QueryContext,
	subPaths []string, projection []string, useSubDoc bool) errors.Errors {
	if this.store.fetchErr != nil {
		return errors.Errors{this.store.fetchErr}
	}
	this.store.Lock()
	defer this.store.Unlock()
	for _, key := range keys {
		if doc, ok := this.store.docs[key]; ok {
			b, _ := json.Marshal(doc)
			res[key] = value.NewAnnotatedValue(value.NewValue(b))
		}
	}
	return nil
}

func (this *testKeyspace) set(pairs value.Pairs) {
	for _, pair := range pairs {
		b, _ := pair.Value.MarshalJSON()
		doc := map[string]interface{}{}
		json.Unmarshal(b, &doc)
		this.store.docs[pair.Name] = doc
	}
	this.store.writes++
}

func (this *testKeyspace) Insert(pairs value.Pairs, context datastore.QueryContext, preserve bool) (
	int, value.Pairs, errors.Errors) {
	this.store.Lock()
	if _, ok := this.store.docs[pairs[0].Name]; ok {
		this.store.Unlock()
		return 0, nil, errors.Errors{errors.NewDuplicateKeyError(pairs[0].Name, "", nil)}
	}
	this.set(pairs)
	this.store.Unlock()
	if this.store.inserted != nil {
		this.store.inserted()
	}
	return len(pairs), pairs, nil
}

func (this *testKeyspace) Update(pairs value.Pairs, context datastore.QueryContext, preserve bool) (
	int, value.Pairs, errors.Errors) {
	this.store.Lock()
	defer this.store.Unlock()
	this.set(pairs)
	return len(pairs), pairs, nil
}

func (this *testKeyspace) Delete(pairs value.Pairs, context datastore.QueryContext, preserve bool) (
	int, value.Pairs, errors.Errors) {
	this.store.Lock()
	for _, pair := range pairs {
		delete(this.store.docs, pair.Name)
	}
	this.store.Unlock()
	if this.store.deleted != nil {
		this.store.deleted()
	}
	return len(pairs), pairs, nil
}

// as with the MKDOC flag: creates the document
func (this *testKeyspace) SetSubDoc(key string, elems value.Pairs, context datastore.QueryContext) (value.Pairs, errors.Error) {
	this.store.Lock()
	defer this.store.Unlock()
	if this.store.writes > 10000 {
		return nil, errors.NewSubDocSetError(fmt.Errorf("endless loop"))
	}
	doc, ok := this.store.docs[key]
	if !ok {
		doc = map[string]interface{}{}
		this.store.docs[key] = doc
	}
	this.store.writes++
	res := make(value.Pairs, 0, len(elems))
	for i, elem := range elems {
		if elem.Options != nil && elem.Options.Truth() {
			n, _ := doc[elem.Name].(float64)
			n += float64(value.AsNumberValue(elem.Value).Int64())
			doc[elem.Name] = n
			res = append(res, value.Pair{Name: elem.Name, Value: value.NewValue(int64(n)), Options: value.NewValue(i)})
		} else {
			doc[elem.Name] = elem.Value.Actual()
		}
	}
	return res, nil
}

// A query node: what it has cached
type testNode struct {
	cache *util.GenCache
	rev   int32
}

type testCluster struct {
	*testing.T
	store *testStore
	nodes []*testNode
}

func newTestCluster(t *testing.T, n int) *testCluster {
	rv := &testCluster{T: t, store: &testStore{docs: map[string]map[string]interface{}{}, uid: "00000008"}}
	for i := 0; i < n; i++ {
		rv.nodes = append(rv.nodes, &testNode{cache: util.NewGenCache(_CACHE_LIMIT)})
	}
	datastore.SetDatastore(&testDatastore{store: rv.store})
	return rv
}

// run on a node, the other nodes are notified of changes
func (this *testCluster) on(node int, f func()) {
	n := this.nodes[node]
	sequences, cacheRevision = n.cache, n.rev
	f()
	changes := cacheRevision - n.rev
	for _, o := range this.nodes {
		o.rev += changes
	}
}

const testName = "default:b.s.seq"

var testPath = algebra.NewPathFromElements([]string{"default", "b", "s", "seq"})

func result(v int64, err errors.Error) string {
	if err == nil {
		return fmt.Sprintf("%d", v)
	}
	switch err.Code() {
	case errors.E_SEQUENCE_EXHAUSTED:
		return "limit"
	case errors.E_SEQUENCE_NOT_FOUND:
		return "not found"
	case errors.W_SEQUENCE_NO_PREV_VALUE:
		return "none"
	}
	return err.Error()
}

func (this *testCluster) check(what, got, want string) {
	this.Helper()
	if got != want {
		this.Errorf("%s: got %s, want %s", what, got, want)
	}
}

func (this *testCluster) next(node int, want ...interface{}) {
	this.Helper()
	for i, w := range want {
		this.on(node, func() {
			this.Helper()
			this.check(fmt.Sprintf("NEXTVAL %d", i+1), result(NextSequenceValue(testName)), fmt.Sprint(w))
		})
	}
}

func (this *testCluster) prev(node int, want interface{}) {
	this.Helper()
	this.on(node, func() {
		this.Helper()
		writes := this.store.writes
		this.check("PREVVAL", result(PrevSequenceValue(testName)), fmt.Sprint(want))
		if writes != this.store.writes {
			this.Errorf("PREVVAL changes the sequence")
		}
	})
}

func with(options ...interface{}) value.Value {
	m := map[string]interface{}{}
	for i := 0; i < len(options); i += 2 {
		m[options[i].(string)] = options[i+1]
	}
	return value.NewValue(m)
}

func (this *testCluster) ddl(node int, f func(*algebra.Path, value.Value) errors.Error, ok bool, options ...interface{}) {
	this.Helper()
	this.on(node, func() {
		this.Helper()
		if err := f(testPath, with(options...)); (err == nil || err.IsWarning()) != ok {
			this.Errorf("%v: %v", options, err)
		}
	})
}

func (this *testCluster) drop(node int) {
	this.Helper()
	this.on(node, func() {
		this.Helper()
		if err := DropSequence(testPath, false); err != nil {
			this.Errorf("DROP: %v", err)
		}
	})
}

// MB-76787
func TestPrevValue(t *testing.T) {
	c := newTestCluster(t, 2)
	c.ddl(0, CreateSequence, true, "cache", 1)
	c.prev(0, "none")
	c.next(0, 0)
	c.prev(0, 0)
	c.prev(0, 0)
	c.next(0, 1)
	c.prev(1, "none")
	c.next(1, 2)
	c.prev(0, 1)
	c.prev(1, 2)

	// at the end of a block, and at the limit
	c = newTestCluster(t, 1)
	c.ddl(0, CreateSequence, true, "start", 1, "cache", 2, "max", 4)
	c.next(0, 1, 2)
	c.prev(0, 2)
	c.next(0, 3, 4)
	c.prev(0, 4)

	// ALTER doesn't change the last value
	c.ddl(0, AlterSequence, true, "restart", 1)
	c.prev(0, 4)
	c.next(0, 1)
	c.prev(0, 1)
}

// MB-76788
func TestDropOtherNode(t *testing.T) {
	c := newTestCluster(t, 2)
	c.ddl(0, CreateSequence, true, "cache", 10)
	c.next(0, 0)
	c.next(1, 10, 11)
	c.drop(0)
	c.on(1, func() {
		if v, err := FetchSequence(testName, false); v != nil || err != nil {
			t.Errorf("dropped sequence: %v %v", v, err)
		}
	})
	c.prev(1, "not found")
	c.next(1, "not found")
	if len(c.store.docs) != 0 {
		t.Errorf("sequence was created again: %v", c.store.docs)
	}
	c.ddl(1, CreateSequence, true, "cache", 10)
	c.next(0, 0)

	// not notified yet, but there are no values left on the node
	c = newTestCluster(t, 2)
	c.ddl(0, CreateSequence, true, "cache", 1)
	c.next(1, 0)
	rev := c.nodes[1].rev
	c.drop(0)
	c.nodes[1].rev = rev
	c.next(1, "not found")
	if len(c.store.docs) != 0 {
		t.Errorf("sequence was created again: %v", c.store.docs)
	}

	// left by an earlier version
	c.store.docs[getStorageKey(testPath)] = map[string]interface{}{"version": 0.0}
	c.on(0, func() {
		if v, err := FetchSequence(testName, false); v != nil || err != nil {
			t.Errorf("invalid sequence: %v %v", v, err)
		}
	})
	c.drop(0)
	c.ddl(0, CreateSequence, true)
	c.next(0, 0)
}

// MB-76789
func TestCreateAgain(t *testing.T) {
	for _, start := range []int{1, 1000} {
		c := newTestCluster(t, 2)
		c.ddl(0, CreateSequence, true, "start", 1, "cache", 10)
		c.next(0, 1)
		c.next(1, 11)
		c.drop(0)
		c.ddl(0, CreateSequence, true, "start", start, "cache", 10)
		c.next(0, start)
		c.prev(1, "none")
		seen := map[string]bool{fmt.Sprint(start): true}
		for i := 0; i < 30; i++ {
			c.on(i%2, func() {
				v, err := NextSequenceValue(testName)
				if s := result(v, err); err != nil || v < int64(start) || seen[s] {
					t.Errorf("start %d: %s, repeated: %v", start, s, seen[s])
				} else {
					seen[s] = true
				}
			})
		}
	}

	// a sequence created by an earlier version
	c := newTestCluster(t, 2)
	c.ddl(0, CreateSequence, true, "cache", 10)
	doc := c.store.docs[getStorageKey(testPath)]
	delete(doc, "created")
	doc["version"] = 0.0
	c.next(1, 0, 1)
	c.ddl(0, AlterSequence, true, "restart", 50)
	c.prev(1, 1)
	c.next(1, 50)
	c.drop(0)
	c.ddl(0, CreateSequence, true, "start", 7)
	c.next(1, 7)
}

// MB-76790, MB-76791
func TestLimit(t *testing.T) {
	tests := []struct {
		cache, start, incr, limit, newLimit int
		option                              string
		want                                interface{} // after the limit is changed
	}{
		{1, 1, 1, 3, 10, "max", 4},
		{3, 1, 1, 3, 10, "max", 4},
		{50, 1, 1, 100, 200, "max", 101},
		{10, 1, 1, 3, 100, "max", 11}, // the rest of the block is lost, as with any change
		{1, -1, -1, -3, -10, "min", -4},
		{2, 0, 5, 19, 100, "max", 20},
		{2, 0, 5, 19, 19, "max", "limit"},
	}
	for _, test := range tests {
		c := newTestCluster(t, 2)
		c.ddl(0, CreateSequence, true, "cache", test.cache, "start", test.start, "increment", test.incr, test.option, test.limit)
		last := test.start
		for v := test.start; (test.incr > 0 && v <= test.limit) || (test.incr < 0 && v >= test.limit); v += test.incr {
			c.next(0, v)
			last = v
		}
		for i := 0; i < 5; i++ {
			writes := c.store.writes
			c.next(0, "limit")
			c.prev(0, last)
			c.next(1, "limit")
			c.prev(1, "none")
			if writes != c.store.writes {
				t.Errorf("%v: failed NEXTVAL changes the sequence", test)
			}
		}
		c.ddl(0, AlterSequence, true, test.option, test.newLimit)
		c.next(0, test.want)
	}
}

func TestLimitOverflow(t *testing.T) {
	c := newTestCluster(t, 1)
	c.ddl(0, CreateSequence, true, "start", math.MaxInt64-2, "increment", 2, "cache", 5)
	c.next(0, int64(math.MaxInt64-2), int64(math.MaxInt64), "limit", "limit")
	c = newTestCluster(t, 1)
	c.ddl(0, CreateSequence, true, "start", 5, "min", 5, "increment", int64(1)<<61, "cache", 1<<20, "cycle", true)
	c.next(0, 5, 5+int64(1)<<61, 5+int64(2)<<61, 5+int64(3)<<61, 5, 5+int64(1)<<61)
}

func TestCycle(t *testing.T) {
	for _, cache := range []int{1, 2, 3, 50} {
		c := newTestCluster(t, 1)
		c.ddl(0, CreateSequence, true, "start", 2, "min", 1, "max", 3, "cache", cache, "cycle", true)
		c.next(0, 2, 3, 1, 2, 3, 1, 2)
		c.prev(0, 2)
		c = newTestCluster(t, 1)
		c.ddl(0, CreateSequence, true, "min", 1, "max", 3, "increment", -1, "cache", cache, "cycle", true)
		c.next(0, 3, 2, 1, 3, 2, 1, 3)
	}
}

// MB-76792
func TestAlterRange(t *testing.T) {
	c := newTestCluster(t, 2)
	c.ddl(0, CreateSequence, true, "min", 1, "max", 10)
	c.next(1, 1)
	c.ddl(0, AlterSequence, false, "min", 20)
	c.ddl(0, AlterSequence, false, "max", 0)
	c.ddl(0, AlterSequence, false, "min", 30, "max", 20)
	c.ddl(0, AlterSequence, true, "min", 20, "max", 30, "restart", 20)
	c.next(0, 20)
	c.next(1, "limit")
	c.ddl(0, AlterSequence, true, "min", 1, "max", 10, "restart", 5)
	c.next(1, 5)
	// continues after the block that was taken
	c.ddl(0, AlterSequence, true, "max", 100)
	c.ddl(0, AlterSequence, true, "increment", 2, "cache", 3)
	c.next(1, 55, 57)
}

// run without notifying a node
func (this *testCluster) unnoticed(node int, f func()) {
	rev := this.nodes[node].rev
	f()
	this.nodes[node].rev = rev
}

// The end of the range is reached in a block that is cached: the sequence has to be read before starting again
func TestCycleOtherNode(t *testing.T) {
	c := newTestCluster(t, 2)
	c.ddl(0, CreateSequence, true, "start", 1, "min", 1, "max", 3, "cache", 10, "cycle", true)
	c.next(1, 1, 2, 3)
	c.unnoticed(1, func() { c.drop(0) })
	c.next(1, "not found")
	if len(c.store.docs) != 0 {
		t.Errorf("sequence was created again: %v", c.store.docs)
	}

	c = newTestCluster(t, 2)
	c.ddl(0, CreateSequence, true, "start", 1, "min", 1, "max", 15, "cache", 10, "cycle", true)
	c.next(0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10)
	c.next(1, 11, 12, 13, 14, 15)
	c.unnoticed(1, func() { c.next(0, 1, 2, 3) })
	c.next(1, 11, 12, 13)
}

// The scope is dropped and created again; both sequences are created by an earlier version
func TestCreateScopeAgain(t *testing.T) {
	c := newTestCluster(t, 2)
	create := func(start int) {
		c.ddl(0, CreateSequence, true, "start", start, "cache", 10)
		doc := c.store.docs[getStorageKey(testPath)]
		delete(doc, "created")
		doc["version"] = 0.0
		c.nodes[0].cache.Delete(testName, nil)
	}
	create(1)
	c.next(1, 1, 2)
	c.store.docs = map[string]map[string]interface{}{}
	c.store.uid = "00000009"
	create(1000)
	c.prev(1, "none")
	c.next(1, 1000, 1001)
}

func TestAlterOtherNode(t *testing.T) {
	c := newTestCluster(t, 2)
	c.ddl(0, CreateSequence, true, "start", 1, "min", 1, "max", 100, "cycle", true)
	c.next(1, 1)
	c.unnoticed(1, func() { c.ddl(0, AlterSequence, true, "max", 10) })
	c.ddl(1, AlterSequence, false, "min", 50)
	c.unnoticed(1, func() { c.ddl(0, AlterSequence, true, "max", 20) })
	c.ddl(1, AlterSequence, true, "max", 10) // the value this node has cached
	for key, doc := range c.store.docs {
		c.check(key, fmt.Sprint(doc["max"]), "10")
		// as an earlier version may have left it
		doc["min"] = "50"
		doc["version"] = doc["version"].(float64) + 1
	}
	c.next(0, "limit")
}

// What is cached is kept if the sequence can't be read
func TestReadError(t *testing.T) {
	c := newTestCluster(t, 1)
	c.ddl(0, CreateSequence, true, "start", 1, "cache", 10)
	c.next(0, 1, 2)
	c.nodes[0].rev++
	c.store.fetchErr = errors.NewSubDocSetError(fmt.Errorf("timeout"))
	c.on(0, func() {
		if _, err := NextSequenceValue(testName); err == nil {
			t.Errorf("no error")
		}
	})
	c.store.fetchErr = nil
	c.prev(0, 2)
	c.next(0, 3)
}

// The sequence is used after CREATE has stored it, before CREATE is done
func TestUseDuringCreate(t *testing.T) {
	c := newTestCluster(t, 1)
	c.store.inserted = func() {
		c.check("NEXTVAL", result(NextSequenceValue(testName)), "1")
	}
	c.ddl(0, CreateSequence, true, "start", 1, "cache", 10)
	c.prev(0, 1)
	c.next(0, 2)
}

func (this *testCluster) wait(what string, done chan string, want string) {
	this.Helper()
	select {
	case got := <-done:
		this.check(what, got, want)
	case <-time.After(5 * time.Second):
		this.Errorf("%s doesn't return", what)
	}
}

func TestDropConcurrent(t *testing.T) {
	// the sequence is removed from the cache during DROP
	c := newTestCluster(t, 1)
	c.ddl(0, CreateSequence, true, "start", 1, "cache", 10)
	c.next(0, 1)
	done := make(chan string, 1)
	c.store.deleted = func() {
		go func() { done <- result(NextSequenceValue(testName)) }()
		time.Sleep(50 * time.Millisecond)
		sequences.Delete(testName, nil)
	}
	c.drop(0)
	c.wait("NEXTVAL", done, "not found")

	// DROP during CREATE
	c = newTestCluster(t, 1)
	inserted, dropping, created := make(chan bool), make(chan bool), make(chan string, 2)
	c.store.inserted = func() { inserted <- true; <-dropping }
	c.store.deleted = func() { dropping <- true; created <- <-created }
	c.on(0, func() {
		go func() { created <- fmt.Sprint(CreateSequence(testPath, with("cache", 10)) == nil) }()
		<-inserted
		c.check("NEXTVAL", result(NextSequenceValue(testName)), "0")
		if err := DropSequence(testPath, false); err != nil {
			t.Errorf("DROP: %v", err)
		}
		c.wait("CREATE", created, "true")
		done := make(chan string, 1)
		go func() { done <- result(NextSequenceValue(testName)) }()
		c.wait("NEXTVAL", done, "not found")
	})
}

func TestConcurrent(t *testing.T) {
	c := newTestCluster(t, 1)
	c.ddl(0, CreateSequence, true, "start", 1, "cache", 3)
	c.on(0, func() {
		var wg sync.WaitGroup
		var mutex sync.Mutex
		seen := map[int64]bool{}
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				for i := 0; i < 200; i++ {
					if g == 0 && i%50 == 0 {
						if err := AlterSequence(testPath, with("max", 100000+i)); err != nil {
							t.Errorf("ALTER: %v", err)
						}
					}
					PrevSequenceValue(testName)
					FetchSequence(testName, true)
					v, err := NextSequenceValue(testName)
					mutex.Lock()
					if err != nil || seen[v] {
						t.Errorf("NEXTVAL: %v %v", v, err)
					}
					seen[v] = true
					mutex.Unlock()
				}
			}(g)
		}
		wg.Wait()
	})
}

func TestRestartValue(t *testing.T) {
	c := newTestCluster(t, 1)
	c.ddl(0, CreateSequence, true, "start", math.MaxInt64-2, "increment", 2, "cache", 5)
	c.next(0, int64(math.MaxInt64-2))
	c.ddl(0, AlterSequence, true, "increment", 10)
	c.next(0, int64(math.MaxInt64), "limit")
}

// MB-77045: a listed sequence is found again by its name, also with a backtick or a dot
func TestParseName(t *testing.T) {
	for _, e := range [][]string{
		{"default", "b", "s", "seq"},
		{"default", "b", "s", "o`clock"},
		{"default", "b", "s", "a`b`c"},
		{"default", "b", "s", "`"},
		{"default", "b", "s", "a.b"},
		{"default", "b", "s", "`x`"},
		{"default", "b", "s", "``"},
		{"default", "b", "s", "`a.b`"},
		{"default", "b", "s", "a`.b:c"},
		{"default", "my.bucket", "s", "o`clock"},
	} {
		path := algebra.NewPathFromElements(e)
		key := getCacheKey(e[0], e[1], _SEQUENCE+"00000008::"+e[2]+"."+e[3])
		if key != FullName(path) {
			t.Errorf("%v: listed as %s, cached as %s", e, key, FullName(path))
		}
		op := expression.NewSequenceNext(e[:3]...)
		op.AddPart(e[3])
		if op.FullName() != key {
			t.Errorf("%v: listed as %s, NEXTVAL uses %s", e, key, op.FullName())
		}
		for _, name := range []string{key, path.ProtectedString()} {
			if got := ParseName(name); fmt.Sprintf("%q", got) != fmt.Sprintf("%q", e) {
				t.Errorf("%s: got %q, want %q", name, got, e)
			}
		}
	}
	if got := getCacheKey("default", "b", "s"); got != "default:b.s" {
		t.Errorf("scope: got %s", got)
	}
	if got := ParseName("default:b.s"); len(got) != 3 {
		t.Errorf("scope: got %q", got)
	}
}
