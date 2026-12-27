//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package system

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/distributed"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/natural"
	"github.com/couchbase/query/timestamp"
	"github.com/couchbase/query/value"
)

type naturalchatsKeyspace struct {
	keyspaceBase
	indexer datastore.Indexer
}

// hasChatAccess reports whether one of users is listed in item's "users" field.
// An empty users list means the requester is an admin, who always has access.
// A missing or malformed "users" field denies access rather than allowing it.
func hasChatAccess(item value.Value, users []string) bool {
	if len(users) == 0 {
		return true
	}
	val, ok := item.Field("users")
	if !ok {
		return false
	}
	userlist, ok := val.Actual().([]interface{})
	if !ok {
		return false
	}
	for _, u := range userlist {
		if ustr, ok := u.(string); ok && slices.Contains(users, ustr) {
			return true
		}
	}
	return false
}

// hasChatUsers reports whether item is a chat document, with the users hasChatAccess checks
func hasChatUsers(item value.Value) bool {
	if item == nil {
		return false
	}
	_, ok := item.Field("users")
	return ok
}

func (b *naturalchatsKeyspace) Count(context datastore.QueryContext) (int64, errors.Error) {
	// only local active chats + paused chats
	var count int64

	users := datastore.NonAdminUsers(context.Credentials())

	natural.ForEachConversation(func(chatId string, entry *natural.ChatEntry) bool {
		if entry.CheckUser(users) == nil {
			count++
		}
		return true
	}, nil)

	store := context.Datastore()
	if store == nil {
		context.Warning(errors.NewNoDatastoreError())
	} else {
		keys := []string{}
		var handler func(key string, keyspace datastore.Keyspace) errors.Error
		if users != nil && len(users) > 0 {
			handler = func(key string, keyspace datastore.Keyspace) errors.Error {
				if strings.HasPrefix(key, natural.CHAT_DOC_PREFIX) {
					keys = append(keys, key)
				}
				return nil
			}
		} else {
			handler = func(key string, keyspace datastore.Keyspace) errors.Error {
				if strings.HasPrefix(key, natural.CHAT_DOC_PREFIX) {
					count++
				}
				return nil
			}
		}
		err := natural.ScanQueryMetadataForNLChat(nil,
			handler,
			nil)
		if err != nil {
			if err.Code() == errors.E_ENTERPRISE_FEATURE {
				return count, nil
			}
			context.Warning(err)
		}

		if len(keys) > 0 {
			queryMetadata, err := store.GetQueryMetadata()
			if err != nil {
				context.Warning(err)
			} else {
				fetchMap := make(map[string]value.AnnotatedValue, len(keys))
				queryMetadata.Fetch(keys, fetchMap, datastore.NULL_QUERY_CONTEXT, nil, nil, false)
				for _, key := range keys {
					if val, ok := fetchMap[key]; ok {
						b, err := natural.GetChatDataFromObjectValue(val)
						if err != nil {
							context.Warning(errors.NewQueryMetadataError("unexpected document for key "+key, err))
							continue
						}
						if b != nil {
							item := value.NewAnnotatedValue(b)
							if hasChatAccess(item, users) {
								count++
							}
						}
					}
				}
			}
		}
	}
	return count, nil
}

func (b *naturalchatsKeyspace) Fetch(keys []string, keysMap map[string]value.AnnotatedValue, context datastore.QueryContext,
	subPath []string, projection []string, useSubDoc bool) errors.Errors { // Bulk key-value fetch from this keyspace

	var creds distributed.Creds

	users := datastore.NonAdminUsers(context.Credentials())

	if len(users) == 0 {
		creds = distributed.NO_CREDS
	} else {
		creds = distributed.Creds(users[0])
	}

	whoamI := distributed.RemoteAccess().WhoAmI()
	diskkeys := []string{}
	for _, key := range keys {

		prefixlen := len(natural.CHAT_DOC_PREFIX)
		if len(key) > prefixlen && key[:prefixlen] == natural.CHAT_DOC_PREFIX {
			diskkeys = append(diskkeys, key)
			continue
		}

		node, localkey := distributed.RemoteAccess().SplitKey(key)

		// a key without a node is local, as in system:active_requests
		if node == "" || node == whoamI {
			rv := natural.GetConversation(localkey)
			if rv == nil {
				continue // no such chat, possibly removed
			}
			ce := rv.(*natural.ChatEntry)
			if err := ce.CheckUser(users); err != nil {
				continue
			}
			itemMap := natural.FormatChatEntry(ce)
			itemMap["node"] = whoamI
			item := value.NewAnnotatedValue(itemMap)
			item.SetId(key)

			keysMap[key] = item
		} else {
			// GetRemoteDoc escapes the key: the remote node runs as the internal user, so a crafted key that
			// ended the path (e.g. with '#' or '?') could drop or override the impersonated user and skip the
			// ownership check
			distributed.RemoteAccess().GetRemoteDoc(node, localkey, "natural_chats", "GET",
				func(doc map[string]interface{}) {
					if doc != nil {
						doc["node"] = node
						item := value.NewAnnotatedValue(doc)
						item.SetId(key)
						keysMap[key] = item
					}
				},
				func(warn errors.Error) {
					if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) && !warn.HasCause(errors.E_NL_CHAT_WRONG_USER) {
						context.Warning(warn)
					}
				}, creds, "", nil)
		}
	}

	var errs errors.Errors
	if len(diskkeys) > 0 {
		store := context.Datastore()
		if store == nil {
			return []errors.Error{errors.NewNoDatastoreError()}
		} else {
			queryMetadata, err := store.GetQueryMetadata()
			if err != nil {
				if !(err.Code() == errors.E_CB_KEYSPACE_NOT_FOUND &&
					strings.Contains(err.Error(), "No bucket named QUERY_METADATA")) {
					return []errors.Error{err}
				}
				return nil
			}
			fetchMap := make(map[string]value.AnnotatedValue, len(diskkeys))
			errs = queryMetadata.Fetch(diskkeys, fetchMap, datastore.NULL_QUERY_CONTEXT, nil, nil, false)
			for _, key := range diskkeys {
				if val, ok := fetchMap[key]; ok {
					b, err := natural.GetChatDataFromObjectValue(val)
					if err != nil {
						context.Warning(errors.NewQueryMetadataError("unexpected document for key "+key, err))
						continue
					}
					if b != nil {
						item := value.NewAnnotatedValue(b)
						if !hasChatAccess(item, users) {
							continue
						}
						chatId := strings.TrimPrefix(key, natural.CHAT_DOC_PREFIX)
						item.SetId(key)
						item.SetField("paused", true)
						item.SetField("chatId", chatId)
						keysMap[key] = item
					}
				}
			}
		}
	}
	return errs
}

func (b *naturalchatsKeyspace) Delete(deletes value.Pairs, context datastore.QueryContext, preserveMutations bool) (
	int, value.Pairs, errors.Errors) {

	var creds distributed.Creds

	users := datastore.NonAdminUsers(context.Credentials())

	if len(users) == 0 {
		creds = distributed.NO_CREDS
	} else {
		creds = distributed.Creds(users[0])
	}

	whoAmI := distributed.RemoteAccess().WhoAmI()
	var err errors.Error
	diskPairs := []value.Pair{}
	deletedCount := 0
	deleted := []value.Pair{}

	for _, pair := range deletes {
		name := pair.Name
		prefixlen := len(natural.CHAT_DOC_PREFIX)
		if len(name) > prefixlen && name[:prefixlen] == natural.CHAT_DOC_PREFIX {
			diskPairs = append(diskPairs, pair)
			continue
		}
		node, localKey := distributed.RemoteAccess().SplitKey(name)

		// a key without a node is local, as in system:active_requests
		local := node == "" || node == whoAmI
		if !local {
			// remote entry
			// a chat the remote node did not delete (another user's, or no longer there) is not counted.
			// If the node has become the local node since the deletes started, the chat is deleted here
			var done bool
			done, local = remoteMutation(node, "natural_chats", "DELETE", localKey, "", creds,
				func(warn errors.Error) {
					// as for a local chat, one that expired or was paused after the scan is skipped silently
					if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) &&
						!warn.HasCause(errors.E_NL_NO_SUCH_CHAT) {
						context.Warning(warn)
					}
				})
			if done {
				deletedCount++
			} else if !local {
				continue
			}
		}

		// local entry
		if local {
			var removed bool
			removed, err = natural.RemoveChat(localKey, users)

			// a chat that expired or was paused after the scan is no longer in the cache: nothing to delete
			// (a paused chat is deleted through its disk key, if it was scanned)
			if err != nil && err.HasCause(errors.E_NL_NO_SUCH_CHAT) {
				err = nil
				continue
			}
			if err == nil {
				if !removed {
					// already removed or paused, possibly by another routine
					continue
				}
				deletedCount++
			}
		}

		if err != nil {
			errs := errors.Errors{err}
			if preserveMutations {
				return deletedCount, deleted, errs
			} else {
				return deletedCount, nil, errs
			}
		} else {
			if preserveMutations {
				deleted = append(deleted, pair)
			}
		}
	}

	var errs errors.Errors
	var diskdeletes []value.Pair
	var dCount int
	var derrs errors.Errors
	if len(diskPairs) > 0 {
		store := context.Datastore()
		fetchKeys := []string{}
		allowedpairs := []value.Pair{}
		if store == nil {
			errs = []errors.Error{errors.NewNoDatastoreError()}
			if preserveMutations {
				return deletedCount, deleted, errs
			} else {
				return deletedCount, nil, errs
			}
		} else {
			queryMetadata, err := store.GetQueryMetadata()
			if err != nil {
				errs = []errors.Error{err}
				if preserveMutations {
					return deletedCount, deleted, errs
				} else {
					return deletedCount, nil, errs
				}
			}

			for _, pair := range diskPairs {
				if len(users) > 0 && !hasChatUsers(pair.Value) {
					// not the chat document: a DELETE ... USE KEYS that needs nothing from the document doesn't
					// fetch it (dummy fetch), and has an empty document without the users to check, so fetch it.
					// An unrestricted user has access to any chat and needs no document
					fetchKeys = append(fetchKeys, pair.Name)
				} else if hasChatAccess(pair.Value, users) {
					allowedpairs = append(allowedpairs, pair)
				} else {
					errs = append(errs, errors.NewNaturalLanguageRequestError(errors.E_NL_CHAT_WRONG_USER,
						map[string]interface{}{"key": pair.Name}))
				}
			}

			if len(fetchKeys) > 0 {
				fetchMap := make(map[string]value.AnnotatedValue, len(fetchKeys))

				// keep the E_NL_CHAT_WRONG_USER errors of the chats checked above
				errs = append(errs, queryMetadata.Fetch(fetchKeys, fetchMap, datastore.NULL_QUERY_CONTEXT, nil, nil,
					false)...)
				for _, key := range fetchKeys {
					if val, ok := fetchMap[key]; ok {
						b, err := natural.GetChatDataFromObjectValue(val)
						if err != nil {
							context.Warning(errors.NewQueryMetadataError("unexpected document for key "+key, err))
							continue
						}
						if b != nil {
							item := value.NewAnnotatedValue(b)
							if !hasChatAccess(item, users) {
								errs = append(errs, errors.NewNaturalLanguageRequestError(errors.E_NL_CHAT_WRONG_USER,
									map[string]interface{}{"key": key}))
								continue
							}
							allowedpairs = append(allowedpairs, value.Pair{Name: key, Value: item})
						}
					}
				}
			}
			if len(allowedpairs) > 0 {
				dCount, diskdeletes, derrs = queryMetadata.Delete(allowedpairs, context, preserveMutations)
				deletedCount += dCount
				if preserveMutations {
					deleted = append(deleted, diskdeletes...)
				}
				if len(derrs) > 0 {
					errs = append(errs, derrs...)
				}
			}
		}
	}

	if preserveMutations {
		return deletedCount, deleted, errs
	} else {
		return deletedCount, nil, errs
	}
}

func (b *naturalchatsKeyspace) Update(updates value.Pairs, context datastore.QueryContext, preserveMutations bool) (
	int, value.Pairs, errors.Errors) {

	var errs errors.Errors
	var creds distributed.Creds

	users := datastore.NonAdminUsers(context.Credentials())

	if len(users) == 0 {
		creds = distributed.NO_CREDS
	} else {
		creds = distributed.Creds(users[0])
	}
	whoAmI := distributed.RemoteAccess().WhoAmI()
	updatedCount := 0
	var updated value.Pairs

	// algebra.ValidateSystemUpdate only allows SET of inactivityTimeout, so no other field needs checking
	for _, pair := range updates {
		name := pair.Name
		var err errors.Error

		// paused (on-disk) chats cannot be updated
		prefixlen := len(natural.CHAT_DOC_PREFIX)
		if len(name) > prefixlen && name[:prefixlen] == natural.CHAT_DOC_PREFIX {
			err = errors.NewSystemNotSupportedError(nil, fmt.Sprintf("UPDATE not supported for paused chats in system:natural_chats, chatid: %s", name[prefixlen:]))
		} else if t, ok := pair.Value.Field("inactivityTimeout"); !ok {
			err = errors.NewUpdateInvalidField(name, "inactivityTimeout", true)
		} else if timeout, perr := natural.ParseChatTimeout(t.Actual()); perr != nil {
			// validate here so remote chats fail the same way as local ones
			err = errors.NewNaturalLanguageRequestError(errors.E_NL_INVALID_CHAT_TIMEOUT, perr)
		} else {
			node, localKey := distributed.RemoteAccess().SplitKey(name)

			// a key without a node is local, as in system:active_requests
			local := node == "" || node == whoAmI
			if !local {
				data := map[string]interface{}{
					"inactivityTimeout": t.Actual(),
				}
				dt, derr := json.Marshal(data)
				if derr != nil {
					err = errors.NewSystemDatastoreError(derr, "")
				} else {
					// a chat the remote node did not update is not counted. If the node has become the local
					// node since the updates started, the chat is updated here
					var done bool
					done, local = remoteMutation(node, "natural_chats", "PATCH", localKey, string(dt), creds,
						func(warn errors.Error) {
							// as for a local chat, one that expired or was paused after the scan is skipped silently
							if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) &&
								!warn.HasICause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) &&
								!warn.HasCause(errors.E_NL_NO_SUCH_CHAT) {
								context.Warning(warn)
							}
						})
					if !done && !local {
						continue
					}
				}
			}

			// local entry
			if local {
				err = natural.ProcessAlterChat(localKey, users, timeout)

				// a chat that expired or was paused after the scan is no longer in the cache: nothing to update
				if err != nil && err.HasCause(errors.E_NL_NO_SUCH_CHAT) {
					continue
				}
			}
		}

		if err != nil {
			errs = append(errs, err)
		} else {
			updatedCount++
			if preserveMutations {
				updated = append(updated, pair)
			}
		}
	}

	if preserveMutations {
		return updatedCount, updated, errs
	}
	return updatedCount, nil, errs
}

func (b *naturalchatsKeyspace) Id() string {
	return b.name
}

func (b *naturalchatsKeyspace) Indexer(name datastore.IndexType) (datastore.Indexer, errors.Error) {
	return b.indexer, nil
}

func (b *naturalchatsKeyspace) Indexers() ([]datastore.Indexer, errors.Error) {
	return []datastore.Indexer{b.indexer}, nil
}

func (b *naturalchatsKeyspace) Name() string {
	return b.name
}

func (b *naturalchatsKeyspace) NamespaceId() string {
	return b.namespace.Id()
}

func (b *naturalchatsKeyspace) Release(close bool) {
}

func (b *naturalchatsKeyspace) Size(context datastore.QueryContext) (int64, errors.Error) {
	return -1, nil
}

func NewNaturalChatsKeyspace(p *namespace) (*naturalchatsKeyspace, errors.Error) {
	b := new(naturalchatsKeyspace)
	setKeyspaceBase(&b.keyspaceBase, p, KEYSPACE_NAME_NATURAL_CHAT)

	primary := &naturalChatIndex{
		name:     PRIMARY_INDEX_NAME,
		primary:  true,
		keyspace: b,
	}
	b.indexer = newSystemIndexer(b, primary)
	setIndexBase(&primary.indexBase, b.indexer)

	expr, err := parser.Parse(`node`)

	if err == nil {
		key := expression.Expressions{expr}
		nodes := &naturalChatIndex{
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

type naturalChatIndex struct {
	indexBase
	name     string
	primary  bool
	keyspace *naturalchatsKeyspace
	idxKey   expression.Expressions
}

func (pi *naturalChatIndex) Condition() expression.Expression {
	return nil
}

func (pi *naturalChatIndex) Drop(requestId string) errors.Error {
	return errors.NewSystemIdxNoDropError(nil, "")
}

func (pi *naturalChatIndex) Id() string {
	return pi.name
}

func (pi *naturalChatIndex) IsPrimary() bool {
	return pi.primary
}

func (pi *naturalChatIndex) KeyspaceId() string {
	return pi.keyspace.Id()
}

func (pi *naturalChatIndex) Name() string {
	return pi.name
}

func (pi *naturalChatIndex) RangeKey() expression.Expressions {
	return pi.idxKey
}

func (pi *naturalChatIndex) Scan(requestId string, span *datastore.Span, distinct bool, limit int64,
	cons datastore.ScanConsistency, vector timestamp.Vector, conn *datastore.IndexConnection) {
	if span == nil || pi.primary {
		if err := setPrimaryKeyFilter(span, conn); err != nil {
			conn.Error(err)
			conn.Sender().Close()
			return
		}
		pi.ScanEntries(requestId, limit, cons, vector, conn)
	} else {

		defer conn.Sender().Close()

		var dsEntry *datastore.IndexEntry

		whoAmI := distributed.RemoteAccess().WhoAmI()
		spanEvaluator, err := compileSpan(span)
		if err != nil {
			conn.Error(err)
			return
		}

		process := func(chatId string, entry *natural.ChatEntry) bool {
			dsEntry = &datastore.IndexEntry{
				PrimaryKey: distributed.RemoteAccess().MakeKey(whoAmI, chatId),
				EntryKey:   value.Values{value.NewValue(whoAmI)},
			}
			return true
		}

		send := func() bool {
			return sendSystemKey(conn, dsEntry)
		}

		idx := spanEvaluator.isEquals()
		if idx >= 0 {
			if spanEvaluator.key(idx) == whoAmI {
				natural.ForEachConversation(process, send)
			} else {
				nodes := []string{decodeNodeName(spanEvaluator.key(idx))}
				distributed.RemoteAccess().GetRemoteKeys(nodes, "natural_chats", func(id string) bool {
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
				if spanEvaluator.evaluate(node) {
					if node == whoAmI {
						natural.ForEachConversation(process, send)
					} else {
						eligibleNodes = append(eligibleNodes, node)
					}
				}
			}

			if len(eligibleNodes) > 0 {
				distributed.RemoteAccess().GetRemoteKeys(eligibleNodes, "natural_chats", func(id string) bool {
					n, _ := distributed.RemoteAccess().SplitKey(id)
					indexEntry := datastore.IndexEntry{
						PrimaryKey: id,
						EntryKey:   value.Values{value.NewValue(n)},
					}
					return sendSystemKey(conn, &indexEntry)
				},
					func(warn errors.Error) {
						if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) {
							conn.Warning(warn)
						}
					}, distributed.NO_CREDS, "")
			}
		}
	}
}

func (pi *naturalChatIndex) ScanEntries(requestId string, limit int64, cons datastore.ScanConsistency,
	vector timestamp.Vector, conn *datastore.IndexConnection) {

	defer conn.Sender().Close()
	var entry *datastore.IndexEntry

	whoAmI := distributed.RemoteAccess().WhoAmI()
	natural.ForEachConversation(
		func(chatId string, elem *natural.ChatEntry) bool {
			entry = &datastore.IndexEntry{PrimaryKey: distributed.RemoteAccess().MakeKey(whoAmI, chatId)}
			return true
		},
		func() bool {
			return sendSystemKey(conn, entry)
		})

	distributed.RemoteAccess().GetRemoteKeys([]string{}, "natural_chats", func(id string) bool {
		indexEntry := datastore.IndexEntry{PrimaryKey: id}
		return sendSystemKey(conn, &indexEntry)
	}, func(warn errors.Error) {
		if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) {
			conn.Warning(warn)
		}
	}, distributed.NO_CREDS, "")

	err := natural.ScanQueryMetadataForNLChat(nil,
		func(key string, keyspace datastore.Keyspace) errors.Error {
			if strings.HasPrefix(key, natural.CHAT_DOC_PREFIX) {
				indexEntry := datastore.IndexEntry{PrimaryKey: key}
				sendSystemKey(conn, &indexEntry)
			}
			return nil
		},
		nil)
	if err != nil {
		if err.Code() == errors.E_ENTERPRISE_FEATURE {
			return
		}
		conn.Error(err)
		return
	}
}

func (pi *naturalChatIndex) SeekKey() expression.Expressions {
	return pi.idxKey
}

func (pi *naturalChatIndex) State() (state datastore.IndexState, msg string, err errors.Error) {
	return datastore.ONLINE, "", nil
}

func (pi *naturalChatIndex) Statistics(requestId string, span *datastore.Span) (datastore.Statistics, errors.Error) {
	return nil, nil
}

func (pi *naturalChatIndex) Type() datastore.IndexType {
	return datastore.SYSTEM
}
