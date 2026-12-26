//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package system

import (
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/datastore/mock"
	"github.com/couchbase/query/distributed"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/value"
)

type testRemoteAccess struct {
	distributed.SystemRemoteAccess
}

func (this *testRemoteAccess) GetNodeNames() []string {
	return []string{"127.0.0.2:8091", "127.0.0.1:8091"}
}

func (this *testRemoteAccess) MakeKey(node string, key string) string {
	return "[" + node + "]" + key
}

func (this *testRemoteAccess) SplitKey(key string) (string, string) {
	if i := strings.Index(key, "]"); i > 0 && key[0] == '[' {
		return key[1:i], key[i+1:]
	}
	return "", key
}

func (this *testRemoteAccess) GetRemoteKeys(nodes []string, endpoint string, keyFn func(id string) bool,
	warnFn func(warn errors.Error), creds distributed.Creds, authToken string) {

	keys := []string{"default:b2.s.seq1", "default:b1.s.seq2", "default:b1.s.seq1"}
	if endpoint == "completed_requests_history" {
		keys = []string{"3-2"} // file and number of requests
	}
	for _, k := range keys {
		if !keyFn("[127.0.0.2:8091]" + k) {
			return
		}
	}
}

// Each entry must be returned only by the spans it belongs to. MB-76677, MB-76678, MB-76679, MB-76680
func TestScanSpans(t *testing.T) {
	m, err := mock.NewDatastore("mock:namespaces=2,keyspaces=5,items=5000")
	if err != nil {
		t.Fatalf("failed to create mock store: %v", err)
	}
	datastore.SetDatastore(m)
	s, err := NewDatastore(m, nil)
	if err != nil {
		t.Fatalf("failed to create system store: %v", err)
	}
	p, err := s.NamespaceById(datastore.SYSTEM_NAMESPACE)
	if err != nil {
		t.Fatalf("failed to get system namespace: %v", err)
	}

	saved := distributed.RemoteAccess()
	distributed.SetRemoteAccess(&testRemoteAccess{saved})
	defer distributed.SetRemoteAccess(saved)

	eq := func(s string) *datastore.Span {
		v := value.Values{value.NewValue(s)}
		return &datastore.Span{Range: datastore.Range{Low: v, High: v, Inclusion: datastore.BOTH}}
	}
	after := func(s string) *datastore.Span {
		return &datastore.Span{Range: datastore.Range{Low: value.Values{value.NewValue(s)}}}
	}

	rng := func(low, high interface{}, incl datastore.Inclusion) *datastore.Span {
		return &datastore.Span{Range: datastore.Range{Low: value.Values{value.NewValue(low)},
			High: value.Values{value.NewValue(high)}, Inclusion: incl}}
	}
	empty := []interface{}{}

	for _, c := range []struct {
		keyspace string
		index    string
		span     *datastore.Span
		expected []string
	}{
		{"namespaces", "#primary", eq("p0"), []string{"p0"}},
		{"namespaces", "#primary", eq("none"), []string{}},
		{"namespaces", "#primary", after("p0"), []string{"p1"}},
		{"namespaces", "#primary", rng("", empty, datastore.LOW), []string{"p0", "p1"}},
		{"namespaces", "#primary", rng(5, 5, datastore.BOTH), []string{}},
		{"namespaces", "#primary", rng(empty, empty, datastore.BOTH), []string{}},
		{"namespaces", "#primary", rng(true, "p0", datastore.BOTH), []string{"p0"}},
		{"dual", "#primary", eq("dual"), []string{"dual"}},
		{"dual", "#primary", eq("none"), []string{}},
		{"vitals", "#primary", eq("127.0.0.1:8091"), []string{"127.0.0.1:8091"}},
		{"vitals", "#primary", after("1"), []string{"127.0.0.1:8091", "127.0.0.2:8091"}},
		{"sequences", "#primary", eq("default:b1.s.seq1"), []string{"default:b1.s.seq1"}},
		{"sequences", "#primary", after("default:b1.s.seq1"), []string{"default:b1.s.seq2", "default:b2.s.seq1"}},
		{"sequences", "#buckets", rng("", empty, datastore.LOW), []string{"default:b1.s.seq1", "default:b1.s.seq2",
			"default:b2.s.seq1"}},
		{"sequences", "#buckets", eq("b1"), []string{"default:b1.s.seq1", "default:b1.s.seq2"}},

		// META().id has the request id, the keys do not
		{"completed_requests_history", "#primary", eq("[127.0.0.2:8091]request1"), []string{"[127.0.0.2:8091]3-0",
			"[127.0.0.2:8091]3-1"}},
	} {
		ks, err := p.KeyspaceByName(c.keyspace)
		if err != nil {
			t.Fatalf("failed to get keyspace %v: %v", c.keyspace, err)
		}
		indexer, _ := ks.Indexer(datastore.DEFAULT)
		index, err := indexer.IndexByName(c.index)
		if err != nil {
			t.Fatalf("failed to get index %v on %v: %v", c.index, c.keyspace, err)
		}
		conn := datastore.NewIndexConnection(&queryContextImpl{t: t, creds: &auth.Credentials{}})
		go index.Scan("", c.span, false, 1000, datastore.UNBOUNDED, nil, conn)
		res := []string{}
		for {
			entry, ok := conn.Sender().GetEntry()
			if !ok || entry == nil {
				break
			}
			res = append(res, entry.PrimaryKey)
		}
		// a primary scan that resumes relies on the order of the keys
		if c.index != "#primary" {
			sort.Strings(res)
		}
		if !reflect.DeepEqual(res, c.expected) {
			t.Errorf("%v %v low %v high %v: expected %v, got %v", c.keyspace, c.index, c.span.Range.Low, c.span.Range.High,
				c.expected, res)
		}
	}
}

// A span that is not accepted must end the scan, or the reader waits for keys until it times out
func TestSpanErrorEndsScan(t *testing.T) {
	m, err := mock.NewDatastore("mock:namespaces=2,keyspaces=5,items=5000")
	if err != nil {
		t.Fatalf("failed to create mock store: %v", err)
	}
	datastore.SetDatastore(m)
	s, err := NewDatastore(m, nil)
	if err != nil {
		t.Fatalf("failed to create system store: %v", err)
	}
	p, err := s.NamespaceById(datastore.SYSTEM_NAMESPACE)
	if err != nil {
		t.Fatalf("failed to get system namespace: %v", err)
	}

	null := value.NULL_VALUE
	span := &datastore.Span{Range: datastore.Range{High: value.Values{null}, Inclusion: datastore.LOW}}
	spans := datastore.Spans2{&datastore.Span2{Ranges: datastore.Ranges2{
		&datastore.Range2{High: null, Inclusion: datastore.LOW}}}}
	if _, err := compileSpan(span); err == nil {
		t.Fatalf("span expected not to be accepted")
	}

	check := func(name string, scan func(conn *datastore.IndexConnection)) {
		conn := datastore.NewIndexConnection(&queryContextImpl{t: t, creds: &auth.Credentials{}})
		done := make(chan bool)
		go func() {
			for {
				if entry, ok := conn.Sender().GetEntry(); !ok || entry == nil {
					break
				}
			}
			close(done)
		}()
		go scan(conn)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("%v: scan did not end", name)
			conn.SendStop()
		}
	}
	for _, name := range []string{KEYSPACE_NAME_DICTIONARY, KEYSPACE_NAME_FUNCTIONS, KEYSPACE_NAME_INDEXES,
		KEYSPACE_NAME_KEYSPACES, KEYSPACE_NAME_SCOPES, KEYSPACE_NAME_BUCKETS, KEYSPACE_NAME_SEQUENCES,
		KEYSPACE_NAME_DUAL, KEYSPACE_NAME_NAMESPACES, KEYSPACE_NAME_VITALS} {

		ks, err := p.KeyspaceByName(name)
		if err != nil {
			t.Errorf("failed to get keyspace %v: %v", name, err)
			continue
		}
		indexer, _ := ks.Indexer(datastore.DEFAULT)
		indexes, _ := indexer.Indexes()
		for _, index := range indexes {
			if !index.IsPrimary() {
				check(name+" "+index.Name(), func(conn *datastore.IndexConnection) {
					index.Scan("", span, false, 1000, datastore.UNBOUNDED, nil, conn)
				})
				if index2, ok := index.(datastore.Index2); ok {
					check(name+" "+index.Name()+" Scan2", func(conn *datastore.IndexConnection) {
						index2.Scan2("", spans, false, false, false, nil, 0, 1000, datastore.UNBOUNDED, nil, conn)
					})
				}
			} else if name != KEYSPACE_NAME_INDEXES { // does not use the span
				check(name+" "+index.Name(), func(conn *datastore.IndexConnection) {
					index.Scan("", span, false, 1000, datastore.UNBOUNDED, nil, conn)
				})
			}
		}
	}
}

// The limit applies to the sorted keys
func TestSequencesLimit(t *testing.T) {
	m, err := mock.NewDatastore("mock:namespaces=2,keyspaces=5,items=5000")
	if err != nil {
		t.Fatalf("failed to create mock store: %v", err)
	}
	datastore.SetDatastore(m)
	s, err := NewDatastore(m, nil)
	if err != nil {
		t.Fatalf("failed to create system store: %v", err)
	}
	saved := distributed.RemoteAccess()
	distributed.SetRemoteAccess(&testRemoteAccess{saved})
	defer distributed.SetRemoteAccess(saved)

	p, err := s.NamespaceById(datastore.SYSTEM_NAMESPACE)
	if err != nil {
		t.Fatalf("failed to get system namespace: %v", err)
	}
	ks, err := p.KeyspaceByName(KEYSPACE_NAME_SEQUENCES)
	if err != nil {
		t.Fatalf("failed to get keyspace: %v", err)
	}
	indexer, _ := ks.Indexer(datastore.DEFAULT)
	index, err := indexer.IndexByName("#primary")
	if err != nil {
		t.Fatalf("failed to get index: %v", err)
	}
	conn := datastore.NewIndexConnection(&queryContextImpl{t: t, creds: &auth.Credentials{}})
	index.(datastore.PrimaryIndex).ScanEntries("", 1, datastore.UNBOUNDED, nil, conn)
	if n := conn.Sender().Length(); n != 1 {
		t.Errorf("expected 1 key, got %v", n)
	}
	if entry, _ := conn.Sender().GetEntry(); entry == nil || entry.PrimaryKey != "default:b1.s.seq1" {
		t.Errorf("expected default:b1.s.seq1, got %v", entry)
	}
}

// Primary indexes that list all of their keys send the keys of the span only, unless a primary scan resumes
func TestPrimaryKeyFilter(t *testing.T) {
	v := value.Values{value.NewValue("k2")}
	span := &datastore.Span{Range: datastore.Range{Low: v, High: v, Inclusion: datastore.BOTH}}
	scan := func(span *datastore.Span, primary bool) int {
		conn := datastore.NewIndexConnection(&queryContextImpl{t: t, creds: &auth.Credentials{}})
		if primary {
			conn.SetPrimary()
		}
		if err := setPrimaryKeyFilter(span, conn); err != nil {
			t.Fatalf("span not accepted: %v", err)
		}
		for _, k := range []string{"k1", "k2", "k3"} {
			sendSystemKey(conn, &datastore.IndexEntry{PrimaryKey: k})
		}
		return conn.Sender().Length()
	}
	if n := scan(span, false); n != 1 {
		t.Errorf("expected 1 key, got %v", n)
	}
	if n := scan(nil, false); n != 3 {
		t.Errorf("expected 3 keys without a span, got %v", n)
	}
	if n := scan(span, true); n != 3 {
		t.Errorf("expected 3 keys when a primary scan resumes, got %v", n)
	}
}

// Only the authenticated users count against the limit
func TestMyUserInfoLimit(t *testing.T) {
	m, err := mock.NewDatastore("mock:namespaces=2,keyspaces=5,items=5000")
	if err != nil {
		t.Fatalf("failed to create mock store: %v", err)
	}
	if _, err = m.UserInfo(); err != nil {
		t.Skipf("mock store has no users: %v", err)
	}
	s, err := NewDatastore(m, nil)
	if err != nil {
		t.Fatalf("failed to create system store: %v", err)
	}
	p, err := s.NamespaceById(datastore.SYSTEM_NAMESPACE)
	if err != nil {
		t.Fatalf("failed to get system namespace: %v", err)
	}
	ks, err := p.KeyspaceByName(KEYSPACE_NAME_MY_USER_INFO)
	if err != nil {
		t.Fatalf("failed to get keyspace: %v", err)
	}
	indexer, _ := ks.Indexer(datastore.DEFAULT)
	index, err := indexer.IndexByName("#primary")
	if err != nil {
		t.Fatalf("failed to get index: %v", err)
	}
	conn := datastore.NewIndexConnection(&queryContextImpl{t: t, creds: &auth.Credentials{
		AuthenticatedUsers: auth.AuthenticatedUsers{"local:petrpetrov"}}})
	index.Scan("", &datastore.Span{}, false, 1, datastore.UNBOUNDED, nil, conn)
	entry, _ := conn.Sender().GetEntry()
	if entry == nil || entry.PrimaryKey != "local:petrpetrov" {
		t.Errorf("expected local:petrpetrov, got %v", entry)
	}
}

// A low bound no key can reach is not a test for missing
func TestSpanMissing(t *testing.T) {
	for _, c := range []struct {
		low      value.Value
		expected bool
	}{
		{value.NewValue([]interface{}{}), false},
		{value.NewValue(5), false},
		{value.NewValue("b1"), false},
		{nil, true},
	} {
		spans, err := compileSpan2(datastore.Spans2{&datastore.Span2{Ranges: datastore.Ranges2{
			&datastore.Range2{Low: c.low, High: c.low, Inclusion: datastore.BOTH}}}})
		if err != nil {
			t.Errorf("low %v: %v", c.low, err)
		} else if spans.acceptMissing() != c.expected {
			t.Errorf("low %v: expected missing %v", c.low, c.expected)
		}
	}
}

// Store that authorizes a list of privileges on paths only
type authStore struct {
	datastore.Datastore
	allowed map[string]auth.Privilege
}

type authNamespace struct {
	datastore.Namespace
	store datastore.Datastore
}

func (this *authNamespace) Datastore() datastore.Datastore {
	return this.store
}

func (this *authStore) NamespaceById(id string) (datastore.Namespace, errors.Error) {
	namespace, err := this.Datastore.NamespaceById(id)
	if err != nil {
		return nil, err
	}
	return &authNamespace{namespace, this}, nil
}

func (this *authStore) AuthorizeInternal(privs *auth.Privileges, creds *auth.Credentials) errors.Error {
	for _, p := range privs.List {
		if priv, ok := this.allowed[p.Target]; !ok || priv != p.Priv {
			return errors.NewDatastoreAuthorizationError(nil)
		}
	}
	return nil
}

// Sequences of scopes the user has no access to are not shown, wherever their keys come from
func TestSequenceAccess(t *testing.T) {
	m, err := mock.NewDatastore("mock:namespaces=2,keyspaces=5,items=5000")
	if err != nil {
		t.Fatalf("failed to create mock store: %v", err)
	}
	old := datastore.GetDatastore()
	defer datastore.SetDatastore(old)

	context := &queryContextImpl{t: t}
	check := func(allowed map[string]auth.Privilege, expected map[string]bool) {
		store := &authStore{m, allowed}
		datastore.SetDatastore(store)
		canAccess := sequenceAccess(context, store)
		for key, exp := range expected {
			if res := canAccess(algebra.ParsePath(key)); res != exp {
				t.Errorf("%v: %v: expected %v, got %v", allowed, key, exp, res)
			}
		}
	}
	check(map[string]auth.Privilege{
		"p0:b1.s1": auth.PRIV_QUERY_SELECT,
		"p0:b1.s2": auth.PRIV_QUERY_USE_SEQUENCES,
		"p0:b1.s3": auth.PRIV_QUERY_MANAGE_SEQUENCES,
	}, map[string]bool{
		"p0:b1.s1.seq": true,
		"p0:b1.s2.seq": true,
		"p0:b1.s3.seq": true,
		"p0:b1.s4.seq": false,
		"p0:b2.s1.seq": false,
		"p9:b1.s1.seq": false,
	})
	check(map[string]auth.Privilege{"": auth.PRIV_SYSTEM_READ}, map[string]bool{"p0:b2.s1.seq": true})
}
