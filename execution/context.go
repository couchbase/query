//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/couchbase/cbauth"
	ntls "github.com/couchbase/goutils/tls"
	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/distributed"
	"github.com/couchbase/query/encryption"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/logging/event"
	"github.com/couchbase/query/memory"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/planner"
	"github.com/couchbase/query/prepareds"
	"github.com/couchbase/query/sequences"
	"github.com/couchbase/query/settings"
	"github.com/couchbase/query/system"
	"github.com/couchbase/query/tenant"
	"github.com/couchbase/query/timestamp"
	"github.com/couchbase/query/transactions"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

type Phases int

const (
	// Execution layer
	AUTHORIZE = Phases(iota)
	FETCH
	INDEX_SCAN
	PRIMARY_SCAN
	JOIN
	INDEX_JOIN
	NL_JOIN
	HASH_JOIN
	NEST
	INDEX_NEST
	NL_NEST
	HASH_NEST
	COUNT
	INDEX_COUNT
	FILTER
	SORT
	PROJECT
	STREAM
	INSERT
	DELETE
	UPDATE
	UPSERT
	MERGE
	INFER
	FTS_SEARCH
	UPDATE_STAT
	INDEX_SCAN_GSI
	PRIMARY_SCAN_GSI
	INDEX_SCAN_FTS
	PRIMARY_SCAN_FTS
	INDEX_SCAN_SEQ
	PRIMARY_SCAN_SEQ
	INDEX_SCAN_CVI
	INDEX_SCAN_HVI
	FTS_SEARCH_SVI
	EXTERNAL_SCAN

	// Expression layer
	ADVISOR

	//  Natural Language request
	NLPARSE
	GETJWT
	INFERSCHEMA
	CHATCOMPLETIONSREQ
	NLWAIT
	NLRETRY

	// Server layer
	INSTANTIATE
	PARSE
	PLAN
	PLAN_KEYSPACE_METADATA
	PLAN_INDEX_METADATA
	REPREPARE
	RUN
	SETUP
	QUEUED
	PIPELINE_PAUSED
	VECTOR_DISTANCE
	APPROX_VECTOR_DISTANCE
	PHASES // Sizer
)

func (phase Phases) String() string {
	return _PHASE_NAMES[phase]
}

var _PHASE_NAMES = []string{
	AUTHORIZE:        "authorize",
	FETCH:            "fetch",
	INDEX_SCAN:       "indexScan",
	PRIMARY_SCAN:     "primaryScan",
	JOIN:             "join",
	INDEX_JOIN:       "indexJoin",
	NL_JOIN:          "nestedLoopJoin",
	HASH_JOIN:        "hashJoin",
	NEST:             "nest",
	INDEX_NEST:       "indexNest",
	NL_NEST:          "nestedLoopNest",
	HASH_NEST:        "hashNest",
	COUNT:            "count",
	INDEX_COUNT:      "indexCount",
	SORT:             "sort",
	FILTER:           "filter",
	PROJECT:          "project",
	STREAM:           "stream",
	INSERT:           "insert",
	DELETE:           "delete",
	UPDATE:           "update",
	UPSERT:           "upsert",
	MERGE:            "merge",
	INFER:            "inferKeySpace",
	FTS_SEARCH:       "ftsSearch",
	UPDATE_STAT:      "updateStatistics",
	INDEX_SCAN_GSI:   "indexScan.GSI",
	PRIMARY_SCAN_GSI: "primaryScan.GSI",
	INDEX_SCAN_FTS:   "indexScan.FTS",
	PRIMARY_SCAN_FTS: "primaryScan.FTS",
	INDEX_SCAN_SEQ:   "indexScan.Seq",
	PRIMARY_SCAN_SEQ: "primaryScan.Seq",
	INDEX_SCAN_CVI:   "indexScan.CVI",
	INDEX_SCAN_HVI:   "indexScan.HVI",
	FTS_SEARCH_SVI:   "ftsSearch.SVI",
	EXTERNAL_SCAN:    "externalScan",

	ADVISOR: "advisor",

	NLPARSE:            "nlparse",
	GETJWT:             "getjwt",
	INFERSCHEMA:        "inferschema",
	CHATCOMPLETIONSREQ: "chatcompletionsrequest",
	NLWAIT:             "nlwait",
	NLRETRY:            "nlretry",

	INSTANTIATE:            "instantiate",
	PARSE:                  "parse",
	PLAN:                   "plan",
	PLAN_KEYSPACE_METADATA: "plan.keyspace.metadata",
	PLAN_INDEX_METADATA:    "plan.index.metadata",
	REPREPARE:              "reprepare",
	RUN:                    "run",
	SETUP:                  "setup",
	QUEUED:                 "queued",
	PIPELINE_PAUSED:        "pausedPipeline",
	VECTOR_DISTANCE:        "vector_distance",
	APPROX_VECTOR_DISTANCE: "approx_vector_distance",
	PHASES:                 "unknown",
}

func PhaseByName(name string) Phases {
	for i := range _PHASE_NAMES {
		if _PHASE_NAMES[i] == name {
			return Phases(i)
		}
	}
	return Phases(PHASES)
}

const _PHASE_UPDATE_COUNT uint64 = 100

type Output interface {
	SetUp()                                // Any action necessary before processing results
	Result(item value.AnnotatedValue) bool // Process individual items
	CloseResults()                         // Signal that results are through
	Abort(err errors.Error)
	Fatal(err errors.Error)
	Error(err errors.Error)
	Warning(wrn errors.Error)
	Errors() []errors.Error
	AddMutationCount(uint64)
	MutationCount() uint64
	SortCount() uint64
	SetSortCount(i uint64)
	AddPhaseOperator(p Phases)
	AddPhaseCount(p Phases, c uint64)
	FmtPhaseCounts() map[string]interface{}
	FmtPhaseOperators() map[string]interface{}
	AddPhaseTime(phase Phases, duration time.Duration)
	FmtPhaseTimes(util.DurationStyle) map[string]interface{}
	RawPhaseTimes() map[string]interface{}
	FmtOptimizerEstimates(op Operator) map[string]interface{}
	AddCpuTime(duration time.Duration)
	AddIoTime(duration time.Duration)
	AddWaitTime(duration time.Duration)
	AddTenantUnits(s tenant.Service, cu tenant.Unit)
	TrackMemory(size uint64)
	SetTransactionStartTime(t time.Time)
	Loga(logging.Level, func() string)
	LogLevel() logging.Level
	GetErrorLimit() int
	GetErrorCount() int
	SetErrors(errs errors.Errors) // add a list of errors
}

// context flags
const (
	CONTEXT_IS_ADVISOR = 1 << iota // Advisor() function
	CONTEXT_PRESERVE_PROJECTION_ORDER
	CONTEXT_IS_ADVISE // Advise statement
	CONTEXT_IS_AUS    // AUS execution context
)

// Per operator context

type opContext struct {
	base *base // base is named to make sure that it doesn't inherit anything from the base type
	*Context
}

// changeCallerState: whether to change the state of the calling operator to prevent accrual of execution timings
// in the calling operator and in the operators executing the subquery/ UDF
// Set to true in most cases
func (this *opContext) Park(stop func(bool), changeCallerState bool) {
	this.base.setExternalStop(stop)

	if changeCallerState {
		this.base.switchPhase(_KERNTIME)
	}
}

func (this *opContext) Resume(changeCallerState bool) {
	this.base.setExternalStop(nil)

	if changeCallerState {
		this.base.switchPhase(_EXECTIME)
	}
}

// Add a handle created under this operator
func (this *opContext) AddUdfHandle(handle *executionHandle) {
	this.base.addHandle(handle)
}

func (this *opContext) DeleteUdfHandle(handle *executionHandle) {
	this.base.deleteHandle(handle)
}

// Returns whether new handles can be created under this operator
func (this *opContext) HandlesInActive() bool {
	return this.base.getHandlesInActive()
}

func (this *opContext) IsActive() bool {
	return this.base.opState == _RUNNING
}

func (this *opContext) Copy() *opContext {
	return &opContext{this.base, this.Context.Copy()}
}

func (this *opContext) NewQueryContext(queryContext string, readonly bool) interface{} {
	return &opContext{this.base, this.Context.NewQueryContext(queryContext, readonly).(*Context)}
}

// Depth of the chain of inline UDF calls: a stream of a parallel section has its own, and a subquery carries on from the
// call that evaluates it
func (this *opContext) IncInlineUdfDepth(inc int) int {
	if this.base == nil {
		return 0
	}
	return int(atomic.LoadInt32(&this.base.inlineUdfStart) + atomic.AddInt32(&this.base.inlineUdfDepth, int32(inc)))
}

func NewOpContext(context *Context) *opContext {
	b := &base{}
	newBase(b, context)
	return &opContext{b, context}
}

func (this *opContext) AdminContext() (interface{}, error) {
	rv, err := this.Context.AdminContext()
	if err != nil {
		return nil, err
	}
	return &opContext{this.base, rv.(*Context)}, nil
}

func (this *opContext) CopyOpContext() interface{} {
	b := &base{}
	ctx := this.Context.Copy()
	// the copy evaluates expressions of the same statement
	ctx.namedArgs = this.namedArgs
	ctx.positionalArgs = this.positionalArgs
	ctx.prepared = this.prepared
	ctx.isPrepared = this.isPrepared
	ctx.SetReqDeadline(this.GetReqDeadline())
	newBase(b, ctx)
	return &opContext{b, ctx}
}

// Stops what is executed under a context returned by CopyOpContext(). The copy is not known to the calling
// operator, so the caller has to Park() the original context with a function that stops the copies.
func (this *opContext) StopOpContext(stop bool) {
	if stop {
		this.base.SendAction(_ACTION_STOP)
	} else {
		this.base.SendAction(_ACTION_PAUSE)
	}
}

// Per request context

type Context struct {
	requestId                 string
	stmtType                  string
	datastore                 datastore.Datastore
	systemstore               datastore.Systemstore
	namespace                 string
	indexApiVersion           int
	featureControls           uint64
	queryContext              string
	useFts                    bool
	useCBO                    bool
	useReplica                bool
	optimizer                 planner.Optimizer
	readonly                  bool
	maxParallelism            int
	scanCap                   int64
	pipelineCap               int64
	pipelineBatch             int
	isPrepared                bool
	reqDeadline               time.Time
	now                       time.Time
	namedArgs                 map[string]value.Value
	positionalArgs            value.Values
	credentials               *auth.Credentials
	firstCreds                atomic.Pointer[string] // set once, read by concurrent operators
	consistency               datastore.ScanConsistency
	originalConsistency       datastore.ScanConsistency
	scanVectorSource          timestamp.ScanVectorSource
	output                    Output
	prepared                  *plan.Prepared
	subExecTrees              *subqueryArrayMap
	subqueryPlans             *algebra.SubqueryPlans
	subresults                *subqueryMap
	httpRequest               *http.Request
	mutex                     sync.RWMutex
	allowlist                 map[string]interface{}
	inlistHashMap             map[*expression.In]*expression.InlistHash
	inlistHashLock            sync.RWMutex
	inlistHashOn              atomic.Bool
	memoryQuota               uint64
	reqTimeout                time.Duration
	deltaKeyspaces            map[string]bool
	durabilityLevel           datastore.DurabilityLevel
	durabilityTimeout         time.Duration
	txContext                 *transactions.TranContext
	txTimeout                 time.Duration
	txImplicit                bool
	txData                    []byte
	txDataVal                 value.Value
	atrCollection             string
	numAtrs                   int
	kvTimeout                 time.Duration
	scanReportWait            time.Duration
	pendingScanReports        *int32 // shared across context copies
	preserveExpiry            bool
	flags                     uint32
	recursionCount            int32
	inlineUdfsStopped         int32 // not copied
	result                    func(context *Context, item value.AnnotatedValue) bool
	likeRegexMap              map[*expression.Like]*expression.LikeRegex
	queryVectors              sync.Map // vector function (expression.Expression) -> *expression.QueryVector
	udfValueMap               *sync.Map
	udfHandleMap              map[*executionHandle]bool
	tracked                   bool
	bitFilterMap              map[string]*BitFilterTerm
	bitFilterLock             sync.RWMutex
	externalFilterMap         map[string]*ExternalFilterTerms
	externalFilterLock        sync.RWMutex
	tenantCtx                 tenant.Context
	memorySession             memory.MemorySession
	keysToSkip                *sync.Map
	keysToSkipSize            uint64
	keysToSkipMaxSize         uint64
	planPreparedTime          time.Time // time the plan was created
	logLevel                  logging.Level
	errorLimit                int
	udfStmtExecTrees          *udfExecTreeMap // cache of execution trees of embedded N1QL statements in Javascript/Golang UDFs
	durationStyle             util.DurationStyle
	reqLoggingEnabled         bool
	serverDebugLoggingEnabled bool
	logMemTracking            func(reqLog bool, srvLog bool, size uint64, sz uint64, track bool, context *Context)

	// Key: unique identifier of the Inline UDF, Value: Info on the function body of Inline UDFs executed in the query
	inlineUdfEntries map[string]*inlineUdfEntry

	userAgent  string
	users      string
	remoteAddr string

	// queryMutex is a pointer and is meant to be shared when we share certain fields
	// when calling NewQueryContext(). Since the fields are shared the mutex that protect
	// them also needs to be shared
	queryMutex *sync.RWMutex

	pauseWg    sync.WaitGroup
	pauseStart int64

	// Encryption related structures and the mutex that protects them must be shared across all context copies.
	// Hence, the mutex that protects them is a pointer.
	// Key material cache stores active key material. It maintains a snapshot of key material used by the query to prevent the query
	// from being affected by key drops/rotations in the node's encryption manager.
	activeKeyInfo map[encryption.KeyDataType]*encryption.EaRKey
	keysMutex     *sync.RWMutex

	// plan stability settings
	planStabilityMode        settings.PlanStabilityMode
	planStabilityErrorPolicy settings.PlanStabilityErrorPolicy
}

func NewContext(requestId string, datastore datastore.Datastore, systemstore datastore.Systemstore,
	namespace string, readonly bool, maxParallelism int, scanCap, pipelineCap int64,
	pipelineBatch int, namedArgs map[string]value.Value, positionalArgs value.Values,
	credentials *auth.Credentials, consistency datastore.ScanConsistency,
	scanVectorSource timestamp.ScanVectorSource, output Output,
	prepared *plan.Prepared, indexApiVersion int, featureControls uint64, queryContext string,
	useFts, useCBO bool, optimizer planner.Optimizer, kvTimeout, reqTimeout time.Duration,
	reqLog logging.Level) *Context {

	rv := &Context{
		requestId:        requestId,
		datastore:        datastore,
		systemstore:      systemstore,
		namespace:        namespace,
		readonly:         readonly,
		maxParallelism:   maxParallelism,
		scanCap:          scanCap,
		pipelineCap:      pipelineCap,
		pipelineBatch:    pipelineBatch,
		now:              time.Now(),
		namedArgs:        namedArgs,
		positionalArgs:   positionalArgs,
		credentials:      credentials,
		consistency:      consistency,
		scanVectorSource: scanVectorSource,
		output:           output,
		subresults:       nil,
		prepared:         prepared,
		indexApiVersion:  indexApiVersion,
		featureControls:  featureControls,
		useReplica:       false,
		queryContext:     queryContext,
		useFts:           useFts,
		useCBO:           useCBO,
		optimizer:        optimizer,
		inlistHashMap:    nil,
		kvTimeout:        kvTimeout,
		result:           setup,
		likeRegexMap:     nil,
		reqTimeout:       reqTimeout,
		udfValueMap:      &sync.Map{},
		keysToSkip:       &sync.Map{},
		// These need to be done front. If context switch and allocated this will be lost.
		subqueryPlans:    algebra.NewSubqueryPlans(),
		udfStmtExecTrees: newUdfStmtExecTreeMap(),
		subExecTrees:     newSubqueryArrayMap(),
		inlineUdfEntries: make(map[string]*inlineUdfEntry),
		durationStyle:    util.LEGACY,
		queryMutex:       &sync.RWMutex{},

		// The key cache must be initialized upfront so all context copies share the same cache.
		// If the original context does not initialize it before a copy is made, the copy may initialize it. This leads to
		// inconsistent key caches.
		activeKeyInfo: make(map[encryption.KeyDataType]*encryption.EaRKey),
		keysMutex:     &sync.RWMutex{},

		planStabilityMode:        settings.GetPlanStabilityMode(),
		planStabilityErrorPolicy: settings.GetPlanStabilityErrorPolicy(),
	}
	rv.logLevel = reqLog
	rv.SetupMemTrackingLogging(logging.LogLevel())

	if rv.maxParallelism <= 0 || rv.maxParallelism > util.NumCPU() {
		rv.maxParallelism = util.NumCPU()
	}

	return rv
}

func (this *Context) Copy() *Context {
	rv := &Context{
		requestId: this.requestId,
		// do NOT copy stmtType
		// do NOT copy queryVectors: the copy may have different arguments
		datastore:                 this.datastore,
		systemstore:               this.systemstore,
		namespace:                 this.namespace,
		readonly:                  this.readonly,
		maxParallelism:            this.maxParallelism,
		scanCap:                   this.scanCap,
		pipelineCap:               this.pipelineCap,
		pipelineBatch:             this.pipelineBatch,
		now:                       this.now,
		credentials:               this.credentials,
		consistency:               this.consistency,
		originalConsistency:       this.originalConsistency,
		scanVectorSource:          this.scanVectorSource,
		output:                    this.output,
		result:                    this.result,
		httpRequest:               this.httpRequest,
		indexApiVersion:           this.indexApiVersion,
		featureControls:           this.featureControls,
		useReplica:                this.useReplica,
		queryContext:              this.queryContext,
		useFts:                    this.useFts,
		useCBO:                    this.useCBO,
		deltaKeyspaces:            this.deltaKeyspaces,
		txTimeout:                 this.txTimeout,
		txImplicit:                this.txImplicit,
		txContext:                 this.txContext,
		txData:                    this.txData,
		txDataVal:                 this.txDataVal,
		kvTimeout:                 this.kvTimeout,
		atrCollection:             this.atrCollection,
		numAtrs:                   this.numAtrs,
		preserveExpiry:            this.preserveExpiry,
		flags:                     this.flags,
		reqTimeout:                this.reqTimeout,
		memoryQuota:               this.memoryQuota,
		allowlist:                 this.allowlist,
		udfValueMap:               this.udfValueMap,
		recursionCount:            this.recursionCount,
		tenantCtx:                 this.tenantCtx,
		memorySession:             this.memorySession,
		keysToSkip:                this.keysToSkip,
		keysToSkipSize:            this.keysToSkipSize,
		keysToSkipMaxSize:         this.keysToSkipMaxSize,
		planPreparedTime:          this.planPreparedTime,
		logLevel:                  this.logLevel,
		errorLimit:                this.errorLimit,
		durationStyle:             this.durationStyle,
		reqLoggingEnabled:         this.reqLoggingEnabled,
		serverDebugLoggingEnabled: this.serverDebugLoggingEnabled,
		logMemTracking:            this.logMemTracking,
		// suqbery/udf information should share the same info
		subExecTrees:     this.subExecTrees,
		udfStmtExecTrees: this.udfStmtExecTrees,
		inlineUdfEntries: this.inlineUdfEntries,

		userAgent:      this.userAgent,
		users:          this.users,
		remoteAddr:     this.remoteAddr,
		subqueryPlans:  this.subqueryPlans,
		queryMutex:     this.queryMutex,
		scanReportWait: this.scanReportWait,

		pendingScanReports: this.pendingScanReports,

		// Encryption material should be the shared across contexts
		activeKeyInfo: this.activeKeyInfo,
		keysMutex:     this.keysMutex,

		planStabilityMode:        this.planStabilityMode,
		planStabilityErrorPolicy: this.planStabilityErrorPolicy,
	}

	if this.optimizer != nil {
		rv.optimizer = this.optimizer.Copy()
	}

	rv.SetPreserveProjectionOrder(false) // always reset on copy
	rv.SetDurability(this.DurabilityLevel(), this.DurabilityTimeout())
	return rv
}

// MB-73749: gives a scheduled task its own Context with an independent memory session, so that
// memory it tracks isn't leaked once the originating request's session has already been
// released while the task is still pending/running.
func (this *Context) CopyForScheduledTask() expression.Context {
	rv := this.Copy()
	if this.memorySession != nil {
		rv.SetMemorySession(memory.Register())
	}
	return rv
}

func (this *Context) NewQueryContext(queryContext string, readonly bool) interface{} {
	rv := this.Copy()
	rv.queryContext = queryContext
	rv.readonly = readonly
	return rv
}

func (this *Context) AdminContext() (interface{}, error) {
	node := distributed.RemoteAccess().WhoAmI()
	if node == "" {

		// This can only happen for nodes running autside of the cluster
		return nil, errors.NewNoAdminPrivilegeError(fmt.Errorf("cannot establish node name"))
	}
	creds, err := datastore.AdminCreds(node)
	if err != nil {
		return nil, errors.NewNoAdminPrivilegeError(err)
	}
	rv := this.Copy()
	rv.credentials = creds
	return rv, nil
}

func (this *Context) IsActive() bool {
	return true
}

func (this *Context) QueryContext() string {
	return this.queryContext
}

func (this *Context) QueryContextParts() []string {
	return algebra.ParseQueryContext(this.queryContext)
}

func (this *Context) RequestId() string {
	return this.requestId
}

func (this *Context) ScanReportWait() time.Duration {
	return this.scanReportWait
}

func (this *Context) SetScanReportWait(w time.Duration) {
	this.scanReportWait = w
	if w > time.Duration(0) {
		this.pendingScanReports = new(int32)
	} else {
		this.pendingScanReports = nil
	}
}

// MB-74759 a scan stopped early (LIMIT, timeout, cancel) has its scan report merged in only after
// the request has had all its results and has moved on to writing the profile, so the scans still
// waiting on their report are tracked and the request waits for them (up to scanreport_wait)
func (this *Context) AddPendingScanReport() bool {
	if this.pendingScanReports == nil {
		return false
	}
	atomic.AddInt32(this.pendingScanReports, 1)
	return true
}

func (this *Context) DonePendingScanReport() {
	atomic.AddInt32(this.pendingScanReports, -1)
}

const _SCAN_REPORT_WAIT_LOOPS = 25

func (this *Context) WaitScanReports() {
	if this.pendingScanReports == nil {
		return
	}
	st := this.scanReportWait / _SCAN_REPORT_WAIT_LOOPS
	for i := 0; atomic.LoadInt32(this.pendingScanReports) > 0 && i < _SCAN_REPORT_WAIT_LOOPS; i++ {
		time.Sleep(st)
	}
}

func (this *Context) Type() string {
	if this.prepared != nil {
		return this.prepared.Type()
	}
	return ""
}

func (this *Context) Datastore() datastore.Datastore {
	return this.datastore
}

func (this *Context) SetNamedArgs(namedArgs map[string]value.Value) {
	this.namedArgs = namedArgs
}

func (this *Context) SetPositionalArgs(positionalArgs value.Values) {
	this.positionalArgs = positionalArgs
}

func (this *Context) SetPrepared(prepared *plan.Prepared) {
	this.prepared = prepared
}

func (this *Context) SetAllowlist(val map[string]interface{}) {
	this.allowlist = val
}

func (this *Context) GetAllowlist() map[string]interface{} {
	return this.allowlist
}

func (this *Context) Optimizer() planner.Optimizer {
	return this.optimizer
}

func (this *Context) DatastoreVersion() string {
	return this.datastore.Info().Version()
}

func (this *Context) Systemstore() datastore.Systemstore {
	return this.systemstore
}

func (this *Context) Namespace() string {
	return this.namespace
}

func (this *Context) Readonly() bool {
	return this.readonly
}

func (this *Context) MaxParallelism() int {
	return this.maxParallelism
}

func (this *Context) Now() time.Time {
	return this.now
}

func (this *Context) NamedArg(name string) (value.Value, bool) {
	val, ok := this.namedArgs[name]
	return val, ok
}

// The position is 1-based (i.e. 1 is the first position)
func (this *Context) PositionalArg(position int) (value.Value, bool) {
	position--

	if position >= 0 && position < len(this.positionalArgs) {
		return this.positionalArgs[position], true
	} else {
		return nil, false
	}
}

func (this *Context) GetTimeout() time.Duration {
	return this.reqTimeout
}

func (this *Context) GetTxContext() interface{} {
	return this.txContext
}

func (this *Context) TxContext() *transactions.TranContext {
	return this.txContext
}

func (this *Context) TxDataVal() value.Value {
	return this.txDataVal
}

func (this *Context) SetTxContext(tc interface{}) {
	this.txContext, _ = tc.(*transactions.TranContext)
}

func (this *Context) AdjustTimeout(timeout time.Duration, stmtType string, isPrepare bool) time.Duration {

	if this.txContext != nil {
		if !isPrepare && (stmtType == "COMMIT" || stmtType == "ROLLBACK") {
			// Don't start timer for the commit and rollback
			return 0
		}
		timeout = this.txContext.TxTimeRemaining()
		// At least keep 10ms so that executor can lanunch before timer kicks in.
		if timeout <= 10*time.Millisecond {
			timeout = 10 * time.Millisecond
		}
	}

	return timeout
}

func (this *Context) Credentials() *auth.Credentials {
	return this.credentials
}

func (this *Context) Credential() cbauth.Creds {
	cred := this.Credentials()
	if cred == nil || len(cred.CbauthCredentialsList) == 0 {
		return nil
	}
	return cred.CbauthCredentialsList[0]
}

func (this *Context) ExternalCredential(credId string) (*cbauth.Credential, error) {
	if credId == "" {
		return nil, fmt.Errorf("Empty Credential id provided")
	}
	cred := this.Credentials()
	if cred == nil || len(cred.CbauthCredentialsList) == 0 {
		return nil, fmt.Errorf("No Credentials found for the given Credential id '%s'", credId)
	}
	return cred.CbauthCredentialsList[0].GetCredential(credId)
}

func (this *Context) IsAdmin() bool {
	return datastore.IsAdmin(this.credentials)
}

// SetFirstCreds caches the user operators on system keyspaces restrict to, which they may set concurrently:
// a single atomic store, so that no reader can see the cache set without the user
func (this *Context) SetFirstCreds(creds string) {
	this.firstCreds.Store(&creds)
}

func (this *Context) FirstCreds() (string, bool) {
	if creds := this.firstCreds.Load(); creds != nil {
		return *creds, true
	}
	return "", false
}

func (this *Context) UrlCredentials(urlS string) *auth.Credentials {
	// For the cases where the request doesnt have credentials but uses an auth
	// token or x509 certs, we need to derive the credentials to be able to query
	// the fts index.
	if urlS == "" {
		dUrl, _ := url.Parse(this.DatastoreURL())
		urlS = dUrl.Hostname() + ":" + dUrl.Port()
	}

	authenticator := cbauth.Default
	u, p, _ := authenticator.GetHTTPServiceAuth(urlS)
	return auth.NewCredentials(u, p)
}

/*
MB-55036: If Read From Replica is set as true in the context:
And the statement is a SELECT and not within a transaction
Use Replica is returned as True
context.UseReplica() is used to determine if we allow KV to return results from replicas during Fetch
*/
func (this *Context) UseReplica() bool {
	txId := ""
	txContext := this.txContext
	if txContext != nil {
		txId = txContext.TxId()
	}
	return this.useReplica && this.stmtType == "SELECT" && txId == ""
}

func (this *Context) SetUseReplica(r bool) {
	this.useReplica = r
}

func (this *Context) SetStmtType(t string) {
	this.stmtType = t
}

func (this *Context) ScanConsistency() datastore.ScanConsistency {
	return this.consistency
}

func (this *Context) SetScanConsistency(consistency, originalConsistency datastore.ScanConsistency) {
	this.consistency = consistency
	this.originalConsistency = originalConsistency
}

func (this *Context) ScanVectorSource() timestamp.ScanVectorSource {
	return this.scanVectorSource
}

func (this *Context) GetScanCap() int64 {
	if this.scanCap > 0 {
		return this.scanCap
	} else {
		return datastore.GetScanCap()
	}
}

func (this *Context) ScanCap() int64 {
	return this.scanCap
}

func (this *Context) SetScanCap(scanCap int64) {
	this.scanCap = scanCap
}

func (this *Context) GetReqDeadline() time.Time {
	return this.reqDeadline
}

func (this *Context) SetReqDeadline(reqDeadline time.Time) {
	this.reqDeadline = reqDeadline
}

func (this *Context) SetMemoryQuota(memoryQuota uint64) {
	this.memoryQuota = memoryQuota * util.MiB
}

func (this *Context) SetMemorySession(m memory.MemorySession) {
	if m != nil {
		this.memorySession = m
	}
}

func (this *Context) GetPipelineCap() int64 {
	if this.pipelineCap > 0 {
		return this.pipelineCap
	} else {
		return GetPipelineCap()
	}
}

func (this *Context) PipelineCap() int64 {
	return this.pipelineCap
}

func (this *Context) SetPipelineCap(pipelineCap int64) {
	this.pipelineCap = pipelineCap
}

func (this *Context) GetPipelineBatch() int {
	if this.pipelineBatch > 0 {
		return this.pipelineBatch
	} else {
		return PipelineBatchSize()
	}
}

func (this *Context) PipelineBatch() int {
	return this.pipelineBatch
}

func (this *Context) SetPipelineBatch(pipelineBatch int) {
	this.pipelineBatch = pipelineBatch
}

func (this *Context) IsPrepared() bool {
	return this.isPrepared
}

func (this *Context) SetIsPrepared(isPrepared bool) {
	this.isPrepared = isPrepared
}

func (this *Context) AddMutationCount(i uint64) {
	this.output.AddMutationCount(i)
}

func (this *Context) MutationCount() uint64 {
	return this.output.MutationCount()
}

func (this *Context) SetSortCount(i uint64) {
	this.output.SetSortCount(i)
}

func (this *Context) SortCount() uint64 {
	return this.output.SortCount()
}

func (this *Context) AddPhaseOperator(p Phases) {
	this.output.AddPhaseOperator(p)
}

func (this *Context) AddPhaseCount(p Phases, c uint64) {
	this.output.AddPhaseCount(p, c)
}

func (this *Context) AddFunctionsPhaseCount(fname string, c uint64) {
	if p, ok := FunctionsPhaseCount[fname]; ok {
		this.output.AddPhaseCount(p, c)
	}
}

func (this *Context) AddPhaseTime(phase Phases, duration time.Duration) {
	this.output.AddPhaseTime(phase, duration)
}

func (this *Context) AddPhaseOperatorWithAgg(p Phases) {
	this.output.AddPhaseOperator(p)
	if a, ok := phaseAggs[p]; ok {
		this.output.AddPhaseOperator(a)
	}
}

func (this *Context) AddPhaseCountWithAgg(p Phases, c uint64) {
	this.output.AddPhaseCount(p, c)
	if a, ok := phaseAggs[p]; ok {
		this.output.AddPhaseCount(a, c)
	}
}

func (this *Context) AddPhaseTimeWithAgg(p Phases, duration time.Duration) {
	this.output.AddPhaseTime(p, duration)
	if a, ok := phaseAggs[p]; ok {
		this.output.AddPhaseTime(a, duration)
	}
}

func (this *Context) queryCU(duration time.Duration) {
}

func setup(context *Context, item value.AnnotatedValue) bool {
	context.output.SetUp()
	context.result = result
	return context.output.Result(item)
}

func result(context *Context, item value.AnnotatedValue) bool {
	return context.output.Result(item)
}

func (this *Context) Result(item value.AnnotatedValue) bool {
	return this.result(this, item)
}

func (this *Context) CloseResults() {
	this.output.CloseResults()
}

func (this *Context) RecursionCount() int {
	return int(this.recursionCount)
}

func (this *Context) IncRecursionCount(inc int) int {
	return int(atomic.AddInt32(&this.recursionCount, int32(inc)))
}

// Once the limit of nested inline UDF calls has been reached, no further call is made: the levels above would otherwise carry on
// with their next row, and reach the limit again
func (this *Context) StopInlineUdfs() {
	atomic.StoreInt32(&this.inlineUdfsStopped, 1)
}

func (this *Context) InlineUdfsStopped() bool {
	return atomic.LoadInt32(&this.inlineUdfsStopped) != 0
}

type eventError struct {
	t event.EventType
	l event.EventLevel
}

var eventErrors = map[errors.ErrorCode]eventError{
	errors.E_MEMORY_QUOTA_EXCEEDED: {event.QUOTA_EXCEEDED, event.INFO},
}

func (this *Context) Error(err errors.Error) {
	if evt, ok := eventErrors[err.Code()]; ok {
		event.Report(evt.t, evt.l, "request-id", this.RequestId())
	}
	this.output.Error(err)
}

func (this *Context) Errors(errs errors.Errors) {
	this.output.SetErrors(errs)
}

func (this *Context) Abort(err errors.Error) {
	this.output.Abort(err)
}

func (this *Context) Fatal(err errors.Error) {
	this.output.Fatal(err)
}

func (this *Context) Warning(wrn errors.Error) {
	this.output.Warning(wrn)
}

func (this *Context) GetErrors() []errors.Error {
	return this.output.Errors()
}

// memory quota

func (this *Context) UseRequestQuota() bool {
	return this.memorySession != nil
}

func (this *Context) MemoryQuota() uint64 {
	return this.memoryQuota
}

func (this *Context) ProducerThrottleQuota() uint64 {
	return this.memoryQuota / 10
}

func logMemTracking(reqLog bool, srvLog bool, size uint64, sz uint64, track bool, context *Context) {
	if !reqLog && !srvLog {
		return
	}

	allocMemory := memory.AllocatedMemory()
	trackOrRelease := "release"
	if track {
		trackOrRelease = "track"
	}

	if reqLog {
		context.Infof("MEM: [%p]  %v: %v (%v) %v %v", context, trackOrRelease, size, sz, allocMemory, errors.CallerN(2))
	}

	if srvLog {
		logging.Debugf("MEM: [%p] [%v] %v: %v (%v) %v %v", context, context.requestId, trackOrRelease,
			size, sz, allocMemory, errors.CallerN(2))
	}
}

func (this *Context) SetupMemTrackingLogging(serverLogLevel logging.Level) {
	if this.logMemTracking != nil {
		return
	}

	this.reqLoggingEnabled = this.logLevel >= logging.INFO
	this.serverDebugLoggingEnabled = serverLogLevel >= logging.DEBUG

	if this.reqLoggingEnabled || this.serverDebugLoggingEnabled {
		this.logMemTracking = logMemTracking
	} else {
		this.logMemTracking = func(reqLog, srvLog bool, size, sz uint64, track bool, context *Context) {}
	}
}

func (this *Context) TrackValueSize(size uint64) errors.Error {
	sz, _, err := this.memorySession.Track(size)
	// uncomment when debugging tracking issues
	//logging.Infof("MEM: [%p] track: %v (%v) %v", this, size, sz, errors.CallerN(1))

	this.logMemTracking(this.reqLoggingEnabled, this.serverDebugLoggingEnabled, size, sz, true, this)
	this.output.TrackMemory(sz)
	if memQuota := this.memoryQuota; memQuota > 0 && sz > memQuota {
		return errors.NewMemoryQuotaExceededError(sz, memQuota)
	}
	return err
}

func (this *Context) ReleaseValueSize(size uint64) {
	sz, _, _ := this.memorySession.Track(^(size - 1))
	// uncomment when debugging tracking issues
	//logging.Infof("MEM: [%p] release: %v (%v) %v", this, size, sz, errors.CallerN(1))
	this.logMemTracking(this.reqLoggingEnabled, this.serverDebugLoggingEnabled, size, sz, false, this)
}

func (this *Context) Release() {
	if this.memorySession != nil {
		this.memorySession.Release()
	}

	// MB-74532 the request is done: drop cached subquery (and CTE) results, so that they are
	// not held for as long as something still references this context
	this.mutex.Lock()
	this.subresults = nil
	this.mutex.Unlock()
}

func (this *Context) CurrentQuotaUsage() float64 {
	if this.memorySession == nil || this.memoryQuota == 0 {
		return 0.0
	}
	sz := this.memorySession.InUseMemory()
	if sz <= 0 {
		return 0.0
	}
	return float64(sz) / float64(this.memoryQuota)
}

func (this *Context) AvailableMemory() uint64 {
	if this.memorySession != nil {
		return this.memorySession.AvailableMemory()
	}
	return system.GetMemActualFree()
}

func (this *Context) SessionMemory() uint64 {
	if this.memorySession != nil && memory.Quota() > 0 {
		return this.memorySession.Allocated()
	}
	return 0
}

// UDF memory storage

func (this *Context) StoreValue(key string, val interface{}) {
	this.udfValueMap.Store(key, val)
}

func (this *Context) RetrieveValue(key string) interface{} {
	res, _ := this.udfValueMap.Load(key)
	return res
}

func (this *Context) ReleaseValue(key string) {
	this.udfValueMap.Delete(key)
}

func (this *Context) SetDeltaKeyspaces(d map[string]bool) {
	this.deltaKeyspaces = d
}

func (this *Context) DeltaKeyspaces() map[string]bool {
	return this.deltaKeyspaces
}

func (this *Context) SetDurability(l datastore.DurabilityLevel, d time.Duration) {
	this.durabilityLevel = l
	this.durabilityTimeout = d
}

func (this *Context) DurabilityLevel() datastore.DurabilityLevel {
	return this.durabilityLevel
}

func (this *Context) DurabilityTimeout() time.Duration {
	return this.durabilityTimeout
}

func (this *Context) KvTimeout() time.Duration {
	return this.kvTimeout
}

func (this *Context) SetPreserveExpiry(preserve bool) {
	this.preserveExpiry = preserve
}

func (this *Context) PreserveExpiry() bool {
	return this.preserveExpiry
}

func (this *Context) ResetTxContext() {
	if this.txContext != nil {
		this.txContext = nil
	}
}

func (this *Context) SetTxTimeout(txTimeout time.Duration) {
	this.txTimeout = txTimeout
}

func (this *Context) SetTransactionInfo(txId string, txStmtNum int64) (err errors.Error) {
	// Only the users that started the transaction may use it. Another user gets the same error as for an
	// unknown txid, so that the error does not tell whether the transaction exists. Bad credentials do not
	// get this far: an HTTP request whose credentials fail to authenticate is refused with an authentication
	// error when it is read (server/http/service_request.go).
	txContext := transactions.GetUserTransContext(txId, transactions.UsersKey(this.credentials))
	if txContext == nil {
		return errors.NewTransactionContextError(fmt.Errorf("transaction (%s) is not present", txId))
	} else if err := txContext.TxValid(); err != nil {
		return err
	}

	this.txTimeout = txContext.TxTimeout()
	if this.originalConsistency == datastore.NOT_SET {
		this.consistency = txContext.TxScanConsistency()
	} else if this.originalConsistency == datastore.AT_PLUS {
		this.consistency = datastore.SCAN_PLUS
	}
	this.SetDurability(txContext.TxDurabilityLevel(), txContext.TxDurabilityTimeout())
	this.atrCollection = txContext.AtrCollection()
	this.numAtrs = txContext.NumAtrs()

	this.txImplicit = false
	if txStmtNum > 0 {
		lastStmtNum := txContext.TxLastStmtNum()
		if lastStmtNum >= txStmtNum {
			return errors.NewTranStatementOutOfOrderError(lastStmtNum, txStmtNum)
		}
		txContext.SetTxLastStmtNum(txStmtNum)
	}
	this.txContext = txContext
	return nil
}

func (this *Context) SetTransactionContext(stmtType string, txImplicit bool, rTxTimeout, sTxTimeout time.Duration,
	atrCollection string, numAtrs int, txData []byte) (err errors.Error) {

	if this.txContext != nil || stmtType == "START_TRANSACTION" || (txImplicit && stmtType != "EXECUTE_FUNCTION") {
		this.txData = txData
		if len(txData) > 0 {
			this.txDataVal = value.NewValue(txData)
		}

		if this.txContext == nil {
			// start transaction or implicit transaction
			if sTxTimeout > 0 && sTxTimeout < rTxTimeout {
				rTxTimeout = sTxTimeout
			}
			this.txTimeout = rTxTimeout
			this.atrCollection = atrCollection
			this.numAtrs = numAtrs

			if stmtType != "START_TRANSACTION" {
				// start implicit transaction
				this.txImplicit = txImplicit
				txId, _, err := this.ExecuteTranStatement("START", !txImplicit)
				if err != nil {
					return err
				}
				this.txContext = transactions.GetTransContext(txId)
				if this.txContext == nil {
					return errors.NewTransactionContextError(fmt.Errorf("transaction (%s) is not present", txId))
				}
				if this.txImplicit {
					this.SetDeltaKeyspaces(make(map[string]bool, 1))
				}
			}
		} else {
			switch stmtType {
			case "START_TRANSACTION", "COMMIT", "ROLLBACK":
			case "ROLLBACK_SAVEPOINT", "SAVEPOINT", "SET_TRANSACTION_ISOLATION":
			default:
				// setup atomicity
				_, dks, err := this.ExecuteTranStatement("START", true)
				if err != nil {
					return err
				}
				this.SetDeltaKeyspaces(dks)
			}
		}
	} else if stmtType == "EXECUTE_FUNCTION" {

		// set up transaction timeout in case the function starts a transaction
		if sTxTimeout > 0 && sTxTimeout < rTxTimeout {
			rTxTimeout = sTxTimeout
		}
		this.txTimeout = rTxTimeout
	}
	return nil
}

func (this *Context) SetAtrCollection(atrCollection string, numAtrs int) {
	this.atrCollection = atrCollection
	this.numAtrs = numAtrs
}

func (this *Context) AtrCollection() (string, int) {
	return this.atrCollection, this.numAtrs
}

func (this *Context) TxExpired() bool {
	return this.txContext != nil && this.txContext.TxExpired()
}

func (this *Context) recordIoTime(d time.Duration) {
	this.output.AddIoTime(d)
}

func (this *Context) recordWaitTime(d time.Duration) {
	this.output.AddWaitTime(d)
}

// Serverless management

func (this *Context) recordCU(d time.Duration) {
	this.output.AddCpuTime(d)
}

// Serverless cost from other services
// TODO TENANT placeholder: jsevaluator is undefined as of yet
func (this *Context) RecordJsCU(d time.Duration, m uint64) {
	if tenant.IsServerless() {
		units := tenant.RecordJsCU(this.tenantCtx, d, m)
		this.output.AddTenantUnits(tenant.JS_CU, units)
	}
}

// Serverless cost from other services

// TODO TENANT Gsi and Fts are undefined as of yet
func (this *Context) RecordFtsRU(ru tenant.Unit) {
	if tenant.IsServerless() {
		this.output.AddTenantUnits(tenant.FTS_RU, ru)
	}
}

func (this *Context) RecordGsiRU(ru tenant.Unit) {
	if tenant.IsServerless() {
		this.output.AddTenantUnits(tenant.GSI_RU, ru)
	}
}

// Kv returns actual RUs and WUs
func (this *Context) RecordKvRU(ru tenant.Unit) {
	if tenant.IsServerless() {
		this.output.AddTenantUnits(tenant.KV_RU, ru)
	}
}

func (this *Context) RecordKvWU(wu tenant.Unit) {
	if tenant.IsServerless() {
		this.output.AddTenantUnits(tenant.KV_WU, wu)
	}
}

// Generate given Select subquery plan. At any given time one plan generation allowed. One per algebra Select.

func (this *opContext) SubqueryPlan(node *algebra.Select, mutex *sync.RWMutex, deltaKeyspaces map[string]bool,
	namedArgs map[string]value.Value, positionalArgs value.Values,
	lock bool) (interface{}, interface{}, error) {
	var prepContext planner.PrepareContext
	var optimizer planner.Optimizer
	var err1 errors.Error

	if mutex != nil && lock {
		mutex.Lock()
	}
	if this.optimizer != nil {
		optimizer = this.optimizer.Copy()
	}
	planner.NewPrepareContext(&prepContext, this.requestId, this.queryContext, namedArgs, positionalArgs,
		this.indexApiVersion, this.featureControls, this.useFts, this.useCBO, optimizer,
		deltaKeyspaces, this, false, this.planStabilityMode, this.planStabilityErrorPolicy,
		this.ScanConsistency())
	qp, subplanIsks, err, _ := planner.Build(node, this.datastore, this.systemstore, this.namespace,
		true, false, false, &prepContext)
	if err != nil {
		err1 = errors.NewSubqueryBuildError(err)
		this.Error(err1)
	}
	if mutex != nil && lock {
		mutex.Unlock()
	}
	return qp, subplanIsks, err1
}

// Generate all subqueries (even nested) plans. At any given time one plan generation allowed. One per algebra Select.
// At present this is used in Inline UDF.

func (this *opContext) SubqueryPlans(expr expression.Expression, subqPlans *algebra.SubqueryPlans,
	deltaKeyspaces map[string]bool, namedArgs map[string]value.Value, positionalArgs value.Values, lock bool) (bool, error) {
	subqueries, err := expression.ListSubqueries(expression.Expressions{expr}, true)
	if err != nil {
		err := errors.NewSubqueryBuildError(err)
		this.Error(err)
		return false, err
	}
	if len(subqueries) == 0 {
		subqPlans.Set(nil, expr, nil, nil, lock)
		return false, nil
	}

	mutex := subqPlans.GetMutex()

	for _, sq := range subqueries {
		if subq, ok := sq.(*algebra.Subquery); ok {
			query := subq.Select()
			plan, isk, err := this.SubqueryPlan(query, mutex, deltaKeyspaces, namedArgs, positionalArgs, false)
			if err != nil {
				return false, err
			}
			subqPlans.Set(query, expr, plan, isk, lock)
		}
	}
	return true, nil
}

/*
Setup Inline UDF plans.
generate - true. Plans are generated and stored in UDF. Also Dummy prepared created so that Metadata check can be done.
trans    - true.  plan is part of transaction and delta table involved. Generate plan again and store in the context Subquery plans.
Otherwise    copy Inline UDF subquery plans by reference into local context so that same plan will be re-used repeated execution.
lock     - indicate second argument require lock
*/
func (this *opContext) SetupSubqueryPlans(udfName string, expr expression.Expression,
	subqPlans *algebra.SubqueryPlans, lock, generate, trans bool) (err error) {

	var prepared *plan.Prepared
	var err1 errors.Error
	var hasSubquery, hasPreparedPlans bool
	planStability := this.IsPlanStabilityEnabled()
	replace := true

	// MB-75480: the UDF body before planning (which changes it, e.g. covered expressions), to recognize a
	// prepared entry for it
	var udfText string
	if generate && planStability {
		udfText = expr.String()
	}
	// MB-75515: only an inline UDF with subqueries has a prepared entry: no need to look for one otherwise (it is
	// looked for in QUERY_METADATA when it is not cached)
	lookUp := planStability
	if lookUp {
		if generate {
			subqueries, er := expression.ListSubqueries(expression.Expressions{expr}, true)
			lookUp = er != nil || len(subqueries) > 0
		} else {
			lookUp = subqPlans.HasSubquery(lock)
		}
	}
	if lookUp {
		// look for subquery plans in prepareds cache
		// SetupSubqueryPlans() is called with generate == false on every execution of the UDF,
		// so track usage of the prepared entry only then
		prepared, err1 = prepareds.GetUdfPrepared(udfName, !generate, this.planStabilityMode,
			this.planStabilityErrorPolicy, this)
		if err1 != nil {
			return err1
		}
		if prepared != nil && generate {
			// MB-75480: an entry for another body of the UDF (e.g. left from before CREATE OR REPLACE FUNCTION,
			// when removing it failed) would make the UDF run that body: remove it, and plan the current body
			// (the error policy does not apply: it is not a plan of this UDF that failed verification)
			if same, er := prepared.IsUdfExpr(expr); !same {
				logging.Infof("Prepared entry for inline UDF %s is not for its current body (%v): replacing it",
					udfName, er)
				if er1 := settings.DeleteUdfPrepared(udfName); er1 != nil {
					// the new entry replaces it
					logging.Errorf("Error removing prepared entry for inline UDF %s: %v", udfName, er1)
				}
				prepared = nil
			}
		}
		if prepared != nil {
			if !generate {
				// subqPlans (from the UDF) is already populated and verified by the
				// caller, either from this prepared entry or freshly generated and
				// added as this prepared entry; no need to unmarshal the subquery
				// plans into subqPlans again
				hasPreparedPlans = true
				hasSubquery = true
			} else {
				// only an inline UDF with subqueries should have a prepared entry
				// MB-75515: the plans are set for the subqueries of the expression of the entry (the expression to
				// run, see GetUdfSubqPlans()), and verified for that expression; the entry is kept with them, as
				// for plans generated, so that it is added again if it is removed
				er := prepared.GetUdfSubqPlans(lock, subqPlans)
				if er != nil && plan.IsUdfEntryMismatch(er) {
					// as an entry for another body: remove it, and plan the expression (the error policy does
					// not apply: it is not a plan of this UDF that failed verification)
					logging.Infof("Prepared entry for inline UDF %s can not be used (%v): replacing it", udfName, er)
					if er1 := settings.DeleteUdfPrepared(udfName); er1 != nil {
						logging.Errorf("Error removing prepared entry for inline UDF %s: %v", udfName, er1)
					}
					prepared = nil
					subqPlans.Reset(lock)
				} else if er != nil {
					// the plans can not be decoded (e.g. an index was dropped): they can not be used, as plans
					// failing verification (the error policy applies)
					err1 = errors.NewPlanVerificationError(fmt.Sprintf("Subquery plans of inline UDF %s can not "+
						"be used", udfName), er)
				} else {
					subqPlans.SetPrepared(prepared, lock)
					err1, _ = this.VerifySubqueryPlans(subqPlans.GetExpression(lock), subqPlans, lock)
				}
			}
			if prepared != nil && generate {
				if err1 != nil {
					// the plans are generated again, for the expression to run
					subqPlans.Reset(lock)
					if this.IsPlanStabilityErrorStrict() {
						return errors.NewReprepareError(fmt.Errorf("Plan Stability error policy STRICT prevents reprepare"))
					} else if this.IsPlanStabilityErrorModerate() {
						replace = false
					}
					prepared = nil
				} else {
					hasPreparedPlans = true
					hasSubquery = true // prepared only generated when subqueries present
				}
			}
		}
	}

	if generate {
		if !hasPreparedPlans {
			hasSubquery, err = this.SubqueryPlans(expr, subqPlans, nil, nil, nil, lock)
			if err == nil && hasSubquery {
				prepared = plan.NewPrepared(nil, nil, nil, nil, nil)
				prepared.SetDummyPlanVersion()
				prepared.SetUdfText(udfText)
				subqPlans.SetPrepared(prepared, lock)
			}
		} // else subqPlans should be populated already above (from GetUdfSubqPlans())
	} else {
		// we get here when we already have subquery plans in subqPlans (input argument)
		// and want to populate subquery plans on current context, by either reparsing and
		// regenerate the plan in case of transactions, or simply copy over the subquery
		// plans if not transaction.
		contextSubqPlans := this.GetSubqueryPlans(true)
		if trans {
			if !hasPreparedPlans {
				// last argument will be true because second argument is from context
				hasSubquery, err = this.SubqueryPlans(expr, contextSubqPlans,
					this.deltaKeyspaces, this.namedArgs, this.positionalArgs, true)
			} else if prepared != nil {
				// hasSubquery should be true if hasPreparedPlans is true
				// generate subquery plans from prepared plan to put on context
				// lock is true since subqPlans is from context
				err = prepared.GetUdfSubqPlans(true, contextSubqPlans)
			} else {
				// should not happen
				err = errors.NewExecutionInternalError("SetupSubqueryPlans: prepared is nil")
			}
		} else {
			// lock is meant source (subqPlans). Destination this.... always do lock
			subqPlans.Copy(contextSubqPlans, lock)
			hasSubquery = subqPlans.HasSubquery(lock)
		}

		if err == nil && hasSubquery && planStability && !hasPreparedPlans && replace {
			prep := subqPlans.GetPrepared(lock)
			if prep != nil {
				prepared = prep.(*plan.Prepared)
			}
		}
	}
	if err != nil {
		return err
	}

	// in case of plan stability, if the inline UDF does not yet has an entry in prepared cache, add it
	if hasSubquery && planStability && !hasPreparedPlans && replace {
		if prepared == nil {
			// should not happen
			return errors.NewExecutionInternalError("SetupSubqueryPlans: missing prepared")
		}
		prepared.SetName(prepareds.GetUdfPreparedName(udfName))
		prepared.SetIndexApiVersion(this.indexApiVersion)
		prepared.SetFeatureControls(this.featureControls)
		prepared.SetNamespace(this.namespace)
		// MB-75462: the entry is keyed by the UDF name only, which is fully qualified: the subquery plans
		// are those of the UDF, whatever the query context of the request, and GetUdfPrepared() and
		// DeleteUdfPrepared() look the entry up without a query context
		prepared.SetQueryContext("")
		prepared.SetUseFts(this.useFts)
		prepared.SetUseCBO(this.useCBO)
		prepared.SetUserAgent(this.userAgent)
		prepared.SetRemoteAddr(this.remoteAddr)
		prepared.SetPreparedTime(time.Now())
		prepared.SetInlineUdf()
		prepared.SetInlineUdfPlanVersion()

		err = prepared.SetupUdfSubqPlans(expr, subqPlans, lock)
		if err != nil {
			return err
		}

		// build encoded_plan after setting up UDF subquery plans
		_, err = prepared.BuildEncodedPlan()
		if err != nil {
			return err
		}

		err = prepareds.AddUdfPrepared(prepared, lock)
		if err != nil {
			return err
		}
	}

	return nil
}

/*
Inline UDFs.
Verify Metadata check (if any addition/drop index, scope/collections may trigger auto regenrate plan before first execution.
Also decides paln is part of transaction and delta tabe involved.
*/
func (this *opContext) VerifySubqueryPlans(expr expression.Expression, subqPlans *algebra.SubqueryPlans, lock bool) (errors.Error, bool) {
	var prepared *plan.Prepared
	prep := subqPlans.GetPrepared(lock)
	if prep != nil {
		prepared, _ = prep.(*plan.Prepared)
		if prepared != nil && !prepared.MetadataCheck() {
			return errors.NewPlanVerificationError("Subquery meta data check failed", nil), false
		}
	}

	verifyF := func(key *algebra.Select, options uint32, splan, isk interface{}) (errors.Error, bool) {
		var local bool
		var err errors.Error
		if qp, ok := splan.(*plan.QueryPlan); ok {
			err = qp.Verify(prepared)
		}

		if err == nil && isk != nil {
			for ks, _ := range isk.(map[string]bool) {
				if _, ok := this.deltaKeyspaces[ks]; ok {
					local = true
					break
				}
			}
		}
		return err, local
	}

	return subqPlans.ForEach(expr, uint32(0), lock, verifyF)
}

type inlineUdfEntry struct {
	expr     expression.Expression // UDF expression
	varNames []string              // argument names
}

/*
  Inline UDFs.
  First execution in the statement gets upto expression and store as part of the context and resuse.
  Any change UDF will not be reused. This gives consistent for each UDF execution.
  If any drop of collection/index will raise error and new statement will detect those.
*/

func (this *Context) GetInlineUdf(udf string) (expression.Expression, []string, bool) {
	this.queryMutex.RLock()
	e, ok := this.inlineUdfEntries[udf]
	this.queryMutex.RUnlock()
	if ok {
		return e.expr, e.varNames, ok
	} else {
		return nil, nil, false
	}

}

func (this *Context) SetInlineUdf(udf string, expr expression.Expression, varNames []string) {
	this.queryMutex.Lock()
	this.inlineUdfEntries[udf] = &inlineUdfEntry{expr, varNames}
	this.queryMutex.Unlock()
}

// Each subquery evaluated by an inline UDF has its own operators, and counts as this many additional nested calls: the limit of
// 1024 calls allows for 128 levels
const _INLINE_UDF_SUBQUERY_LEVELS = 7

// subquery evaluation

func (this *opContext) EvaluateSubquery(query *algebra.Select, parent value.Value) (value.Value, error) {

	var subplan, subplanIsks interface{}
	var err error
	planFound := false

	useCache := useSubqCachedResult(query)
	if useCache {
		subresults := this.getSubresults()
		subresult, ok := subresults.get(query)
		if ok {
			return subresult.(value.Value), nil
		}
	}

	subplans := this.GetSubqueryPlans(true)
	_, subplan, subplanIsks, planFound = subplans.Get(query, true)

	if !planFound && this.IsPrepared() {
		// MB-34749 make subquery plans a property of the prepared statement
		psubplans := this.prepared.GetSubqueryPlans(true)
		_, subplan, subplanIsks, planFound = psubplans.Get(query, true)
		if !planFound {
			persist := false
			mutex := psubplans.GetMutex()
			mutex.Lock()
			// check again, just in case somebody has done it while we were waiting
			_, subplan, subplanIsks, planFound = psubplans.Get(query, false)
			if !planFound {
				// a transaction plan is only used while its keyspaces have changes
				var deltaKeyspaces map[string]bool
				if this.prepared.IsTxPlan() {
					deltaKeyspaces = this.deltaKeyspaces
				}
				subplan, subplanIsks, err = this.SubqueryPlan(query, mutex, deltaKeyspaces, nil, nil, false)
				if err != nil {
					mutex.Unlock()
					return nil, err
				}
				planFound = true
				psubplans.Set(query, nil, subplan, subplanIsks, false)
				if subqp, ok := subplan.(*plan.QueryPlan); ok {
					subqp.Verify(this.prepared)
				}
				// if a subquery plan is newly generated for a prepared statement
				// (e.g. subquery plans not available when the prepared statement
				// was first generated, i.e. no plan stability at the time),
				// save the subquery plan
				persist = this.prepared.Persist() || this.IsPlanStabilityEnabled()
			}
			mutex.Unlock()
			// persist outside of the lock, marshalling of subquery plans acquires the same mutex
			if persist {
				err1 := prepareds.PersistSubqueryPlan(this.prepared, this.planStabilityMode)
				if err1 != nil {
					logging.Errorf("Plan Stability: error saving subquery plan for prepared statement %s: %v",
						this.prepared.Name(), err1)
				}
			}
		}
		if subplanIsks != nil {
			for ks, delta := range subplanIsks.(map[string]bool) {
				if _, ok := this.deltaKeyspaces[ks]; ok && !delta {
					planFound = false
					break
				}
			}
		}
		if !planFound && (this.prepared.Persist() || this.IsPlanStabilityEnabled()) {
			logging.Debugf("Plan Stability (mode %d): subquery plan not found. Prepared name(%s) persist(%t) subquery (%s)",
				this.GetPlanStabilityMode(), this.prepared.Name(), this.prepared.Persist(), query.String())
		}
	}

	if !planFound {
		// adhoc + transaction plans. mutex needed to handle max_parallelism
		_, subplan, subplanIsks, planFound = subplans.Get(query, true)
		if !planFound {
			mutex := subplans.GetMutex()
			mutex.Lock()
			// check again, just in case somebody has done it while we were waiting
			_, subplan, subplanIsks, planFound = subplans.Get(query, false)
			if !planFound {
				subplan, subplanIsks, err = this.SubqueryPlan(query, mutex, this.deltaKeyspaces,
					this.namedArgs, this.positionalArgs, false)
				if err != nil {
					mutex.Unlock()
					return nil, err
				}
				subplans.Set(query, nil, subplan, subplanIsks, false)
			}
			mutex.Unlock()
		}
	}

	var sequence *Sequence
	var collect *Collect
	var ok bool

	subExecTrees := this.getSubExecTrees()
	ops, opc, opsFound := subExecTrees.get(query)
	if opsFound {
		sequence = ops
		collect = opc
		ok = sequence.reopen(this.Context)
		if !ok {
			logging.Warna(func() string { return fmt.Sprintf("Failed to reopen: <ud>%v</ud>", query.String()) })

			// Since the tree cannot be re-opened - clean up the resources associated with it.
			// Do not use ANY references to the cleaned up sequence, collect operators after this Done() call
			// until the variables pointing to the cleanued up operators are re-assigned
			sequence.Done()
		}
	}
	if !ok {
		qp := subplan.(*plan.QueryPlan)
		// if any additional permissions need to be checked, check them now
		authErr := qp.Authorize(this.Context.Credentials())
		if authErr != nil {
			return nil, authErr
		}
		pipeline, err := Build(qp.PlanOp(), this.Context)
		if err != nil {
			// Generate our own error for this subquery, in addition to whatever the query above is doing.
			err1 := errors.NewSubqueryBuildError(err)
			this.Error(err1)
			return nil, err1
		}

		// Collect subquery results
		collect = NewCollect(plan.NewCollect(), this.Context)
		sequence = NewSequence(plan.NewSequence(), this.Context, pipeline, collect)
	}
	var track int32
	av, stashTracking := parent.(value.AnnotatedValue)
	if stashTracking {
		track = av.Stash()
	}

	this.Park(func(stop bool) {
		if stop {
			sequence.SendAction(_ACTION_STOP)
		} else {
			sequence.SendAction(_ACTION_PAUSE)
		}
	}, true)
	depth := this.IncInlineUdfDepth(0)
	if depth > 0 {
		depth += _INLINE_UDF_SUBQUERY_LEVELS
	}
	atomic.StoreInt32(&sequence.inlineUdfStart, int32(depth))
	sequence.RunOnce(this.Context, parent)

	// Await completion
	collect.waitComplete()
	this.Resume(true)

	results := collect.ValuesOnce()

	// mark execution tree for reuse if possible
	if collect.opState == _DONE {
		collect.opState = _COMPLETED
	}
	subExecTrees.set(query, sequence, collect)

	if stashTracking {
		check := int32(0)
		if a, ok := av.(interface{ RefCnt() int32 }); ok {
			check = a.RefCnt()
		}
		if track > check {
			av.Restore(track)
		}
	}

	// Cache results
	if useCache {
		subresults := this.getSubresults()
		subresults.set(query, results)
	}

	return results, nil
}

func useSubqCachedResult(query *algebra.Select) bool {
	return !query.IsCorrelated()
}

func (this *Context) DatastoreURL() string {
	return this.datastore.URL()
}

func (this *Context) getSubqueryTimes() interface{} {
	trees := this.contextSubExecTrees()
	if trees != nil {
		trees.mutex.RLock()
		times := make([]interface{}, 0, len(trees.entries))
		for q, e := range trees.entries {
			var t Operator

			switch len(e) {
			case 0:
				continue
			case 1:
				t = e[0].sequence
			default:
				for _, i := range e {
					if i.sequence == nil {
						continue
					}
					// Create ac opy of the first execution tree
					// accumulate all timing information into this copy
					// This handles the query executing & its execution plan being accessed concurrently from system:active_requests
					if t == nil {
						t = i.sequence.CustomizedCopy(true)
					}
					t.accrueTimes(i.sequence)
				}

			}
			if t == nil {
				continue
			}
			mq := q.String()
			mt, err := json.Marshal(t)
			if err == nil {
				times = append(times, map[string]interface{}{"subquery": mq, "correlated": q.IsCorrelated(),
					"executionTimings": value.NewValue(mt)})
			}
		}
		trees.mutex.RUnlock()
		if len(times) == 0 {
			return nil
		}
		return times
	}
	return nil
}

func (this *Context) getUdfStmtTimes() interface{} {

	trees := this.contextUdfStmtExecTrees()

	if trees != nil {
		trees.mutex.RLock()
		times := make([]interface{}, 0, len(trees.trees))

		for _, t := range trees.trees {
			et, err := json.Marshal(t.root)
			if err == nil {
				prof := map[string]interface{}{"statement": t.query, "function": t.funcKey, "executionTimings": value.NewValue(et)}
				times = append(times, prof)
			}
		}

		trees.mutex.RUnlock()

		if len(times) == 0 {
			return nil
		}

		return times
	}

	return nil
}

func (this *Context) done() {
	trees := this.contextSubExecTrees()
	if trees != nil {
		// Done() on a cached execution tree can block waiting for it to finish executing.
		// A subquery still in flight may itself need this same lock (subqueryArrayMap.get/set),
		// so the lock must not be held across the Done() calls below - MB-71026.
		trees.mutex.Lock()
		entries := trees.entries
		trees.entries = make(map[*algebra.Select][]subqueryEntry)
		trees.closed = true
		trees.mutex.Unlock()

		for _, e := range entries {
			for _, i := range e {
				if i.sequence != nil {
					i.sequence.Done()
				}
			}
		}
	}

	// clean up all cached execution trees from JS UDF execution
	udfs := this.contextUdfStmtExecTrees()
	if udfs != nil {
		// Same reasoning as above: don't hold the lock across the blocking Done() calls.
		udfs.mutex.Lock()
		udfTrees := udfs.trees
		udfs.trees = make([]*execTreeMapEntry, 0)
		udfs.closed = true
		udfs.mutex.Unlock()

		for _, t := range udfTrees {
			t.root.Done()
		}
	}
}

func (this *Context) getSubExecTrees() *subqueryArrayMap {
	subExecTrees := this.contextSubExecTrees()
	if subExecTrees != nil {
		return subExecTrees
	}
	return this.initSubExecTrees()
}

func (this *Context) initSubExecTrees() *subqueryArrayMap {
	this.queryMutex.Lock()
	defer this.queryMutex.Unlock()
	if this.subExecTrees == nil {
		this.subExecTrees = newSubqueryArrayMap()
	}
	return this.subExecTrees
}

func (this *Context) contextSubExecTrees() *subqueryArrayMap {
	this.queryMutex.RLock()
	defer this.queryMutex.RUnlock()
	return this.subExecTrees
}

// Context Subquery Plans
func (this *Context) GetSubqueryPlans(init bool) *algebra.SubqueryPlans {
	this.queryMutex.RLock()
	subqueryPlans := this.subqueryPlans
	this.queryMutex.RUnlock()

	if subqueryPlans == nil && init {
		this.queryMutex.Lock()
		subqueryPlans = this.subqueryPlans
		if subqueryPlans == nil {
			subqueryPlans = algebra.NewSubqueryPlans()
			this.subqueryPlans = subqueryPlans
		}
		this.queryMutex.Unlock()
	}
	return subqueryPlans
}

func (this *Context) getSubresults() *subqueryMap {
	subResults := this.contextSubresults()
	if subResults != nil {
		return subResults
	}
	return this.initSubresults()
}

func (this *Context) contextSubresults() *subqueryMap {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.subresults
}

func (this *Context) initSubresults() *subqueryMap {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	if this.subresults == nil {
		this.subresults = newSubqueryMap(false)
	}
	return this.subresults
}

// Synchronized map
type subqueryMap struct {
	mutex   sync.RWMutex
	entries map[*algebra.Select]interface{}
}

func newSubqueryMap(plan bool) *subqueryMap {
	rv := &subqueryMap{}
	rv.entries = make(map[*algebra.Select]interface{})
	return rv
}

func (this *subqueryMap) get(key *algebra.Select) (interface{}, bool) {
	this.mutex.RLock()
	rv, ok := this.entries[key]
	this.mutex.RUnlock()
	return rv, ok
}

func (this *subqueryMap) set(key *algebra.Select, value interface{}) {
	this.mutex.Lock()
	this.entries[key] = value
	this.mutex.Unlock()
}

type subqueryEntry struct {
	sequence *Sequence
	collect  *Collect
}

// since the same copy of a subquery may be running in parallel
// we instantiate as many execution trees as required, and collate
// the times at the end
// while an execution tree is in use, it is removed from the map
type subqueryArrayMap struct {
	mutex   sync.RWMutex
	entries map[*algebra.Select][]subqueryEntry
	closed  bool // set once the request's cleanup (Context.done()) has swept this cache - MB-71026
}

func newSubqueryArrayMap() *subqueryArrayMap {
	rv := &subqueryArrayMap{}
	rv.entries = make(map[*algebra.Select][]subqueryEntry)
	return rv
}

func (this *subqueryArrayMap) get(key *algebra.Select) (*Sequence, *Collect, bool) {
	this.mutex.Lock()
	if this.closed {
		this.mutex.Unlock()
		return nil, nil, false
	}
	e, ok := this.entries[key]
	if ok {
		for i, l := range e {
			// if we didn't manage to reopen the execution tree, the previous copies are there for profiling only
			if l.collect.opState == _PAUSED || l.collect.opState == _COMPLETED {
				this.entries[key] = append(e[:i], e[i+1:]...)
				this.mutex.Unlock()
				return l.sequence, l.collect, ok
			}
		}
	}
	this.mutex.Unlock()
	return nil, nil, false
}

func (this *subqueryArrayMap) set(key *algebra.Select, sequence *Sequence, collect *Collect) {
	this.mutex.Lock()
	if this.closed {
		// cleanup has already swept the cache and won't run again: this execution tree
		// finished too late to be picked up, so free it here instead of orphaning it - MB-71026
		this.mutex.Unlock()
		if sequence != nil {
			sequence.Done()
		}
		return
	}
	e := this.entries[key]
	if e == nil {
		e = []subqueryEntry{{sequence, collect}}
	} else {
		e = append(e, subqueryEntry{sequence, collect})
	}
	this.entries[key] = e
	this.mutex.Unlock()
}

// assertion checks

func (this *Context) assert(test bool, what string) bool {
	if test {
		return true
	}
	buf := make([]byte, 1<<16)
	n := runtime.Stack(buf, false)
	s := string(buf[0:n])
	var plan []byte
	if !this.prepared.Sensitive() {
		plan, _ = json.Marshal(this.prepared.Operator)
	}
	logging.Severef("assert failure: %v ", what)
	logging.Severef("request text:<ud>%v</ud> ", this.prepared.RedactedText())
	logging.Severef(" request plan: <ud>%s</ud> ", plan)
	logging.Severef("stack: %v", s)
	this.Abort(errors.NewExecutionInternalError(what))
	return false
}

func (this *Context) Recover(base *base) {
	err := recover()
	if err != nil {
		buf := make([]byte, 1<<16)
		n := runtime.Stack(buf, false)
		s := string(buf[0:n])
		stmt := "<ud>" + this.prepared.RedactedText() + "</ud>"
		qc := "<ud>" + this.queryContext + "</ud>"
		logging.Severef("panic: %v ", err, this)
		logging.Severef("request text: %v", stmt, this)
		logging.Severef("query context: %v", qc, this)
		logging.Severef("stack: %v", s, this)

		// TODO - this may very well be a duplicate, if the orchestrator is redirecting
		// the standard error to the same file as the log
		os.Stderr.WriteString(s)
		os.Stderr.Sync()

		event.Report(event.CRASH, event.ERROR, "error", err, "request-id", this.RequestId(),
			"statement", event.UpTo(stmt, 500), "query_context", event.UpTo(qc, 250), "stack", event.CompactStack(s, 2000))

		this.Abort(errors.NewExecutionPanicError(nil, fmt.Sprintf("Panic: %v", err)))

		// signal other operators that we are done, release resources
		if base != nil {
			base.release(this)
		}
	}
}

// contextless assert - for when we don't have a context!
// no statement text printend, but behaviour consistent with other asserts
func assert(test bool, what string) bool {
	if test {
		return true
	}
	buf := make([]byte, 1<<16)
	n := runtime.Stack(buf, false)
	s := string(buf[0:n])
	logging.Severef("assert failure: %v ", what)
	logging.Severef("stack: %v", s)
	return false
}

/*
The map entry for hash list in the context can be shared among all parallel instances
of an operator (e.g. Filter), and the same hash table can be shared since all instances
should have the same expression for the IN-list and we should have already checked that
the elements of the IN-list are "static".
*/
func (this *Context) GetInlistHash(in *expression.In) *expression.InlistHash {
	// avoid taking the lock if no IN-list hash is enabled
	if !this.inlistHashOn.Load() {
		return nil
	}
	this.inlistHashLock.RLock()
	ih := this.inlistHashMap[in]
	this.inlistHashLock.RUnlock()
	return ih
}

func (this *Context) EnableInlistHash(in *expression.In) {
	this.inlistHashLock.Lock()
	if this.inlistHashMap == nil {
		this.inlistHashMap = make(map[*expression.In]*expression.InlistHash, 4)
	}
	ih := this.inlistHashMap[in]
	if ih == nil {
		ih = expression.NewInlistHash()
		this.inlistHashMap[in] = ih
	}
	this.inlistHashOn.Store(true)
	this.inlistHashLock.Unlock()
	ih.EnableHash()
}

func (this *Context) RemoveInlistHash(in *expression.In) {
	this.inlistHashLock.Lock()
	if ih := this.inlistHashMap[in]; ih != nil {
		ih.DropHashTab()
		delete(this.inlistHashMap, in)
		if len(this.inlistHashMap) == 0 {
			this.inlistHashOn.Store(false)
		}
	}
	this.inlistHashLock.Unlock()
}

func (this *Context) SetAdvisor() {
	this.flags |= CONTEXT_IS_ADVISOR
}

func (this *Context) IsAdvisor() bool {
	return (this.flags & CONTEXT_IS_ADVISOR) != 0
}

func (this *Context) SetAdvise() {
	this.flags |= CONTEXT_IS_ADVISE
}

func (this *Context) UnsetAdvise() {
	this.flags &^= CONTEXT_IS_ADVISE
}

func (this *Context) IsAdvise() bool {
	return (this.flags & CONTEXT_IS_ADVISE) != 0
}

func (this *Context) SetAUS() {
	this.flags |= CONTEXT_IS_AUS
}

func (this *Context) IsAUS() bool {
	return (this.flags & CONTEXT_IS_AUS) != 0
}

func (this *Context) SetPreserveProjectionOrder(on bool) bool {
	prev := (this.flags & CONTEXT_PRESERVE_PROJECTION_ORDER) != 0
	if on {
		this.flags |= CONTEXT_PRESERVE_PROJECTION_ORDER
	} else {
		this.flags &^= CONTEXT_PRESERVE_PROJECTION_ORDER
	}
	return prev
}

func (this *Context) PreserveProjectionOrder() bool {
	return (this.flags & CONTEXT_PRESERVE_PROJECTION_ORDER) != 0
}

func (this *Context) SetTracked(t bool) {
	this.tracked = t
}

func (this *Context) IsTracked() bool {
	return this.tracked
}

func (this *Context) SetTenantCtx(ctx tenant.Context) {
	this.tenantCtx = ctx
}

func (this *Context) TenantCtx() tenant.Context {
	return this.tenantCtx
}

func (this *Context) TenantBucket() string {
	return tenant.Bucket(this.tenantCtx)
}

// Return the cached regex for the input operator only if the like pattern is unchanged
func (this *Context) GetLikeRegex(in *expression.Like, s string) *regexp.Regexp {
	this.mutex.RLock()
	if this.likeRegexMap == nil {
		this.mutex.RUnlock()
		return nil
	}
	e, ok := this.likeRegexMap[in]
	this.mutex.RUnlock()

	if ok && e.Orig == s {
		return e.Re
	}
	return nil
}

func (this *Context) CacheLikeRegex(in *expression.Like, s string, re *regexp.Regexp) {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	if this.likeRegexMap == nil {
		this.likeRegexMap = make(map[*expression.Like]*expression.LikeRegex, 4)
	}
	if _, ok := this.likeRegexMap[in]; !ok {
		this.likeRegexMap[in] = new(expression.LikeRegex)
	}
	this.likeRegexMap[in].Orig = s
	this.likeRegexMap[in].Re = re
}

func (this *Context) GetQueryVector(expr expression.Expression) *expression.QueryVector {
	if v, ok := this.queryVectors.Load(expr); ok {
		return v.(*expression.QueryVector)
	}
	return nil
}

func (this *Context) CacheQueryVector(expr expression.Expression, queryVec *expression.QueryVector) {
	this.queryVectors.Store(expr, queryVec)
}

func (this *Context) getBitFilter(alias, indexId string) (*BloomFilter, errors.Error) {
	if len(this.bitFilterMap) == 0 {
		return nil, nil
	}
	this.bitFilterLock.RLock()
	bft := this.bitFilterMap[alias]
	this.bitFilterLock.RUnlock()
	if bft == nil {
		return nil, nil
	}
	return bft.getBitFilter(indexId)
}

func (this *Context) setBitFilter(alias, indexId string, nTerms, nIndexes int, filter *BloomFilter) errors.Error {
	if this.bitFilterMap == nil {
		this.bitFilterLock.Lock()
		if this.bitFilterMap == nil {
			this.bitFilterMap = make(map[string]*BitFilterTerm, nTerms)
		}
		this.bitFilterLock.Unlock()
	}
	this.bitFilterLock.RLock()
	bft := this.bitFilterMap[alias]
	this.bitFilterLock.RUnlock()
	if bft == nil {
		this.bitFilterLock.Lock()
		bft = this.bitFilterMap[alias]
		if bft == nil {
			bft = newBitFilterTerm(nIndexes)
			this.bitFilterMap[alias] = bft
		}
		this.bitFilterLock.Unlock()
	}

	return bft.setBitFilter(indexId, filter)
}

func (this *Context) clearBitFilter(alias, idxId string) {
	if len(this.bitFilterMap) == 0 {
		return
	}
	this.bitFilterLock.RLock()
	bft := this.bitFilterMap[alias]
	this.bitFilterLock.RUnlock()
	if bft == nil {
		return
	}
	empty := bft.clearBitFilters(idxId)
	if empty {
		this.bitFilterLock.Lock()
		delete(this.bitFilterMap, alias)
		this.bitFilterLock.Unlock()
	}
}

func (this *Context) getExternalFilters(alias string) expression.Expression {
	if len(this.externalFilterMap) == 0 {
		return nil
	}
	this.externalFilterLock.RLock()
	eft := this.externalFilterMap[alias]
	this.externalFilterLock.RUnlock()
	if eft == nil {
		return nil
	}
	return eft.getExternalFilters()
}

func (this *Context) setExternalFilter(alias string, term expression.Expression, nTerms int, vals []interface{}) {
	if this.externalFilterMap == nil {
		this.externalFilterLock.Lock()
		if this.externalFilterMap == nil {
			this.externalFilterMap = make(map[string]*ExternalFilterTerms, nTerms)
		}
		this.externalFilterLock.Unlock()
	}
	this.externalFilterLock.RLock()
	eft := this.externalFilterMap[alias]
	this.externalFilterLock.RUnlock()
	if eft == nil {
		this.externalFilterLock.Lock()
		eft = this.externalFilterMap[alias]
		if eft == nil {
			eft = newExternalFilterTerms(nTerms)
			this.externalFilterMap[alias] = eft
		}
		this.externalFilterLock.Unlock()
	}
	eft.addTermValues(term, vals)
}

func (this *Context) clearExternalFilters(alias string) {
	if len(this.externalFilterMap) == 0 {
		return
	}
	this.externalFilterLock.RLock()
	eft := this.externalFilterMap[alias]
	this.externalFilterLock.RUnlock()
	if eft == nil {
		return
	}
	eft.clearExternalFilters()
	this.externalFilterLock.Lock()
	delete(this.externalFilterMap, alias)
	this.externalFilterLock.Unlock()
}

// the problem with this is it is effectively a limit on the size of an INSERT operation...
const _MIN_KEYS_TO_SKIP_SIZE = uint64(128 * util.MiB)

func (this *Context) SkipKey(key string) bool {
	_, found := this.keysToSkip.Load(key)
	return found
}

func (this *Context) AddKeyToSkip(key string) bool {
	_, loaded := this.keysToSkip.LoadOrStore(key, nil)
	if !loaded {
		if this.UseRequestQuota() {
			err := this.TrackValueSize(uint64(len(key)))
			if err != nil {
				this.Error(err)
				return false
			}
		} else {
			if this.keysToSkipMaxSize == 0 {
				this.keysToSkipMaxSize = this.AvailableMemory() / uint64(util.NumCPU())
				if this.keysToSkipMaxSize < _MIN_KEYS_TO_SKIP_SIZE {
					this.keysToSkipMaxSize = _MIN_KEYS_TO_SKIP_SIZE
				}
			}
			if atomic.AddUint64(&this.keysToSkipSize, uint64(len(key))) > this.keysToSkipMaxSize {
				this.Error(errors.NewExecutionKeyValidationSpaceError())
				return false
			}
		}
	}
	return true
}

func (this *Context) ReleaseSkipKeys() {
	if this.UseRequestQuota() {
		this.keysToSkip.Range(func(key, value interface{}) bool {
			this.ReleaseValueSize(uint64(len(key.(string))))
			return true
		})
	}
	this.keysToSkip = &sync.Map{}
	this.keysToSkipSize = 0
	this.keysToSkipMaxSize = 0
}

func (this *Context) SetPlanPreparedTime(time time.Time) {
	this.planPreparedTime = time
}

func (this *Context) PlanPreparedTime() time.Time {
	return this.planPreparedTime
}

func (this *Context) SetLogLevel(l logging.Level) {
	this.logLevel = l
}

func (this *Context) Loga(l logging.Level, f func() string) {
	if this.logLevel >= l {
		this.output.Loga(l, f)
	}
}

func (this *Context) Debuga(f func() string) {
	if this.logLevel >= logging.DEBUG {
		this.output.Loga(logging.DEBUG, f)
	}
}

func (this *Context) Tracea(f func() string) {
	if this.logLevel >= logging.TRACE {
		this.output.Loga(logging.TRACE, f)
	}
}

func (this *Context) Infoa(f func() string) {
	if this.logLevel >= logging.INFO {
		this.output.Loga(logging.INFO, f)
	}
}

func (this *Context) Warna(f func() string) {
	if this.logLevel >= logging.WARN {
		this.output.Loga(logging.WARN, f)
	}
}

func (this *Context) Errora(f func() string) {
	if this.logLevel >= logging.ERROR {
		this.output.Loga(logging.ERROR, f)
	}
}

func (this *Context) Severea(f func() string) {
	if this.logLevel >= logging.SEVERE {
		this.output.Loga(logging.SEVERE, f)
	}
}

func (this *Context) Fatala(f func() string) {
	if this.logLevel >= logging.FATAL {
		this.output.Loga(logging.FATAL, f)
	}
}

func (this *Context) Logf(l logging.Level, f string, args ...interface{}) {
	if this.logLevel >= l {
		this.output.Loga(l, func() string { return fmt.Sprintf(f, args...) })
	}
}

func (this *Context) Debugf(f string, args ...interface{}) {
	if this.logLevel >= logging.DEBUG {
		this.output.Loga(logging.DEBUG, func() string { return fmt.Sprintf(f, args...) })
	}
}

func (this *Context) Tracef(f string, args ...interface{}) {
	if this.logLevel >= logging.TRACE {
		this.output.Loga(logging.TRACE, func() string { return fmt.Sprintf(f, args...) })
	}
}

func (this *Context) Infof(f string, args ...interface{}) {
	if this.logLevel >= logging.INFO {
		this.output.Loga(logging.INFO, func() string { return fmt.Sprintf(f, args...) })
	}
}

func (this *Context) Warnf(f string, args ...interface{}) {
	if this.logLevel >= logging.WARN {
		this.output.Loga(logging.WARN, func() string { return fmt.Sprintf(f, args...) })
	}
}

func (this *Context) Errorf(f string, args ...interface{}) {
	if this.logLevel >= logging.ERROR {
		this.output.Loga(logging.ERROR, func() string { return fmt.Sprintf(f, args...) })
	}
}

func (this *Context) Severef(f string, args ...interface{}) {
	if this.logLevel >= logging.SEVERE {
		this.output.Loga(logging.SEVERE, func() string { return fmt.Sprintf(f, args...) })
	}
}

func (this *Context) Fatalf(f string, args ...interface{}) {
	if this.logLevel >= logging.FATAL {
		this.output.Loga(logging.FATAL, func() string { return fmt.Sprintf(f, args...) })
	}
}

func (this *Context) ErrorLimit() int {
	return this.output.GetErrorLimit()
}

func (this *Context) ErrorCount() int {
	return this.output.GetErrorCount()
}

// Exec Tree Map
// Key of this map is : (query_context + query statement)
// Used for storing execution trees of N1QL queries inside JS UDFs for profiling purposes
type udfExecTreeMap struct {
	mutex  sync.RWMutex
	trees  []*execTreeMapEntry
	closed bool // set once the request's cleanup (Context.done()) has swept this cache - MB-71026
}

// Execution Tree Map Entry
type execTreeMapEntry struct {
	root    Operator // Root Operator
	collRcv Operator // Collect or Receive Operator
	query   string   // query string
	funcKey string   // full path of UDF query is executed in
}

func newUdfStmtExecTreeMap() *udfExecTreeMap {
	rv := &udfExecTreeMap{}
	rv.trees = make([]*execTreeMapEntry, 0)
	return rv
}

func (this *udfExecTreeMap) set(funcKey string, query string, root Operator, collRcv Operator) {
	this.mutex.Lock()
	if this.closed {
		// cleanup has already swept the cache and won't run again: this execution tree
		// finished too late to be picked up, so free it here instead of orphaning it - MB-71026
		this.mutex.Unlock()
		if root != nil {
			root.Done()
		}
		return
	}
	entry := &execTreeMapEntry{
		funcKey: funcKey,
		query:   query,
		root:    root,
		collRcv: collRcv,
	}
	this.trees = append(this.trees, entry)
	this.mutex.Unlock()

}

func (this *Context) contextUdfStmtExecTrees() *udfExecTreeMap {
	this.queryMutex.RLock()
	rv := this.udfStmtExecTrees
	this.queryMutex.RUnlock()
	return rv
}

var phaseAggs = map[Phases]Phases{
	INDEX_SCAN_GSI:   INDEX_SCAN,
	INDEX_SCAN_FTS:   INDEX_SCAN,
	INDEX_SCAN_SEQ:   INDEX_SCAN,
	INDEX_SCAN_HVI:   INDEX_SCAN,
	INDEX_SCAN_CVI:   INDEX_SCAN,
	PRIMARY_SCAN_GSI: PRIMARY_SCAN,
	PRIMARY_SCAN_FTS: PRIMARY_SCAN,
	PRIMARY_SCAN_SEQ: PRIMARY_SCAN,
	FTS_SEARCH_SVI:   FTS_SEARCH,
}

var FunctionsPhaseCount = map[string]Phases{
	"vector_distance":        VECTOR_DISTANCE,
	"approx_vector_distance": APPROX_VECTOR_DISTANCE,
}

func (this *Context) DurationStyle() util.DurationStyle {
	return this.durationStyle
}

func (this *Context) SetDurationStyle(style util.DurationStyle) {
	this.durationStyle = style
}

func (this *Context) SetUserAgent(userAgent string) {
	this.userAgent = userAgent
}

func (this *Context) UserAgent() string {
	return this.userAgent
}

func (this *Context) SetRemoteAddr(remoteAddr string) {
	this.remoteAddr = remoteAddr
}

func (this *Context) RemoteAddr() string {
	return this.remoteAddr
}

func (this *Context) SetUsers(users string) {
	this.users = users
}

func (this *Context) Users() string {
	return this.users
}

func (this *Context) FormatDuration(d time.Duration) string {
	return util.FormatDuration(d, this.durationStyle)
}

func (this *Context) NextSequenceValue(name string) (int64, errors.Error) {
	v, e := sequences.NextSequenceValue(name)
	if e == nil && this.txContext != nil && this.txContext.TxValid() == nil {
		this.txContext.SetSequence(name, v)
	}
	return v, e
}

func (this *Context) PrevSequenceValue(name string) (int64, errors.Error) {
	if this.txContext != nil && this.txContext.TxValid() == nil {
		if v, ok := this.txContext.Sequence(name); ok {
			return v, nil
		}
	}
	v, e := sequences.PrevSequenceValue(name)
	return v, e
}

func (this *Context) IsFeatureEnabled(feat uint64) bool {
	return this.featureControls&feat == 0
}

func (this *Context) GetDsQueryContext() datastore.QueryContext {
	return this
}

func (this *Context) Pause(on bool) bool {
	if on {
		if atomic.LoadInt64(&this.pauseStart) != 0 {
			return false
		}
		this.pauseWg.Add(1)
		// don't need this to be atomic since worst case is one additional document it sent
		atomic.StoreInt64(&this.pauseStart, int64(util.Now()))
	} else {
		if atomic.LoadInt64(&this.pauseStart) == 0 {
			return false
		}
		start := atomic.SwapInt64(&this.pauseStart, 0)
		this.pauseWg.Done()
		this.AddPhaseTime(PIPELINE_PAUSED, util.Since(util.Time(start)))
	}
	return true
}

func (this *Context) checkPause(op *base) {
	if atomic.LoadInt64(&this.pauseStart) != 0 {
		phase := op.switchPhase(_PAUSETIME)
		this.pauseWg.Wait()
		op.switchPhase(phase)
	}
}

func (this *Context) LoadX509KeyPair(certFile, keyFile string, passPhrase []byte) (interface{}, error) {
	return ntls.LoadX509KeyPair(certFile, keyFile, passPhrase)
}

func (this *Context) GetActiveEncryptionKey(dt encryption.KeyDataType) (*encryption.EaRKey, errors.Error) {
	if dt.TypeName == "" {
		return nil, nil
	}

	this.keysMutex.RLock()
	key, ok := this.activeKeyInfo[dt]
	this.keysMutex.RUnlock()
	if ok {
		return key, nil
	}

	cbDs, ok := this.datastore.(datastore.CouchbaseDatastore)
	if !ok {
		return nil, nil
	}

	em := cbDs.EncryptionProvider()
	if em == nil {
		return nil, errors.NewEncryptionError(errors.E_NO_ENCRYPTION_MANAGER, nil)
	}

	var err errors.Error
	key, err = em.GetActiveKey(dt)
	if err != nil {
		return nil, err
	}

	this.keysMutex.Lock()
	// The map will not be nil as it initialized with capacity on Context creation
	this.activeKeyInfo[dt] = key
	this.keysMutex.Unlock()
	return key, nil
}

// plan stability
func (this *Context) GetPlanStabilityMode() settings.PlanStabilityMode {
	return this.planStabilityMode
}

func (this *Context) IsPlanStabilityEnabled() bool {
	return this.planStabilityMode == settings.PS_MODE_PREPARED_ONLY ||
		this.planStabilityMode == settings.PS_MODE_AD_HOC ||
		this.planStabilityMode == settings.PS_MODE_AD_HOC_READ_ONLY
}

func (this *Context) IsPlanStabilityDisabled() bool {
	return this.planStabilityMode == settings.PS_MODE_OFF
}

func (this *Context) IsPlanStabilityPreparedOnly() bool {
	return this.planStabilityMode == settings.PS_MODE_PREPARED_ONLY
}

func (this *Context) IsPlanStabilityAdHoc() bool {
	return this.planStabilityMode == settings.PS_MODE_AD_HOC
}

func (this *Context) IsPlanStabilityAdHocReadOnly() bool {
	return this.planStabilityMode == settings.PS_MODE_AD_HOC_READ_ONLY
}

func (this *Context) GetPlanStabilityErrorPolicy() settings.PlanStabilityErrorPolicy {
	return this.planStabilityErrorPolicy
}

func (this *Context) IsPlanStabilityErrorStrict() bool {
	return this.planStabilityErrorPolicy == settings.PS_ERROR_STRICT
}

func (this *Context) IsPlanStabilityErrorModerate() bool {
	return this.planStabilityErrorPolicy == settings.PS_ERROR_MODERATE
}

func (this *Context) IsPlanStabilityErrorFlexible() bool {
	return this.planStabilityErrorPolicy == settings.PS_ERROR_FLEXIBLE
}
