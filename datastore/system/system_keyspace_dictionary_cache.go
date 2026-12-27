//  Copyright 2020-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package system

import (
	"github.com/couchbase/query/datastore"
	dictionary "github.com/couchbase/query/datastore/couchbase"
	"github.com/couchbase/query/distributed"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/timestamp"
	"github.com/couchbase/query/value"
)

type dictionaryCacheKeyspace struct {
	keyspaceBase
	indexer datastore.Indexer
}

func (b *dictionaryCacheKeyspace) Release(close bool) {
}

func (b *dictionaryCacheKeyspace) NamespaceId() string {
	return b.namespace.Id()
}

func (b *dictionaryCacheKeyspace) Id() string {
	return b.Name()
}

func (b *dictionaryCacheKeyspace) Name() string {
	return b.name
}

func (b *dictionaryCacheKeyspace) Count(context datastore.QueryContext) (int64, errors.Error) {
	var count int

	count = 0
	distributed.RemoteAccess().GetRemoteKeys([]string{}, b.name, func(id string) bool {
		count++
		return true
	}, func(warn errors.Error) {
		if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) {
			context.Warning(warn)
		}
	}, distributed.NO_CREDS, "")
	return int64(dictionary.CountDictCacheEntries() + count), nil
}

func (b *dictionaryCacheKeyspace) Size(context datastore.QueryContext) (int64, errors.Error) {
	return -1, nil
}

func (b *dictionaryCacheKeyspace) Indexer(name datastore.IndexType) (datastore.Indexer, errors.Error) {
	return b.indexer, nil
}

func (b *dictionaryCacheKeyspace) Indexers() ([]datastore.Indexer, errors.Error) {
	return []datastore.Indexer{b.indexer}, nil
}

func (b *dictionaryCacheKeyspace) Fetch(keys []string, keysMap map[string]value.AnnotatedValue,
	context datastore.QueryContext, subPaths []string, projection []string, useSubDoc bool) (errs errors.Errors) {

	formData := map[string]interface{}{"duration_style": context.DurationStyle().String()}

	// now that the node name can change in flight, use a consistent one across fetches
	whoAmI := distributed.RemoteAccess().WhoAmI()
	for _, key := range keys {
		node, localKey := distributed.RemoteAccess().SplitKey(key)
		nodeName := decodeNodeName(node)

		// remote entry
		if len(nodeName) != 0 && nodeName != whoAmI {
			distributed.RemoteAccess().GetRemoteDoc(nodeName, localKey, b.name, "POST",
				func(doc map[string]interface{}) {

					distributions := doc["distributions"]
					delete(doc, "distributions")
					if distributions != nil {
						dists := distributions.(map[string]interface{})
						if len(dists) > 0 {
							distKeys := make([]interface{}, 0, len(dists))
							for n, _ := range dists {
								distKeys = append(distKeys, n)
							}
							doc["distributionKeys"] = distKeys
						}
					}
					remoteValue := value.NewAnnotatedValue(doc)
					remoteValue.SetField("node", node)
					remoteValue.SetMetaField(value.META_KEYSPACE, b.fullName)
					remoteValue.SetMetaField(value.META_DISTRIBUTIONS, distributions)
					remoteValue.SetId(key)
					keysMap[key] = remoteValue
				},
				func(warn errors.Error) {
					if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) {
						context.Warning(warn)
					}
				}, distributed.NO_CREDS, "", formData)
		} else {

			// local entry
			dictionary.DictCacheEntryDo(localKey, func(d interface{}) {
				itemMap := map[string]interface{}{}
				entry := d.(dictionary.DictCacheEntry)
				entry.Target(itemMap)
				entry.Dictionary(itemMap)
				distributions := itemMap["distributions"]
				delete(itemMap, "distributions")
				if distributions != nil {
					dists := distributions.(map[string]interface{})
					if len(dists) > 0 {
						distKeys := make([]interface{}, 0, len(dists))
						for n, _ := range dists {
							distKeys = append(distKeys, n)
						}
						itemMap["distributionKeys"] = distKeys
					}
				}
				if node != "" {
					itemMap["node"] = node
				}

				item := value.NewAnnotatedValue(itemMap)
				item.SetMetaField(value.META_KEYSPACE, b.fullName)
				item.SetMetaField(value.META_DISTRIBUTIONS, distributions)
				item.SetId(key)
				keysMap[key] = item
			})
		}
	}
	return
}

func (b *dictionaryCacheKeyspace) Delete(deletes value.Pairs, context datastore.QueryContext, preserveMutations bool) (
	int, value.Pairs, errors.Errors) {

	// now that the node name can change in flight, use a consistent one across deletes
	whoAmI := distributed.RemoteAccess().WhoAmI()

	// a remote entry counts as a mutation only if the remote node confirmed the delete
	count := 0
	var deleted value.Pairs
	for _, pair := range deletes {
		name := pair.Name
		node, localKey := distributed.RemoteAccess().SplitKey(name)
		nodeName := decodeNodeName(node)

		// remote entry
		local := len(nodeName) == 0 || nodeName == whoAmI
		if !local {
			var done bool

			done, local = remoteMutation(nodeName, b.name, "DELETE", localKey, "", distributed.NO_CREDS,
				func(warn errors.Error) {
					if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) {
						context.Warning(warn)
					}
				})
			if !done && !local {
				continue
			}
		}

		// local entry
		if local {

			// DropDictCacheEntry doesn't report whether it found the entry: look it up first, so that an entry
			// evicted since the scan isn't counted (one evicted between the lookup and the drop still is)
			found := false
			dictionary.DictCacheEntryDo(localKey, func(any) {
				found = true
			})
			if !found {
				continue
			}
			dictionary.DropDictCacheEntry(localKey, false)
		}

		count++
		if preserveMutations {
			deleted = append(deleted, pair)
		}
	}

	return mutationResult(count, deleted, preserveMutations, nil)
}

func newDictionaryCacheKeyspace(p *namespace, name string) (*dictionaryCacheKeyspace, errors.Error) {
	b := new(dictionaryCacheKeyspace)
	setKeyspaceBase(&b.keyspaceBase, p, name)

	primary := &dictionaryCacheIndex{
		name:     PRIMARY_INDEX_NAME,
		keyspace: b,
		primary:  true,
	}
	b.indexer = newSystemIndexer(b, primary)
	setIndexBase(&primary.indexBase, b.indexer)

	// add a secondary index on `node`
	expr, err := parser.Parse(`node`)

	if err == nil {
		key := expression.Expressions{expr}
		nodes := &dictionaryCacheIndex{
			name:     "#nodes",
			keyspace: b,
			primary:  false,
			idxKey:   key,
		}
		setIndexBase(&nodes.indexBase, b.indexer)
		b.indexer.(*systemIndexer).AddIndex(nodes.name, nodes)
	} else {
		return nil, errors.NewSystemDatastoreError(err, "")
	}

	return b, nil
}

type dictionaryCacheIndex struct {
	indexBase
	name     string
	keyspace *dictionaryCacheKeyspace
	primary  bool
	idxKey   expression.Expressions
}

func (pi *dictionaryCacheIndex) KeyspaceId() string {
	return pi.keyspace.Id()
}

func (pi *dictionaryCacheIndex) Id() string {
	return pi.Name()
}

func (pi *dictionaryCacheIndex) Name() string {
	return pi.name
}

func (pi *dictionaryCacheIndex) Type() datastore.IndexType {
	return datastore.SYSTEM
}

func (pi *dictionaryCacheIndex) SeekKey() expression.Expressions {
	return pi.idxKey
}

func (pi *dictionaryCacheIndex) RangeKey() expression.Expressions {
	return pi.idxKey
}

func (pi *dictionaryCacheIndex) Condition() expression.Expression {
	return nil
}

func (pi *dictionaryCacheIndex) IsPrimary() bool {
	return pi.primary
}

func (pi *dictionaryCacheIndex) State() (state datastore.IndexState, msg string, err errors.Error) {
	if pi.primary || distributed.RemoteAccess().WhoAmI() != "" {
		return datastore.ONLINE, "", nil
	} else {
		return datastore.OFFLINE, "", nil
	}
}

func (pi *dictionaryCacheIndex) Statistics(requestId string, span *datastore.Span) (
	datastore.Statistics, errors.Error) {
	return nil, nil
}

func (pi *dictionaryCacheIndex) Drop(requestId string) errors.Error {
	return errors.NewSystemIdxNoDropError(nil, "")
}

func (pi *dictionaryCacheIndex) Scan(requestId string, span *datastore.Span, distinct bool, limit int64,
	cons datastore.ScanConsistency, vector timestamp.Vector, conn *datastore.IndexConnection) {

	if span == nil || pi.primary {
		if err := setPrimaryKeyFilter(span, conn); err != nil {
			conn.Error(err)
			conn.Sender().Close()
			return
		}
		pi.ScanEntries(requestId, limit, cons, vector, conn)
	} else {
		var entry *datastore.IndexEntry
		defer conn.Sender().Close()

		spanEvaluator, err := compileSpan(span)
		if err != nil {
			conn.Error(err)
			return
		}

		// now that the node name can change in flight, use a consistent one across the scan
		whoAmI := encodeNodeName(distributed.RemoteAccess().WhoAmI())

		idx := spanEvaluator.isEquals()
		if idx >= 0 {
			if spanEvaluator.key(idx) == whoAmI {
				dictionary.DictCacheEntriesForeach(func(name string, d interface{}) bool {
					entry = &datastore.IndexEntry{
						PrimaryKey: distributed.RemoteAccess().MakeKey(whoAmI, name),
						EntryKey:   value.Values{value.NewValue(whoAmI)},
					}
					return true
				}, func() bool {
					return sendSystemKey(conn, entry)
				})
			} else {
				nodes := []string{decodeNodeName(spanEvaluator.key(idx))}
				distributed.RemoteAccess().GetRemoteKeys(nodes, pi.keyspace.name, func(id string) bool {
					n, _ := distributed.RemoteAccess().SplitKey(id)
					indexEntry := datastore.IndexEntry{
						PrimaryKey: id,
						EntryKey:   value.Values{value.NewValue(n)},
					}
					return sendSystemKey(conn, &indexEntry)
				}, func(warn errors.Error) {
					if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) {
						conn.Warning(warn)
					}
				}, distributed.NO_CREDS, "")
			}
		} else {
			nodes := distributed.RemoteAccess().GetNodeNames()
			eligibleNodes := []string{}
			for _, node := range nodes {
				encodedNode := encodeNodeName(node)

				if spanEvaluator.evaluate(encodedNode) {
					if encodedNode == whoAmI {
						dictionary.DictCacheEntriesForeach(func(name string, d interface{}) bool {
							entry = &datastore.IndexEntry{
								PrimaryKey: distributed.RemoteAccess().MakeKey(whoAmI, name),
								EntryKey:   value.Values{value.NewValue(whoAmI)},
							}
							return true
						}, func() bool {
							return sendSystemKey(conn, entry)
						})
					} else {
						eligibleNodes = append(eligibleNodes, node)
					}
				}
			}
			if len(eligibleNodes) > 0 {
				distributed.RemoteAccess().GetRemoteKeys(eligibleNodes, pi.keyspace.name, func(id string) bool {
					n, _ := distributed.RemoteAccess().SplitKey(id)
					indexEntry := datastore.IndexEntry{
						PrimaryKey: id,
						EntryKey:   value.Values{value.NewValue(n)},
					}
					return sendSystemKey(conn, &indexEntry)
				}, func(warn errors.Error) {
					if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) {
						conn.Warning(warn)
					}
				}, distributed.NO_CREDS, "")
			}
		}
	}
}

func (pi *dictionaryCacheIndex) ScanEntries(requestId string, limit int64, cons datastore.ScanConsistency,
	vector timestamp.Vector, conn *datastore.IndexConnection) {
	var entry *datastore.IndexEntry

	defer conn.Sender().Close()

	// now that the node name can change in flight, use a consistent one across the scan
	whoAmI := encodeNodeName(distributed.RemoteAccess().WhoAmI())
	dictionary.DictCacheEntriesForeach(func(name string, d interface{}) bool {
		entry = &datastore.IndexEntry{PrimaryKey: distributed.RemoteAccess().MakeKey(whoAmI, name)}
		return true
	}, func() bool {
		return sendSystemKey(conn, entry)
	})
	distributed.RemoteAccess().GetRemoteKeys([]string{}, pi.keyspace.name, func(id string) bool {
		indexEntry := datastore.IndexEntry{PrimaryKey: id}
		return sendSystemKey(conn, &indexEntry)
	}, func(warn errors.Error) {
		if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) {
			conn.Warning(warn)
		}
	}, distributed.NO_CREDS, "")
}
