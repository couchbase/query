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
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/couchbase/cbauth"
	"github.com/couchbase/gomemcached" // package name is 'gomemcached'
	ntls "github.com/couchbase/goutils/tls"
	"github.com/couchbase/query/extparams"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/util"
)

const USER_AGENT = "query"

// HTTPClient to use for REST and view operations.
var MaxIdleConnsPerHost = 256
var ClientTimeOut = 10 * time.Second
var HTTPTransport = &http.Transport{MaxIdleConnsPerHost: MaxIdleConnsPerHost}
var HTTPClient = &http.Client{Transport: HTTPTransport, Timeout: ClientTimeOut}

// PoolSize is the size of each connection pool (per host).
var PoolSize = 96

// PoolOverflow is the number of overflow connections allowed in a
// pool.
var PoolOverflow = 32

// AsynchronousCloser turns on asynchronous closing for overflow connections
var AsynchronousCloser = false

// TCP KeepAlive enabled/disabled
var TCPKeepalive = true

// Enable MutationToken
var EnableMutationToken = false

// Enable Data Type response
var EnableDataType = false

// Enable Xattr
var EnableXattr = false

// Enable SyncReplication
var EnableSyncReplication = false

// Enable Collections
var EnableCollections = false

// Enable Preserve Expiry
var EnablePreserveExpiry = false

// Enable KV error map
var EnableXerror = false

// Enable KV unit reporting
var EnableComputeUnits = false

// Enable KV handing throttle handling
// NB having to use functional variables because primitives cannot directly reference tenant, since it references system, and it's
// used outside of query
var EnableHandleThrottle = false
var Suspend func(string, time.Duration, string) = func(b string, d time.Duration, n string) {}
var IsSuspended func(string) bool = func(n string) bool { return false }

// Enable KV tracing (timing information)
var EnableTracing = false

// Enable KV data in snappy compressed format
var EnableSnappyCompression = false

// Quiet time in seconds (TCP_KEEPIDLE) before keepalive probing starts on a connection parked
// in the pool. With the asynchronous closer it is applied once a connection has been parked for a
// whole ConnCloserInterval, i.e. within about two intervals of it being returned, otherwise as
// soon as it is returned to the pool; see
// TCPKeepaliveActiveIdleTime for the value used once it is checked out. Default 30 minutes.
var TCPKeepalivePooledIdleTime = 30 * 60

// Quiet time in seconds (TCP_KEEPIDLE) before keepalive probing starts on a connection that is
// checked out of the pool and actively in use. Kept much lower than
// TCPKeepalivePooledIdleTime so a half-dead socket is detected quickly regardless of how long
// the caller's own read deadline is (which may be as long as the statement timeout). Connections
// parked in the pool keep it until they are relaxed (see TCPKeepalivePooledIdleTime), so idle
// connections don't pay its probe overhead for long. Default 5 seconds.
var TCPKeepaliveActiveIdleTime = 5

// Seconds between individual keepalive probes (TCP_KEEPINTVL) once the idle time above has
// elapsed. Note this is a different quantity from the two idle times: worst case detection is
// idleTime + TCPKeepaliveProbeInterval * TCPKeepaliveProbeCount. Left at 2s so that a
// black-holed peer is noticed in about 11s rather than the ~11 minutes the OS defaults
// (75s x 9 on Linux) would give.
var TCPKeepaliveProbeInterval = 2

// Number of unanswered keepalive probes (TCP_KEEPCNT) before the kernel drops the connection.
var TCPKeepaliveProbeCount = 3

// Used to decide whether to skip verification of certificates when
// connecting to an ssl port.
var skipVerify = true
var certFile = ""
var keyFile = ""
var caFile = ""
var privateKeyPassphrase = []byte{}

func SetSkipVerify(skip bool) {
	skipVerify = skip
}

func SetCertFile(cert string) {
	certFile = cert
}

func SetCaFile(cacert string) {
	caFile = cacert
}

func SetKeyFile(key string) {
	keyFile = key
}

func SetPrivateKeyPassphrase(passphrase []byte) {
	privateKeyPassphrase = passphrase
}

func UnsetCertSettings() {
	caFile = ""
	certFile = ""
	keyFile = ""
	privateKeyPassphrase = []byte{}
}

// Allow applications to speciify the Poolsize and Overflow
func SetConnectionPoolParams(size, overflow int) {

	if size > 0 {
		PoolSize = size
	}

	if overflow > 0 {
		PoolOverflow = overflow
	}
}

// Turn off overflow connections
func DisableOverflowConnections() {
	PoolOverflow = 0
}

// Toggle asynchronous overflow closer
func EnableAsynchronousCloser(closer bool, interval time.Duration) {
	AsynchronousCloser = closer
	ConnCloserInterval = interval
}

// Allow TCP keepalive to be enabled, and the pooled idle time to be set, by the application
func SetTcpKeepalive(enabled bool, pooledIdleTime int) {

	TCPKeepalive = enabled

	// the pooled idle time must stay at or above the active one, otherwise the two tiers invert
	// and a parked connection would probe more aggressively than one in use
	if pooledIdleTime > 0 && pooledIdleTime >= TCPKeepaliveActiveIdleTime {
		TCPKeepalivePooledIdleTime = pooledIdleTime
	}
}

// Allow the active-use TCP keepalive parameters to be set by the application. A non-positive
// value leaves the corresponding parameter at its current setting.
func SetTcpKeepaliveActive(activeIdleTime, probeInterval, probeCount int) {
	if activeIdleTime > 0 && activeIdleTime <= TCPKeepalivePooledIdleTime {
		TCPKeepaliveActiveIdleTime = activeIdleTime
	}
	if probeInterval > 0 {
		TCPKeepaliveProbeInterval = probeInterval
	}
	if probeCount > 0 {
		TCPKeepaliveProbeCount = probeCount
	}
}

// AuthHandler is a callback that gets the auth username and password
// for the given bucket.
type AuthHandler interface {
	GetCredentials() (string, string, string)
}

// HTTPAuthHandler is kind of AuthHandler that performs more general
// for outgoing http requests than is possible via simple
// GetCredentials() call (i.e. digest auth or different auth per
// different destinations).
type HTTPAuthHandler interface {
	AuthHandler
	SetCredsForRequest(req *http.Request) error
}

// RestPool represents a single pool returned from the pools REST API.
type RestPool struct {
	Name         string `json:"name"`
	StreamingURI string `json:"streamingUri"`
	URI          string `json:"uri"`
}

// Pools represents the collection of pools as returned from the REST API.
type Pools struct {
	ComponentsVersion     map[string]string `json:"componentsVersion,omitempty"`
	ImplementationVersion string            `json:"implementationVersion"`
	IsAdmin               bool              `json:"isAdminCreds"`
	UUID                  string            `json:"uuid"`
	Pools                 []RestPool        `json:"pools"`
}

// A Node is a computer in a cluster running the couchbase software.
type Node struct {
	ClusterCompatibility int                           `json:"clusterCompatibility"`
	ClusterMembership    string                        `json:"clusterMembership"`
	CouchAPIBase         string                        `json:"couchApiBase"`
	NodeUUID             string                        `json:"nodeUUID"`
	Hostname             string                        `json:"hostname"`
	AlternateNames       map[string]NodeAlternateNames `json:"alternateAddresses"`
	InterestingStats     map[string]float64            `json:"interestingStats,omitempty"`
	MCDMemoryAllocated   float64                       `json:"mcdMemoryAllocated"`
	MCDMemoryReserved    float64                       `json:"mcdMemoryReserved"`
	MemoryFree           float64                       `json:"memoryFree"`
	MemoryTotal          float64                       `json:"memoryTotal"`
	OS                   string                        `json:"os"`
	Ports                map[string]int                `json:"ports"`
	Services             []string                      `json:"services"`
	Status               string                        `json:"status"`
	Uptime               int                           `json:"uptime,string"`
	Version              string                        `json:"version"`
	ThisNode             bool                          `json:"thisNode,omitempty"`
	CpuCount             any                           `json:"cpuCount"`
}

// A Pool of nodes and buckets.
type Pool struct {
	sync.RWMutex // for BucketMap
	BucketMap    map[string]*Bucket
	Nodes        []Node

	BucketURL map[string]string `json:"buckets"`

	MemoryQuota                 float64 `json:"memoryQuota"`
	CbasMemoryQuota             float64 `json:"cbasMemoryQuota"`
	EventingMemoryQuota         float64 `json:"eventingMemoryQuota"`
	FtsMemoryQuota              float64 `json:"ftsMemoryQuota"`
	IndexMemoryQuota            float64 `json:"indexMemoryQuota"`
	ExternalCatalogsManifestUid uint64  `json:"externalCatalogsManifestUid"`

	updater io.ReadCloser
	client  *Client
	closed  bool
}

func (p *Pool) GetExternalCatalogs() (map[string]*extparams.CatalogEntry, uint64, error) {
	if !ExternalCollectionsCapable() {
		return nil, 0, nil
	}

	p.RLock()
	client := p.client
	p.RUnlock()

	ret, err := client.getCatalogsRaw(nil, nil)
	if err != nil {
		if strings.Contains(err.Error(), HTTP_404) || strings.Contains(err.Error(), HTTP_400) {
			return nil, 0, nil
		}
		return nil, 0, err
	}

	var uid uint64
	rv := make(map[string]*extparams.CatalogEntry, len(ret))
	for n, v := range ret {
		if n == "uid" {
			json.Unmarshal(v, &uid)
			continue
		}
		var vm map[string]any
		if err := json.Unmarshal(v, &vm); err != nil {
			continue
		}
		vm["name"] = n
		entry, err := extparams.GetCatalogEntry(vm)
		if err != nil {
			continue
		}
		rv[n] = entry
	}
	return rv, uid, nil
}

// VBucketServerMap is the a mapping of vbuckets to nodes.
type VBucketServerMap struct {
	HashAlgorithm string   `json:"hashAlgorithm"`
	NumReplicas   int      `json:"numReplicas"`
	ServerList    []string `json:"serverList"`
	VBucketMap    [][]int  `json:"vBucketMap"`

	// MB-75094 per node, the util.Time until which the node is marked down for replica reads
	downUntil atomic.Pointer[[]atomic.Int64]
}

func (this *VBucketServerMap) MarshalJSON() ([]byte, error) {
	m := make(map[string]any)
	m["HashAlgorithm"] = this.HashAlgorithm
	m["NumReplicas"] = this.NumReplicas
	m["ServerList"] = this.ServerList
	m["DownNodes"] = this.downNodes()
	var b strings.Builder
	var last []int
	lasti := -1
	for i := range this.VBucketMap {
		if !sameSlice(last, this.VBucketMap[i]) {
			if lasti != i-1 {
				b.WriteString(fmt.Sprintf("...(%d times)", i-lasti))
			}
			b.WriteString(fmt.Sprintf(",%v", this.VBucketMap[i]))
			last = this.VBucketMap[i]
			lasti = i
		}
	}
	if lasti != len(this.VBucketMap)-1 {
		b.WriteString(fmt.Sprintf("...(%d times)", len(this.VBucketMap)-lasti))
	}
	m["VBucketMap"] = strings.TrimPrefix(b.String(), ",") // the map may have no vbuckets yet
	return json.Marshal(m)
}

func sameSlice(a []int, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// MB-75094 how long a node stays marked down for replica reads after a read fell back to a replica;
// a bucket refresh clears the marks sooner
var downNodeExpiry = 60 * time.Second

// Bucket is the primary entry point for most data operations.
// Bucket is a locked data structure. All access to its fields should be done using read or write locking,
// as appropriate.
//
// Some access methods require locking, but rely on the caller to do so. These are appropriate
// for calls from methods that have already locked the structure. Methods like this
// take a boolean parameter "bucketLocked".
type Bucket struct {
	sync.RWMutex
	readCount                      uint64
	writeCount                     uint64
	retryCount                     uint64
	kvThrottleCount                uint64
	kvThrottleDuration             uint64
	refreshes                      uint64
	vbcTime                        uint64
	doTime                         uint64
	opTime                         uint64
	bulkTime                       uint64
	AuthType                       string             `json:"authType"`
	Capabilities                   []string           `json:"bucketCapabilities"`
	CapabilitiesVersion            string             `json:"bucketCapabilitiesVer"`
	CollectionsManifestUid         string             `json:"collectionsManifestUid"`
	ExternalCollectionsManifestUid string             `json:"externalCollectionsManifestUid"`
	Type                           string             `json:"bucketType"`
	Name                           string             `json:"name"`
	NodeLocator                    string             `json:"nodeLocator"`
	Quota                          map[string]float64 `json:"quota,omitempty"`
	Replicas                       int                `json:"replicaNumber"`
	URI                            string             `json:"uri"`
	StreamingURI                   string             `json:"streamingUri"`
	LocalRandomKeyURI              string             `json:"localRandomKeyUri,omitempty"`
	UUID                           string             `json:"uuid"`
	ConflictResolutionType         string             `json:"conflictResolutionType,omitempty"`
	DDocs                          struct {
		URI string `json:"uri"`
	} `json:"ddocs,omitempty"`
	BasicStats  map[string]any `json:"basicStats,omitempty"`
	Controllers map[string]any `json:"controllers,omitempty"`

	// These are used for JSON IO, but isn't used for processing
	// since it needs to be swapped out safely.
	VBSMJson  VBucketServerMap `json:"vBucketServerMap"`
	NodesJSON []Node           `json:"nodes"`

	// used to detect a new vbmap
	Version int

	pool             *Pool
	connPools        unsafe.Pointer // *[]*connectionPool
	vBucketServerMap unsafe.Pointer // *VBucketServerMap
	nodeList         unsafe.Pointer // *[]Node
	notAvailRefresh  int64          // MB-75752: time of the last refresh for a node that hadn't loaded the bucket
	notAvailOutcome  unsafe.Pointer // *notAvailOutcome: MB-75752: the outcome of the latest of those refreshes
	setupRefresh     int64          // time of the last refresh for a node that didn't answer the TLS handshake or HELLO

	tempServers     []string          // temporary connections for forward NMVB handling
	tempConnPools   []*connectionPool // will be folded on standard connection pools on refresh
	tempPoolLock    sync.Mutex        // one temporary pool creation at a time (see getTempConnPool)
	hostRefreshLock sync.Mutex        // one refresh at a time for bulk gets by node (see refreshIfUnchanged)
	hostRefreshTime time.Time         // when bulk gets by node last refreshed (under hostRefreshLock)
	commonSufix     string
	ah              AuthHandler // auth handler
	closed          bool
	deleted         bool

	updater io.ReadCloser
}

// bucket capabilities
const (
	RANGE_SCAN = "rangeScan"
)

func (b *Bucket) SetDeleted() {
	b.deleted = true
}

func (b *Bucket) DurabilityPossible() bool {
	return b.Replicas == 0 || (b.Replicas > 0 && len(b.NodesJSON) > 1)
}

func (b *Bucket) HasCapability(cap string) bool {
	return slices.Contains(b.Capabilities, cap)
}

func (b *Bucket) IsClosed() bool {
	b.RLock()
	closed := b.closed
	b.RUnlock()
	return closed
}

// PoolServices is all the bucket-independent services in a pool
type PoolServices struct {
	Rev          int             `json:"rev"`
	NodesExt     []NodeServices  `json:"nodesExt"`
	Capabilities json.RawMessage `json:"clusterCapabilities"`
}

// NodeServices is all the bucket-independent services running on
// a node (given by Hostname)
type NodeServices struct {
	Services       map[string]int                `json:"services,omitempty"`
	Hostname       string                        `json:"hostname"`
	ThisNode       bool                          `json:"thisNode"`
	AlternateNames map[string]NodeAlternateNames `json:"alternateAddresses"`
}

type NodeAlternateNames struct {
	Hostname string         `json:"hostname"`
	Ports    map[string]int `json:"ports"`
}

type BucketNotFoundError struct {
	bucket string
}

func (e *BucketNotFoundError) Error() string {
	return fmt.Sprint("No bucket named " + e.bucket)
}

// BucketNotReadyError is returned by refresh() when the bucket exists but ns_server has not
// yet published its vBucket map or server list, e.g. right after bucket creation (MB-75083)
type BucketNotReadyError struct {
	uri    string
	reason string
}

func (e *BucketNotReadyError) Error() string {
	return fmt.Sprintf("Invalid URL (%v) response: %s", e.uri, e.reason)
}

func (v *VBucketServerMap) IsDown(node int) bool {
	downUntil := v.downUntil.Load()
	return downUntil != nil && node >= 0 && node < len(*downUntil) && util.Time((*downUntil)[node].Load()) > util.Now()
}

// for each node, whether it's currently marked down; nil if no node has been marked down
func (v *VBucketServerMap) downNodes() []bool {
	downUntil := v.downUntil.Load()
	if downUntil == nil {
		return nil
	}
	down := make([]bool, len(*downUntil))
	for n := range down {
		down[n] = v.IsDown(n)
	}
	return down
}

// MarkDown marks the nodes ahead of replica in the vbucket's chain down for downNodeExpiry, and returns the ones
// that weren't already marked down
func (v *VBucketServerMap) MarkDown(vb uint32, replica int) []string {
	downUntil := v.downUntil.Load()
	if downUntil == nil {
		newDownUntil := make([]atomic.Int64, len(v.ServerList))
		v.downUntil.CompareAndSwap(nil, &newDownUntil)
		downUntil = v.downUntil.Load()
	}
	now := util.Now()
	until := int64(now.Add(downNodeExpiry))
	var marked []string
	for i := 0; i < replica && i < len(v.VBucketMap[vb]); i++ {
		n := v.VBucketMap[vb][i]
		if n >= 0 && n < len(*downUntil) && util.Time((*downUntil)[n].Swap(until)) <= now {
			marked = append(marked, v.ServerList[n])
		}
	}
	return marked
}

// VBServerMap returns the current VBucketServerMap.
func (b *Bucket) VBServerMap() *VBucketServerMap {
	b.RLock()
	defer b.RUnlock()
	ret := (*VBucketServerMap)(b.vBucketServerMap)
	return ret
}

func (b *Bucket) ChangedVBServerMap(new *VBucketServerMap) bool {
	b.RLock()
	defer b.RUnlock()
	return b.changedVBServerMap(new)
}

func (b *Bucket) changedVBServerMap(new *VBucketServerMap) bool {
	old := (*VBucketServerMap)(b.vBucketServerMap)
	if new.NumReplicas != old.NumReplicas {
		return true
	}
	if len(new.ServerList) != len(old.ServerList) {
		return true
	}

	// this will also catch the same server list in different order,
	// but better safe than sorry
	for i, s := range new.ServerList {
		if s != old.ServerList[i] {
			return true
		}
	}

	if len(new.VBucketMap) != len(old.VBucketMap) {
		return true
	}
	for i, v := range new.VBucketMap {
		if len(v) != len(old.VBucketMap[i]) {
			return true
		}
		for j, n := range v {
			if old.VBucketMap[i][j] != n {
				return true
			}
		}
	}
	return false
}

// true if node is not on the bucket VBmap
func (b *Bucket) obsoleteNode(node string) bool {
	vbmap := b.VBServerMap()
	servers := vbmap.ServerList

	for _, idxs := range vbmap.VBucketMap {
		if len(idxs) == 0 {
			return true
		} else if idxs[0] < 0 || idxs[0] >= len(servers) {
			return true
		}
		if servers[idxs[0]] == node {
			return false
		}
	}
	return true
}

func (b *Bucket) GetAbbreviatedUUID() string {
	b.RLock()
	defer b.RUnlock()
	return b.getAbbreviatedUUID()
}

func (b *Bucket) getAbbreviatedUUID() string {
	return b.UUID[:4] + b.UUID[len(b.UUID)-4:]
}

func (b *Bucket) GetName() string {
	b.RLock()
	defer b.RUnlock()
	ret := b.Name
	return ret
}

// Nodes returns the current list of nodes servicing this bucket.
func (b *Bucket) Nodes() []Node {
	b.RLock()
	defer b.RUnlock()
	ret := *(*[]Node)(b.nodeList)
	return ret
}

// healthChanged returns the KV addresses, as they appear in the vBucket server list, of the nodes
// that went into or out of the unhealthy state between the current node list and newNodes.
// Their connection pools are not reused: a node that was stopped and has come back, or one that is
// no longer reachable, can leave connections in the pool that only fail, and possibly hang until
// their deadline, when used. Nothing in the vBucket map changes when a node goes down and comes
// back without a failover: the status is all there is. Must be called with the bucket locked.
func (b *Bucket) healthChanged(newNodes []Node) map[string]bool {
	if b.nodeList == nil {
		return nil
	}
	oldNodes := *(*[]Node)(b.nodeList)
	if len(oldNodes) == 0 {
		return nil
	}
	status := make(map[string]string, len(oldNodes))
	for i := range oldNodes {
		status[oldNodes[i].Hostname] = oldNodes[i].Status
	}
	var rv map[string]bool
	for i := range newNodes {
		n := &newNodes[i]
		old, ok := status[n.Hostname]
		if !ok || old == n.Status || (old != _NODE_UNHEALTHY && n.Status != _NODE_UNHEALTHY) {
			continue
		}
		kv := kvAddress(n)
		if kv == "" {
			continue
		}
		if rv == nil {
			rv = make(map[string]bool, len(newNodes))
		}
		rv[kv] = true
		logging.Infof("bucket %s node %s status %s -> %s: renewing its connection pool", b.Name, n.Hostname, old, n.Status)
	}
	return rv
}

const _NODE_UNHEALTHY = "unhealthy"

// kvAddress returns the node's KV address as it appears in the vBucket server list, or "" if the node has no KV port
func kvAddress(n *Node) string {
	port, ok := n.Ports["direct"]
	if !ok || port == 0 {
		return ""
	}
	host, _, err := net.SplitHostPort(n.Hostname)
	if err != nil {
		return ""
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func (b *Bucket) getConnPools(bucketLocked bool) []*connectionPool {
	if !bucketLocked {
		b.RLock()
		defer b.RUnlock()
	}
	if b.connPools != nil {
		return *(*[]*connectionPool)(b.connPools)
	} else {
		return nil
	}
}

func (b *Bucket) replaceConnPools(with []*connectionPool) {
	b.Lock()
	defer b.Unlock()

	old := b.connPools
	b.connPools = unsafe.Pointer(&with)
	if old != nil {
		for _, pool := range *(*[]*connectionPool)(old) {
			if pool != nil {
				pool.Close()
			}
		}
	}
	return
}

func (b *Bucket) getConnPool(i int) *connectionPool {

	if i < 0 {
		return nil
	}

	p := b.getConnPools(false /* not already locked */)
	if len(p) > i {
		return p[i]
	}

	return nil
}

/*
Undo a partly built list of connection pools that is not going to be used:
close the pools that were created for it (fresh) and mark the reused ones as
free again.
*/
func releaseNewConnPools(newcps []*connectionPool, fresh []bool) {
	for i, p := range newcps {
		if p == nil {
			continue
		}
		if fresh[i] {
			p.Close()
		} else {
			p.inUse = false
		}
	}
}

// connPoolForServer returns the bucket's (regular) pool for the node the server list names server, whether or not
// the pool uses TLS (the pool's host is the TLS port when it does)
func (b *Bucket) connPoolForServer(server string, bucketLocked bool) *connectionPool {
	for _, p := range b.getConnPools(bucketLocked) {
		if p != nil && p.server == server {
			return p
		}
	}
	return nil
}

// getConnPoolByServer returns the bucket's pool for the node the server list names server, whether or not the pool
// uses TLS (the pool's host is the TLS port when it does), including a temporary pool for a node the bucket's pools
// don't have yet (see getTempConnPool)
func (b *Bucket) getConnPoolByServer(server string) *connectionPool {
	b.RLock()
	defer b.RUnlock()
	if p := b.connPoolForServer(server, true); p != nil {
		return p
	}
	for _, p := range b.tempConnPools {
		if p != nil && p.server == server {
			return p
		}
	}
	return nil
}

func (b *Bucket) getTempConnPool(i int, serverList []string, node string) *connectionPool {
	if i < 0 || i >= len(serverList) || node == "" {
		return nil
	}

	// the entry for this node may already be populated
	b.RLock()
	if connPool, found := b.lookupTempConnPool(i, serverList, node); found {
		b.RUnlock()
		return connPool
	}
	b.RUnlock()

	// create one temporary pool at a time, so that callers for the same node (e.g. many hitting NOT_MY_VBUCKET on
	// it during a rebalance) wait for the first one's pool instead of each making its own ns_server call
	b.tempPoolLock.Lock()
	defer b.tempPoolLock.Unlock()

	b.RLock()
	if connPool, found := b.lookupTempConnPool(i, serverList, node); found {
		b.RUnlock()
		return connPool
	}
	client := b.pool.client
	refreshes := b.refreshes
	b.RUnlock()

	// getKVPoolConfig may issue a REST call: don't hold the bucket lock over it
	cfg, err := getKVPoolConfig(client)

	b.Lock()
	defer b.Unlock()

	// a refresh() while the bucket was unlocked has dropped the temporary pools, and the caller's server list (from
	// KV's NOT_MY_VBUCKET reply) may be older than the bucket's map now: don't record a pool for it. (Streaming
	// updates don't touch the temporary pools, and a refresh before the caller got here isn't seen: both as before.)
	if b.refreshes != refreshes {
		return nil
	}

	// nor if the bucket was closed meanwhile: nothing would close the pool. This includes a bucket whose pools are
	// still open because Pool.Close defers closing them (MB-33208): a NOT_MY_VBUCKET for a new node then falls back to
	// refresh and retry instead of a temporary pool, which is intended
	if b.closed {
		return nil
	}

	// if we have never seen nodes, allocate a new server list
	if len(b.tempServers) == 0 {
		b.tempServers = make([]string, len(serverList))
		b.tempConnPools = make([]*connectionPool, len(serverList))
	}

	// no need to look again: tempPoolLock keeps other callers out, and other than here temporary entries are only
	// cleared (by refresh(), even one that fails and so doesn't count as a refresh), never filled, created or resized,
	// so the entry the lookup above found empty is still empty

	// we have never seen this node, make a new connection pool
	// if we get an error (fetching the node services or creating the pool), we populate the node name, so that we
	// don't try over and over again: this is intentional, and the node isn't tried again until the next refresh drops
	// the temporary pools
	b.tempServers[i] = node
	if err == nil {
		b.tempConnPools[i], _ = b.mkConnPool(node, cfg)
	}
	return b.tempConnPools[i]
}

// lookupTempConnPool returns the temporary pool for node at entry i, and whether that is the final answer.
// The answer is final, with a nil pool, if the temporary server list has a different size (the vbmap has changed),
// if the entry is for a different node (the vbmap has changed *again*), or if creating the pool failed earlier.
// It is not final if the entry has not been populated yet. Called with the bucket locked.
func (b *Bucket) lookupTempConnPool(i int, serverList []string, node string) (*connectionPool, bool) {
	switch {
	case len(b.tempServers) == 0:
		return nil, false
	case len(serverList) != len(b.tempServers):
		return nil, true
	case b.tempServers[i] == "":
		return nil, false
	case b.tempServers[i] == node:
		return b.tempConnPools[i], true
	default:
		return nil, true
	}
}

// Bucket DDL
func uriAdj(s string) string {
	return strings.Replace(s, "%", "%25", -1)
}

func (b *Bucket) CreateScope(cred cbauth.Creds, scope string, ctx context.Context) error {
	b.RLock()
	pool := b.pool
	client := pool.client
	b.RUnlock()
	args := map[string]any{"name": scope}
	return client.parsePostURLResponseTerse("/pools/default/buckets/"+uriAdj(b.Name)+"/scopes", cred, args, nil, ctx)
}

func (b *Bucket) DropScope(cred cbauth.Creds, scope string, ctx context.Context) error {
	b.RLock()
	pool := b.pool
	client := pool.client
	b.RUnlock()
	return client.parseDeleteURLResponseTerse("/pools/default/buckets/"+uriAdj(b.Name)+"/scopes/"+uriAdj(scope), cred, nil, nil, ctx)
}

func (b *Bucket) CreateCollection(cred cbauth.Creds, scope, collection, catalog, credential string, params map[string]any,
	ctx context.Context) error {
	b.RLock()
	client := b.pool.client
	b.RUnlock()

	// External collection - store in metakv
	if catalog != "" {
		return b.CreateExternalCollection(cred, scope, collection, catalog, credential, params, ctx)
	}

	// Regular collection - create via ns_server
	args := map[string]any{"name": collection}
	maps.Copy(args, params)
	return client.parsePostURLResponseTerse("/pools/default/buckets/"+uriAdj(b.Name)+"/scopes/"+uriAdj(scope)+"/collections",
		cred, args, nil, ctx)
}

func (b *Bucket) AlterCollection(cred cbauth.Creds, scope, collection string, params map[string]any, ctx context.Context) error {
	// Only supported for EXTERNAL Collection
	return b.AlterExternalCollection(cred, scope, collection, params, ctx)
}

func (b *Bucket) DropCollection(cred cbauth.Creds, scope, collection string, ctx context.Context) error {
	b.RLock()
	client := b.pool.client
	b.RUnlock()

	// Try to drop external collection from metakv first
	err := b.DropExternalCollection(cred, scope, collection, ctx)
	if err == nil {
		return nil
	}

	// If not found in metakv, try regular collection drop via ns_server
	return client.parseDeleteURLResponseTerse("/pools/default/buckets/"+uriAdj(b.Name)+"/scopes/"+uriAdj(scope)+"/collections/"+
		uriAdj(collection), cred, nil, nil, ctx)
}

func (b *Bucket) FlushCollection(cred cbauth.Creds, scope string, collection string, ctx context.Context) error {
	b.RLock()
	pool := b.pool
	client := pool.client
	b.RUnlock()
	args := map[string]any{"name": collection, "scope": scope}
	return client.parsePostURLResponseTerse("/pools/default/buckets/"+uriAdj(b.Name)+"/collections-flush", cred, args, nil, ctx)
}

func (b *Bucket) authHandler(bucketLocked bool) (ah AuthHandler) {
	if !bucketLocked {
		b.RLock()
		defer b.RUnlock()
	}
	pool := b.pool
	name := b.Name

	if pool != nil {
		ah = pool.client.ah
	}
	if ah == nil {
		ah = &basicAuth{name, ""}
	} else if cbah, ok := ah.(*cbauth.AuthHandler); ok {
		return cbah.ForBucket(name)
	}

	return
}

// A Client is the starting point for all services across all buckets
// in a Couchbase cluster.
type Client struct {
	BaseURL            *url.URL
	ah                 AuthHandler
	Info               Pools
	tlsConfig          *tls.Config
	disableNonSSLPorts bool
	userAgent          string
}

func (this *Client) SetUserAgent(ua string) {
	this.userAgent = ua
}

func maybeAddAuth(req *http.Request, ah AuthHandler) error {
	if hah, ok := ah.(HTTPAuthHandler); ok {
		return hah.SetCredsForRequest(req)
	}
	if ah != nil {
		user, pass, _ := ah.GetCredentials()
		req.Header.Set("Authorization", "Basic "+
			base64.StdEncoding.EncodeToString([]byte(user+":"+pass)))
	}
	return nil
}

// arbitary number, may need to be tuned #FIXME
const HTTP_MAX_RETRY = 5
const HTTP_RETRY_PERIOD = 100 * time.Millisecond

// Someday golang network packages will implement standard
// error codes. Until then #sigh
func isHttpConnError(err error) bool {

	estr := err.Error()
	return strings.Contains(estr, "broken pipe") ||
		strings.Contains(estr, "broken connection") ||
		strings.Contains(estr, "connection refused") ||
		strings.Contains(estr, "connection reset")
}

var client *http.Client

func ClientConfigForX509(caFile, certFile, keyFile string, passphrase []byte) (*tls.Config, error) {
	cfg := &tls.Config{}

	if certFile != "" && keyFile != "" {
		tlsCert, err := ntls.LoadX509KeyPair(certFile, keyFile, passphrase)
		if err != nil {
			return nil, err
		}
		cfg.Certificates = []tls.Certificate{tlsCert}
	} else if certFile != "" || keyFile != "" {
		//error need to pass both certfile and keyfile
		return nil, fmt.Errorf("N1QL: Need to pass both certfile and keyfile")
	}

	var caCert []byte
	var err1 error

	caCertPool := x509.NewCertPool()
	if caFile != "" {
		// Read that value in
		caCert, err1 = os.ReadFile(caFile)
		if err1 != nil {
			return nil, fmt.Errorf(" Error in reading cacert file, err: %v", err1)
		}
		caCertPool.AppendCertsFromPEM(caCert)
	}

	cfg.RootCAs = caCertPool
	return cfg, nil
}

func doHTTPRequest(req *http.Request) (*http.Response, error) {

	var err error
	var res *http.Response

	// we need a client that ignores certificate errors, since we self-sign
	// our certs
	if client == nil && req.URL.Scheme == "https" {
		var tr *http.Transport

		if skipVerify {
			tr = &http.Transport{
				TLSClientConfig:     &tls.Config{},
				MaxIdleConnsPerHost: MaxIdleConnsPerHost,
			}

			tr.TLSClientConfig.InsecureSkipVerify = skipVerify
		} else {
			cfg, err := ClientConfigForX509(caFile, certFile, keyFile, privateKeyPassphrase)
			if err != nil {
				return nil, err
			}

			tr = &http.Transport{
				TLSClientConfig:     cfg,
				MaxIdleConnsPerHost: MaxIdleConnsPerHost,
			}
		}

		client = &http.Client{Transport: tr, Timeout: ClientTimeOut}

	} else if client == nil {
		client = HTTPClient
	}

	// If the request carries any context deadline, let that deadline alone govern by using
	// a client with no fixed Timeout: Go cancels the request at whichever of the client's
	// Timeout or the request's context deadline comes first, so a fixed Timeout here would
	// wrongly cap a longer context deadline, while a shorter context deadline is honored
	// regardless of the client's Timeout. With no context deadline, keep ClientTimeOut.
	useClient := client
	if _, ok := req.Context().Deadline(); ok {
		useClient = &http.Client{Transport: client.Transport}
	}

	ua := req.Header.Get("User-Agent")
	if ua != "" && ua != USER_AGENT {
		ua = ua + "/" + USER_AGENT
	} else {
		ua = USER_AGENT
	}
	req.Header.Set("User-Agent", ua)

	for i := 1; i <= HTTP_MAX_RETRY; i++ {
		res, err = useClient.Do(req)
		if err != nil && isHttpConnError(err) {
			// exclude first and last
			if i > 1 && i < HTTP_MAX_RETRY {
				time.Sleep(HTTP_RETRY_PERIOD)
			}
			continue
		}
		break
	}

	if err != nil {
		return nil, err
	}

	return res, err
}

func doPostAPI(baseURL *url.URL, path string, params map[string]any, authHandler AuthHandler, cred cbauth.Creds, out any,
	terse bool, userAgent string, ctx context.Context) error {

	return doOutputAPI("POST", baseURL, path, params, authHandler, cred, out, terse, userAgent, ctx)
}

func doPatchAPI(baseURL *url.URL, path string, params map[string]any, authHandler AuthHandler, cred cbauth.Creds,
	out any, terse bool, userAgent string, ctx context.Context) error {
	return doOutputAPI("PATCH", baseURL, path, params, authHandler, cred, out, terse, userAgent, ctx)
}

func doDeleteAPI(baseURL *url.URL, path string, params map[string]any, authHandler AuthHandler, cred cbauth.Creds, out any,
	terse bool, userAgent string, ctx context.Context) error {

	return doOutputAPI("DELETE", baseURL, path, params, authHandler, cred, out, terse, userAgent, ctx)
}

func doPutAPI(baseURL *url.URL, path string, params map[string]any, authHandler AuthHandler, cred cbauth.Creds, out any,
	terse bool, userAgent string, ctx context.Context) error {

	return doOutputAPI("PUT", baseURL, path, params, authHandler, cred, out, terse, userAgent, ctx)
}

func doOutputAPI(
	httpVerb string,
	baseURL *url.URL,
	path string,
	params map[string]any,
	authHandler AuthHandler,
	cred cbauth.Creds,
	out any,
	terse bool,
	userAgent string,
	ctx context.Context) error {

	var requestUrl string

	if q := strings.Index(path, "?"); q > 0 {
		requestUrl = baseURL.Scheme + "://" + baseURL.Host + path[:q] + "?" + path[q+1:]
	} else {
		requestUrl = baseURL.Scheme + "://" + baseURL.Host + path
	}

	postData := url.Values{}
	for k, v := range params {
		postData.Set(k, fmt.Sprintf("%v", v))
	}

	var req *http.Request
	var err error
	if ctx != nil {
		req, err = http.NewRequestWithContext(ctx, httpVerb, requestUrl, bytes.NewBufferString(postData.Encode()))
	} else {
		req, err = http.NewRequest(httpVerb, requestUrl, bytes.NewBufferString(postData.Encode()))
	}
	if err != nil {
		return err
	}

	req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}

	cbauth.SetOnBehalfOfHeaders(req, cred)

	err = maybeAddAuth(req, authHandler)
	if err != nil {
		return err
	}

	res, err := doHTTPRequest(req)
	if err != nil {
		return err
	}

	defer res.Body.Close()
	// 200 - ok, 202 - accepted (asynchronously)
	if res.StatusCode != 200 && res.StatusCode != 202 {
		bod, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		if terse {
			var outBuf any

			err := json.Unmarshal(bod, &outBuf)
			if err == nil && outBuf != nil {
				switch errText := outBuf.(type) {
				case string:
					return fmt.Errorf("%s", errText)
				case map[string]any:
					errField := errText["errors"]
					if errField != nil {
						if m, ok := errField.(map[string]any); ok {
							s := ""
							for k, v := range m {
								if s != "" {
									s += "\n"
								}
								s += fmt.Sprintf("(%s) %v", k, v)
							}
							return fmt.Errorf("%s", s)
						}
						return fmt.Errorf("%s", strings.TrimPrefix(fmt.Sprintf("%v", errField), "map"))
					}
				}
			}
			return fmt.Errorf("%s", string(bod))
		}
		return fmt.Errorf("HTTP error %v getting %q: %s",
			res.Status, requestUrl, bod)
	}

	d := json.NewDecoder(res.Body)
	// PUT/POST/DELETE request may not have a response body
	if d.More() {
		if err = d.Decode(&out); err != nil {
			return err
		}
	}

	return nil
}

func queryRestAPI(
	baseURL *url.URL,
	path string,
	authHandler AuthHandler,
	cred cbauth.Creds,
	out any,
	terse bool,
	userAgent string,
	ctx context.Context) error {

	var requestUrl string

	if q := strings.Index(path, "?"); q > 0 {
		requestUrl = baseURL.Scheme + "://" + baseURL.Host + path[:q] + "?" + path[q+1:]
	} else {
		requestUrl = baseURL.Scheme + "://" + baseURL.Host + path
	}

	var req *http.Request
	var err error
	if ctx != nil {
		req, err = http.NewRequestWithContext(ctx, "GET", requestUrl, nil)
	} else {
		req, err = http.NewRequest("GET", requestUrl, nil)
	}
	if err != nil {
		return err
	}
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}

	err = maybeAddAuth(req, authHandler)
	if err != nil {
		return err
	}

	res, err := doHTTPRequest(req)
	if err != nil {
		return err
	}

	defer res.Body.Close()
	if res.StatusCode != 200 {
		bod, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		if terse {
			var outBuf any

			err := json.Unmarshal(bod, &outBuf)
			if err == nil && outBuf != nil {
				errText, ok := outBuf.(string)
				if ok {
					return fmt.Errorf("%s", errText)
				}
			}
			return fmt.Errorf("%s", string(bod))
		}
		return fmt.Errorf("HTTP error %v getting %q: %s",
			res.Status, requestUrl, bod)
	}

	d := json.NewDecoder(res.Body)
	// GET request should have a response body
	if err = d.Decode(&out); err != nil {
		return fmt.Errorf("json decode err: %#v, for requestUrl: %s",
			err, requestUrl)
	}
	return nil
}

func (c *Client) parseURLResponse(path string, cred cbauth.Creds, out any, ctx context.Context) error {
	return queryRestAPI(c.BaseURL, path, c.ah, cred, out, false, c.userAgent, ctx)
}

func (c *Client) parsePostURLResponseTerse(path string, cred cbauth.Creds, params map[string]any, out any, ctx context.Context) error {
	return doPostAPI(c.BaseURL, path, params, c.ah, cred, out, true, c.userAgent, ctx)
}

func (c *Client) parsePatchURLResponseTerse(path string, cred cbauth.Creds, params map[string]any, out any, ctx context.Context) error {
	return doPatchAPI(c.BaseURL, path, params, c.ah, cred, out, true, c.userAgent, ctx)
}

func (c *Client) parseDeleteURLResponseTerse(path string, cred cbauth.Creds, params map[string]any, out any, ctx context.Context) error {
	return doDeleteAPI(c.BaseURL, path, params, c.ah, cred, out, true, c.userAgent, ctx)
}

func (c *Client) parsePutURLResponse(path string, cred cbauth.Creds, params map[string]any, out any, ctx context.Context) error {
	return doPutAPI(c.BaseURL, path, params, c.ah, cred, out, false, c.userAgent, ctx)
}

func (c *Client) parsePatchURLResponse(path string, cred cbauth.Creds, params map[string]any, out any, ctx context.Context) error {
	return doPatchAPI(c.BaseURL, path, params, c.ah, cred, out, false, c.userAgent, ctx)
}

func (c *Client) parsePutURLResponseTerse(path string, cred cbauth.Creds, params map[string]any, out any, ctx context.Context) error {
	return doPutAPI(c.BaseURL, path, params, c.ah, cred, out, true, c.userAgent, ctx)
}

// parsePostURLResponseJSON sends a POST request with JSON body
func (c *Client) parsePostURLResponseJSON(path string, cred cbauth.Creds, params map[string]any, out any, ctx context.Context) error {
	return c.doURLRequestJSON("POST", path, cred, params, out, ctx)
}

// parsePutURLResponseJSON sends a PUT request with JSON body
func (c *Client) parsePutURLResponseJSON(path string, cred cbauth.Creds, params map[string]any, out any, ctx context.Context) error {
	return c.doURLRequestJSON("PUT", path, cred, params, out, ctx)
}

// doURLRequestJSON sends a request with a JSON body and the given HTTP verb, returning an
// error for any non-2xx response instead of silently treating it as success.
func (c *Client) doURLRequestJSON(verb, path string, cred cbauth.Creds, params map[string]any, out any, ctx context.Context) error {
	var requestUrl string
	if q := bytes.IndexByte([]byte(path), '?'); q > 0 {
		requestUrl = c.BaseURL.Scheme + "://" + c.BaseURL.Host + path[:q] + "?" + path[q+1:]
	} else {
		requestUrl = c.BaseURL.Scheme + "://" + c.BaseURL.Host + path
	}

	body, err := json.Marshal(params)
	if err != nil {
		return err
	}

	var req *http.Request
	if ctx != nil {
		req, err = http.NewRequestWithContext(ctx, verb, requestUrl, bytes.NewReader(body))
	} else {
		req, err = http.NewRequest(verb, requestUrl, bytes.NewReader(body))
	}
	if err != nil {
		return err
	}

	req.Header.Add("Content-Type", "application/json")
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}

	cbauth.SetOnBehalfOfHeaders(req, cred)

	err = maybeAddAuth(req, c.ah)
	if err != nil {
		return err
	}

	res, err := doHTTPRequest(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if res.StatusCode < 200 || res.StatusCode >= 300 {
		bod, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		var outBuf any
		if json.Unmarshal(bod, &outBuf) == nil && outBuf != nil {
			if errText, ok := outBuf.(string); ok {
				return fmt.Errorf("%s", errText)
			}
		}
		return fmt.Errorf("HTTP error %v on %s %q: %s", res.Status, verb, requestUrl, bod)
	}

	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	return nil
}

type basicAuth struct {
	u, p string
}

func (b basicAuth) GetCredentials() (string, string, string) {
	return b.u, b.p, b.u
}

func BasicAuthFromURL(us string) (ah AuthHandler) {
	u, err := ParseURL(us)
	if err != nil {
		return
	}
	if user := u.User; user != nil {
		pw, _ := user.Password()
		ah = basicAuth{user.Username(), pw}
	}
	return
}

// ConnectWithAuth connects to a couchbase cluster with the given
// authentication handler.
// The first call also starts the background util.Time resync (util.StartTimeResync()), which
// keeps the KV deadlines computed from util.Now() current; later calls don't start another one.
func ConnectWithAuth(baseU string, ah AuthHandler, userAgent string) (c Client, err error) {

	// KV deadlines are computed from util.Now(): keep its wall clock time current
	util.StartTimeResync()

	c.BaseURL, err = ParseURL(baseU)
	if err != nil {
		return
	}
	c.ah = ah
	c.SetUserAgent(userAgent)

	return c, c.parseURLResponse("/pools", nil, &c.Info, nil)
}

// Call this method with a TLS certificate file name to make communication
// with the KV engine encrypted.
//
// This method should be called immediately after a Connect*() method.
func (c *Client) InitTLS(caFile, certFile, keyFile string, disableNonSSLPorts bool, passphrase []byte,
	useInternalClientCert bool, internalClientCertFile string, internalClientKeyFile string,
	internalClientPrivateKeyPassphrase []byte) error {
	// Set the values for certs
	SetCaFile(caFile)
	SetCertFile(certFile)
	SetKeyFile(keyFile)
	SetPrivateKeyPassphrase(passphrase)

	if len(caFile) > 0 {
		certFile = caFile
	}
	serverCert, err := os.ReadFile(certFile)
	if err != nil {
		c.failClosedTLS(disableNonSSLPorts)
		return err
	}
	CA_Pool := x509.NewCertPool()
	CA_Pool.AppendCertsFromPEM(serverCert)
	tlsConfig := &tls.Config{
		RootCAs: CA_Pool,
		VerifyPeerCertificate: func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error {
			// Verify the server certificate against the node-to-node CRL policy.
			// Use the node-to-node CRL policy as Query is making an outbound connection to another node in the cluster
			return cbauth.CRLsValidate(rawCerts, verifiedChains, cbauth.CRLScopeNodeToNode)
		},
	}

	// Include the internal client cert if n2n encryption is enabled
	// and client certificate authentication is set to Mandatory or Hybrid
	if useInternalClientCert {
		internalClientCert, err := ntls.LoadX509KeyPair(internalClientCertFile, internalClientKeyFile,
			internalClientPrivateKeyPassphrase)
		if err != nil {
			logging.Errorf("Internal client certificate refresh failed during initialization of Couchbase server client: %v", err)
			c.failClosedTLS(disableNonSSLPorts)
			return err
		}

		tlsConfig.Certificates = []tls.Certificate{internalClientCert}
	}

	c.tlsConfig = tlsConfig
	c.disableNonSSLPorts = disableNonSSLPorts
	return nil
}

// Encryption was asked for but the certificates could not be loaded. If there is no TLS
// configuration yet, do not stay in the clear: use one that trusts no CA, so that connections
// to the encrypted ports fail their handshake until a later InitTLS succeeds. An existing
// configuration is kept.
func (c *Client) failClosedTLS(disableNonSSLPorts bool) {
	if c.tlsConfig == nil {
		c.tlsConfig = &tls.Config{RootCAs: x509.NewCertPool()}
		c.disableNonSSLPorts = disableNonSSLPorts
	}
}

func (c *Client) ClearTLS() {
	c.tlsConfig = nil
	c.disableNonSSLPorts = false
	UnsetCertSettings()
}

// Connect to a couchbase cluster.  An authentication handler will be
// created from the userinfo in the URL if provided.
func Connect(baseU string, userAgent string) (Client, error) {
	return ConnectWithAuth(baseU, BasicAuthFromURL(baseU), userAgent)
}

// Sample data for scopes and collections as returned from the
// /pooles/default/$BUCKET_NAME/collections API.
// {"myScope2":{"myCollectionC":{}},"myScope1":{"myCollectionB":{},"myCollectionA":{}},"_default":{"_default":{}}}

// Structures for parsing collections manifest.
// The map key is the name of the scope.
// Example data:
// {"uid":"b","scopes":[
//
//	{"name":"_default","uid":"0","collections":[
//	   {"name":"_default","uid":"0"}]},
//	{"name":"myScope1","uid":"8","collections":[
//	   {"name":"myCollectionB","uid":"c"},
//	   {"name":"myCollectionA","uid":"b"}]},
//	{"name":"myScope2","uid":"9","collections":[
//	   {"name":"myCollectionC","uid":"d"}]}]}
type InputManifest struct {
	Uid    string
	Scopes []InputScope
}
type InputScope struct {
	Name        string
	Uid         string
	Collections []InputCollection
}
type InputCollection struct {
	Name   string
	Uid    string
	MaxTTL int64 `json:"maxTTL"`
}

// Structures for storing collections information.
type Manifest struct {
	Uid    uint64
	Scopes map[string]*Scope // map by name
}
type Scope struct {
	Name        string
	Uid         uint64
	Collections map[string]*Collection // map by name
}
type Collection struct {
	Name   string
	Uid    uint64
	MaxTTL int64
}

var _EMPTY_MANIFEST *Manifest = &Manifest{Uid: 0, Scopes: map[string]*Scope{}}

func parseCollectionsManifest(res *gomemcached.MCResponse) (*Manifest, error) {
	if !EnableCollections {
		return _EMPTY_MANIFEST, nil
	}

	var im InputManifest
	err := json.Unmarshal(res.Body, &im)
	if err != nil {
		return nil, err
	}

	uid, err := strconv.ParseUint(im.Uid, 16, 64)
	if err != nil {
		return nil, err
	}
	mani := &Manifest{Uid: uid, Scopes: make(map[string]*Scope, len(im.Scopes))}
	for _, iscope := range im.Scopes {
		scope_uid, err := strconv.ParseUint(iscope.Uid, 16, 64)
		if err != nil {
			return nil, err
		}
		scope := &Scope{Uid: scope_uid, Name: iscope.Name, Collections: make(map[string]*Collection, len(iscope.Collections))}
		mani.Scopes[iscope.Name] = scope
		for _, icoll := range iscope.Collections {
			coll_uid, err := strconv.ParseUint(icoll.Uid, 16, 64)
			if err != nil {
				return nil, err
			}
			coll := &Collection{Uid: coll_uid, Name: icoll.Name, MaxTTL: icoll.MaxTTL}
			scope.Collections[icoll.Name] = coll
		}
	}

	return mani, nil
}

// Collections manifest retrieval is best-effort: both callers in datastore/couchbase treat a
// failure as non-fatal (the bucket is loaded anyway and a later refresh picks the manifest up).
// Retry up to 3 times to load the manifest.
const _COLLECTIONS_MANIFEST_MAX_TRIES = 3

// This function assumes the bucket is locked.
func (b *Bucket) GetCollectionsManifest() (*Manifest, error) {
	// Collections not used?
	if !EnableCollections {
		return nil, fmt.Errorf("Collections not enabled.")
	}

	vb := uint32(b.VBHash("DUMMY")) // any key
	desc := &doDescriptor{version: b.Version, maxTries: _COLLECTIONS_MANIFEST_MAX_TRIES}
	var res *gomemcached.MCResponse
	var lastError error
	selectFailed := false
	for desc.attempts = 0; desc.attempts < desc.maxTries; desc.attempts++ {
		// The collections manifest is a bucket-level resource available from any KV node,
		// so we use getVbConnection with random=true to pick an arbitrary node while still
		// benefiting from its built-in retry and error-handling logic.
		conn, pool, err := b.getVbConnection(vb, desc, true)
		if err != nil {
			lastError = err
			if desc.retry {
				// "connection refused" means nothing is listening at all (e.g. the KV TLS
				// port isn't up yet during recovery), so don't ride out the
				// backoff budget. Other transient errors still get the normal retries.
				if strings.Contains(err.Error(), "connection refused") {
					break
				}
				continue
			}
			if desc.errorString != "" {
				return nil, fmt.Errorf("Unable to get connection to retrieve collections manifest for bucket %s: %v",
					b.Name, fmt.Errorf(desc.errorString, b.Name, err))
			}
			return nil, fmt.Errorf("Unable to get connection to retrieve collections manifest for bucket %s: %v",
				b.Name, err)
		}

		dl, _ := getDeadline(noDeadline, _NO_TIMEOUT, DefaultTimeout)
		conn.SetDeadline(dl)
		// We need to select the bucket before GetCollectionsManifest()
		// will work. This is sometimes done at startup (see defaultMkConn())
		// but not always, depending on the auth type.
		// Doing this is safe because we collect the the connections
		// by bucket, so the bucket being selected will never change.
		selectFailed = false
		_, lastError = conn.SelectBucket(b.Name)
		if lastError == nil {
			res, lastError = conn.GetCollectionsManifest()
		} else {
			lastError = selectBucketError(lastError, b.Name, pool.Node())
			selectFailed = true
		}
		b.processOpError(vb, lastError, pool.Node(), desc, pool)
		if desc.discard {
			pool.Discard(conn)
		} else {
			conn.SetReplica(false)
			pool.Return(conn)
		}
		if lastError == nil {
			mani, err := parseCollectionsManifest(res)
			if err != nil {
				return nil, fmt.Errorf("Unable to parse collections manifest: %v. No collections access to bucket %s.",
					err, b.Name)
			}
			return mani, nil
		} else if !desc.retry {
			if selectFailed {
				return nil, fmt.Errorf("Unable to select bucket %s: %v. No collections access to bucket %s.",
					b.Name, lastError, b.Name)
			}

			break
		}
	}
	if lastError != nil {
		if selectFailed {
			return nil, fmt.Errorf("Unable to select bucket %s: %v. No collections access to bucket %s.",
				b.Name, lastError, b.Name)
		}
		if desc.errorString != "" {
			return nil, fmt.Errorf("Unable to retrieve collections manifest: %v. No collections access to bucket %s.",
				fmt.Errorf(desc.errorString, b.Name, lastError), b.Name)
		}
		return nil, fmt.Errorf("Unable to retrieve collections manifest: %v after %d attempts. No collections access to bucket %s.", lastError, desc.attempts, b.Name)
	}
	// The final return here is only reachable when lastError == nil after the loop exits. That can only happen if desc.maxTries is 0 — the loop condition
	// desc.attempts < desc.maxTries is immediately false, the body never executes, and lastError stays at its zero value (nil). This is just a defensive
	// guard for the maxTries == 0 edge case and also satisfies Go's requirement that all code paths return a value.
	return nil, fmt.Errorf("Unable to retrieve collections manifest after %d attempts. No collections access to bucket %s.", desc.attempts, b.Name)
}

func (b *Bucket) RefreshFully() error {
	return b.refresh(false)
}

func (b *Bucket) Refresh() error {
	return b.refresh(true)
}

const _REFRESH_RETRIES = 5
const _REFRESH_RETRY_INTERVAL = 100 * time.Millisecond

func (b *Bucket) refresh(preserveConnections bool) error {
	b.RLock()
	pool := b.pool
	uri := b.URI
	client := pool.client
	refreshes := b.refreshes
	b.RUnlock()

	cfg, err := getKVPoolConfig(client)
	if err != nil {
		return err
	}

	var tmpb *Bucket
	retryInterval := time.Duration(0)
	for i := _REFRESH_RETRIES; i > 0; i-- {
		retry := false
		tmpb = &Bucket{}
		err = pool.client.parseURLResponse(uri, nil, tmpb, nil)
		if err == nil && len(tmpb.VBSMJson.VBucketMap) == 0 {
			err = &BucketNotReadyError{uri: uri, reason: "empty vBucketMap"}
			retry = true
		} else if err == nil && len(tmpb.VBSMJson.ServerList) == 0 {
			err = &BucketNotReadyError{uri: uri, reason: "empty serverList"}
			retry = true
		}
		if err == nil || !retry {
			break
		}
		logging.Infof("Failed to refresh bucket %v (%s): %v (remaining retries: %v)", b.Name, b.getAbbreviatedUUID(), err, i-1)
		if i > 1 {
			// no need to sleep after the last attempt
			retryInterval += _REFRESH_RETRY_INTERVAL
			time.Sleep(retryInterval)
		}
	}
	if err != nil {
		if strings.Contains(err.Error(), "HTTP error 404") || strings.Contains(err.Error(), "Object Not Found") {
			logging.Infof("Failed to refresh bucket %v (%s): %v", b.Name, b.getAbbreviatedUUID(), err)
		} else if _, ok := err.(*BucketNotReadyError); ok {
			// expected while a newly created bucket's vBucket map is not yet published, e.g. while
			// CreateSystemBucketIfNotExists() waits for a system bucket it just created (MB-75083); not SEVERE
			logging.Warnf("Failed to refresh bucket %v (%s): %v", b.Name, b.getAbbreviatedUUID(), err)
		} else {
			logging.Severef("Failed to refresh bucket %v (%s): %v", b.Name, b.getAbbreviatedUUID(), err)
		}
		return err
	}

	pools := b.getConnPools(false /* bucket not already locked */)

	// We need this lock to ensure that bucket refreshes happening because
	// of NMVb errors received during bulkGet do not end up over-writing
	// pool.inUse.
	b.Lock()
	if refreshes < b.refreshes && preserveConnections && cfg.tlsConfig == client.tlsConfig {
		// MB-66085 Another routine has already refreshed the bucket.
		// Don't optimize away the refresh if TLS has changed or if PreserveConnections is false.
		b.Unlock()
		return nil
	}

	for _, pool := range pools {
		if pool != nil {
			pool.inUse = false
		}
	}

	renew := b.healthChanged(tmpb.NodesJSON)
	newcps := make([]*connectionPool, len(tmpb.VBSMJson.ServerList))
	fresh := make([]bool, len(newcps)) // pools in newcps not taken from b.connPools
	for i := range newcps {
		hostport := tmpb.VBSMJson.ServerList[i]
		if preserveConnections {
			pool := b.connPoolForServer(hostport, true /* bucket already locked */)
			if pool != nil && pool.inUse == false && cfg.matchesPool(hostport, pool) && !renew[hostport] {
				// the node still has a pool built the way mkConnPool would build it now: reuse it
				newcps[i] = pool
				pool.inUse = true
				continue
			}

			// if we find a temporary pool, save it
			if len(b.tempServers) > i && b.tempServers[i] == hostport {
				tempPool := b.tempConnPools[i]
				b.tempServers[i] = ""
				b.tempConnPools[i] = nil

				// a failed attempt leaves the node name with no pool; a pool built with an older connection security
				// config is closed and replaced
				if tempPool != nil && cfg.matchesPool(hostport, tempPool) {
					newcps[i] = tempPool
					tempPool.inUse = true
					fresh[i] = true
					continue
				} else if tempPool != nil {
					tempPool.Close()
				}
			}
		}

		newcps[i], err = b.mkConnPool(hostport, cfg)
		if err != nil {
			releaseNewConnPools(newcps[:i], fresh)
			b.Unlock()
			return err
		}
		fresh[i] = true
	}

	// ditch any remaining temporary pool
	for i, c := range b.tempConnPools {
		b.tempServers[i] = ""
		b.tempConnPools[i] = nil
		if c != nil {
			c.Close()
		}
	}
	b.tempServers = nil
	b.tempConnPools = nil

	b.replaceConnPools2(newcps, true /* bucket already locked */)
	tmpb.ah = b.ah
	if b.vBucketServerMap != nil && b.changedVBServerMap(&tmpb.VBSMJson) {
		b.Version++
	}
	b.vBucketServerMap = unsafe.Pointer(&tmpb.VBSMJson)
	b.nodeList = unsafe.Pointer(&tmpb.NodesJSON)
	b.refreshes++
	b.Capabilities = tmpb.Capabilities // MB-63078 Ensure capabilities are up-to-date too as we can refresh based on them

	if _, f, l, ok := runtime.Caller(2); ok {
		logging.Infof("Refreshed bucket %s (%s) (%s|%d)", b.Name, b.getAbbreviatedUUID(), path.Base(f), l)
	} else {
		logging.Infof("Refreshed bucket %s (%s)", b.Name, b.getAbbreviatedUUID())
	}

	b.Unlock()
	return nil
}

// kvPoolConfig holds what is needed to create connection pools to KV
type kvPoolConfig struct {
	tlsConfig          *tls.Config  // the tls configuration to be used to create connections in the connection pool
	disableNonSSLPorts bool         // whether non-SSL ports are disabled according to the cluster connection security config
	poolServices       PoolServices // node services, used to map KV ports to SSL ports (only fetched if tlsConfig is set)
}

// getKVPoolConfig snapshots the client's connection security config and, if TLS is enabled, fetches the node
// services. As it may issue a REST call to ns_server, it must not be called with a bucket locked.
func getKVPoolConfig(client *Client) (*kvPoolConfig, error) {
	cfg := &kvPoolConfig{tlsConfig: client.tlsConfig, disableNonSSLPorts: client.disableNonSSLPorts}
	if cfg.tlsConfig != nil {
		var err error
		cfg.poolServices, err = client.GetPoolServices("default")
		if err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

// matchesPool reports whether pool is what mkConnPool would build for node with this config: built under the same
// security config (tls config), with the same (mapped) host and encryption
func (cfg *kvPoolConfig) matchesPool(node string, pool *connectionPool) bool {
	if pool.tlsConfig != cfg.tlsConfig {
		return false
	}
	host, encrypted := node, false
	if cfg.tlsConfig != nil {
		var err error
		host, encrypted, err = MapKVtoSSLExt(node, &cfg.poolServices, cfg.disableNonSSLPorts)
		if err != nil {
			// the node services this config has don't list the node yet (it's being added): mkConnPool would fail
			// too, so keep the pool, which was built under this security config (one built before TLS was turned on
			// has no tls config, and failed the check above)
			return true
		}
	}
	return pool.host == host && pool.encrypted == encrypted
}

// Initializes connection pools for connections to KV
// cfg: the connection security config, see getKVPoolConfig()
func (b *Bucket) mkConnPool(node string, cfg *kvPoolConfig) (*connectionPool, error) {
	var encrypted bool
	var pool *connectionPool
	var err error

	server := node
	if cfg.tlsConfig != nil {
		node, encrypted, err = MapKVtoSSLExt(node, &cfg.poolServices, cfg.disableNonSSLPorts)
		if err != nil {
			return nil, err
		}
	}

	if b.ah != nil {
		pool = newConnectionPool(node,
			b.ah, AsynchronousCloser, PoolSize, PoolOverflow, cfg.tlsConfig, b.Name, encrypted)

	} else {
		pool = newConnectionPool(node,
			b.authHandler(true /* bucket already locked */),
			AsynchronousCloser, PoolSize, PoolOverflow, cfg.tlsConfig, b.Name, encrypted)
	}
	pool.server = server
	return pool, nil
}

func (p *Pool) refresh() (err error) {
	buckets := make([]Bucket, 0, len(p.BucketMap))
	err = p.client.parseURLResponse(p.BucketURL["uri"], nil, &buckets, nil)
	if err != nil {
		return err
	}

	p.Lock()
	defer p.Unlock()
	p.BucketMap = make(map[string]*Bucket)
	for i, _ := range buckets {
		b := new(Bucket)
		*b = buckets[i]
		b.pool = p
		b.nodeList = unsafe.Pointer(&b.NodesJSON)

		// MB-33185 this is merely defensive, just in case
		// refresh() gets called on a perfectly good node pool
		ob, ok := p.BucketMap[b.Name]
		if ok && ob.connPools != nil {
			ob.Close()
		}
		b.replaceConnPools(make([]*connectionPool, len(b.VBSMJson.ServerList)))
		b.Version = 0
		p.BucketMap[b.Name] = b
		runtime.SetFinalizer(b, bucketFinalizer)
	}
	buckets = nil
	return nil
}

// GetPool gets a pool from within the couchbase cluster (usually "default").
func (c *Client) GetPool(name string) (p Pool, err error) {
	var poolURI string

	for _, p := range c.Info.Pools {
		if p.Name == name {
			poolURI = p.URI
			break
		}
	}
	if poolURI == "" {
		return p, errors.New("No pool named " + name)
	}

	err = c.parseURLResponse(poolURI, nil, &p, nil)
	if err != nil {
		return p, err
	}

	p.client = c

	err = p.refresh()
	return
}

// GetPoolServices returns all the bucket-independent services in a pool.
// (See "Exposing services outside of bucket context" in http://goo.gl/uuXRkV)
func (c *Client) GetPoolServices(name string) (ps PoolServices, err error) {
	var poolName string
	for _, p := range c.Info.Pools {
		if p.Name == name {
			poolName = p.Name
		}
	}
	if poolName == "" {
		return ps, errors.New("No pool named " + name)
	}

	poolURI := "/pools/" + poolName + "/nodeServices"
	err = c.parseURLResponse(poolURI, nil, &ps, nil)

	return
}

// Close marks this bucket as no longer needed, closing connections it
// may have open.
func (b *Bucket) Close() {
	b.Lock()
	if b.connPools != nil {
		for _, c := range b.getConnPools(true /* already locked */) {
			if c != nil {
				c.Close()
			}
		}
		b.connPools = nil
	}
	// temporary pools too: their connCloser goroutine keeps them (and their connections) alive until closed
	// (getTempConnPool checks closed under the lock, so none is added after this)
	for _, c := range b.tempConnPools {
		if c != nil {
			c.Close()
		}
	}
	b.tempServers, b.tempConnPools = nil, nil
	if b.updater != nil {
		b.updater.Close()
		b.updater = nil
	}
	b.closed = true
	b.Unlock()
}

func (b *Bucket) StopUpdater() {
	b.Lock()
	if b.updater != nil {
		b.updater.Close()
		b.updater = nil
	}
	b.Unlock()
}

func (b *Bucket) MarshalJSON() ([]byte, error) {
	m := make(map[string]any)
	m["readCount"] = b.readCount
	m["writeCount"] = b.writeCount
	m["retryCount"] = b.retryCount
	m["kvThrottleCount"] = b.kvThrottleCount
	m["kvThrottleDuration"] = b.kvThrottleDuration
	m["refreshes"] = b.refreshes
	m["AuthType"] = b.AuthType
	m["Capabilities"] = b.Capabilities
	m["CapabilitiesVersion"] = b.CapabilitiesVersion
	m["CollectionsManifestUid"] = b.CollectionsManifestUid
	m["ExternalCollectionsManifestUid"] = b.ExternalCollectionsManifestUid
	m["Type"] = b.Type
	m["Name"] = b.Name
	m["NodeLocator"] = b.NodeLocator
	m["Quota"] = b.Quota
	m["Replicas"] = b.Replicas
	m["URI"] = b.URI
	m["StreamingURI"] = b.StreamingURI
	m["LocalRandomKeyURI"] = b.LocalRandomKeyURI
	m["UUID"] = b.UUID
	m["ConflictResolutionType"] = b.ConflictResolutionType
	m["DDocs"] = b.DDocs
	m["BasicStats"] = b.BasicStats
	m["Controllers"] = b.Controllers
	m["VBSMJson"] = b.VBServerMap() // the live map, which carries the down marks
	m["NodesJSON"] = b.NodesJSON
	m["Version"] = b.Version
	m["tempServers"] = b.tempServers
	m["commonSufix"] = b.commonSufix
	m["closed"] = b.closed
	m["deleted"] = b.deleted
	return json.Marshal(m)
}

func (b *Bucket) GetIOStats(reset bool, all bool, prometheus bool, serverless bool, times bool) map[string]any {
	var readCount uint64
	var writeCount uint64
	var retryCount uint64
	var kvThrottleCount uint64
	var kvThrottleDuration uint64
	var vbcTime uint64
	var doTime uint64
	var opTime uint64
	var bulkTime uint64
	var rv map[string]any

	if reset {
		readCount = atomic.SwapUint64(&b.readCount, uint64(0))
		writeCount = atomic.SwapUint64(&b.writeCount, uint64(0))
		retryCount = atomic.SwapUint64(&b.retryCount, uint64(0))
		kvThrottleCount = atomic.SwapUint64(&b.kvThrottleCount, uint64(0))
		kvThrottleDuration = atomic.SwapUint64(&b.kvThrottleDuration, uint64(0))
		vbcTime = atomic.SwapUint64(&b.vbcTime, uint64(0))
		doTime = atomic.SwapUint64(&b.doTime, uint64(0))
		opTime = atomic.SwapUint64(&b.opTime, uint64(0))
		bulkTime = atomic.SwapUint64(&b.bulkTime, uint64(0))
	} else {
		readCount = atomic.LoadUint64(&b.readCount)
		writeCount = atomic.LoadUint64(&b.writeCount)
		retryCount = atomic.LoadUint64(&b.retryCount)
		kvThrottleCount = atomic.LoadUint64(&b.kvThrottleCount)
		kvThrottleDuration = atomic.LoadUint64(&b.kvThrottleDuration)
		if times {
			vbcTime = atomic.LoadUint64(&b.vbcTime)
			doTime = atomic.LoadUint64(&b.doTime)
			opTime = atomic.LoadUint64(&b.opTime)
			bulkTime = atomic.LoadUint64(&b.bulkTime)
		}
	}
	if readCount != 0 || all {
		if rv == nil {
			rv = make(map[string]any)
		}
		rv["reads"] = readCount
	}
	if writeCount != 0 || all {
		if rv == nil {
			rv = make(map[string]any)
		}
		rv["writes"] = writeCount
	}
	if retryCount != 0 || all {
		if rv == nil {
			rv = make(map[string]any)
		}
		rv["retries"] = retryCount
	}
	if serverless {
		if kvThrottleCount != 0 || all {
			if rv == nil {
				rv = make(map[string]any)
			}
			if prometheus {
				rv["kv_throttle_count"] = kvThrottleCount
			} else {
				rv["kvThrottles"] = kvThrottleCount
			}
		}
		if kvThrottleDuration != 0 || all {
			if rv == nil {
				rv = make(map[string]any)
			}
			if prometheus {
				rv["kv_throttle_seconds_total"] = float64(kvThrottleDuration / uint64(time.Second))
			} else {
				rv["kvThrottleTime"] = time.Duration(kvThrottleDuration).String()
			}
		}
	}
	if times {
		if rv == nil {
			rv = make(map[string]any)
		}
		t := make(map[string]any)
		t["cn"] = vbcTime
		t["do"] = doTime
		t["op"] = opTime
		t["bg"] = bulkTime
		rv["times"] = t
	}
	return rv
}

func bucketFinalizer(b *Bucket) {
	if b.connPools != nil || len(b.tempConnPools) > 0 {
		if !b.closed {
			logging.Warnf("Finalizing a bucket with active connections.")
		}

		// MB-33185 do not leak connection pools
		b.Close()
	}
}

// GetBucket gets a bucket from within this pool.
func (p *Pool) GetBucket(name string) (*Bucket, error) {
	p.RLock()
	rv, ok := p.BucketMap[name]
	p.RUnlock()
	if !ok {
		return nil, &BucketNotFoundError{bucket: name}
	}
	if rv.deleted {
		// "HTTP error 404" is so upper levels group this with other equivalent errors
		return nil, fmt.Errorf("HTTP error 404 - bucket being deleted")
	}
	err := rv.Refresh()
	if err != nil {
		return nil, err
	}
	return rv, nil
}

func (p *Pool) BucketExists(name string) bool {
	if p.client == nil {
		return false
	}
	buckets := []Bucket{}
	err := p.client.parseURLResponse(p.BucketURL["uri"], nil, &buckets, nil)
	if err != nil {
		return false
	}
	for _, b := range buckets {
		if b.Name == name {
			buckets = nil
			return true
		}
	}
	buckets = nil
	return false
}

// Release bucket connections when the pool is no longer in use
// force=false: a bucket is closed and its connection pools are torn down immediately only if the bucket is already
// unused; otherwise, the bucket close and connection pool teardown is deferred until the bucket itself is no longer referenced.
// force=true: closes the buckets and all the buckets' connection pools immediately. Pass force=true when the caller
// already knows none of the buckets are in use.
//
// MB-74977: each bucket has a finalizer and points back to itself through bucket.pool -> Pool.BucketMap -> bucket.
// The GC never finalizes or frees an object with a finalizer that can reach itself, so unless this cycle is broken,
// the bucket objects are leaked for the life of the process. The cycle is broken by removing a bucket's entry from
// the pool's BucketMap. Unless all of a pool's buckets have been removed from its BucketMap by other means, the pool
// must be closed once it is no longer needed, even if its buckets were never used. Close() removes every bucket's
// entry, allowing the GC to reclaim them.
func (p *Pool) Close(force bool) {

	p.Lock()

	// MB-36186 make the bucket map inaccessible
	bucketMap := p.BucketMap
	p.BucketMap = nil
	p.closed = true
	if p.updater != nil {
		p.updater.Close()
	}

	p.Unlock()

	// fine to loop through the buckets unlocked
	// locking happens at the bucket level
	for b, _ := range bucketMap {

		// MB-36186 make the bucket unreachable and avoid concurrent read/write map panics
		bucket := bucketMap[b]
		bucketMap[b] = nil

		bucket.Lock()

		// MB-33208 defer closing connection pools until the bucket is no longer used
		// MB-36186 if the bucket is unused make it unreachable straight away
		needClose := force || (bucket.connPools == nil && !bucket.closed)
		if needClose {
			// Un-set the previously set finalizer. If an object has no finalizer associated with it when it becomes unreachable
			// the GC can reclaim the object in a single GC cycle instead of 2 GC cycles ( which is the case when an object has
			// a finalizer associated with it )
			runtime.SetFinalizer(bucket, nil)
		}
		bucket.closed = true
		bucket.Unlock()
		if needClose {
			bucket.Close()
		} else {
			bucket.StopUpdater()
		}
	}
}

// isBucketTransientError returns true for errors that are expected to go away when waiting
// for a bucket, e.g. one that is being created: bucket not found (not created yet), or found
// but not ready yet, i.e. ns_server has not published the vBucket map yet, which can take
// longer than refresh()'s own retries (MB-75083). Used by CreateSystemBucketIfNotExists().
func isBucketTransientError(err error) bool {
	switch err.(type) {
	case *BucketNotFoundError, *BucketNotReadyError:
		return true
	}
	return strings.Contains(err.Error(), HTTP_404)
}

// CreateSystemBucketIfNotExists checks if a system bucket by this name exists in the pool 'p' passed to the function.
// If it does not, it creates it in the cluster, and waits for it to be ready. It does not add the bucket to the passed pool.
// Callers are expected to refresh the pool to obtain the latest bucket information, and to retrieve the system bucket from the
// refreshed pool.
//
// MB-74977: 'p' is only read by the function, never refreshed. A pool returned by GetPool() is a copy of the Pool that
// GetPool() builds: its buckets point back to that original Pool, which shares its BucketMap. Refreshing such a pool
// gives it a new BucketMap, and leaves the old one held only by the original Pool, in the cycle
// bucket.pool -> original Pool -> old BucketMap -> bucket. Each bucket has a finalizer, and the GC never finalizes or
// frees an object with a finalizer that is part of a cycle: the buckets can only be freed once Pool.Close() removes
// them from the BucketMap. Closing the refreshed pool clears only its new BucketMap, so the old buckets and their
// connection pools would leak for the life of the process. Instead, each check for whether the new bucket is ready
// gets a temporary pool, looks the bucket up in it, and closes it straight away.
func CreateSystemBucketIfNotExists(c *Client, p *Pool, name string) error {
	_, err := p.GetBucket(name)
	if err != nil {
		// bucket not found, or found but not ready yet (e.g. just created by another query node)
		if !isBucketTransientError(err) {
			return err
		}

		// create the bucket if not found
		args := map[string]any{
			"bucketType":     "couchbase",
			"name":           name,
			"ramQuotaMB":     100,
			"storageBackend": "magma",
			"numVBuckets":    128,
		}
		var ret any
		// allow "bucket already exists" error in case duplicate create
		// (e.g. two query nodes starting at same time)
		err = c.parsePostURLResponseTerse("/pools/default/buckets", nil, args, &ret, nil)
		if err != nil && !AlreadyExistsError(err) {
			return err
		}

		// bucket created asynchronously, try to get the bucket
		// keep waiting while the bucket is not found or not ready yet (no vBucket map published,
		// MB-75083): worst case is ~25.5s of sleeps here (100ms doubling, 8 attempts) plus ~1s of
		// Bucket.refresh() retries per attempt (plus HTTP round trips), i.e. ~33.5s in total, which is the
		// intended limit for a slow (magma) bucket creation
		maxRetry := 8
		interval := 100 * time.Millisecond
		for range maxRetry {
			time.Sleep(interval)
			interval *= 2

			// MB-74977: Use a temporary pool to check if the system bucket is ready. Do not refresh pool 'p'.
			// Refreshing 'p' directly can cause a memory leak (see comment above function definition)
			var tmp Pool
			tmp, err = c.GetPool("default")
			if err != nil {
				return err
			}

			var ready bool
			ready, err = isBucketReady(&tmp, name)

			// MB-74977: close the temporary pool to break its bucket <-> pool cycle so its buckets can be freed by the GC
			tmp.Close(true)

			if ready || (err != nil && !isBucketTransientError(err)) {
				break
			}
		}
	}

	return err
}

// isBucketReady reports whether the named bucket is in pool 'p' and ready to use, i.e. ns_server has published its
// vBucket map and its connection pools are set up. The caller owns p and must close it.
func isBucketReady(p *Pool, name string) (bool, error) {
	bucket, err := p.GetBucket(name)
	if err != nil {
		return false, err
	}
	bucket.RLock()
	ready := !bucket.closed && len(bucket.getConnPools(true /* already locked */)) > 0
	bucket.RUnlock()
	return ready, nil
}

func DropSystemBucket(c *Client, name string) error {
	err := c.parseDeleteURLResponseTerse("/pools/default/buckets/"+name, nil, nil, nil, nil)
	return err
}

func AlreadyExistsError(err error) bool {
	// Bucket error:     Bucket with given name already exists
	// Scope error:      Scope with this name already exists
	// Collection error: Collection with this name already exists
	return strings.Contains(err.Error(), " name already exists")
}

const _BACK_OFF_INTERVAL = 500 * time.Millisecond

func InvokeEndpointWithRetry(url string, u string, p string, cmd string, ctype string, data string, retries int) ([]byte, error) {

	dataReader := strings.NewReader(data)
	req, err := http.NewRequest(cmd, url, dataReader)
	if err != nil {
		return nil, err
	}
	if ctype != "" {
		req.Header.Add("Content-Type", ctype)
	}
	req.SetBasicAuth(u, p)
	req.Header.Set("User-Agent", USER_AGENT)

	client := &http.Client{}

	extra := ""
	backoffSleep := _BACK_OFF_INTERVAL
	exponential := true
	for i := 0; ; i++ {
		dataReader.Seek(0, io.SeekStart)
		resp, err := client.Do(req)
		if err == nil && resp != nil {
			if resp.StatusCode == 200 {
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil {
					return nil, err
				}
				return body, nil
			}
			delay := resp.Header.Get("Retry-After")
			if delay != "" {
				secs, err := strconv.Atoi(delay)
				if err != nil {
					ts, err := time.Parse(time.RFC1123, delay)
					if err == nil {
						secs = int(ts.Sub(time.Now()).Seconds())
					}
				}
				if secs > 0 {
					backoffSleep = time.Duration(secs) * time.Second
					exponential = false
				}
			}
		}
		if resp != nil && resp.Body != nil {
			if resp.StatusCode != 200 {
				body, err := io.ReadAll(resp.Body)
				if err == nil {
					extra = string(body)
				}
			}
			resp.Body.Close()
		}
		if i < retries {
			time.Sleep(backoffSleep)
			if exponential {
				backoffSleep *= 2
			} else {
				backoffSleep = _BACK_OFF_INTERVAL
				exponential = true
			}
		} else {
			if err == nil {
				if resp == nil {
					return nil, fmt.Errorf("Unknown error")
				} else {
					if len(extra) > 0 {
						return nil, fmt.Errorf("%s [%s]", resp.Status, extra)
					} else {
						return nil, fmt.Errorf("%s", resp.Status)
					}
				}
			}
			return nil, err
		}
	}
}

// obtain and return minimal information on nodes in the pool
type PoolNode struct {
	NodeUUID string `json:"nodeUUID"`
	Hostname string `json:"hostname"`
	Status   string `json:"status"`
}

type PoolNodes struct {
	Nodes []PoolNode `json:"nodes"`
}

func (c *Client) GetPoolNodes(name string) ([]PoolNode, error) {
	var poolURI string
	var err error

	for _, p := range c.Info.Pools {
		if p.Name == name {
			poolURI = p.URI
			break
		}
	}
	if poolURI == "" {
		return nil, errors.New("No pool named " + name)
	}

	p := &PoolNodes{}
	err = c.parseURLResponse(poolURI, nil, p, nil)
	if err != nil {
		return nil, err
	}
	return p.Nodes, err
}
