//  Copyright 2021-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

// package couchbase provides low level access to the KV store and the orchestrator
package couchbase

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/couchbase/gomemcached"
	memcached "github.com/couchbase/gomemcached/client" // package name is 'memcached'
	qerrors "github.com/couchbase/query/errors"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/util"
	"github.com/golang/snappy"
)

// Mutation Token
type MutationToken struct {
	VBid  uint16 // vbucket id
	Guard uint64 // vbuuid
	Value uint64 // sequence number
}

// Maximum number of times to retry a chunk of a bulk get on error.
const maxBulkRetries = 5000
const backOffDuration time.Duration = 100 * time.Millisecond
const deadlineGranularity time.Duration = 100 * time.Millisecond
const minBackOffRetriesLimit = 25  // backOff() sleeps 0.1s * attempt: 0.1s * (1 + ... + 24), about 30s in all
const maxBackOffRetriesLimit = 100 // 0.1s * (1 + ... + 99), about 8 min in all

// if KV has dealt with too many requests in the current period, we will wait this much
const defThrottleRequeue = 500 * time.Millisecond
const maxThrottleRequeue = 1000000 // incoming value is an int in microseconds
const throttleAdjustment = 1000    // we wait 5% less than what KV says

// GET_COLLECTION_ID response extras: 8-byte manifest uid and 4-byte collection id
const collectionCIDExtrasLen = 12

// Return true if error is KEY_EEXISTS
func IsKeyEExistsError(err error) bool {

	res, ok := err.(*gomemcached.MCResponse)
	if ok && res.Status == gomemcached.KEY_EEXISTS {
		return true
	}

	return false
}

// Return true if error is KEY_ENOENT
func IsKeyNoEntError(err error) bool {

	res, ok := err.(*gomemcached.MCResponse)
	if ok && res.Status == gomemcached.KEY_ENOENT {
		return true
	}

	return false
}

// Return true if error suggests a bucket refresh is required
func IsRefreshRequired(err error) bool {

	res, ok := err.(*gomemcached.MCResponse)
	if ok && (res.Status == gomemcached.NO_BUCKET || res.Status == gomemcached.NOT_MY_VBUCKET) {
		return true
	}

	return false
}

// similar to IsRefreshRequired(), but handles nested errors
func CanRetryWithRefresh(err qerrors.Error) bool {
	if err != nil {
		return err.ContainsText(gomemcached.StatusNames[gomemcached.NOT_MY_VBUCKET]) ||
			err.ContainsText(gomemcached.StatusNames[gomemcached.NO_BUCKET])
	}
	return false
}

// Return true if err indicates a client-side KV timeout/network condition, or a KV-side
// SyncWrite ambiguity, where the mutation request may already have reached the server
// (and may still commit) despite the client giving up waiting for a definite response --
// the outcome is ambiguous, not a definite failure, and is worth retrying rather than
// failing immediately.
func IsAmbiguousTimeoutError(err qerrors.Error) bool {
	if err != nil {
		return err.ContainsText("i/o timeout") ||
			err.ContainsText("connection timed out") ||
			err.ContainsText("no route to host") ||
			err.ContainsText("network is unreachable") ||
			err.ContainsText("connection reset by peer") ||
			err.ContainsText("broken pipe") ||
			err.ContainsText("use of closed network connection") ||
			err.ContainsText(gomemcached.StatusNames[gomemcached.SYNC_WRITE_AMBIGUOUS])
	}
	return false
}

func IsBucketNotFound(err error) bool {
	return strings.Contains(err.Error(), BUCKET_NOT_FOUND) ||
		strings.Contains(err.Error(), BUCKET_UUID_MISMATCH)
}

// MB-75752: after memcached on a KV node restarts, the bucket isn't available on that node until it has been loaded
// again, and SELECT_BUCKET on a new connection fails with KEY_ENOENT in the meantime. That isn't a document that
// doesn't exist, so it is replaced by a bucketNotAvailableError, which getVbConnection() retries. Its text must contain
// neither "KEY_ENOENT", which is taken for a key not found, nor BUCKET_NOT_FOUND, which isn't retried.
const BUCKET_NOT_AVAILABLE = "Bucket not available on KV node"

type bucketNotAvailableError struct {
	bucket string
	node   string
}

func (e *bucketNotAvailableError) Error() string {
	if e.node == "" {
		return BUCKET_NOT_AVAILABLE + ": " + e.bucket
	}
	return BUCKET_NOT_AVAILABLE + " " + e.node + ": " + e.bucket
}

// Return true if a KV node didn't have the bucket when a connection selected it, possibly wrapped in another error
func IsBucketNotAvailable(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := err.(*bucketNotAvailableError); ok {
		return true
	}
	return strings.Contains(err.Error(), BUCKET_NOT_AVAILABLE)
}

// Replace a SELECT_BUCKET KEY_ENOENT response with a bucketNotAvailableError, leaving any other error as it is
func selectBucketError(err error, bucket, node string) error {
	if res, ok := err.(*gomemcached.MCResponse); ok && res.Opcode == gomemcached.SELECT_BUCKET &&
		res.Status == gomemcached.KEY_ENOENT {
		return &bucketNotAvailableError{bucket: bucket, node: node}
	}
	return err
}

// Return true if a collection is not known
func IsUnknownCollection(err error) bool {

	res, ok := err.(*gomemcached.MCResponse)
	if ok && (res.Status == gomemcached.UNKNOWN_COLLECTION) {
		return true
	}

	return false
}

// infrastructure for GetBulk() and do()
type doDescriptor struct {
	retry           bool
	delay           time.Duration
	discard         bool
	useReplicas     bool
	version         int
	replica         int
	backOffAttempts int
	attempts        int
	maxTries        int
	errorString     string
	amendReplica    bool
	pool            *connectionPool
	notAvailSince   int64 // MB-75752: when the operation began waiting for a node to load the bucket
	setupSince      int64 // when a new connection first timed out in setup (TLS handshake or HELLO)
}

// MB-75752: while a node loads the bucket, the operations waiting for it refresh the bucket at most this often
// between them: often enough to stop early if the bucket was dropped, without an ns_server request, a bucket lock and
// a log line from every waiting operation
var notAvailRefreshInterval = time.Second

// Return true if the caller is to refresh the bucket now, for a node that hasn't loaded it
func (b *Bucket) notAvailRefreshDue(now int64) bool {
	last := atomic.LoadInt64(&b.notAvailRefresh)
	return now-last >= int64(notAvailRefreshInterval) && atomic.CompareAndSwapInt64(&b.notAvailRefresh, last, now)
}

// the operations retrying a node that doesn't answer the TLS handshake or HELLO refresh the bucket at most this often
// between them
var setupRefreshInterval = time.Second

// Return true if the caller is to refresh the bucket now, for a node that doesn't answer the TLS handshake or HELLO
func (b *Bucket) setupRefreshDue(now int64) bool {
	last := atomic.LoadInt64(&b.setupRefresh)
	return now-last >= int64(setupRefreshInterval) && atomic.CompareAndSwapInt64(&b.setupRefresh, last, now)
}

// The outcome of a refresh for a node that hadn't loaded the bucket, kept for the operations that didn't make it
type notAvailOutcome struct {
	at          int64  // when the refresh ended
	errorString string // the error format for a dropped bucket or a new UUID, or "" if neither
}

// Keep the outcome of a refresh, unless that of one that ended later is already kept
func (b *Bucket) setNotAvailOutcome(o *notAvailOutcome) {
	for {
		cur := atomic.LoadPointer(&b.notAvailOutcome)
		if cur != nil && (*notAvailOutcome)(cur).at >= o.at {
			return
		}
		if atomic.CompareAndSwapPointer(&b.notAvailOutcome, cur, unsafe.Pointer(o)) {
			return
		}
	}
}

// Return the error format of the last refresh for a node that hadn't loaded the bucket, if it ended at or after the
// given time and found the bucket dropped or with a new UUID; "" otherwise
func (b *Bucket) notAvailGone(since int64) string {
	cur := atomic.LoadPointer(&b.notAvailOutcome)
	if cur == nil || (*notAvailOutcome)(cur).at < since {
		return ""
	}
	return (*notAvailOutcome)(cur).errorString
}

// Return true if a node is assigned to the vbucket's replica after this one, for a use_replica read to move to: a
// vbucket's chain has -1 for a replica without a node, e.g. on a single node or after a failover before a rebalance
func (b *Bucket) nextReplicaAssigned(vb uint32, replica int) bool {
	vbm := b.VBServerMap()
	if replica >= vbm.NumReplicas || int(vb) >= len(vbm.VBucketMap) {
		return false
	}
	chain := vbm.VBucketMap[vb]
	return replica+1 < len(chain) && chain[replica+1] >= 0
}

const BUCKET_UUID_MISMATCH = "Bucket uuid does not match the requested"
const BUCKET_NOT_FOUND = "Bucket not found"
const HTTP_400 = "HTTP error 400"
const HTTP_404 = "HTTP error 404"

// Given a vbucket number, returns a memcached connection to it.
// The connection must be returned to its pool after use.
func (b *Bucket) getConnectionToVBucket(vb uint32, desc *doDescriptor) (*memcached.Client, *connectionPool, error) {
	vbm := b.VBServerMap()
	if int(vb) >= len(vbm.VBucketMap) {
		return nil, nil, fmt.Errorf("primitives/couchbase: vbmap smaller than vbucket list: %v vs. %v",
			vb, vbm.VBucketMap)
	}
	for {
		if desc.replica+1 > len(vbm.VBucketMap[vb]) {
			return nil, nil, fmt.Errorf("primitives/couchbase: invalid vbmap entry for vb %v (len %v, replicas %v)", vb,
				len(vbm.VBucketMap[vb]), vbm.NumReplicas)
		}
		masterId := vbm.VBucketMap[vb][desc.replica]
		if masterId < 0 {
			return nil, nil, fmt.Errorf("primitives/couchbase: No master for vbucket %d", vb)
		}
		if desc.useReplicas && vbm.IsDown(masterId) && desc.replica < vbm.NumReplicas {
			desc.replica++
			continue
		}
		pool := b.getConnPool(masterId)
		conn, err := pool.Get()
		if err != errClosedPool {
			return conn, pool, err
		}
		// If conn pool was closed, because another goroutine refreshed the vbucket map, retry...
	}
}

// first part of the retry loop: get a connection and handle errors
// The collections manifest is a bucket-level resource available from any KV node, so we use getVbConnection
// with random=true to pick an arbitrary node while still benefiting from its built-in retry and error-handling logic.
func (b *Bucket) getVbConnection(vb uint32, desc *doDescriptor, random bool) (conn *memcached.Client, pool *connectionPool, err error) {
	mark := util.Now()
	desc.errorString = ""

	if random {
		desc.pool = nil
		conn, pool, err = b.getRandomConnection()
	} else if desc.pool != nil {
		// if we had a NMVB and have successfully identified the pool for the correct node, use it
		// if it doesn't work out, fall back to the old method
		pool = desc.pool
		desc.pool = nil
		conn, err = pool.Get()
		if conn == nil {
			conn, pool, err = b.getConnectionToVBucket(vb, desc)
		}
	} else {
		conn, pool, err = b.getConnectionToVBucket(vb, desc)
	}
	desc.retry = false
	if err == nil {
		atomic.AddUint64(&b.vbcTime, uint64(util.Since(mark)))
		return conn, pool, nil
	} else if err == errNoPool {
		if backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true) {
			rerr := b.Refresh()
			if rerr != nil {
				desc.retry = true
				errStr := rerr.Error()
				switch {
				case strings.Contains(errStr, BUCKET_UUID_MISMATCH):
					desc.retry = false
					desc.errorString = BUCKET_UUID_MISMATCH + " %v : %v"
				case strings.Contains(errStr, HTTP_404):
					desc.retry = false
					desc.errorString = BUCKET_NOT_FOUND + " %v : %v"
				default:
					desc.backOffAttempts++
				}
			} else {
				desc.retry = true
				desc.backOffAttempts++
			}
		} else {
			desc.errorString = "Connection Error no pool %v : %v"
		}
	} else if isConnError(err) || isSeveredConnectionError(err) {
		if backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true) {
			// every pool, unencrypted ones (e.g. the local node's) too, keeps the client's tls config it was built under,
			// so this and the checks below only see a mismatch after a security config change
			securityCfgMismatch := pool.tlsConfig != b.pool.client.tlsConfig

			// check for a new vbmap
			// Or if there is a mismatch between the current connection security config, and the one used to initialize the bucket's
			// connection pools. If there is, refresh the bucket
			if desc.version == b.Version || securityCfgMismatch {
				b.Refresh()
			}

			// if one's available, assume the master is up
			// Or if there was a connection security config mismatch, assume the master is up and the error was due to the
			// connection having been created with an older security config. The caller can retry the operation against the master
			if desc.version != b.Version || securityCfgMismatch {
				desc.version = b.Version
				desc.replica = 0
				desc.amendReplica = false
			} else if desc.useReplicas && b.nextReplicaAssigned(vb, desc.replica) {

				// see if we can use a replica
				desc.replica++
				desc.amendReplica = true
			}
			desc.backOffAttempts++
			desc.retry = true
		} else {
			desc.errorString = "Connection Error %v : %v"
		}
	} else if isAddrNotAvailable(err) {
		if backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true) {
			b.Refresh()
			desc.backOffAttempts++
			desc.retry = true
		} else {
			desc.errorString = "Out of ephemeral ports: %v : %v"
		}
	} else if IsBucketNotAvailable(err) {
		// MB-75752: the node is up but hasn't loaded the bucket yet (e.g. memcached restarted): wait and retry. The
		// operation is waiting from now, before its first backoff, so that it acts on a refresh that ends meanwhile
		if desc.notAvailSince == 0 {
			desc.notAvailSince = time.Now().UnixNano()
		}
		if backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true) {
			desc.retry = true

			// refresh now and then, unless another refresh has brought a new vbmap in the meantime, to stop early if
			// the bucket was dropped. Only one of the waiting operations refreshes at a time; the others act on the
			// outcome of a refresh made since they began waiting
			if desc.version == b.Version {
				if b.notAvailRefreshDue(time.Now().UnixNano()) {
					outcome := &notAvailOutcome{}
					if rerr := b.Refresh(); rerr != nil {
						errStr := rerr.Error()
						switch {
						case strings.Contains(errStr, BUCKET_UUID_MISMATCH):
							outcome.errorString = BUCKET_UUID_MISMATCH + " %v : %v"
						case strings.Contains(errStr, HTTP_404):
							outcome.errorString = BUCKET_NOT_FOUND + " %v : %v"
						}
					}
					outcome.at = time.Now().UnixNano()
					b.setNotAvailOutcome(outcome)
				}
				if errorString := b.notAvailGone(desc.notAvailSince); errorString != "" {
					desc.retry = false
					desc.errorString = errorString
				}
			}

			// a new vbmap may have moved the vbucket; otherwise, as for a connection error, try a replica if allowed
			if desc.version != b.Version {
				desc.version = b.Version
				desc.replica = 0
				desc.amendReplica = false
			} else if desc.useReplicas && b.nextReplicaAssigned(vb, desc.replica) {
				desc.replica++
				desc.amendReplica = true
			}
			desc.backOffAttempts++
		} else if errorString := b.notAvailGone(desc.notAvailSince); errorString != "" {

			// out of retries: still report a dropped bucket that a refresh found
			desc.errorString = errorString
		} else {
			desc.errorString = "Connection Error %v : %v"
		}
	} else if isTimeoutError(err) {
		desc.retry = true
		securityCfgMismatch := pool.tlsConfig != b.pool.client.tlsConfig

		// check for a new vbmap
		// Or if there is a mismatch between the current connection security config, and the one used to initialize the bucket's
		// connection pools. If there is, refresh the bucket
		// The operations retrying a node that doesn't answer the TLS handshake or HELLO refresh at most once an interval
		// between them, not each on every retry: a new map usually comes streamed (a failover), which bumps the version
		setup := isSetupTimeout(err)
		if (desc.version == b.Version && (!setup || b.setupRefreshDue(time.Now().UnixNano()))) || securityCfgMismatch {
			b.Refresh()
		}

		// if one's available, assume the master is up
		// Or if there was a connection security config mismatch, assume the master is up and the error was due to the
		// connection having been created with an older security config. The caller can retry the operation against the master
		if desc.version != b.Version || securityCfgMismatch {
			desc.version = b.Version
			desc.replica = 0
			desc.amendReplica = false
		} else if desc.useReplicas && b.nextReplicaAssigned(vb, desc.replica) {

			// see if we can use a replica
			desc.replica++
			desc.amendReplica = true
		} else if setup {
			// the node accepted the connection but didn't answer the TLS handshake or HELLO (e.g. it hung): no
			// connection was made and nothing was sent, so as for a connection error, back off and retry, until a new
			// map (e.g. a failover) moves the vbucket, the node answers, or the retries run out; for no longer in all
			// than DefaultTimeout from the first such timeout, which is as long as a connection used to wait for HELLO.
			// A timeout connecting or authenticating isn't retried
			now := time.Now().UnixNano()
			if desc.setupSince == 0 {
				desc.setupSince = now
			}
			desc.retry = (DefaultTimeout <= 0 || now-desc.setupSince < int64(DefaultTimeout)) &&
				backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true)
			desc.backOffAttempts++
		} else {
			desc.retry = false
		}

		if !desc.retry {
			desc.errorString = "Connection Error %v : %v"
		}
	} else if isNoRouteError(err) || isHostChangedError(err) {
		desc.retry = true
		b.RefreshFully()
	}
	atomic.AddUint64(&b.vbcTime, uint64(util.Since(mark)))
	return nil, nil, err
}

// WOULD_THROTTLE response from KV
type delayResp struct {
	Delay int `json:"next_tick_us"`
}

func getDelay(resp *gomemcached.MCResponse) time.Duration {
	delayResp := &delayResp{}

	// the response is in usec and must be less than a second
	if json.Unmarshal(resp.Body, &delayResp) == nil && delayResp.Delay > 0 && delayResp.Delay < maxThrottleRequeue {
		return time.Duration(delayResp.Delay * throttleAdjustment)
	}

	return defThrottleRequeue
}

// second part of the retry loop: handle the command errors and retry strategy
func (b *Bucket) processOpError(vb uint32, lastError error, node string, desc *doDescriptor, pool *connectionPool) {
	desc.retry = false
	desc.discard = false
	desc.delay = time.Duration(0)

	// MB-30967 / MB-31001 implement back off for transient errors
	if resp, ok := lastError.(*gomemcached.MCResponse); ok {
		switch resp.Status {
		case gomemcached.NOT_MY_VBUCKET:

			// first, can we use the NMVB response vbmap entry?
			newPool, newNode := b.handleNMVB(vb, node, resp)

			// KV response might still send old map
			// go the old way if we don't have a different node
			if newPool != nil && newNode != node {
				desc.retry = true
				desc.pool = newPool
				desc.discard = b.obsoleteNode(node)
				break
			}

			// if it didn't work out, refresh and retry until we get a new vbmap
			desc.backOffAttempts++
			desc.retry = backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, false)
			if desc.retry && desc.version == b.Version {
				b.Refresh()
			}
			desc.version = b.Version

			// MB-28842: in case of NMVB, check if the node is still part of the map
			// and ditch the connection if it isn't.
			desc.discard = b.obsoleteNode(node)
		case gomemcached.WOULD_THROTTLE:
			desc.retry = true
			desc.delay = getDelay(resp)
			atomic.AddUint64(&b.kvThrottleCount, 1)
			atomic.AddUint64(&b.kvThrottleDuration, uint64(desc.delay))
			if desc.delay > backOffDuration {
				Suspend(b.Name, desc.delay, node)
			}
		case gomemcached.NOT_SUPPORTED:
			b.Refresh()
			desc.discard = b.obsoleteNode(node)
			desc.backOffAttempts++
			desc.retry = backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true)
		case gomemcached.EBUSY, gomemcached.LOCKED:
			// TODO backOff instead?
			if (desc.attempts % (maxBulkRetries / 100)) == 0 {
				desc.errorString = "Retrying Memcached error (%v) FOR %v(vbid:%d, keys:<ud>%v</ud>)"
			}
			desc.retry = true
		case gomemcached.ENOMEM, gomemcached.TMPFAIL:
			desc.errorString = "Retrying Memcached error (%v) FOR %v(vbid:%d, keys:<ud>%v</ud>)"
			desc.backOffAttempts++
			desc.retry = backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true)
		case gomemcached.UNKNOWN_COLLECTION:
			// Query may submit a request for a collection it knows about before all the KV's v-buckets know about it
			// in this case Query is expected to handle the KV's response by retrying
			desc.errorString = "Retrying Memcached error (%v) FOR %v(vbid:%d, keys:<ud>%v</ud>)"
			desc.backOffAttempts++
			desc.retry = backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true)
		case gomemcached.SYNC_WRITE_IN_PROGRESS:
			desc.backOffAttempts++
			desc.retry = backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true)
		case gomemcached.SYNC_WRITE_RECOMMITINPROGRESS:
			desc.backOffAttempts++
			desc.retry = backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true)
		case gomemcached.CONFIG_ONLY:
			// Wait for sometime and check for a new vbmap
			desc.backOffAttempts++
			desc.retry = backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true)
			if desc.retry && desc.version == b.Version {
				b.Refresh()
			}
			desc.version = b.Version

			// If there are no vbuckets for this bucket on the node, discard the connection
			desc.discard = b.obsoleteNode(node)
		}
		if logging.LogLevel() == logging.DEBUG {
			logging.Debugf("[%p:%s:%s:%d] %s retry:%v", b, b.Name, b.getAbbreviatedUUID(), vb, resp.Status.String(), desc.retry)
		}
	} else if lastError != nil {
		if isOutOfBoundsError(lastError) {

			// We got an out of bounds error or a read timeout error; retry the operation
			desc.discard = true
			desc.retry = true
		} else if IsBucketNotAvailable(lastError) {

			// MB-75752: the operation selected the bucket again, and the node didn't have it: retry on a new
			// connection, which getVbConnection() waits for while the node loads the bucket
			desc.discard = true
			desc.backOffAttempts++
			desc.retry = backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true)
		} else if isConnError(lastError) {
			desc.discard = true
			desc.backOffAttempts++
			desc.retry = backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true)
			if desc.retry && pool.tlsConfig != b.pool.client.tlsConfig {
				b.Refresh()
			}
		} else if isAddrNotAvailable(lastError) {
			desc.discard = true
			desc.backOffAttempts++
			desc.retry = backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true)
			if desc.retry {
				b.Refresh()
			}
		} else if isSeveredConnectionError(lastError) {
			desc.discard = true
			desc.backOffAttempts++
			desc.retry = backOff(desc.backOffAttempts, desc.maxTries, backOffDuration, true)
			if desc.retry && pool.tlsConfig != b.pool.client.tlsConfig {
				b.Refresh()
			}
		} else if IsReadTimeOutError(lastError) {
			desc.discard = true
			desc.retry = true
			securityCfgMismatch := pool.tlsConfig != b.pool.client.tlsConfig

			// check for a new vbmap
			// Or if there is a mismatch between the current connection security config, and the one used to initialize the bucket's
			// connection pools. If there is, refresh the bucket
			if desc.version == b.Version || securityCfgMismatch {
				b.Refresh()
			}

			// if one's available, assume the master is up
			// Or if there was a connection security config mismatch, assume the master is up and the error was due to the
			// connection having been created with an older security config. The caller can retry the operation against the master
			if desc.version != b.Version || securityCfgMismatch {
				desc.version = b.Version
				desc.replica = 0
				desc.amendReplica = false
			} else if desc.useReplicas && b.nextReplicaAssigned(vb, desc.replica) {

				// see if we can use a replica
				desc.replica++
				desc.amendReplica = true
			} else {
				desc.retry = false
			}
		} else if isSeveredConnectionError(lastError) {
			// discard and retry immediately
			desc.retry = true
			desc.discard = true
		}
		if logging.LogLevel() == logging.DEBUG {
			logging.Debugf("[%p:%s:%s:%d] %v retry:%v", b, b.Name, b.getAbbreviatedUUID(), vb, lastError, desc.retry)
		}
	} else if desc.amendReplica {

		// if we successfully used a replica, mark the node down, so that until the mark expires or the next refresh
		// we start from the same place
		for _, node := range b.VBServerMap().MarkDown(vb, desc.replica) {
			logging.Infof("Bucket %s (%s): read from replica %d of vbucket %d succeeded, marked node %s down for replica"+
				" reads for %v", b.Name, b.getAbbreviatedUUID(), desc.replica, vb, node, downNodeExpiry)
		}
	}
}

type kVBucketServerMap struct {
	ServerList        []string `json:"serverList"`
	VBucketMap        [][]int  `json:"vBucketMap"`
	VBucketMapForward [][]int  `json:"vBucketMapForward"`
}

// dummy type to extract the VB map from a memcached error
type refreshVB struct {
	VBSMJson kVBucketServerMap `json:"vBucketServerMap"`
}

// the placeholder ns_server puts in a node's own configuration, in place of the address of any node that is addressed
// as localhost; KV passes the configuration on as it is (e.g. in not my v-bucket responses)
const localHostMarker = "$HOST"

// resolveLocalHost replaces the localhost placeholder in a server list from KV with the host of the node it came from
func resolveLocalHost(servers []string, from string) {
	host, _, err := net.SplitHostPort(from)
	if err != nil {
		return
	}
	for i, s := range servers {
		if h, port, err := net.SplitHostPort(s); err == nil && h == localHostMarker {
			servers[i] = net.JoinHostPort(host, port)
		}
	}
}

func (b *Bucket) handleNMVB(vb uint32, oldNode string, resp *gomemcached.MCResponse) (*connectionPool, string) {
	if m := parseNMVBMap(resp, oldNode); m != nil {
		return b.nmvbPool(vb, oldNode, m)
	}
	return nil, ""
}

// parseNMVBMap returns the map in a not my v-bucket response from oldNode, with its localhost placeholders resolved, or
// nil if it has none
func parseNMVBMap(resp *gomemcached.MCResponse, oldNode string) *refreshVB {
	if resp == nil || len(resp.Body) == 0 {
		return nil
	}
	tmpVB := &refreshVB{}
	if json.Unmarshal(resp.Body, &tmpVB) != nil || len(tmpVB.VBSMJson.ServerList) == 0 {
		return nil
	}
	resolveLocalHost(tmpVB.VBSMJson.ServerList, oldNode)
	return tmpVB
}

// nmvbPool returns the pool for the node that the map from a not my v-bucket response from oldNode has v-bucket vb on
// (in its current map, or in its future map if the current one still has oldNode), with the node; nil if there is no
// other node, or no pool for it can be had
func (b *Bucket) nmvbPool(vb uint32, oldNode string, tmpVB *refreshVB) (*connectionPool, string) {
	var masterId int
	node := oldNode
	var nodes []string
	if vbm := b.VBServerMap(); vbm != nil {
		nodes = vbm.ServerList
	}

	// search the current map
	// an entry can be empty, or -1 when there's no active copy
	activeNode := func(vbMap [][]int) (int, string, bool) {
		if int(vb) < len(vbMap) && len(vbMap[vb]) > 0 {
			id := vbMap[vb][0]
			if id >= 0 && id < len(tmpVB.VBSMJson.ServerList) {
				return id, tmpVB.VBSMJson.ServerList[id], true
			}
		}
		return 0, "", false
	}
	if id, n, ok := activeNode(tmpVB.VBSMJson.VBucketMap); ok {
		masterId, node = id, n
	}

	// if we haven't found a different node and there's a future map, search there
	if node == oldNode {
		if id, n, ok := activeNode(tmpVB.VBSMJson.VBucketMapForward); ok {
			masterId, node = id, n
		}
	}
	if node != oldNode {
		if masterId < len(nodes) && nodes[masterId] == node {
			return b.getConnPool(masterId), node
		}
		for i := range nodes {
			if nodes[i] == node {
				return b.getConnPool(i), node
			}
		}
		pool := b.getTempConnPool(masterId, tmpVB.VBSMJson.ServerList, node)
		if pool != nil {
			return pool, node
		}
	}
	return nil, ""
}

func (b *Bucket) backOffRetries() int {
	res := 2 * len(b.Nodes())
	if res < minBackOffRetriesLimit {
		return minBackOffRetriesLimit
	}
	if res > maxBackOffRetriesLimit {
		return maxBackOffRetriesLimit
	}
	return res
}

// Do executes a function on a memcached connection to the node owning key "k"
//
// Note that this automatically handles transient errors by replaying
// your function on a (for example) "not-my-vbucket" error, so don't assume your command will only be executed once.
func (b *Bucket) do(k string, f func(mc *memcached.Client, vb uint16) error) (err error) {
	return b.do2(k, f, true, false, false, b.backOffRetries())
}

func (b *Bucket) do2(k string, f func(mc *memcached.Client, vb uint16) error, deadline, useReplicas, random bool,
	backOffRetries int) (err error) {

	vb := b.VBHash(k)

	mark := util.Now()
	err = b.do3(uint16(vb), f, deadline, useReplicas, random, backOffRetries)
	atomic.AddUint64(&b.doTime, uint64(util.Since(mark)))
	return err
}

func (b *Bucket) do3(vb uint16, f func(mc *memcached.Client, vb uint16) error, deadline, useReplicas, random bool,
	backOffRetries int) (err error) {

	var lastError error

	desc := &doDescriptor{useReplicas: useReplicas, version: b.Version, maxTries: backOffRetries}
	for desc.attempts = 0; desc.attempts < desc.maxTries; desc.attempts++ {
		conn, pool, err := b.getVbConnection(uint32(vb), desc, random)
		if err != nil {
			lastError = err
			if desc.retry {
				continue
			}

			if desc.errorString != "" {
				return fmt.Errorf(desc.errorString, b.Name, err)
			}
			return err
		}
		if deadline && DefaultTimeout > 0 {
			dl, _ := getDeadline(noDeadline, _NO_TIMEOUT, DefaultTimeout)
			conn.SetDeadline(dl)
		} else {
			conn.SetDeadline(noDeadline)
		}
		if desc.replica > 0 {
			conn.SetReplica(true)
		}
		lastError = f(conn, uint16(vb))
		b.processOpError(uint32(vb), lastError, pool.Node(), desc, pool)

		if desc.discard {
			pool.Discard(conn)
		} else {
			conn.SetReplica(false)
			pool.Return(conn)
		}

		if lastError == nil {
			return nil
		}

		if !desc.retry {
			desc.attempts++
			break
		}
		atomic.AddUint64(&b.retryCount, 1)

		// KV is not willing to service any more requests for this interval
		if desc.delay > time.Duration(0) {
			time.Sleep(desc.delay)
			desc.delay = time.Duration(0)
			desc.attempts--
		}
	}

	if resp, ok := lastError.(*gomemcached.MCResponse); ok {
		var err any

		if gomemcached.IsTenantLimit(resp) {
			err = gomemcached.StatusDesc[resp.Status]
		} else {

			// The status of the memcached response
			err = gomemcached.StatusNames[resp.Status]
			if err == "" {
				err = fmt.Sprintf("KV status %v", resp.Status)
			}

			// Add the memcached error response
			if len(resp.Body) > 0 {
				var r map[string]any
				if json.Unmarshal(resp.Body, &r) == nil {
					if e, ok := r["error"]; ok {
						if em, ok := e.(map[string]any); ok {
							// Add the status of the memcached response
							// This status is necessary for further processing in some cases.
							// For example: DML/ mutation operations check if the memcached error is a KEY_ENOENT error
							em["error"] = err
							err = em
						}
					}
				}
			}
		}
		return qerrors.NewBucketActionError(err, desc.attempts)
	} else {
		return qerrors.NewBucketActionError(lastError, desc.attempts)
	}
}

type GatheredStats struct {
	Server string
	Stats  map[string]string
	Err    error
}

func getStatsParallelFunc(fn func(key, val []byte), sn string, b *Bucket, offset int, which string,
	ch chan<- GatheredStats) {

	var conn *memcached.Client
	var err error
	backOffRetries := b.backOffRetries()
	for i := range backOffRetries {
		pool := b.getConnPool(offset)
		conn, err = pool.Get()

		if err == nil {
			dl, _ := getDeadline(noDeadline, _NO_TIMEOUT, DefaultTimeout)
			conn.SetDeadline(dl)
			err = conn.StatsFunc(which, fn)
			if err == nil {
				pool.Return(conn)
			} else if isConnError(err) || isAddrNotAvailable(err) {
				pool.Discard(conn)
				backOff(i, backOffRetries, backOffDuration, true)
				continue
			} else if IsReadTimeOutError(err) {
				pool.Discard(conn)
			} else if isSeveredConnectionError(err) {
				// discard and retry immediately
				pool.Discard(conn)
				continue
			} else {
				pool.Return(conn)
			}
			break
		}
	}
	ch <- GatheredStats{Server: sn, Err: err}
}

// GatherStats returns a map of server ID -> GatheredStats from all servers.
func (b *Bucket) GatherStatsFunc(which string, fn func(key, val []byte)) map[string]error {
	var errMap map[string]error

	vsm := b.VBServerMap()
	if vsm.ServerList == nil {
		return errMap
	}

	// Go grab all the things at once.
	ch := make(chan GatheredStats, len(vsm.ServerList))
	for i, sn := range vsm.ServerList {
		go getStatsParallelFunc(fn, sn, b, i, which, ch)
	}

	// Gather the results
	for range vsm.ServerList {
		gs := <-ch
		if gs.Err != nil {
			if errMap == nil {
				errMap = make(map[string]error)
			}
			errMap[gs.Server] = gs.Err
		}
	}
	return errMap
}

type BucketStats int

const (
	StatCount = BucketStats(iota)
	StatSize
	StatMemSize
)

var bucketStatString = []string{
	"curr_items",
	"ep_value_size",
	"ep_value_size",
}

var collectionStatString = []string{
	"items",
	"data_size",
	"collections_mem_used",
}

// Get selected bucket or collection stats
func (b *Bucket) GetIntStats(refresh bool, which []BucketStats, context ...*memcached.ClientContext) ([]int64, error) {
	if refresh {
		b.Refresh()
	}

	var vals []int64 = make([]int64, len(which))
	if len(vals) == 0 {
		return vals, nil
	}

	var outErr error
	if len(context) > 0 {

		collKey := fmt.Sprintf("collections-byid 0x%x", context[0].CollId)
		errs := b.GatherStatsFunc(collKey, func(key, val []byte) {
			for i, f := range which {
				lk := len(key)
				ls := len(collectionStatString[f])
				if lk >= ls && string(key[lk-ls:]) == collectionStatString[f] {
					v, err := strconv.ParseInt(string(val), 10, 64)
					if err == nil {
						atomic.AddInt64(&vals[i], v)
					} else if outErr == nil {
						outErr = err
					}
				}
			}
		})

		// have to use a range to access any one element of a map
		for _, err := range errs {
			return nil, err
		}
	} else {
		errs := b.GatherStatsFunc("", func(key, val []byte) {
			for i, f := range which {
				if string(key) == bucketStatString[f] {
					v, err := strconv.ParseInt(string(val), 10, 64)
					if err == nil {
						atomic.AddInt64(&vals[i], v)
					} else if outErr == nil {
						outErr = err
					}
				}
			}
		})

		// have to use a range to access any one element of a map
		for _, err := range errs {
			return nil, err
		}
	}

	return vals, outErr
}

func isAuthError(err error) bool {
	estr := err.Error()
	return strings.Contains(estr, "Auth failure")
}

func IsReadTimeOutError(err error) bool {
	if err == nil {
		return false
	}
	estr := err.Error()
	return strings.Contains(estr, "read tcp") ||
		strings.Contains(estr, "i/o timeout") ||
		strings.Contains(estr, "connection timed out") ||
		strings.Contains(estr, "network is unreachable")
}

func isTimeoutError(err error) bool {
	estr := err.Error()
	return strings.Contains(estr, "i/o timeout") ||
		strings.Contains(estr, "connection timed out") ||
		strings.Contains(estr, "no route to host") ||
		strings.Contains(estr, "network is unreachable")
}

// Errors that are not considered fatal for our fetch loop
func isConnError(err error) bool {
	estr := err.Error()
	return strings.Contains(estr, "broken pipe") ||
		strings.Contains(estr, "connection reset") ||
		strings.Contains(estr, "connection refused") ||
		strings.Contains(estr, "connection pool is closed")
}

func isNoRouteError(err error) bool {
	return strings.Contains(err.Error(), "no route to host")
}

func isHostChangedError(err error) bool {
	return strings.Contains(err.Error(), "host address changed since pool was created")
}

func isOutOfBoundsError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "Out of Bounds error")
}

func isAddrNotAvailable(err error) bool {
	if err == nil {
		return false
	}
	estr := err.Error()
	return strings.Contains(estr, "cannot assign requested address")
}

func isSeveredConnectionError(err error) bool {
	if err == nil {
		return false
	}
	if err == io.EOF {
		return true
	}
	estr := err.Error()
	return strings.Contains(estr, "use of closed network connection") ||
		strings.Contains(estr, "connection closed") ||
		strings.Contains(estr, "broken pipe") ||
		strings.Contains(estr, "connection reset")
}

// Get the deadline for your connection
func getDeadline(reqDeadline time.Time, kvTimeout time.Duration, duration time.Duration) (time.Time, error) {

	// if both are unset, return default
	if reqDeadline.IsZero() && kvTimeout <= _NO_TIMEOUT {
		if duration > 0 {
			return time.Unix(0, util.Now().UnixNano()+int64(duration+deadlineGranularity)).Truncate(deadlineGranularity), nil
		} else {
			return noDeadline, nil
		}
	} else {
		wallNow := util.Now().UnixNano()

		// if request deadline has been exceeded
		if !reqDeadline.IsZero() && wallNow > reqDeadline.UnixNano() {

			// The wall clock times of util.Now() and reqDeadline disagree if the system clock
			// moved between the request start and the last util.Time resync.
			// reqDeadline comes from time.Now(), so check it on the monotonic clock before
			// failing the request, and compute all deadlines from the current wall clock time.
			// (A reqDeadline without a monotonic clock reading is checked on the current wall
			// clock instead.)
			// Only requests that have expired, or have straddled a clock change, get here
			n := time.Now()
			left := reqDeadline.Sub(n)
			if left <= 0 {
				return reqDeadline, fmt.Errorf("Deadline expired")
			}
			reqDeadline = n.Add(left)
			wallNow = n.UnixNano()
		}

		// if kvTimeout is set
		if kvTimeout > _NO_TIMEOUT {
			kvTimeoutDeadline := time.Unix(0, wallNow+int64(kvTimeout+deadlineGranularity)).Truncate(deadlineGranularity)

			if !reqDeadline.IsZero() {
				reqDeadlineTruncated := reqDeadline.Truncate(deadlineGranularity).Add(deadlineGranularity)

				// if kvTimeout's deadline is earlier than reqDeadline
				if kvTimeoutDeadline.Sub(reqDeadlineTruncated) < _NO_TIMEOUT {
					return kvTimeoutDeadline, nil
				}

				return reqDeadlineTruncated, nil
			}

			return kvTimeoutDeadline, nil
		} else {
			// reqDeadline is set
			return reqDeadline.Truncate(deadlineGranularity).Add(deadlineGranularity), nil
		}
	}
}

func backOff(attempt, maxAttempts int, duration time.Duration, exponential bool) bool {
	if attempt < maxAttempts {
		// 0th attempt return immediately
		if attempt > 0 {
			if exponential {
				duration = time.Duration(attempt) * duration
			}
			time.Sleep(duration)
		}
		return true
	}

	return false
}

func (b *Bucket) doBulkGet(vb uint16, keys []string, active func() bool, reqDeadline time.Time, kvTimeout time.Duration,
	ech chan<- error, subPaths []string, useReplica bool, eStatus *errorStatus,
	context ...*memcached.ClientContext) (map[string]*gomemcached.MCResponse, time.Duration, int) {

	rv := _STRING_MCRESPONSE_POOL.Get()
	done := false
	bname := b.Name
	retries := -1
	desc := &doDescriptor{useReplicas: useReplica, version: b.Version, maxTries: b.backOffRetries()}
	var lastError error
	for ; desc.attempts < maxBulkRetries && !done && !eStatus.errStatus.Load(); desc.attempts++ {
		retries++
		if !active() {
			return rv, desc.delay, retries
		}

		// This stack frame exists to ensure we can clean up
		// connection at a reasonable time.
		err := func() error {
			conn, pool, err := b.getVbConnection(uint32(vb), desc, false)
			if err != nil {
				if !desc.retry {
					if desc.errorString != "" {
						err = fmt.Errorf(desc.errorString, b.Name, err)
						logging.Infof("%v", err.Error())
					}
					ech <- err
					return err
				}
				if lastError == nil || err.Error() != lastError.Error() || maxBulkRetries-1 == desc.attempts {
					if lastError != nil {
						logging.Infof("(... attempt: %v) Pool Get returned %v: %v", desc.attempts-1, bname, err)
					}
					logging.Infof("(Attempt: %v) Pool Get returned %v: %v", desc.attempts, bname, err)
					lastError = err
				}

				return nil
			}
			lastError = nil

			// GetBulk reads every response even when a key fails, so a retry gets only the keys not yet got
			if len(rv) > 0 {
				keys = keysNotIn(keys, rv)
				if len(keys) == 0 {
					pool.Return(conn)
					done = true
					return nil
				}
			}

			// kvTimeout parameter is for a singular KV op but bulkGet handles multiple keys.
			// Accomodate this by setting the kvTimeout for a bulk get as kvTimeout*numKeys
			dl, err := getDeadline(reqDeadline, time.Duration(int64(kvTimeout)*int64(len(keys))), DefaultTimeout)
			if err != nil {
				// the request deadline is the request timeout: the request's timer fails the request with a timeout
				// error (1080) as it expires, so the expiry isn't reported again here as a bulk get error
				logging.Debugf("Request deadline expired.")
				pool.Return(conn)
				return err
			}
			conn.SetDeadline(dl)
			if desc.replica > 0 {
				conn.SetReplica(true)
			}
			// registered before GetBulk(), so that the connection is released on a panic too;
			// it is discarded then, as it may still hold unread responses
			defer func() {
				if r := recover(); r != nil {
					pool.Discard(conn)
					panic(r)
				}
				if desc.discard {
					pool.Discard(conn)
				} else {
					conn.SetReplica(false)
					pool.Return(conn)
				}
			}()

			mark := util.Now()
			err = conn.GetBulk(vb, keys, rv, subPaths, context...)
			atomic.AddUint64(&b.bulkTime, uint64(util.Since(mark)))

			b.processOpError(uint32(vb), err, pool.Node(), desc, pool)
			if desc.errorString != "" {
				logging.Infof(desc.errorString, err.Error(), bname, vb, keys)
			}
			if desc.retry {
				err = nil

				// KV can't service in this time cycle
				// free the worker, who will requeue for the rest
				done = desc.delay != time.Duration(0)

			} else if err == nil {
				done = true
			} else {
				ech <- err
			}
			return err
		}()

		if err != nil {
			return rv, time.Duration(0), retries
		}
	}

	if desc.attempts >= maxBulkRetries {
		err := fmt.Errorf("bulkget exceeded MaxBulkRetries for %v(vbid:%d,keys:<ud>%v</ud>)", bname, vb, keys)
		logging.Errorf("%v", err.Error())
		ech <- err
	}

	return rv, desc.delay, retries
}

type errorStatus struct {
	errStatus atomic.Bool // set by errorCollector, read by the workers
}

type vbBulkGet struct {
	task        func() // a batch of a bulk get by node, run by a worker instead of the rest
	b           *Bucket
	ch          chan<- map[string]*gomemcached.MCResponse
	ech         chan<- error
	k           uint16
	keys        []string
	reqDeadline time.Time
	wg          *sync.WaitGroup
	subPaths    []string
	useReplica  bool
	groupError  *errorStatus
	context     []*memcached.ClientContext
	active      func() bool
	kvTimeout   time.Duration
}

const _NUM_CHANNELS = 5
const _NO_TIMEOUT = time.Duration(0)

var _NUM_CHANNEL_WORKERS = (util.NumCPU() + 1) / 2
var DefaultDialTimeout = time.Duration(0)
var DefaultTimeout = time.Duration(0)
var noDeadline = time.Time{}

// Buffer 4k requests per worker
var _VB_BULK_GET_CHANNELS []chan *vbBulkGet

func InitBulkGet() {

	DefaultDialTimeout = 20 * time.Second
	DefaultTimeout = 120 * time.Second

	memcached.SetDefaultDialTimeout(DefaultDialTimeout)
	memcached.SetConnectionName("cbq-engine")

	_VB_BULK_GET_CHANNELS = make([]chan *vbBulkGet, _NUM_CHANNELS)

	for i := range _NUM_CHANNELS {
		channel := make(chan *vbBulkGet, 16*1024*_NUM_CHANNEL_WORKERS)
		_VB_BULK_GET_CHANNELS[i] = channel

		for range _NUM_CHANNEL_WORKERS {
			go vbBulkGetWorker(channel)
		}
	}
}

func vbBulkGetWorker(ch chan *vbBulkGet) {
	defer func() {
		// Workers cannot panic and die
		recover()
		go vbBulkGetWorker(ch)
	}()

	for vbg := range ch {
		if vbg.task != nil {
			vbg.task()
			continue
		}
		delay := vbDoBulkGet(vbg)
		if delay > time.Duration(0) {
			go func(newVbg *vbBulkGet, delay time.Duration) {
				time.Sleep(delay)
				ch <- newVbg
			}(vbg, delay)
		}
	}
}

// keysNotIn returns, in a new slice, the keys not in rv
func keysNotIn(keys []string, rv map[string]*gomemcached.MCResponse) []string {
	left := make([]string, 0, len(keys))
	for _, k := range keys {
		if _, ok := rv[k]; !ok {
			left = append(left, k)
		}
	}
	return left
}

func vbDoBulkGet(vbg *vbBulkGet) time.Duration {
	var delay time.Duration
	var rv map[string]*gomemcached.MCResponse
	var retries int

	defer func() {

		// in a panic this will be 0 and we will free the client
		vbg.wg.Done()
	}()
	defer func() {
		// Workers cannot panic and die, but the request must not succeed
		// with this v-bucket's documents missing
		r := recover()
		if r != nil {
			buf := make([]byte, 1<<16)
			n := runtime.Stack(buf, false)
			logging.Severef("Bulk get worker panic: <ud>%v</ud>\n%s", r, buf[:n])
			vbg.ech <- fmt.Errorf("bulk get of v-bucket %d failed: worker panic (see the log)", vbg.k)
		}
	}()
	rv, delay, retries = vbg.b.doBulkGet(vbg.k, vbg.keys, vbg.active, vbg.reqDeadline, vbg.kvTimeout, vbg.ech, vbg.subPaths,
		vbg.useReplica, vbg.groupError, vbg.context...)
	if retries > 0 {
		atomic.AddUint64(&vbg.b.retryCount, uint64(retries))
	}
	if delay != time.Duration(0) {

		// find received documents and remove the keys from the key slice
		if len(rv) > 0 {
			vbg.keys = keysNotIn(vbg.keys, rv)
		}
		// free the worker and try again (counted for the requeue at the end, so that a panic before then can't leave
		// the count raised)
		if len(vbg.keys) == 0 {

			// should never happen
			delay = time.Duration(0)
		}
	}
	if len(rv) > 0 {
		atomic.AddUint64(&vbg.b.readCount, uint64(len(rv)))
		vbg.ch <- rv
	}
	if delay != time.Duration(0) {
		vbg.wg.Add(1)
	}
	return delay
}

var _ERR_CHAN_FULL = fmt.Errorf("Data request queue full, aborting query.")

func (b *Bucket) processBulkGet(kdm map[uint16][]string, active func() bool, reqDeadline time.Time, kvTimeout time.Duration,
	ch chan<- map[string]*gomemcached.MCResponse, ech chan<- error, subPaths []string,
	useReplica bool, eStatus *errorStatus, context ...*memcached.ClientContext) {

	defer close(ch)
	defer close(ech)

	wg := &sync.WaitGroup{}

	for k, keys := range kdm {

		// GetBulk() group has error donot Queue items for this group
		if eStatus.errStatus.Load() {
			break
		}

		vbg := &vbBulkGet{
			b:           b,
			ch:          ch,
			ech:         ech,
			k:           k,
			keys:        keys,
			reqDeadline: reqDeadline,
			wg:          wg,
			subPaths:    subPaths,
			useReplica:  useReplica,
			groupError:  eStatus,
			context:     context,
			active:      active,
			kvTimeout:   kvTimeout,
		}

		wg.Add(1)

		// Random int
		// Right shift to avoid 8-byte alignment, and take low bits
		c := (uintptr(unsafe.Pointer(vbg)) >> 4) % _NUM_CHANNELS

		select {
		case _VB_BULK_GET_CHANNELS[c] <- vbg:
			// No-op
		default:
			// Buffer full, abandon the bulk get
			ech <- _ERR_CHAN_FULL
			wg.Add(-1)
		}
	}

	// Wait for my vb bulk gets
	wg.Wait()
}

type multiError []error

func (m multiError) Error() string {
	if len(m) == 0 {
		panic("Error of none")
	}

	return fmt.Sprintf("{%v errors, starting with %v}", len(m), m[0].Error())
}

// Unwrap lets callers (and errors.Is/As) look at every error, not only the first one, which Error() shows
func (m multiError) Unwrap() []error {
	return m
}

// IsNotFoundError reports a not found key, which fetch callers ignore. The error can be wrapped, so its text (and a
// query error's cause) is matched too; a combined error is not found only if every error in it is. Bulk get uses the
// same check to decide whether to stop, so that it can't stop on an error that its caller then ignores.
func IsNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	if IsKeyNoEntError(err) {
		return true
	}
	if m, ok := err.(interface{ Unwrap() []error }); ok {
		errs := m.Unwrap()
		for _, e := range errs {
			if !IsNotFoundError(e) {
				return false
			}
		}
		return len(errs) > 0
	}
	if ee, ok := err.(qerrors.Error); ok {
		return ee.ContainsText("KEY_ENOENT")
	}
	return strings.Contains(err.Error(), "KEY_ENOENT")
}

// the order errors are kept in: a missing bucket (not retryable), another real error, then a not found key
func errorRank(err error, notFound bool) int {
	switch {
	case notFound:
		return 2
	case IsBucketNotFound(err):
		return 0
	}
	return 1
}

// Convert a stream of errors from ech into a multiError (or nil) and
// send down eout.
//
// At least one send is guaranteed on eout, but two is possible, so
// buffer the out channel appropriately.
func errorCollector(ech <-chan error, eout chan<- error, eStatus *errorStatus) {
	defer func() { eout <- nil }()
	var errs multiError
	var firstRank int
	for e := range ech {
		// stop the bulk get on the same errors that callers don't ignore as not found
		notFound := IsNotFoundError(e)
		if !notFound {
			eStatus.errStatus.Store(true)
		}

		errs = append(errs, e)
		// keep the most serious error first: checks on the combined error's text (bucket not found, read timeout)
		// and its message see only the first one
		rank := errorRank(e, notFound)
		if len(errs) == 1 {
			firstRank = rank
		} else if rank < firstRank {
			errs[0], errs[len(errs)-1] = errs[len(errs)-1], errs[0]
			firstRank = rank
		}
	}

	if len(errs) > 0 {
		eout <- errs
	}
}

// GetBulk fetches multiple keys concurrently.
//
// Unlike more convenient GETs, the entire response is returned in the
// map array for each key.  Keys that were not found will not be included in
// the map.
//
// With byHost, the keys are first got with one request batch per node (see getBulkByHost), and only those that
// aren't got that way are got per v-bucket.
func (b *Bucket) GetBulk(keys []string, active func() bool, reqDeadline time.Time, kvTimeout time.Duration, subPaths []string,
	useReplica bool, byHost bool, context ...*memcached.ClientContext) (map[string]*gomemcached.MCResponse, error) {

	if !byHost || useReplica {
		return b.getBulk(keys, active, reqDeadline, kvTimeout, subPaths, useReplica, context...)
	}

	// the keys the first round leaves for the v-bucket way are got at once, while the others are retried by node
	type result struct {
		rv  map[string]*gomemcached.MCResponse
		err error
	}
	var early chan result
	startEarly := func(keys []string) {
		if len(keys) == 0 || !active() {
			return
		}
		early = make(chan result, 1)
		go func() {
			var r result
			defer func() {
				// the early fetch is waited for: it must send whatever happens
				if p := recover(); p != nil {
					r.err = fmt.Errorf("bulk get failed: %v", p)
				}
				early <- r
			}()
			r.rv, r.err = b.getBulk(keys, active, reqDeadline, kvTimeout, subPaths, false, context...)
		}()
	}

	rv, rest := b.getBulkByHost(keys, active, reqDeadline, kvTimeout, subPaths, startEarly, context...)
	merge := func(m map[string]*gomemcached.MCResponse) {
		if m == nil {
			return
		}
		if rv == nil {
			rv = m
			return
		}
		for k, v := range m {
			rv[k] = v
		}
		_STRING_MCRESPONSE_POOL.Put(m)
	}
	var err error
	if early != nil {
		r := <-early
		merge(r.rv)
		err = r.err
	}
	if len(rest) > 0 && active() {
		rv2, err2 := b.getBulk(rest, active, reqDeadline, kvTimeout, subPaths, false, context...)
		merge(rv2)
		if err == nil {
			err = err2
		}
	}
	return rv, err
}

// the map refresh after not my v-bucket answers to a bulk get by node (tests replace it)
var hostBulkRefresh = func(b *Bucket) {
	b.Refresh()
}

// bulk gets by node refresh the map at most this often between them (tests change it)
var hostRefreshInterval = time.Second

// refreshIfUnchanged refreshes the map unless it has changed since vbm was read (by a refresh or a streamed update,
// which both replace it), and returns the map then. One refresh runs at a time: a bulk get that finds another one
// running doesn't refresh too, nor wait for it (past its deadline, if ns_server is slow), but goes on with the map as
// it is; the keys that map doesn't place are retried after a backoff, with the new map by then.
//
// A refresh replaces the map even when nothing has changed, so a bulk get finds the map it read replaced by its next
// round, and would refresh again: while a node refuses connections and hasn't been failed over (e.g. its KV is
// restarting), every bulk get touching it would refresh in every round, each a bucket fetch from ns_server. So bulk
// gets refresh at most once every hostRefreshInterval between them; a failover still comes in at once with the
// streamed map updates.
func (b *Bucket) refreshIfUnchanged(vbm *VBucketServerMap) *VBucketServerMap {
	if !b.hostRefreshLock.TryLock() {
		return b.VBServerMap()
	}
	defer b.hostRefreshLock.Unlock()
	if vbm == b.VBServerMap() {
		if now := time.Now(); now.Sub(b.hostRefreshTime) >= hostRefreshInterval {
			b.hostRefreshTime = now
			hostBulkRefresh(b)
		}
	}
	return b.VBServerMap()
}

// runBulkTask runs a node's batch of a bulk get by node on the bulk get workers, so that the batches of all requests
// run no more at once than the workers, as v-bucket batches do. The task must not panic, nor wait for other work on the
// workers. If the workers' queue is full (or they haven't been started), it runs on its own goroutine rather than fail.
func runBulkTask(task func()) {
	if len(_VB_BULK_GET_CHANNELS) > 0 {
		vbg := &vbBulkGet{task: task}
		c := (uintptr(unsafe.Pointer(vbg)) >> 4) % _NUM_CHANNELS
		select {
		case _VB_BULK_GET_CHANNELS[c] <- vbg:
			return
		default:
		}
	}
	go task()
}

// a node's keys, with their v-buckets
type hostKeys struct {
	keys []string
	vbs  []uint16
}

// getBulkByHost gets keys from their active nodes, with one connection and one request batch per node (in parallel),
// rather than one per v-bucket: see memcached.Client.GetMulti(). It returns what it got, and the keys it didn't
// (which it hasn't found not to exist), to be got per v-bucket, which handles every error and retry as it always has:
//   - keys of a node that has only one, or of a v-bucket with no active copy
//   - all the keys of a node it couldn't get a connection to, or whose batch failed (which includes timing out), less
//     those that were got before it failed
//   - keys answered with a status other than not found, e.g. throttled or a temporary failure
//
// Keys answered with not my v-bucket are retried by node until they are got, as their v-buckets move, with the same
// backoff the v-bucket path uses: each goes to the node that the map in its response has its v-bucket on (as KV routes
// with that map, it is usually ahead of ours during a rebalance). Only the keys that map can't place, and those of a
// node that isn't answering, are grouped by our map, refreshed first (unless someone else has refreshed, or a streamed
// update has come, in the meantime). The keys still on a node whose batch timed out go the v-bucket way, as do those
// still not got when the retries run out, the request is no longer active or its deadline has passed.
func (b *Bucket) getBulkByHost(keys []string, active func() bool, reqDeadline time.Time, kvTimeout time.Duration,
	subPaths []string, early func([]string), context ...*memcached.ClientContext) (map[string]*gomemcached.MCResponse,
	[]string) {

	var rv map[string]*gomemcached.MCResponse
	var rest []string

	// a node whose batch timed out (it may have hung, or only have been slow) isn't tried again by this bulk get: a new
	// connection to a node that has hung waits for the connect timeout. Its keys that the map, refreshed, still has on
	// it go the v-bucket way, which retries them with its own backoff; those it has moved (e.g. the node has been
	// failed over) are got from their new node.
	down := map[*connectionPool]bool{}

	if !active() {
		return nil, keys
	}
	groups, vbm := b.groupByMap(keys, &rest)
	moved := b.getByHostRound(groups, 2, &rv, &rest, active, reqDeadline, kvTimeout, subPaths, context...)

	// the keys the first round leaves for the v-bucket way needn't wait for the retries of the others
	if early != nil {
		early(rest)
		rest = nil
	}
	maxTries := 0
	for attempt := 0; len(moved) > 0; attempt++ {
		if attempt == 0 {
			// half the budget: the keys still not got go the v-bucket way, which has a budget of its own, so that a
			// node that stays unreachable isn't waited for twice as long as before
			maxTries = (b.backOffRetries() + 1) / 2
		}
		if !active() || (!reqDeadline.IsZero() && time.Now().After(reqDeadline)) ||
			!backOff(attempt, maxTries, backOffDuration, true) {
			break
		}

		// the keys of a node that isn't answering (timed out, or refused or reset the connection, e.g. a node failed
		// over or a port closed) go by our map, refreshed; those answered with not my v-bucket by the map in the
		// response, or by ours, refreshed, if it can't place them
		var nmvb []movedKey
		var byMap []string
		for _, m := range moved {
			if m.down != nil {
				down[m.down] = true
			}
			if m.res != nil {
				nmvb = append(nmvb, m)
			} else {
				byMap = append(byMap, m.key)
			}
		}
		groups, unplaced := b.groupByNMVB(nmvb)
		if len(byMap) > 0 || len(unplaced) > 0 {
			b.refreshIfUnchanged(vbm)
		}
		if byMap = append(byMap, unplaced...); len(byMap) > 0 {
			var more map[*connectionPool]*hostKeys
			more, vbm = b.groupByMap(byMap, &rest)
			for pool, hk := range more {
				if g := groups[pool]; g != nil {
					g.keys = append(g.keys, hk.keys...)
					g.vbs = append(g.vbs, hk.vbs...)
				} else {
					groups[pool] = hk
				}
			}
		}

		// the keys still on a node that has timed out go the v-bucket way
		for pool, hk := range groups {
			if down[pool] {
				rest = append(rest, hk.keys...)
				delete(groups, pool)
			}
		}

		// a retry for each batch, as the v-bucket way counts one for each of its batches
		atomic.AddUint64(&b.retryCount, uint64(len(groups)))

		// few keys are left: a node's only one is retried with it too
		moved = b.getByHostRound(groups, 1, &rv, &rest, active, reqDeadline, kvTimeout, subPaths, context...)
	}
	for _, m := range moved {
		rest = append(rest, m.key)
	}
	return rv, rest
}

// a key answered with not my v-bucket, with the response and the node (as the server list names it) that sent it; or
// a key of a node that isn't answering, with no response
type movedKey struct {
	key  string
	vb   uint16
	res  *gomemcached.MCResponse
	node string
	down *connectionPool // the pool of the node that isn't answering
}

// groupByMap groups keys by the node our map has their v-buckets on, adding to rest those it can't (a v-bucket with no
// active copy, a node with no pool), and returns the map it used
func (b *Bucket) groupByMap(keys []string, rest *[]string) (map[*connectionPool]*hostKeys, *VBucketServerMap) {
	groups := make(map[*connectionPool]*hostKeys)
	vbm := b.VBServerMap()
	if vbm == nil {
		*rest = append(*rest, keys...)
		return groups, vbm
	}
	pools := map[int]*connectionPool{}
	for _, k := range keys {
		if k == "" {
			continue
		}
		vb := b.VBHash(k)
		if int(vb) >= len(vbm.VBucketMap) || len(vbm.VBucketMap[vb]) == 0 || vbm.VBucketMap[vb][0] < 0 {
			*rest = append(*rest, k)
			continue
		}
		h := vbm.VBucketMap[vb][0]
		pool, ok := pools[h]
		if !ok {
			pool = b.getConnPool(h)
			pools[h] = pool
		}
		if pool == nil {
			*rest = append(*rest, k)
			continue
		}
		hk := groups[pool]
		if hk == nil {
			hk = &hostKeys{}
			groups[pool] = hk
		}
		hk.keys = append(hk.keys, k)
		hk.vbs = append(hk.vbs, uint16(vb))
	}
	return groups, vbm
}

// groupByNMVB groups moved keys by the node that the map in their not my v-bucket responses has their v-buckets on,
// returning those it can't place: no map in the response, no other node in it, or no pool for that node. A node sends
// the same map with all its responses: each is parsed once.
func (b *Bucket) groupByNMVB(moved []movedKey) (map[*connectionPool]*hostKeys, []string) {
	groups := make(map[*connectionPool]*hostKeys)
	var unplaced []string

	// the keys a node moved share the response with its map (getFromHost), so each map is parsed once
	maps := map[*gomemcached.MCResponse]*refreshVB{}
	for _, m := range moved {
		var vbMap *refreshVB
		if m.res != nil {
			var ok bool
			if vbMap, ok = maps[m.res]; !ok {
				vbMap = parseNMVBMap(m.res, m.node)
				maps[m.res] = vbMap
			}
		}
		var pool *connectionPool
		if vbMap != nil {
			pool, _ = b.nmvbPool(uint32(m.vb), m.node, vbMap)
		}
		if pool == nil {
			unplaced = append(unplaced, m.key)
			continue
		}
		hk := groups[pool]
		if hk == nil {
			hk = &hostKeys{}
			groups[pool] = hk
		}
		hk.keys = append(hk.keys, m.key)
		hk.vbs = append(hk.vbs, m.vb)
	}
	return groups, unplaced
}

// getByHostRound gets keys grouped by node, adding what it gets to rv and what it doesn't to rest, but for the keys
// answered with not my v-bucket, which it returns. The keys of a node that has fewer than minKeys of them are left for
// the v-bucket path, as are those of a node whose batch would start when the request is no longer active (it can wait
// for a worker).
func (b *Bucket) getByHostRound(groups map[*connectionPool]*hostKeys, minKeys int, rv *map[string]*gomemcached.MCResponse,
	rest *[]string, active func() bool, reqDeadline time.Time, kvTimeout time.Duration, subPaths []string,
	context ...*memcached.ClientContext) []movedKey {

	type hostResult struct {
		rv    map[string]*gomemcached.MCResponse
		rest  []string
		moved []movedKey
	}
	results := make([]hostResult, 0, len(groups))
	var mu sync.Mutex
	var wg sync.WaitGroup
	submit := func(pool *connectionPool, hk *hostKeys) {
		wg.Add(1)
		runBulkTask(func() {
			defer wg.Done()
			defer func() {
				// the keys go the v-bucket way
				if r := recover(); r != nil {
					buf := make([]byte, 1<<16)
					n := runtime.Stack(buf, false)
					logging.Severef("Bulk get by node panic: <ud>%v</ud>\n%s", r, buf[:n])
					mu.Lock()
					results = append(results, hostResult{rest: hk.keys})
					mu.Unlock()
				}
			}()
			var res hostResult
			if active() {
				res.rv, res.rest, res.moved = b.getFromHost(pool, hk, reqDeadline, kvTimeout, subPaths, context...)
			} else {
				res.rest = hk.keys
			}
			mu.Lock()
			results = append(results, res)
			mu.Unlock()
		})
	}
	for pool, hk := range groups {
		// one key is got as cheaply per v-bucket
		if len(hk.keys) < minKeys {
			*rest = append(*rest, hk.keys...)
			continue
		}

		submit(pool, hk)
	}
	wg.Wait()

	var moved []movedKey
	for _, res := range results {
		if res.rv != nil {
			if *rv == nil {
				*rv = res.rv
			} else {
				for k, v := range res.rv {
					(*rv)[k] = v
				}
				_STRING_MCRESPONSE_POOL.Put(res.rv)
			}
		}
		*rest = append(*rest, res.rest...)
		moved = append(moved, res.moved...)
	}
	return moved
}

// nodeUnreachable reports an error that says the node isn't answering (it timed out, refused or dropped the
// connection), rather than one about the request: the node's keys are retried by node, as the map may move them (e.g.
// when the node is failed over), rather than sent to the v-bucket path, which would try the same node again
func nodeUnreachable(err error) bool {
	return isTimeoutError(err) || IsReadTimeOutError(err) || isConnError(err) || isSeveredConnectionError(err)
}

// timedOut reports a network operation that hit its deadline (not one that failed fast, such as a reset connection)
func timedOut(err error) bool {
	var ne net.Error
	if errors.As(err, &ne) {
		return ne.Timeout()
	}
	return strings.Contains(err.Error(), "i/o timeout")
}

// unreached returns a node's keys to be retried by node, as keys that the map in a response doesn't place. A node
// that timed out (it may have hung) is marked down, so that it isn't tried again at once: a dropped or refused
// connection fails fast, and is retried at once.
func unreached(hk *hostKeys, pool *connectionPool, err error) []movedKey {
	var down *connectionPool
	if timedOut(err) {
		down = pool
	}
	moved := make([]movedKey, len(hk.keys))
	for i, k := range hk.keys {
		moved[i] = movedKey{key: k, vb: hk.vbs[i], node: pool.server, down: down}
	}
	return moved
}

// getFromHost gets a node's keys in one batch, returning what it got, what it didn't, and what is to be retried by
// node: the keys answered with not my v-bucket, and all the keys it didn't get from a node that isn't answering.
//
// The batch's reads time out at the earliest of:
//   - the request deadline
//   - the KV timeout for each key, as a v-bucket batch is given, but at most the default timeout (2 minutes): one
//     batch can hold hundreds of keys
//   - the KV timeout after the last data was received: the node answers the keys in turn, so this is the KV timeout
//     of each key, and finds a node that has stopped responding however many keys it has
func (b *Bucket) getFromHost(pool *connectionPool, hk *hostKeys, reqDeadline time.Time, kvTimeout time.Duration,
	subPaths []string, context ...*memcached.ClientContext) (rv map[string]*gomemcached.MCResponse, rest []string,
	moved []movedKey) {

	batchTimeout := time.Duration(int64(kvTimeout) * int64(len(hk.keys)))
	if batchTimeout <= 0 || batchTimeout > DefaultTimeout {
		batchTimeout = DefaultTimeout
	}
	dl, err := getDeadline(reqDeadline, batchTimeout, DefaultTimeout)
	if err != nil {
		// the request has timed out; it is reported as that
		return nil, hk.keys, nil
	}
	// a node's pool can be busy (each bulk get by node holds one of its connections for the whole batch): wait for one
	// no longer than the batch could take, rather than the pool's own timeout, and get the keys the v-bucket way after
	wait := ConnPoolTimeout
	if !dl.IsZero() {
		if wait = time.Until(dl); wait <= 0 {
			return nil, hk.keys, nil
		}
	}
	if DefaultTimeout > 0 && wait > DefaultTimeout {
		wait = DefaultTimeout
	}
	conn, err := pool.GetWithTimeout(wait)
	if err != nil {
		if nodeUnreachable(err) {
			return nil, nil, unreached(hk, pool, err)
		}
		return nil, hk.keys, nil
	}

	// on a panic the connection is discarded, as it may still hold unread responses
	returned := false
	defer func() {
		if !returned {
			pool.Discard(conn)
		}
	}()

	rv = _STRING_MCRESPONSE_POOL.Get()
	mark := util.Now()
	retry, err := conn.GetMulti(hk.keys, hk.vbs, rv, subPaths, dl, kvTimeout, context...)
	atomic.AddUint64(&b.bulkTime, uint64(util.Since(mark)))

	// an unhealthy connection is closed rather than kept
	pool.Return(conn)
	returned = true
	if len(rv) > 0 {
		atomic.AddUint64(&b.readCount, uint64(len(rv)))
	}

	if err != nil {
		logging.Debugf("Bucket %s: bulk get of %d keys from %s failed: %v", b.Name, len(hk.keys), pool.Node(), err)
		left := &hostKeys{}
		for i, k := range hk.keys {
			if _, ok := rv[k]; !ok {
				left.keys = append(left.keys, k)
				left.vbs = append(left.vbs, hk.vbs[i])
			}
		}
		if nodeUnreachable(err) {
			return rv, nil, unreached(left, pool, err)
		}
		return rv, left.keys, nil
	}
	// the node's map comes with the first of its not my v-bucket responses only (it is the same in all of them)
	var mapRes *gomemcached.MCResponse
	for _, r := range retry {
		if r.Res != nil && r.Res.Status == gomemcached.NOT_MY_VBUCKET && len(r.Res.Body) > 0 {
			mapRes = r.Res
			break
		}
	}
	for _, r := range retry {
		if r.Res != nil && r.Res.Status == gomemcached.NOT_MY_VBUCKET {
			res := r.Res
			if len(res.Body) == 0 && mapRes != nil {
				res = mapRes
			}
			moved = append(moved, movedKey{key: hk.keys[r.Index], vb: hk.vbs[r.Index], res: res, node: pool.server})
		} else {
			rest = append(rest, hk.keys[r.Index])
		}
	}
	return rv, rest, moved
}

func (b *Bucket) ReleaseGetBulkPools(rv map[string]*gomemcached.MCResponse) {
	_STRING_MCRESPONSE_POOL.Put(rv)
}

func (b *Bucket) getBulk(keys []string, active func() bool, reqDeadline time.Time, kvTimeout time.Duration, subPaths []string,
	useReplica bool, context ...*memcached.ClientContext) (map[string]*gomemcached.MCResponse, error) {

	kdm := _VB_STRING_POOL.Get()
	defer _VB_STRING_POOL.Put(kdm)
	for _, k := range keys {
		if k != "" {
			vb := uint16(b.VBHash(k))
			a, ok1 := kdm[vb]
			if !ok1 {
				a = _STRING_POOL.Get()
			}
			kdm[vb] = append(a, k)
		}
	}

	eout := make(chan error, 2)
	groupErrorStatus := &errorStatus{}

	// processBulkGet will own both of these channels and
	// guarantee they're closed before it returns.
	ch := make(chan map[string]*gomemcached.MCResponse)
	ech := make(chan error)

	go errorCollector(ech, eout, groupErrorStatus)
	go b.processBulkGet(kdm, active, reqDeadline, kvTimeout, ch, ech, subPaths, useReplica, groupErrorStatus, context...)

	var rv map[string]*gomemcached.MCResponse

	for m := range ch {
		if rv == nil {
			rv = m
			continue
		}

		maps.Copy(rv, m)
		_STRING_MCRESPONSE_POOL.Put(m)
	}

	return rv, <-eout
}

// WriteOptions is the set of option flags availble for the Write
// method.  They are ORed together to specify the desired request.
type WriteOptions int

const (
	// Raw specifies that the value is raw []byte or nil; don't
	// JSON-encode it.
	Raw = WriteOptions(1 << iota)
	// AddOnly indicates an item should only be written if it
	// doesn't exist, otherwise ErrKeyExists is returned.
	AddOnly
	// Persist causes the operation to block until the server
	// confirms the item is persisted.
	Persist
	// Indexable causes the operation to block until it's availble via the index.
	Indexable
	// Append indicates the given value should be appended to the
	// existing value for the given key.
	Append
)

var optNames = []struct {
	opt  WriteOptions
	name string
}{
	{Raw, "raw"},
	{AddOnly, "addonly"}, {Persist, "persist"},
	{Indexable, "indexable"}, {Append, "append"},
}

// String representation of WriteOptions
func (w WriteOptions) String() string {
	f := []string{}
	for _, on := range optNames {
		if w&on.opt != 0 {
			f = append(f, on.name)
			w &= ^on.opt
		}
	}
	if len(f) == 0 || w != 0 {
		f = append(f, fmt.Sprintf("0x%x", int(w)))
	}
	return strings.Join(f, "|")
}

// Error returned from Write with AddOnly flag, when key already exists in the bucket.
var ErrKeyExists = errors.New("key exists")

// General-purpose value setter.
//
// The Set, Add and Delete methods are just wrappers around this.  The
// interpretation of `v` depends on whether the `Raw` option is
// given. If it is, v must be a byte array or nil. (A nil value causes
// a delete.) If `Raw` is not given, `v` will be marshaled as JSON
// before being written. It must be JSON-marshalable and it must not
// be nil.
func (b *Bucket) Write(k string, flags, exp int, v any, xattrs map[string]any,
	opt WriteOptions, context ...*memcached.ClientContext) (wu uint64, err error) {

	_, wu, err = b.WriteWithCAS(k, flags, exp, v, xattrs, opt, context...)

	return wu, err
}

func (b *Bucket) WriteWithCAS(k string, flags, exp int, v any, xattrs map[string]any,
	opt WriteOptions, context ...*memcached.ClientContext) (cas uint64, wu uint64, err error) {

	var data []byte
	if opt&Raw == 0 {
		data, err = json.Marshal(v)
		if err != nil {
			return
		}
	} else if v != nil {
		data = v.([]byte)
	}

	var ops []memcached.SubDocOp
	var res *gomemcached.MCResponse
	var compressed bool
	err = b.do(k, func(mc *memcached.Client, vb uint16) error {
		if data != nil && !compressed && mc.IsFeatureEnabled(memcached.FeatureSnappyCompression) {
			data = snappy.Encode(nil, data)
			compressed = true
			var cc *memcached.ClientContext
			context, cc = ownContext(context)
			cc.Compressed = true
		}
		if len(xattrs) > 0 && data != nil {
			ops = make([]memcached.SubDocOp, len(xattrs)+1)
			n := 0
			for k, v := range xattrs {
				var data []byte
				if v != nil {
					data, err = json.Marshal(v)
					if err != nil {
						return err
					}
				}
				ops[n].Value = data
				ops[n].Xattr = true
				ops[n].Path = k
				n++
			}
			ops[n].Value = data
		}
		mark := util.Now()
		if opt&AddOnly != 0 {
			if len(xattrs) == 0 {
				res, err = memcached.UnwrapMemcachedError(mc.Add(vb, k, flags, exp, data, context...))
			} else {
				res, err = memcached.UnwrapMemcachedError(mc.SetSubdoc(vb, k, ops, true, exp, 0, context...))
			}
			if err == nil && res.Status != gomemcached.SUCCESS {
				if res.Status == gomemcached.KEY_EEXISTS {
					err = ErrKeyExists
				} else if res.Status == gomemcached.SUBDOC_BAD_MULTI {
					err = processSubdocMultiError(ops, res)
				} else {
					err = res
				}
			} else if err != nil {
				if r, ok := err.(*gomemcached.MCResponse); ok {
					if r.Status == gomemcached.KEY_EEXISTS {
						err = ErrKeyExists
					} else if r.Status == gomemcached.SUBDOC_BAD_MULTI {
						err = processSubdocMultiError(ops, r)
					}
				}
			}
		} else if opt&Append != 0 {
			if len(xattrs) == 0 {
				res, err = mc.Append(vb, k, data, context...)
			} else {
				res, err = memcached.UnwrapMemcachedError(mc.SetSubdoc(vb, k, ops, false, exp, 0, context...))
				if err == nil && res.Status == gomemcached.SUBDOC_BAD_MULTI {
					err = processSubdocMultiError(ops, res)
				} else if err != nil {
					err = processSubdocMultiError(ops, err)
				}
			}
		} else if data == nil {
			res, err = mc.Del(vb, k, context...)
		} else {
			if len(xattrs) == 0 {
				res, err = mc.Set(vb, k, flags, exp, data, context...)
			} else {
				res, err = memcached.UnwrapMemcachedError(mc.SetSubdoc(vb, k, ops, false, exp, cas, context...))
				if err == nil && res.Status == gomemcached.SUBDOC_BAD_MULTI {
					err = processSubdocMultiError(ops, res)
				} else if err != nil {
					err = processSubdocMultiError(ops, err)
				}
			}
		}
		atomic.AddUint64(&b.opTime, uint64(util.Since(mark)))

		if err == nil {
			cas = res.Cas
		}

		return err
	})

	if err == nil && (opt&(Persist|Indexable) != 0) {
		err = b.WaitForPersistence(k, cas, data == nil)
	}
	atomic.AddUint64(&b.writeCount, 1)
	if res != nil {
		_, wu = res.ComputeUnits()
	}

	return
}

// Extended CAS operation. These functions will return the mutation token, i.e vbuuid & guard
func (b *Bucket) CasWithMeta(k string, flags int, exp int, cas uint64, v any, xattrs map[string]any,
	context ...*memcached.ClientContext) (uint64, uint64, *MutationToken, error) {

	return b.WriteCasWithMT(k, flags, exp, cas, v, xattrs, 0, context...)
}

func (b *Bucket) WriteCasWithMT(k string, flags, exp int, cas uint64, v any, xattrs map[string]any,
	opt WriteOptions, context ...*memcached.ClientContext) (newCas uint64, wu uint64, mt *MutationToken, err error) {

	var data []byte
	if opt&Raw == 0 {
		data, err = json.Marshal(v)
		if err != nil {
			return 0, 0, nil, err
		}
	} else if v != nil {
		data = v.([]byte)
	}

	var res *gomemcached.MCResponse
	var compressed bool
	err = b.do(k, func(mc *memcached.Client, vb uint16) error {
		if data != nil && !compressed && mc.IsFeatureEnabled(memcached.FeatureSnappyCompression) {
			data = snappy.Encode(nil, data)
			compressed = true
			var cc *memcached.ClientContext
			context, cc = ownContext(context)
			cc.Compressed = true
		}
		if xattrs == nil {
			mark := util.Now()
			res, err = mc.SetCas(vb, k, flags, exp, cas, data, context...)
			atomic.AddUint64(&b.opTime, uint64(util.Since(mark)))
		} else {
			ops := make([]memcached.SubDocOp, len(xattrs)+1)
			n := 0
			for k, v := range xattrs {
				var data []byte
				if v != nil {
					data, err = json.Marshal(v)
					if err != nil {
						return err
					}
				}
				ops[n].Value = data
				ops[n].Xattr = true
				ops[n].Path = k
				n++
			}
			ops[n].Value = data
			mark := util.Now()
			res, err = mc.SetSubdoc(vb, k, ops, false, exp, cas, context...)
			atomic.AddUint64(&b.opTime, uint64(util.Since(mark)))
			if err == nil && res.Status == gomemcached.SUBDOC_BAD_MULTI {
				err = processSubdocMultiError(ops, res)
			} else if err != nil {
				err = processSubdocMultiError(ops, err)
			}
		}
		return err
	})

	atomic.AddUint64(&b.writeCount, 1)
	if res != nil {
		_, wu = res.ComputeUnits()
	}

	if err != nil {
		return 0, wu, nil, err
	}

	// check for extras
	if len(res.Extras) >= 16 {
		vbuuid := uint64(binary.BigEndian.Uint64(res.Extras[0:8]))
		seqNo := uint64(binary.BigEndian.Uint64(res.Extras[8:16]))
		vb := b.VBHash(k)
		mt = &MutationToken{VBid: uint16(vb), Guard: vbuuid, Value: seqNo}
	}

	if err == nil && (opt&(Persist|Indexable) != 0) {
		err = b.WaitForPersistence(k, res.Cas, data == nil)
	}

	return res.Cas, wu, mt, err
}

// Set a value in this bucket.
func (b *Bucket) SetWithCAS(k string, exp int, v any, xattrs map[string]any,
	context ...*memcached.ClientContext) (uint64, uint64, error) {

	return b.WriteWithCAS(k, 0, exp, v, xattrs, 0, context...)
}

// Add adds a value to this bucket; like Set except that nothing
// happens if the key exists. Return the CAS value.
func (b *Bucket) AddWithCAS(k string, exp int, v any, xattrs map[string]any,
	context ...*memcached.ClientContext) (bool, uint64, uint64, error) {

	cas, wu, err := b.WriteWithCAS(k, 0, exp, v, xattrs, AddOnly, context...)
	if ee, ok := err.(qerrors.Error); ok {
		if ee.ContainsText(ErrKeyExists.Error()) {
			return false, 0, wu, nil
		}
	}
	return (err == nil), cas, wu, err
}

// Returns collectionUid, manifestUid, error.
func (b *Bucket) GetCollectionCID(scope string, collection string, reqDeadline time.Time) (uint32, uint32, error) {
	var err error
	var response *gomemcached.MCResponse

	var key = "DUMMY" // Contact any server.
	var manifestUid uint32
	var collUid uint32
	err = b.do2(key, func(mc *memcached.Client, vb uint16) error {
		var err1 error

		dl, err := getDeadline(reqDeadline, _NO_TIMEOUT, DefaultTimeout)
		if err != nil {
			logging.Debugf("Request deadline expired")
			return err
		}
		mc.SetDeadline(dl)
		mark := util.Now()
		_, err1 = mc.SelectBucket(b.Name)
		atomic.AddUint64(&b.opTime, uint64(util.Since(mark)))
		if err1 != nil {
			return selectBucketError(err1, b.Name, "")
		}

		mark = util.Now()
		response, err1 = mc.CollectionsGetCID(scope, collection)
		atomic.AddUint64(&b.opTime, uint64(util.Since(mark)))
		if err1 != nil {
			return err1
		}

		if len(response.Extras) < collectionCIDExtrasLen {
			return fmt.Errorf("invalid collection id response for %s.%s: extras length %d", scope, collection,
				len(response.Extras))
		}
		manifestUid = binary.BigEndian.Uint32(response.Extras[4:8])
		collUid = binary.BigEndian.Uint32(response.Extras[8:12])

		return nil
	}, false, false, true, b.backOffRetries())

	return collUid, manifestUid, err
}

// Get a value straight from Memcached
func (b *Bucket) GetsMC(key string, active func() bool, reqDeadline time.Time, kvTimeout time.Duration, useReplica bool,
	context ...*memcached.ClientContext) (*gomemcached.MCResponse, error) {

	var err error
	var response *gomemcached.MCResponse

	if key == "" {
		return nil, nil
	}

	err = b.do2(key, func(mc *memcached.Client, vb uint16) error {
		var err1 error

		// if the operator is not running, break the loop with an is not found
		if !active() {
			response = &gomemcached.MCResponse{Status: gomemcached.KEY_ENOENT}
			return nil
		}
		dl, err := getDeadline(reqDeadline, kvTimeout, DefaultTimeout)
		if err != nil {
			logging.Debugf("Request deadline expired")
			return err
		}
		mc.SetDeadline(dl)
		mark := util.Now()
		response, err1 = mc.Get(vb, key, context...)
		atomic.AddUint64(&b.opTime, uint64(util.Since(mark)))
		if err1 != nil {
			return err1
		}
		return nil
	}, false, useReplica, false, b.backOffRetries())
	atomic.AddUint64(&b.readCount, 1)
	return response, err
}

// Get a value through the subdoc API
func (b *Bucket) GetsSubDoc(key string, reqDeadline time.Time, kvTimeout time.Duration, paths []string,
	context ...*memcached.ClientContext) (*gomemcached.MCResponse, error) {

	var err error
	var response *gomemcached.MCResponse

	if key == "" {
		return nil, nil
	}

	err = b.do2(key, func(mc *memcached.Client, vb uint16) error {
		var err1 error

		dl, err := getDeadline(reqDeadline, kvTimeout, DefaultTimeout)
		if err != nil {
			logging.Debugf("Request deadline expired")
			return err
		}
		mc.SetDeadline(dl)
		mark := util.Now()
		response, err1 = mc.GetSubdoc(vb, key, paths, context...)
		atomic.AddUint64(&b.opTime, uint64(util.Since(mark)))
		return err1
	}, false, false, false, b.backOffRetries())
	return response, err
}

// Set values through the subdoc API
func (b *Bucket) SetsSubDoc(key string, ops []memcached.SubDocOp, context ...*memcached.ClientContext) (
	*gomemcached.MCResponse, error) {

	if key == "" {
		return nil, nil
	}

	var err error
	var err1 error
	var response *gomemcached.MCResponse

	err1 = b.do2(key, func(mc *memcached.Client, vb uint16) error {
		mc.SetDeadline(noDeadline)
		mark := util.Now()
		response, err = mc.SetSubdoc(vb, key, ops, false, 0, 0, context...)
		atomic.AddUint64(&b.opTime, uint64(util.Since(mark)))
		if err == nil && response.Status == gomemcached.SUBDOC_BAD_MULTI {
			err = processSubdocMultiError(ops, response)
		} else if err != nil {
			err = processSubdocMultiError(ops, err)
		}
		return err
	}, false, false, false, b.backOffRetries())
	if err == nil && err1 != nil {
		err = err1
	}
	return response, err
}

// getRandomConnection() with the retries of transient errors that getVbConnection() does, e.g. MB-75752: a node that
// hasn't loaded the bucket yet after memcached restarted
func (b *Bucket) getRandomConnectionWithRetry() (*memcached.Client, *connectionPool, error) {
	var err error
	desc := &doDescriptor{version: b.Version, maxTries: b.backOffRetries()}
	for desc.attempts = 0; desc.attempts < desc.maxTries; desc.attempts++ {
		var conn *memcached.Client
		var pool *connectionPool
		conn, pool, err = b.getVbConnection(0, desc, true)
		if err == nil {
			return conn, pool, nil
		}
		if !desc.retry {
			break
		}
	}
	if desc.errorString != "" {
		err = fmt.Errorf(desc.errorString, b.Name, err)
	}
	return nil, nil, err
}

// To get random documents, we need to cover all the nodes, so select a connection at random.
func (b *Bucket) getRandomConnection() (*memcached.Client, *connectionPool, error) {
	for {
		var currentPool = 0
		pools := b.getConnPools(false /* not already locked */)
		if len(pools) == 0 {
			return nil, nil, errNoPool
		} else if len(pools) > 1 { // choose a random connection
			currentPool = rand.Intn(len(pools))
		} // if only one pool, currentPool defaults to 0, i.e., the only pool

		// get the pool
		pool := pools[currentPool]
		conn, err := pool.Get()
		if err != errClosedPool {
			return conn, pool, err
		}

		// If conn pool was closed, because another goroutine refreshed the vbucket map, retry...
	}
}

/*
Return a copy of context whose first ClientContext is a private copy that the
caller can change. The ClientContext passed in may be shared with other
operations, possibly running in parallel, and must not be modified. The copy
is shallow: its own fields can be set, but what they point to (DataTransferInfo,
shared for RU/WU accounting, VbState and SeqScanSnapshotReqs) is still shared
and must not be modified through it.
*/
func ownContext(context []*memcached.ClientContext) ([]*memcached.ClientContext, *memcached.ClientContext) {
	cc := &memcached.ClientContext{}
	if len(context) > 0 {
		*cc = *context[0]
		context = context[1:]
	}
	return append([]*memcached.ClientContext{cc}, context...), cc
}

// Get a random document from a bucket. Since the bucket may be distributed
// across nodes, we must first select a random connection, and then use the
// Client.GetRandomDoc() call to get a random document from that node.
func (b *Bucket) GetRandomDoc(xattrs bool, context ...*memcached.ClientContext) (*gomemcached.MCResponse, error) {

	// get a connection from the pool
	conn, pool, err := b.getRandomConnectionWithRetry()
	if err != nil {
		return nil, err
	}

	dl, _ := getDeadline(noDeadline, _NO_TIMEOUT, DefaultTimeout)
	conn.SetDeadline(dl)

	// We may need to select the bucket before GetRandomDoc()
	// will work. This is sometimes done at startup (see defaultMkConn())
	// but not always, depending on the auth type.
	if conn.LastBucket() != b.Name {
		_, err = conn.SelectBucket(b.Name)
		err = selectBucketError(err, b.Name, pool.Node())
		if err != nil {
			pool.Discard(conn)
			return nil, err
		}
	}

	if xattrs {
		var cc *memcached.ClientContext
		context, cc = ownContext(context)
		cc.IncludeXATTRs = true
	}

	// get a randomm document from the connection
	mark := util.Now()
	doc, err := conn.GetRandomDoc(context...)
	atomic.AddUint64(&b.opTime, uint64(util.Since(mark)))

	// need to return the connection to the pool
	pool.Return(conn)
	return doc, err
}

// Delete a key from this bucket.
func (b *Bucket) Delete(k string, context ...*memcached.ClientContext) (uint64, error) {
	return b.Write(k, 0, 0, nil, nil, Raw, context...)
}

// Wrapper around memcached.CASNext()
func (b *Bucket) casNext(k string, exp int, state *memcached.CASState) bool {
	keepGoing := false
	state.Err = b.do(k, func(mc *memcached.Client, vb uint16) error {
		mark := util.Now()
		keepGoing = mc.CASNext(vb, k, exp, state)
		atomic.AddUint64(&b.opTime, uint64(util.Since(mark)))
		return state.Err
	})
	return keepGoing && state.Err == nil
}

// An UpdateFunc is a callback function to update a document
type UpdateFunc func(current []byte) (updated []byte, err error)

// Return this as the error from an UpdateFunc to cancel the Update
// operation.
const UpdateCancel = memcached.CASQuit

// Update performs a Safe update of a document, avoiding conflicts by
// using CAS.
//
// The callback function will be invoked with the current raw document
// contents (or nil if the document doesn't exist); it should return
// the updated raw contents (or nil to delete.)  If it decides not to
// change anything it can return UpdateCancel as the error.
//
// If another writer modifies the document between the get and the
// set, the callback will be invoked again with the newer value.
func (b *Bucket) Update(k string, exp int, callback UpdateFunc) error {
	_, err := b.update(k, exp, callback)
	return err
}

// internal version of Update that returns a CAS value
func (b *Bucket) update(k string, exp int, callback UpdateFunc) (newCas uint64, err error) {
	var state memcached.CASState
	for b.casNext(k, exp, &state) {
		var err error
		if state.Value, err = callback(state.Value); err != nil {
			return 0, err
		}
	}
	return state.Cas, state.Err
}

// Observe observes the current state of a document.
func (b *Bucket) Observe(k string) (result memcached.ObserveResult, err error) {
	err = b.do(k, func(mc *memcached.Client, vb uint16) error {
		mark := util.Now()
		result, err = mc.Observe(vb, k)
		atomic.AddUint64(&b.opTime, uint64(util.Since(mark)))
		return err
	})
	return
}

// Returned from WaitForPersistence (or Write, if the Persistent or Indexable flag is used)
// if the value has been overwritten by another before being persisted.
var ErrOverwritten = errors.New("overwritten")

// Returned from WaitForPersistence (or Write, if the Persistent or Indexable flag is used)
// if the value hasn't been persisted by the timeout interval
var ErrTimeout = errors.New("timeout")

// WaitForPersistence waits for an item to be considered durable.
//
// Besides transport errors, ErrOverwritten may be returned if the
// item is overwritten before it reaches durability.  ErrTimeout may
// occur if the item isn't found durable in a reasonable amount of
// time.
func (b *Bucket) WaitForPersistence(k string, cas uint64, deletion bool) error {
	timeout := 10 * time.Second
	sleepDelay := 5 * time.Millisecond
	start := util.Now()
	for {
		time.Sleep(sleepDelay)
		sleepDelay += sleepDelay / 2 // multiply delay by 1.5 every time

		result, err := b.Observe(k)
		if err != nil {
			return err
		}
		if persisted, overwritten := result.CheckPersistence(cas, deletion); overwritten {
			return ErrOverwritten
		} else if persisted {
			return nil
		}

		if result.PersistenceTime > 0 {
			timeout = 2 * result.PersistenceTime
		}
		if util.Now().Sub(start) >= timeout-sleepDelay {
			return ErrTimeout
		}
	}
}

var _STRING_MCRESPONSE_POOL = gomemcached.NewStringMCResponsePool(16)
var _STRING_POOL = util.NewStringPool(16)

type vbStringPool struct {
	pool    util.FastPool
	strPool *util.StringPool
}

func newVBStringPool(size int, sp *util.StringPool) *vbStringPool {
	rv := &vbStringPool{
		strPool: sp,
	}
	util.NewFastPool(&rv.pool, func() any {
		return make(map[uint16][]string, size)
	})
	return rv
}

func (this *vbStringPool) Get() map[uint16][]string {
	return this.pool.Get().(map[uint16][]string)
}

func (this *vbStringPool) Put(s map[uint16][]string) {
	if s == nil {
		return
	}

	for k, v := range s {
		delete(s, k)
		this.strPool.Put(v)
	}
	this.pool.Put(s)
}

var _VB_STRING_POOL = newVBStringPool(16, _STRING_POOL)

func processSubdocMultiError(ops []memcached.SubDocOp, err any) error {
	if err == nil {
		return nil
	}
	res, ok := err.(*gomemcached.MCResponse)
	if !ok || res.Status != gomemcached.SUBDOC_BAD_MULTI {
		return error(res)
	}
	// we need to examine the body for the error details
	m := make(map[string]any, 7)
	for i := 0; i < len(res.Body); i += 3 {
		status := gomemcached.Status(binary.BigEndian.Uint16(res.Body[i+1:]))
		em := gomemcached.StatusNames[status]
		if em == "" {
			em = fmt.Sprintf("KV status %v", status)
		}
		var name string
		if int(res.Body[i]) < len(ops) {
			if ops[res.Body[i]].Xattr {
				name = fmt.Sprintf("xattrs.%s", ops[res.Body[i]].Path)
			} else {
				name = fmt.Sprintf("%s", ops[res.Body[i]].Path)
			}
		} else {
			name = fmt.Sprintf("%d", res.Body[i])
		}
		m[name] = em
	}
	if len(m) == 0 {
		return error(res)
	}
	return qerrors.NewSubDocSetError(m)
}
