//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package server

import (
	sys_json "encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"

	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	atomic "github.com/couchbase/go-couchbase/platform"
	json "github.com/couchbase/go_json"
	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/execution"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/logging/event"
	"github.com/couchbase/query/natural"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/sanitizer"
	"github.com/couchbase/query/tenant"
	"github.com/couchbase/query/timestamp"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

type State int32

const (
	SUBMITTED State = iota
	PREPROCESSING
	RUNNING
	SUCCESS
	ERRORS
	COMPLETED
	STOPPED
	TIMEOUT
	CLOSED
	FATAL
	ABEND /* Changed from ABORTED to ABEND, flags that there was an internal error like panic */
)

var states = [...]string{
	"submitted",
	"pre-processing",
	"running",
	"success",
	"errors",
	"completed",
	"stopped",
	"timeout",
	"closed",
	"fatal",
	"aborted", // unchanged for backward compatibility, this is state string for ABEND
}

type Request interface {
	Id() RequestID
	ClientID() ClientContextID
	SetClientID(id string)
	Statement() string
	SetStatement(statement string)
	IncrementStatementCount()
	Natural() string
	SetNatural(natural string)
	SetNaturalContext(s string)
	NaturalContext() string
	SetNaturalConfig(v value.Value)
	NaturalConfig() value.Value
	SetNaturalRequestTokens(prompt, completion, total int)
	SetNaturalChatTokens(prompt, completion, total int)
	FmtNaturalRequestTokens() map[string]interface{}
	FmtNaturalChatTokens() map[string]interface{}
	SetNaturalCred(cred string)
	NaturalCred() string
	SetNaturalOrganizationId(orgId string)
	NaturalOrganizationId() string
	SetNaturalHint(hint string)
	NaturalHint() string
	SetNaturalStatement(algebra.Statement)
	NaturalStatement() algebra.Statement
	NaturalShowOnly() bool
	SetNaturalStatementExecuted(bool)
	NaturalStatementExecuted() bool
	SetNaturalOutput(n string)
	NaturalOutput() string
	SetNaturalVendor(vendor string)
	NaturalVendor() string
	SetNaturalModel(model string)
	NaturalModel() string
	SetNaturalAdvise(adv bool)
	NaturalAdvise() bool
	SetNaturalExplain(exp bool)
	NaturalExplain() bool
	SetNaturalUseKnowledge(use bool)
	NaturalUseKnowledge() bool
	SetNaturalBeginChat(beg bool)
	NaturalBeginChat() bool
	SetNaturalEndChat(end bool)
	NaturalEndChat() bool
	SetNaturalPauseChat(pause bool)
	NaturalPauseChat() bool
	SetNaturalResumeChat(bool)
	NaturalResumeChat() bool
	SetNaturalAlterChat(bool)
	NaturalAlterChat() bool
	SetNaturalChatTimeout(time.Duration)
	NaturalChatTimeout() time.Duration
	SetNaturalSummarize(value.Tristate)
	NaturalSummarize() value.Tristate
	SetNaturalChatId(chatId string)
	NaturalChatId() string
	Prepared() *plan.Prepared
	SetPrepared(prepared *plan.Prepared)
	Type() string
	SetType(string)
	SetAuditType(string)
	IsPrepare() bool
	SetIsPrepare(bool)
	NamedArgs() map[string]value.Value
	SetNamedArgs(args map[string]value.Value)
	PositionalArgs() value.Values
	SetPositionalArgs(args value.Values)
	Namespace() string
	SetNamespace(namespace string)
	Timeout() time.Duration
	SetTimeout(timeout time.Duration)
	SetTimer(*time.Timer)
	MaxParallelism() int
	SetMaxParallelism(maxParallelism int)
	ScanCap() int64
	SetScanCap(scanCap int64)
	PipelineCap() int64
	SetPipelineCap(pipelineCap int64)
	PipelineBatch() int
	SetPipelineBatch(pipelineBatch int)
	Readonly() value.Tristate
	SetReadonly(readonly value.Tristate)
	Metrics() value.Tristate
	SetMetrics(metrics value.Tristate)
	Signature() value.Tristate
	SetSignature(signature value.Tristate)
	Pretty() value.Tristate
	SetPretty(pretty value.Tristate)
	Controls() value.Tristate
	SetControls(controls value.Tristate)
	Profile() Profile
	SetProfile(p Profile)
	ScanConsistency() datastore.ScanConsistency
	SetScanConfiguration(consistency ScanConfiguration)
	OriginalScanConsistency() datastore.ScanConsistency
	SetScanConsistency(consistency datastore.ScanConsistency)
	ScanVectorSource() timestamp.ScanVectorSource
	IndexApiVersion() int
	SetIndexApiVersion(ver int)
	FeatureControls() uint64
	SetFeatureControls(controls uint64)
	AutoPrepare() value.Tristate
	SetAutoPrepare(a value.Tristate)
	AutoExecute() value.Tristate
	SetAutoExecute(a value.Tristate)
	SetQueryContext(s string)
	QueryContext() string
	UseFts() bool
	SetUseFts(a bool)
	UseCBO() bool
	SetUseCBO(useCBO bool)
	UseReplica() value.Tristate
	SetUseReplica(useReplica value.Tristate)
	MemoryQuota() uint64
	SetMemoryQuota(q uint64)
	UsedMemory() uint64
	TxId() string
	ProcessNatural() errors.Error
	SetTxId(s string)
	TxImplicit() bool
	SetTxImplicit(b bool)
	TxStmtNum() int64
	SetTxStmtNum(n int64)
	TxTimeout() time.Duration
	SetTxTimeout(d time.Duration)
	TxData() []byte
	SetTxData(b []byte)
	DurabilityLevel() datastore.DurabilityLevel
	SetDurabilityLevel(l datastore.DurabilityLevel)
	DurabilityTimeout() time.Duration
	SetDurabilityTimeout(d time.Duration)
	KvTimeout() time.Duration
	SetKvTimeout(d time.Duration)
	ScanReportWait() time.Duration
	SetScanReportWait(w time.Duration)
	AtrCollection() string
	SetAtrCollection(s string)
	NumAtrs() int
	SetNumAtrs(n int)
	PreserveExpiry() bool
	SetPreserveExpiry(a bool)
	ExecutionContext() *execution.Context
	SetExecutionContext(ctx *execution.Context)
	SetExecTime(time time.Time)
	RequestTime() time.Time
	ServiceTime() time.Time
	TransactionStartTime() time.Time
	SetTransactionStartTime(t time.Time)
	Output() execution.Output
	Servicing()
	Fail(err errors.Error)
	CompletedNaturalRequest(srvr *Server)
	Error(err errors.Error)
	Execute(server *Server, context *execution.Context, reqType string, signature value.Value, startTx bool)
	NotifyStop(stop execution.Operator)
	Failed(server *Server)
	Expire(state State, timeout time.Duration)
	SortCount() uint64
	State() State
	SetState(State)
	Halted() bool
	Credentials() *auth.Credentials
	SetCredentials(credentials *auth.Credentials)
	RemoteAddr() string
	SetRemoteAddr(remoteAddr string)
	UserAgent() string
	SetUserAgent(userAgent string)
	SetTimings(o execution.Operator)
	GetTimings() execution.Operator
	SetFmtTimings(e []byte)
	GetFmtTimings() []byte
	SetFmtOptimizerEstimates(e map[string]interface{})
	GetFmtOptimizerEstimates() map[string]interface{}
	IsAdHoc() bool
	SetErrorLimit(limit int)
	GetErrorLimit() int
	SetTracked()
	Tracked() bool
	SetTenantCtx(ctx tenant.Context)
	TenantCtx() tenant.Context
	SortProjection() bool
	ThrottleTime() time.Duration
	CpuTime() time.Duration
	IoTime() time.Duration
	WaitTime() time.Duration
	SetThrottleTime(d time.Duration)
	Alive() bool
	Loga(logging.Level, func() string)
	LogLevel() logging.Level

	setSleep() // internal methods for load control
	sleep()
	release()

	DurationStyle() util.DurationStyle
	SetDurationStyle(util.DurationStyle)

	SetAdmissionWaitTime(time.Duration)
	AdmissionWaitTime() time.Duration

	Sensitive() bool
	RedactedStatement() string
	FormattedRedactedNamedArgs() map[string]value.Value
	RedactedPositionalArgs() value.Values

	SessionMemory() uint64

	Halt(err errors.Error)

	Format(util.DurationStyle, bool, bool, bool) map[string]interface{}
	NaturalTime() time.Duration
}

type RequestID interface {
	String() string
}

type ClientContextID interface {
	IsValid() bool
	String() string
}

type ScanConsistency int

const (
	NOT_SET ScanConsistency = iota
	NOT_BOUNDED
	REQUEST_PLUS
	STATEMENT_PLUS
	AT_PLUS
	UNDEFINED_CONSISTENCY
)

type ScanConfiguration interface {
	ScanConsistency() datastore.ScanConsistency
	ScanWait() time.Duration
	ScanVectorSource() timestamp.ScanVectorSource
	SetScanConsistency(consistency datastore.ScanConsistency) interface{}
}

// API for tracking active requests
type ActiveRequests interface {

	// adds a request to the active queue
	Put(Request) errors.Error

	// processes a request
	Get(string, func(Request)) errors.Error

	// removes a request from the active queue / returns success
	Delete(string, bool, func(Request) bool) bool

	// request count
	Count() (int, errors.Error)

	// processes all requests
	// first function processes within lock (must be non blocking)
	// second function processes outside of a lock (can be blocking)
	// both return false if no more processing should be done
	ForEach(func(string, Request) bool, func() bool)

	// current active request server load
	Load() int
}

var actives ActiveRequests

func ActiveRequestsCount() (int, errors.Error) {
	if actives != nil {
		return actives.Count()
	}
	return 0, nil
}

func ActiveRequestsDelete(id string) bool {
	if actives != nil {
		return actives.Delete(id, true, nil)
	}
	return false
}

func ActiveRequestsDeleteFunc(id string, f func(Request) bool) bool {
	if actives != nil {
		return actives.Delete(id, true, f)
	}
	return false
}

func ActiveRequestsGet(id string, f func(Request)) errors.Error {
	if actives != nil {
		return actives.Get(id, f)
	}
	return nil
}

// IsRequestOwner reports whether userName (as returned by datastore.SystemReadUser) may access request:
// "" may access every request, any other user only requests whose first credential is theirs
func IsRequestOwner(request Request, userName string) bool {
	if userName == "" {
		return true
	}
	users := datastore.CredsArray(request.Credentials())
	return len(users) > 0 && userName == users[0]
}

func ActiveRequestsForEach(nonBlocking func(string, Request) bool, blocking func() bool) {
	if actives != nil {
		actives.ForEach(nonBlocking, blocking)
	}
}

func ActiveRequestsLoad() int {
	if actives != nil {
		return actives.Load()
	}
	return 0
}

func SetActives(ar ActiveRequests) {
	actives = ar
}

type BaseRequest struct {
	// Aligned ints need to be declared right at the top
	// of the struct to avoid alignment issues on x86 platforms
	usedMemory    atomic.AlignedUint64
	mutationCount atomic.AlignedUint64
	sortCount     atomic.AlignedUint64
	cpuTime       atomic.AlignedUint64
	ioTime        atomic.AlignedUint64
	waitTime      atomic.AlignedUint64
	phaseStats    [execution.PHASES]phaseStat
	tenantUnits   tenant.Services

	sync.RWMutex
	id                   requestIDImpl
	client_id            clientContextIDImpl
	statement            string
	redactedStatement    string
	prepared             *plan.Prepared
	reqType              string
	auditType            string // type for the audit of a statement that fails before reqType is set
	isPrepare            bool
	namedArgs            map[string]value.Value
	positionalArgs       value.Values
	namespace            string
	timeout              time.Duration
	timer                *time.Timer
	maxParallelism       int
	scanCap              int64
	pipelineCap          int64
	pipelineBatch        int
	readonly             value.Tristate
	signature            value.Tristate
	metrics              value.Tristate
	pretty               value.Tristate
	consistency          ScanConfiguration
	credentials          *auth.Credentials
	remoteAddr           string
	userAgent            string
	requestTime          time.Time
	serviceTime          time.Time
	execTime             time.Time
	transactionStartTime time.Time
	state                State
	abend                bool
	errorLimit           int
	errorCount           int
	duplicateErrorCount  int
	warningCount         int
	errors               []errors.Error
	warnings             []errors.Error
	stopGate             sync.WaitGroup
	servicerGate         sync.WaitGroup
	stopResult           chan bool          // stop consuming results
	stopExecute          chan bool          // stop executing request
	stopOperator         execution.Operator // notified when request execution stops
	timings              execution.Operator
	fmtTimings           []byte
	fmtEstimates         map[string]interface{}
	controls             value.Tristate
	profile              Profile
	indexApiVersion      int    // Index API version
	featureControls      uint64 // feature bit controls
	autoPrepare          value.Tristate
	autoExecute          value.Tristate
	useFts               bool
	useCBO               bool
	useReplica           value.Tristate
	queryContext         string
	memoryQuota          uint64
	txId                 string
	txImplicit           bool
	txStmtNum            int64
	txTimeout            time.Duration
	txData               []byte
	durabilityTimeout    time.Duration
	durabilityLevel      datastore.DurabilityLevel
	kvTimeout            time.Duration
	scanReportWait       time.Duration
	atrCollection        string
	numAtrs              int
	preserveExpiry       bool
	executionContext     *execution.Context
	resultCount          int64
	resultSize           int64
	serviceDuration      time.Duration
	totalDuration        time.Duration
	tracked              bool
	tenantCtx            tenant.Context
	sortProjection       bool
	throttleTime         time.Duration
	logLevel             logging.Level
	durationStyle        util.DurationStyle
	seqScanKeys          int64
	natural              string
	naturalCred          string
	naturalOrgId         string
	naturalConfig        value.Value
	naturalTokens        [3]int // this request's own LLM usage: prompt, completion, total
	naturalChatTokens    [3]int // running conversation total (chat only): prompt, completion, total
	naturalContext       string
	naturalHint          string
	naturalVendor        string
	naturalModel         string
	nlStatement          algebra.Statement
	nlShowOnly           bool
	nlStatementExecuted  bool
	nloutput             string
	nladvise             bool
	nlexplain            bool
	nlknowledge          bool
	nlchatid             string
	nlbeginchat          bool
	nlendchat            bool
	nlpausechat          bool
	nlresumechat         bool
	nlalterchat          bool
	nlchattimeout        time.Duration
	nlsummarize          value.Tristate

	// effectively temporary storage for the TRACE level request logging ahead of being included in completed_requests
	logContent []interface{}
}

type requestIDImpl struct {
	id string
}

type phaseStat struct {
	count     atomic.AlignedUint64
	operators atomic.AlignedUint64
	duration  atomic.AlignedUint64
}

// requestIDImpl implements the RequestID interface
func (r *requestIDImpl) String() string {
	return r.id
}

type clientContextIDImpl struct {
	id string
}

func (this *clientContextIDImpl) IsValid() bool {
	return len(this.id) > 0
}

func (this *clientContextIDImpl) String() string {
	return this.id
}

func NewBaseRequest(rv *BaseRequest) {
	rv.timeout = -1
	rv.txTimeout = datastore.DEF_TXTIMEOUT
	rv.state = SUBMITTED
	rv.abend = false
	rv.stopResult = make(chan bool, 1)
	rv.stopExecute = make(chan bool, 1)
	rv.metrics = value.NONE
	rv.pretty = value.NONE
	rv.readonly = value.NONE
	rv.signature = value.NONE
	rv.profile = ProfUnset
	rv.controls = value.NONE
	rv.autoPrepare = value.NONE
	rv.indexApiVersion = util.GetMaxIndexAPI()
	rv.featureControls = util.GetN1qlFeatureControl()
	rv.id.id, _ = util.UUIDV4()
	rv.client_id.id = ""
	rv.SetMaxParallelism(1)
	rv.useCBO = util.GetUseCBO()
	rv.useReplica = value.NONE
	rv.durabilityTimeout = datastore.DEF_DURABILITY_TIMEOUT
	rv.kvTimeout = datastore.DEF_KVTIMEOUT
	rv.scanReportWait = time.Duration(0)
	rv.durabilityLevel = datastore.DL_UNSET
	rv.errorLimit = -1
	rv.durationStyle = util.DEFAULT
}

func (this *BaseRequest) SetRequestTime(time time.Time) {
	this.requestTime = time
}

func (this *BaseRequest) SetExecTime(time time.Time) {
	this.execTime = time
}

func (this *BaseRequest) SetTimer(timer *time.Timer) {
	this.timer = timer
}

func (this *BaseRequest) Id() RequestID {
	return &this.id
}

func (this *BaseRequest) ClientID() ClientContextID {
	return &this.client_id
}

func (this *BaseRequest) SetClientID(id string) {
	this.client_id.id = id
}

func (this *BaseRequest) Statement() string {
	return this.statement
}

func (this *BaseRequest) RedactedStatement() string {
	if len(this.statement) == 0 || !this.Sensitive() {
		return this.statement
	}
	if this.notParsed() {
		return util.RedactUnparsedStatement(this.statement) // not kept: it may still be parsed
	}
	if len(this.redactedStatement) > 0 {
		return this.redactedStatement
	}

	this.redactedStatement = redactUserStatement(this.reqType, this.statement)
	return this.redactedStatement
}

// Whether the statement could not be parsed, or isn't parsed yet. The type is set later, and never for
// a PREPARE; the audit type is set once it is parsed.
func (this *BaseRequest) notParsed() bool {
	return this.reqType == "" && this.auditType == "" && this.Prepared() == nil
}

// A syntax error quotes the text of the statement where it was found
var _SYNTAX_ERROR_TEXT = regexp.MustCompile(`(?s), (near '|at: ).*`)

func redactSyntaxError(obj map[string]interface{}) {
	for k, v := range obj {
		if text, ok := v.(string); ok && k != "caller" {
			obj[k] = _SYNTAX_ERROR_TEXT.ReplaceAllString(text, ", near ****")
		}
	}
}

// For the text of a sensitive request. It isn't known where the password is if the statement could not be parsed, or if the
// statement is in a string (an argument of a function).
func redactUserStatement(reqType string, statement string) string {
	return util.RedactSensitiveStatement(statement, reqType == "" || reqType == "EXECUTE_FUNCTION" ||
		reqType == "EXPLAIN" || reqType == "ADVISE")
}

// An argument may be the text of a statement
func SensitiveArg(v value.Value) bool {
	if v == nil || v.Type() != value.STRING {
		return false
	}
	text, ok := v.Actual().(string)
	return ok && util.IsSensitiveStatement(text)
}

// Whether the request may have a password
func (this *BaseRequest) Sensitive() bool {
	if util.IsSensitive(this.reqType, this.statement) {
		return true
	}
	switch this.reqType {
	case "", "PREPARE", "EXPLAIN", "ADVISE", "EXECUTE_FUNCTION":
		prep := this.Prepared()
		return prep != nil && prep.Sensitive()
	}
	return false
}

func (this *BaseRequest) SetStatement(statement string) {
	this.statement = statement
}

func (this *BaseRequest) Prepared() *plan.Prepared {
	return this.prepared
}

func (this *BaseRequest) Type() string {
	return this.reqType
}

func (this *BaseRequest) IsPrepare() bool {
	return this.isPrepare
}

var REDACTED_VALUE = value.NewValue(map[string]interface{}{"redacted": true})

func IsSpecialNamedParam(param string) bool {
	return len(param) > 2 && param[0] == '_' && param[len(param)-1] == '_'
}

func (this *BaseRequest) NamedArgs() map[string]value.Value {
	return this.namedArgs
}

var _REDACTED_VALUE = value.NewValue(map[string]interface{}{"redacted": true})

func (this *BaseRequest) FormattedRedactedNamedArgs() map[string]value.Value {

	if !this.Sensitive() {
		prependedNamedArgs := make(map[string]value.Value, len(this.namedArgs))

		for k, v := range this.namedArgs {
			if IsSpecialNamedParam(k) || SensitiveArg(v) {
				prependedNamedArgs["$"+k] = REDACTED_VALUE
			} else {
				prependedNamedArgs["$"+k] = v
			}
		}
		return prependedNamedArgs
	}

	rv := make(map[string]value.Value, len(this.namedArgs))
	for k, _ := range this.namedArgs {
		rv[k] = _REDACTED_VALUE
	}
	return rv
}

func (this *BaseRequest) SetNamedArgs(args map[string]value.Value) {
	this.namedArgs = args
}

func (this *BaseRequest) PositionalArgs() value.Values {
	return this.positionalArgs
}

func (this *BaseRequest) RedactedPositionalArgs() value.Values {
	sensitive := this.Sensitive()
	if !sensitive && !slices.ContainsFunc(this.positionalArgs, SensitiveArg) {
		return this.positionalArgs
	}
	rv := make(value.Values, len(this.positionalArgs))
	for i, v := range this.positionalArgs {
		if sensitive || SensitiveArg(v) {
			rv[i] = _REDACTED_VALUE
		} else {
			rv[i] = v
		}
	}
	return rv
}

func (this *BaseRequest) SetPositionalArgs(args value.Values) {
	this.positionalArgs = args
}

func (this *BaseRequest) Namespace() string {
	return this.namespace
}

func (this *BaseRequest) SetNamespace(namespace string) {
	this.namespace = namespace
}

func (this *BaseRequest) Timeout() time.Duration {
	return this.timeout
}

func (this *BaseRequest) SetTimeout(timeout time.Duration) {
	this.timeout = timeout
}

func (this *BaseRequest) MaxParallelism() int {
	return this.maxParallelism
}

func (this *BaseRequest) SetMaxParallelism(maxParallelism int) {
	if maxParallelism <= 0 {
		maxParallelism = util.NumCPU()
	}
	this.maxParallelism = maxParallelism
}

func (this *BaseRequest) ScanCap() int64 {
	return this.scanCap
}

func (this *BaseRequest) SetScanCap(scanCap int64) {
	this.scanCap = scanCap
}

func (this *BaseRequest) PipelineCap() int64 {
	return this.pipelineCap
}

func (this *BaseRequest) SetPipelineCap(pipelineCap int64) {
	this.pipelineCap = pipelineCap
}

func (this *BaseRequest) PipelineBatch() int {
	return this.pipelineBatch
}

func (this *BaseRequest) SetPipelineBatch(pipelineBatch int) {
	this.pipelineBatch = pipelineBatch
}

func (this *BaseRequest) Readonly() value.Tristate {
	return this.readonly
}

func (this *BaseRequest) SetReadonly(readonly value.Tristate) {
	this.readonly = readonly
}

func (this *BaseRequest) Signature() value.Tristate {
	return this.signature
}

func (this *BaseRequest) SetSignature(signature value.Tristate) {
	this.signature = signature
}

func (this *BaseRequest) Metrics() value.Tristate {
	return this.metrics
}

func (this *BaseRequest) SetMetrics(metrics value.Tristate) {
	this.metrics = metrics
}

func (this *BaseRequest) Pretty() value.Tristate {
	return this.pretty
}

func (this *BaseRequest) SetPretty(pretty value.Tristate) {
	this.pretty = pretty
}

func (this *BaseRequest) OriginalScanConsistency() datastore.ScanConsistency {
	if this.consistency == nil {
		return datastore.NOT_SET
	}
	return this.consistency.ScanConsistency()
}

func (this *BaseRequest) SetScanConsistency(consistency datastore.ScanConsistency) {
	this.consistency = this.consistency.SetScanConsistency(consistency).(ScanConfiguration)
}

func (this *BaseRequest) ScanConsistency() datastore.ScanConsistency {
	consistency := this.OriginalScanConsistency()
	if consistency == datastore.NOT_SET {
		consistency = datastore.UNBOUNDED
	}
	return consistency
}

func (this *BaseRequest) SetScanConfiguration(consistency ScanConfiguration) {
	this.consistency = consistency
}

func (this *BaseRequest) ScanVectorSource() timestamp.ScanVectorSource {
	if this.consistency == nil {
		return nil
	}
	return this.consistency.ScanVectorSource()
}

func (this *BaseRequest) RequestTime() time.Time {
	return this.requestTime
}

func (this *BaseRequest) ServiceTime() time.Time {
	return this.serviceTime
}

func (this *BaseRequest) ExecTime() time.Time {
	return this.execTime
}

func (this *BaseRequest) TransactionStartTime() time.Time {
	return this.transactionStartTime
}

func (this *BaseRequest) SetTransactionStartTime(t time.Time) {
	this.transactionStartTime = t
}

func (this *BaseRequest) SetPrepared(prepared *plan.Prepared) {
	this.Lock()
	defer this.Unlock()
	this.prepared = prepared
}

func (this *BaseRequest) SetType(reqType string) {
	this.Lock()
	defer this.Unlock()
	this.reqType = reqType
}

func (this *BaseRequest) SetAuditType(auditType string) {
	this.Lock()
	defer this.Unlock()
	this.auditType = auditType
}

func (this *BaseRequest) SetIsPrepare(ip bool) {
	this.Lock()
	defer this.Unlock()
	this.isPrepare = ip
}

func (this *BaseRequest) SetState(state State) {
	this.Lock()
	defer this.Unlock()

	// Once we transition to TIMEOUT or CLOSE, we don't transition
	// to STOPPED or COMPLETED to allow the request to close
	// gracefully on timeout or network errors and report the
	// right state. Ditto for FATAL.
	if this.state == FATAL ||
		((this.state == TIMEOUT || this.state == CLOSED || this.state == STOPPED) &&
			(state == STOPPED || state == COMPLETED)) {
		return
	}
	this.state = state
}

func (this *BaseRequest) State() State {
	this.RLock()
	defer this.RUnlock()
	if this.abend {
		return ABEND
	}
	return this.state
}

func (this State) StateName() string {
	return states[int(this)]
}

func (this *BaseRequest) Halted() bool {

	// we purposly do not take the lock
	// as this is used repeatedly in Execution()
	// if we mistakenly report the State as RUNNING,
	// we'll catch the right state in other places...
	state := State(atomic.LoadInt32((*int32)(&this.state)))
	return state != RUNNING && state != SUBMITTED && state != PREPROCESSING
}

func (this *BaseRequest) Credentials() *auth.Credentials {
	return this.credentials
}

func (this *BaseRequest) SetCredentials(credentials *auth.Credentials) {
	this.credentials = credentials
}

func (this *BaseRequest) RemoteAddr() string {
	return this.remoteAddr
}

func (this *BaseRequest) SetRemoteAddr(remoteAddr string) {
	this.remoteAddr = remoteAddr
}

func (this *BaseRequest) UserAgent() string {
	return this.userAgent
}

func (this *BaseRequest) SetUserAgent(userAgent string) {
	this.userAgent = userAgent
}

func (this *BaseRequest) SetServiceTime() {
	this.serviceTime = time.Now()
}

func (this *BaseRequest) Servicing() {
	this.serviceTime = time.Now()
	this.state = RUNNING
}

func (this *BaseRequest) Fatal(err errors.Error) {
	this.Error(err)
	this.Stop(FATAL)
}

func (this *BaseRequest) Abort(err errors.Error) {
	this.abend = true
	this.Error(err)
	this.Stop(FATAL)
}

func (this *BaseRequest) SetErrorLimit(limit int) {
	if limit < 0 {
		limit = 0
	}
	this.errorLimit = limit
}

func (this *BaseRequest) GetErrorLimit() int {
	return this.errorLimit
}

func (this *BaseRequest) GetErrorCount() int {
	return this.errorCount
}

func (this *BaseRequest) GetWarningCount() int {
	return this.warningCount
}

func (this *BaseRequest) Error(err errors.Error) {
	if err.Level() == errors.WARNING {
		this.Warning(err)
		return
	}

	this.Lock()
	if err.Level() == errors.EXCEPTION {
		this.errors = append(this.errors, err)
		this.errorCount++
		this.Unlock()
		this.Stop(FATAL)
		return
	}

	if this.errorLimit > 0 && this.errorCount+this.duplicateErrorCount >= this.errorLimit {
		this.errors = append(this.errors,
			errors.NewErrorLimit(this.errorLimit, this.errorCount, this.duplicateErrorCount, this.MutationCount()))
		this.errorCount++
		this.Unlock()
		this.Stop(FATAL)
		return
	}
	this.addErrorLOCKED(err)
	this.Unlock()
}

func (this *BaseRequest) addErrorLOCKED(err errors.Error) {
	// don't add duplicate errors
	for _, e := range this.errors {
		if err.Code() != 0 && err.Code() == e.Code() && err.Error() == e.Error() {
			e.Repeat()
			this.duplicateErrorCount++
			return
		}
	}
	this.errors = append(this.errors, err)
	this.errorCount++
}

func (this *BaseRequest) Warning(wrn errors.Error) {
	this.Lock()
	this.addWarningLOCKED(wrn)
	this.Unlock()
}

func (this *BaseRequest) addWarningLOCKED(wrn errors.Error) {
	// de-duplicate warnings
	if wrn.OnceOnly() {
		for _, w := range this.warnings {
			if wrn.Code() == w.Code() && wrn.Error() == w.Error() {
				w.Repeat()
				return
			}
		}
	}
	this.warnings = append(this.warnings, wrn)
	this.warningCount++
}

func (this *BaseRequest) AddMutationCount(i uint64) {
	atomic.AddUint64(&this.mutationCount, i)
}

func (this *BaseRequest) MutationCount() uint64 {
	return atomic.LoadUint64(&this.mutationCount)
}

func (this *BaseRequest) SetSortCount(i uint64) {
	atomic.StoreUint64(&this.sortCount, i)
}

func (this *BaseRequest) SortCount() uint64 {
	return atomic.LoadUint64(&this.sortCount)
}

func (this *BaseRequest) AddPhaseCount(p execution.Phases, c uint64) {
	atomic.AddUint64(&this.phaseStats[p].count, c)
}

func (this *BaseRequest) PhaseCount(p execution.Phases) uint64 {
	return uint64(this.phaseStats[p].count)
}

func (this *BaseRequest) FmtPhaseCounts() map[string]interface{} {
	var p map[string]interface{} = nil

	// Use simple iteration rather than a range clause to avoid a spurious data race report. MB-20692
	nr := len(this.phaseStats)
	for i := 0; i < nr; i++ {
		count := atomic.LoadUint64(&this.phaseStats[i].count)
		if count > 0 {
			if p == nil {
				p = make(map[string]interface{}, execution.PHASES)
			}
			p[execution.Phases(i).String()] = count
		}
	}
	return p
}

func (this *BaseRequest) AddPhaseOperator(p execution.Phases) {
	atomic.AddUint64(&this.phaseStats[p].operators, 1)
}

func (this *BaseRequest) PhaseOperator(p execution.Phases) uint64 {
	return uint64(this.phaseStats[p].operators)
}

func (this *BaseRequest) FmtPhaseOperators() map[string]interface{} {
	var p map[string]interface{} = nil

	// Use simple iteration rather than a range clause to avoid a spurious data race report. MB-20692
	nr := len(this.phaseStats)
	for i := 0; i < nr; i++ {
		operators := atomic.LoadUint64(&this.phaseStats[i].operators)
		if operators > 0 {
			if p == nil {
				p = make(map[string]interface{}, execution.PHASES)
			}
			p[execution.Phases(i).String()] = operators
		}
	}
	return p
}

func (this *BaseRequest) AddPhaseTime(p execution.Phases, duration time.Duration) {
	atomic.AddUint64(&this.phaseStats[p].duration, uint64(duration))
}

func (this *BaseRequest) FmtPhaseTimes(style util.DurationStyle) map[string]interface{} {
	var p map[string]interface{} = nil

	// Use simple iteration rather than a range clause to avoid a spurious data race report. MB-20692
	nr := len(this.phaseStats)
	for i := 0; i < nr; i++ {
		duration := atomic.LoadUint64(&this.phaseStats[i].duration)
		if duration > 0 {
			if p == nil {
				p = make(map[string]interface{}, execution.PHASES)
			}
			p[execution.Phases(i).String()] = util.FormatDuration(time.Duration(duration), style)
		}
	}
	return p
}

func (this *BaseRequest) RawPhaseTimes() map[string]interface{} {
	var p map[string]interface{} = nil

	nr := len(this.phaseStats)
	for i := 0; i < nr; i++ {
		duration := atomic.LoadUint64(&this.phaseStats[i].duration)
		if duration > 0 {
			if p == nil {
				p = make(map[string]interface{},
					execution.PHASES)
			}
			p[execution.Phases(i).String()] = time.Duration(duration)
		}
	}
	return p
}

func (this *BaseRequest) FmtOptimizerEstimates(op execution.Operator) map[string]interface{} {
	var p map[string]interface{} = nil

	if op != nil {
		planOp := op.PlanOp()
		if planOp != nil && planOp.Cost() > 0.0 && planOp.Cardinality() > 0.0 {
			p = make(map[string]interface{}, 2)
			p["cost"] = planOp.Cost()
			p["cardinality"] = planOp.Cardinality()
		}
	}

	return p
}

func (this *BaseRequest) AddTenantUnits(s tenant.Service, cu tenant.Unit) {
	tenant.AddUnit(&this.tenantUnits[s], cu)
}

func (this *BaseRequest) GetTenantUnits(s tenant.Service) tenant.Unit {
	return this.tenantUnits[s]
}

func (this *BaseRequest) TenantUnits() tenant.Services {
	return this.tenantUnits
}

func (this *BaseRequest) AddCpuTime(duration time.Duration) {
	atomic.AddUint64(&(this.cpuTime), uint64(duration))
}

func (this *BaseRequest) CpuTime() time.Duration {
	return time.Duration(this.cpuTime)
}

func (this *BaseRequest) AddIoTime(duration time.Duration) {
	atomic.AddUint64(&(this.ioTime), uint64(duration))
}

func (this *BaseRequest) IoTime() time.Duration {
	return time.Duration(this.ioTime)
}

func (this *BaseRequest) AddWaitTime(duration time.Duration) {
	atomic.AddUint64(&(this.waitTime), uint64(duration))
}

func (this *BaseRequest) WaitTime() time.Duration {
	return time.Duration(this.waitTime)
}

func (this *BaseRequest) TrackMemory(size uint64) {
	util.TestAndSetUint64(&this.usedMemory, size,
		func(old, new uint64) bool { return old < new }, 1)
}

func (this *BaseRequest) UsedMemory() uint64 {
	return uint64(this.usedMemory)
}

func (this *BaseRequest) SetTimings(o execution.Operator) {
	this.timings = o
}

func (this *BaseRequest) GetTimings() execution.Operator {
	return this.timings
}

// The execution tree of a request, marshalled on demand.
//
// system:active_requests and /admin/active_requests report on requests other than the one doing
// the reporting, and do so from a different goroutine: the request being reported on can complete
// at any moment, cleaning up its execution tree and returning its operators to their pools, so a
// concurrent marshal can fault on memory that is being torn down underneath it.
// There is no contention to speak of on this path and the plan is best effort reporting rather
// than something the request depends on, so rather than synchronise the whole execution tree
// against its own cleanup, the fault is contained here and the plan reported as null.
type requestPlan struct {
	id      string
	timings execution.Operator
}

func (this *requestPlan) MarshalJSON() (b []byte, err error) {

	// the tree can be cleaned up while it is being walked: returning an error leaves the caller
	// with a null plan, which beats aborting the request that is doing the reporting
	defer func() {
		if e := recover(); e != nil {
			b = nil
			err = fmt.Errorf("execution tree cleaned up whilst marshalling: %v", e)
			logPlanCleanedUp(this.id, e)
		}
	}()

	return json.Marshal(this.timings)
}

func logPlanCleanedUp(id string, e interface{}) {
	logging.Debugf("Execution tree of request %v cleaned up whilst gathering its plan: %v", id, e)
}

// Gathers a request's plan and optimizer estimates on behalf of another request.
// The plan is marshalled lazily - and only if it is actually projected - but is protected against
// the execution tree being cleaned up in the meantime; the estimates are gathered now, so they
// need the same protection here.
// Both are nil if the request has no execution tree, or if it was cleaned up whilst gathering.
func RequestPlan(request Request) (value.Value, map[string]interface{}) {
	return gatherRequestPlan(request.Id().String(), request.GetTimings(),
		func(op execution.Operator) map[string]interface{} { return request.Output().FmtOptimizerEstimates(op) })
}

// The estimates are gathered through a function so that whichever way the caller reaches them -
// Output() for a foreign request, the request itself when formatting - is resolved inside the
// guarded region, along with the walk of the tree they are gathered from.
func gatherRequestPlan(id string, timings execution.Operator,
	fmtEstimates func(execution.Operator) map[string]interface{}) (plan value.Value, estimates map[string]interface{}) {

	if timings == nil {
		return nil, nil
	}

	defer func() {
		if e := recover(); e != nil {
			plan = nil
			estimates = nil
			logPlanCleanedUp(id, e)
		}
	}()

	estimates = fmtEstimates(timings)
	return value.NewMarshalledValue(&requestPlan{id: id, timings: timings}), estimates
}

func (this *BaseRequest) SetFmtTimings(t []byte) {
	this.fmtTimings = t
}

func (this *BaseRequest) GetFmtTimings() []byte {
	return this.fmtTimings
}

func (this *BaseRequest) SetFmtOptimizerEstimates(e map[string]interface{}) {
	this.fmtEstimates = e
}

func (this *BaseRequest) GetFmtOptimizerEstimates() map[string]interface{} {
	return this.fmtEstimates
}

func (this *BaseRequest) SetControls(c value.Tristate) {
	this.controls = c
}

func (this *BaseRequest) Controls() value.Tristate {
	return this.controls
}

func (this *BaseRequest) SetProfile(p Profile) {
	this.profile = p
}

func (this *BaseRequest) Profile() Profile {
	return this.profile
}

func (this *BaseRequest) SetIndexApiVersion(ver int) {
	// By default this.indexApiVersion is Server level. request level needs to be lessthan server level
	if ver < this.indexApiVersion {
		this.indexApiVersion = ver
	}
}

func (this *BaseRequest) IndexApiVersion() int {
	return this.indexApiVersion
}

func (this *BaseRequest) SetFeatureControls(controls uint64) {
	// By default this.featureControls is Server level. request level can only turn off server level
	this.featureControls = this.featureControls | controls
}

func (this *BaseRequest) FeatureControls() uint64 {
	return this.featureControls
}

func (this *BaseRequest) SetAutoPrepare(a value.Tristate) {
	this.autoPrepare = a
}

func (this *BaseRequest) AutoPrepare() value.Tristate {
	return this.autoPrepare
}

func (this *BaseRequest) SetAutoExecute(a value.Tristate) {
	this.autoExecute = a
}

func (this *BaseRequest) AutoExecute() value.Tristate {
	return this.autoExecute
}

func (this *BaseRequest) SetUseFts(a bool) {
	this.useFts = a
}

func (this *BaseRequest) UseFts() bool {
	return this.useFts && util.IsFeatureEnabled(this.featureControls, util.N1QL_FLEXINDEX)
}

func (this *BaseRequest) SetMemoryQuota(q uint64) {
	this.memoryQuota = q
}

func (this *BaseRequest) MemoryQuota() uint64 {
	return this.memoryQuota
}

func (this *BaseRequest) SetQueryContext(s string) {
	this.queryContext = s
}

func (this *BaseRequest) QueryContext() string {
	return this.queryContext
}

func (this *BaseRequest) UseCBO() bool {
	return this.useCBO && util.IsFeatureEnabled(this.featureControls, util.N1QL_CBO)
}

func (this *BaseRequest) SetUseCBO(useCBO bool) {
	// use-cbo can only be set at request level if it is not turned off in n1ql-feat-ctrl
	if util.IsFeatureEnabled(this.featureControls, util.N1QL_CBO) {
		this.useCBO = useCBO
	}
}

func (this *BaseRequest) UseReplica() value.Tristate {
	return this.useReplica
}

func (this *BaseRequest) SetUseReplica(useReplica value.Tristate) {
	this.useReplica = useReplica
}

func (this *BaseRequest) SetTxId(s string) {
	this.txId = s
}

func (this *BaseRequest) TxId() string {
	return this.txId
}

func (this *BaseRequest) SetTxImplicit(b bool) {
	this.txImplicit = b
}

func (this *BaseRequest) TxImplicit() bool {
	if this.txId == "" {
		return this.txImplicit
	}
	return false
}

func (this *BaseRequest) SetTxStmtNum(n int64) {
	this.txStmtNum = n
}

func (this *BaseRequest) TxStmtNum() int64 {
	return this.txStmtNum
}

func (this *BaseRequest) SetTxTimeout(d time.Duration) {
	if d > 0 {
		this.txTimeout = d
	}
}

func (this *BaseRequest) TxTimeout() time.Duration {
	return this.txTimeout
}

func (this *BaseRequest) SetTxData(b []byte) {
	this.txData = b
}

func (this *BaseRequest) TxData() []byte {
	return this.txData
}

func (this *BaseRequest) SetDurabilityLevel(l datastore.DurabilityLevel) {
	this.durabilityLevel = l
}

func (this *BaseRequest) DurabilityLevel() datastore.DurabilityLevel {
	return this.durabilityLevel
}

func (this *BaseRequest) SetDurabilityTimeout(d time.Duration) {
	this.durabilityTimeout = d
}

func (this *BaseRequest) DurabilityTimeout() time.Duration {
	return this.durabilityTimeout
}

func (this *BaseRequest) SetKvTimeout(d time.Duration) {
	this.kvTimeout = d
}

func (this *BaseRequest) KvTimeout() time.Duration {
	return this.kvTimeout
}

func (this *BaseRequest) SetScanReportWait(w time.Duration) {
	this.scanReportWait = w
}

func (this *BaseRequest) ScanReportWait() time.Duration {
	return this.scanReportWait
}

func (this *BaseRequest) SetAtrCollection(s string) {
	this.atrCollection = s
}

func (this *BaseRequest) AtrCollection() string {
	return this.atrCollection
}

func (this *BaseRequest) SetNumAtrs(n int) {
	this.numAtrs = n
}

func (this *BaseRequest) NumAtrs() int {
	return this.numAtrs
}

func (this *BaseRequest) SetPreserveExpiry(a bool) {
	this.preserveExpiry = a
}

func (this *BaseRequest) PreserveExpiry() bool {
	return this.preserveExpiry
}

func (this *BaseRequest) SetExecutionContext(ctx *execution.Context) {
	this.executionContext = ctx
}

func (this *BaseRequest) ExecutionContext() *execution.Context {
	return this.executionContext
}

func (this *BaseRequest) SetTracked() {
	this.tracked = true
}

func (this *BaseRequest) Tracked() bool {
	return this.tracked
}

func (this *BaseRequest) SetTenantCtx(ctx tenant.Context) {
	this.tenantCtx = ctx
}

func (this *BaseRequest) TenantCtx() tenant.Context {
	return this.tenantCtx
}

func (this *BaseRequest) ThrottleTime() time.Duration {
	return this.throttleTime
}

func (this *BaseRequest) SetThrottleTime(d time.Duration) {
	this.throttleTime = d
}

func (this *BaseRequest) Results() chan bool {
	return this.stopResult
}

func (this *BaseRequest) CloseResults() {
	sendStop(this.stopResult)
}

func (this *BaseRequest) Errors() []errors.Error {
	this.RLock()
	rv := make([]errors.Error, len(this.errors))
	copy(rv, this.errors)
	this.RUnlock()
	return rv
}

func (this *BaseRequest) Warnings() []errors.Error {
	this.RLock()
	rv := make([]errors.Error, len(this.warnings))
	copy(rv, this.warnings)
	this.RUnlock()
	return rv
}

func (this *BaseRequest) NotifyStop(o execution.Operator) {
	this.Lock()
	this.stopOperator = o
	this.Unlock()
}

func (this *BaseRequest) StopNotify() execution.Operator {
	this.RLock()
	rv := this.stopOperator
	this.RUnlock()
	return rv
}

func (this *BaseRequest) StopExecute() chan bool {
	return this.stopExecute
}

func (this *BaseRequest) Stop(state State) {
	this.SetState(state)
	this.Lock()
	if this.executionContext != nil {
		this.executionContext.Pause(false)
	}
	stopOperator := this.stopOperator

	// make sure that a stop can only be sent once (eg close OR timeout)
	this.stopOperator = nil
	this.Unlock()

	// guard against the root operator not being set (eg fatal error)
	if stopOperator != nil {
		// only one in between Stop() and Done() can happen at any one time
		this.stopGate.Wait()
		this.stopGate.Add(1)
		execution.OpStop(stopOperator)
		this.stopGate.Done()
	}
	sendStop(this.stopExecute)
}

// load control gate
func (this *BaseRequest) setSleep() {
	this.servicerGate.Add(1)
}
func (this *BaseRequest) sleep() {
	this.servicerGate.Wait()
}

func (this *BaseRequest) release() {
	this.servicerGate.Done()
}

// this logs the request if needed and takes any other action required to
// put this request to rest
func (this *BaseRequest) CompleteRequest(requestTime, serviceTime, transaction_time time.Duration,
	resultCount int, resultSize int, errorCount int, req *http.Request, server *Server, seqScanCount int64,
	forceCapture bool) {

	if this.timer != nil {
		this.timer.Stop()
		this.timer = nil
	}

	LogRequest(requestTime, serviceTime, transaction_time, resultCount, resultSize, errorCount, req, this, server, seqScanCount,
		forceCapture)

	// Request Profiling - signal that request has completed and
	// resources can be pooled / released as necessary
	if this.timings != nil {

		// only one in between Stop() and Done() can happen at any one time
		this.stopGate.Wait()
		this.stopGate.Add(1)

		// sending a stop is illegal after this point
		this.NotifyStop(nil)
		this.done()
		this.stopGate.Done()
		this.timings = nil
	}

	if this.executionContext != nil {
		this.executionContext.Release()
	}
}

// this function exists to make sure that if a panic occurs in the Done() machinery
// the servicer can still be released
func (this *BaseRequest) done() {
	defer func() {
		err := recover()
		if err != nil {
			buf := make([]byte, 1<<16)
			n := runtime.Stack(buf, false)
			s := string(buf[0:n])
			stmt := "<ud>" + this.RedactedStatement() + "</ud>"
			qc := "<ud>" + this.QueryContext() + "</ud>"
			logging.Severef("panic: %v ", err, this.ExecutionContext())
			logging.Severef("request text: %v", stmt, this.ExecutionContext())
			logging.Severef("query context: %v", qc, this.ExecutionContext())
			logging.Severef("stack: %v", s, this.ExecutionContext())
			os.Stderr.WriteString(s)
			os.Stderr.Sync()
			event.Report(event.CRASH, event.ERROR, "error", err, "request-id", this.Id().String(),
				"statement", event.UpTo(stmt, 500), "query_context", event.UpTo(qc, 250), "stack", event.CompactStack(s, 2000))

		}
	}()
	this.timings.Done()
}

func sendStop(ch chan bool) {
	select {
	case ch <- false:
	default:
	}
}

// For audit.Auditable interface.
func (this *BaseRequest) EventStatement() string {
	statement := this.Statement()
	prep := this.Prepared()
	if prep != nil {
		statement = prep.Text()
	}

	// MB-77038: no passwords in the audit log. The type does not tell for EXPLAIN, PREPARE or a statement
	// that could not be parsed.
	if this.Sensitive() {
		if this.notParsed() {
			return util.RedactUnparsedStatement(statement)
		}
		return redactUserStatement(this.reqType, statement)
	}
	return statement
}

// For audit.Auditable interface.
func (this *BaseRequest) EventErrorMessage() []errors.Error {
	return this.errors
}

// For audit.Auditable interface.
func (this *BaseRequest) EventQueryContext() string {
	return this.QueryContext()
}

// For audit.Auditable interface.
func (this *BaseRequest) EventTxId() string {
	return this.TxId()
}

// For audit.Auditable interface.
func (this *BaseRequest) PreparedId() string {
	prep := this.Prepared()
	if prep != nil {
		return prep.Name()
	}
	return ""
}

// For audit.Auditable interface.
func (this *BaseRequest) EventId() string {
	return this.Id().String()
}

// For audit.Auditable interface.
func (this *BaseRequest) EventType() string {
	t := this.Type()
	if t == "" && this.IsPrepare() {
		t = "PREPARE"
	}
	if t == "" {
		this.RLock()
		t = this.auditType
		this.RUnlock()
	}
	return t
}

// For audit.Auditable interface.
func (this *BaseRequest) EventUsers() []string {
	return datastore.CredsArray(this.credentials)
}

// For audit.Auditable interface.
func (this *BaseRequest) EventNamedArgs() map[string]interface{} {
	argsMap := this.FormattedRedactedNamedArgs()
	ret := make(map[string]interface{}, len(argsMap))
	for name, argValue := range argsMap {
		ret[name] = argValue.Actual()
	}
	return ret
}

// For audit.Auditable interface.
func (this *BaseRequest) EventPositionalArgs() []interface{} {
	args := this.RedactedPositionalArgs()
	ret := make([]interface{}, len(args))
	for i, v := range args {
		ret[i] = v.Actual()
	}
	return ret
}

// For audit.Auditable interface.
func (this *BaseRequest) IsAdHoc() bool {
	return this.Prepared() == nil
}

// For audit.Auditable interface.
func (this *BaseRequest) ClientContextId() string {
	return this.ClientID().String()
}

func (this *BaseRequest) SetSortProjection(on bool) {
	this.sortProjection = on
}

func (this *BaseRequest) SortProjection() bool {
	return this.sortProjection
}

// Add a list of errors
// If the number of errors exceeds the error limit , append a E_REQUEST_ERROR_LIMIT error to the error list
func (this *BaseRequest) SetErrors(errs errors.Errors) {
	this.Lock()

	for _, err := range errs {
		if err.Level() == errors.EXCEPTION {
			this.errors = append(this.errors, err)
			this.errorCount++
			this.Unlock()
			this.Stop(FATAL)
			return
		}

		if err.Level() == errors.WARNING {
			this.addWarningLOCKED(err)
		} else if this.errorLimit <= 0 || (this.errorCount+this.duplicateErrorCount) <= this.errorLimit {
			this.addErrorLOCKED(err)
		}
	}

	// Append a single E_REQUEST_ERROR_LIMIT error
	if this.errorLimit > 0 && ((this.errorCount + this.duplicateErrorCount) > this.errorLimit) {
		this.errors = append(this.errors, errors.NewErrorLimit(this.errorLimit, this.errorCount, this.duplicateErrorCount,
			this.MutationCount()))
		this.Unlock()
		this.Stop(FATAL)
	} else {
		this.Unlock()
	}
}

func (this *BaseRequest) DurationStyle() util.DurationStyle {
	return this.durationStyle
}

func (this *BaseRequest) SetDurationStyle(style util.DurationStyle) {
	this.durationStyle = style
}

func (this *BaseRequest) SessionMemory() uint64 {
	if this.executionContext != nil {
		return this.executionContext.SessionMemory()
	}
	return 0
}

func (this *BaseRequest) SetNatural(natural string) {
	this.natural = natural
}

func (this *BaseRequest) Natural() string {
	return this.natural
}

func (this *BaseRequest) SetNaturalCred(cred string) {
	this.naturalCred = cred
}

func (this *BaseRequest) NaturalCred() string {
	return this.naturalCred
}

func (this *BaseRequest) SetNaturalOrganizationId(orgId string) {
	this.naturalOrgId = orgId
}

func (this *BaseRequest) NaturalOrganizationId() string {
	return this.naturalOrgId
}

func (this *BaseRequest) SetNaturalContext(naturalContext string) {
	this.naturalContext = naturalContext
}

func (this *BaseRequest) NaturalContext() string {
	return this.naturalContext
}

func (this *BaseRequest) SetNaturalConfig(v value.Value) {
	this.naturalConfig = v
}

func (this *BaseRequest) NaturalConfig() value.Value {
	return this.naturalConfig
}

// SetNaturalRequestTokens records this request's own LLM token usage (the
// generation for a single request/turn, or a pause's summarization call).
func (this *BaseRequest) SetNaturalRequestTokens(prompt, completion, total int) {
	this.naturalTokens[0] = prompt
	this.naturalTokens[1] = completion
	this.naturalTokens[2] = total
}

// SetNaturalChatTokens records the running conversation total, surfaced only for
// chat requests (conversational turns and lifecycle commands).
func (this *BaseRequest) SetNaturalChatTokens(prompt, completion, total int) {
	this.naturalChatTokens[0] = prompt
	this.naturalChatTokens[1] = completion
	this.naturalChatTokens[2] = total
}

// fmtTokenTriple renders a prompt/completion/total triple, or nil when all three
// are zero, so an unused field is omitted from the response.
func fmtTokenTriple(t [3]int) map[string]interface{} {
	if t[0] == 0 && t[1] == 0 && t[2] == 0 {
		return nil
	}
	return map[string]interface{}{
		"promptTokens":     t[0],
		"completionTokens": t[1],
		"totalTokens":      t[2],
	}
}

// FmtNaturalRequestTokens returns this request's own LLM token usage, or nil when
// none was spent (e.g. a non-natural request, a Capella-path request, or a
// lifecycle command that made no LLM call), so the field is omitted.
func (this *BaseRequest) FmtNaturalRequestTokens() map[string]interface{} {
	return fmtTokenTriple(this.naturalTokens)
}

// FmtNaturalChatTokens returns the running conversation total, or nil when there
// is no chat total to report (a non-chat request, or a Capella-path chat that
// never accumulates usage), so the field is omitted.
func (this *BaseRequest) FmtNaturalChatTokens() map[string]interface{} {
	return fmtTokenTriple(this.naturalChatTokens)
}

func (this *BaseRequest) SetNaturalHint(hint string) {
	this.naturalHint = hint
}

func (this *BaseRequest) NaturalHint() string {
	return this.naturalHint
}

func (this *BaseRequest) SetNaturalStatement(nlstmt algebra.Statement) {
	this.nlStatement = nlstmt
}

func (this *BaseRequest) NaturalStatement() algebra.Statement {
	return this.nlStatement
}

func (this *BaseRequest) SetNaturalShowOnly(show bool) {
	this.nlShowOnly = show
}

func (this *BaseRequest) NaturalShowOnly() bool {
	return this.nlShowOnly
}

func (this *BaseRequest) SetNaturalStatementExecuted(executed bool) {
	this.nlStatementExecuted = executed
}

func (this *BaseRequest) NaturalStatementExecuted() bool {
	return this.nlStatementExecuted
}

func (this *BaseRequest) SetNaturalOutput(n string) {
	this.nloutput = n
}

func (this *BaseRequest) NaturalOutput() string {
	return this.nloutput
}

func (this *BaseRequest) SetNaturalVendor(vendor string) {
	this.naturalVendor = vendor
}

func (this *BaseRequest) NaturalVendor() string {
	return this.naturalVendor
}

func (this *BaseRequest) SetNaturalModel(model string) {
	this.naturalModel = model
}

func (this *BaseRequest) NaturalModel() string {
	return this.naturalModel
}

func (this *BaseRequest) SetNaturalAdvise(adv bool) {
	this.nladvise = adv
}

func (this *BaseRequest) NaturalAdvise() bool {
	return this.nladvise
}

func (this *BaseRequest) SetNaturalExplain(exp bool) {
	this.nlexplain = exp
}

func (this *BaseRequest) NaturalExplain() bool {
	return this.nlexplain
}

func (this *BaseRequest) SetNaturalUseKnowledge(use bool) {
	this.nlknowledge = use
}

func (this *BaseRequest) NaturalUseKnowledge() bool {
	return this.nlknowledge
}

func (this *BaseRequest) SetNaturalBeginChat(begin bool) {
	this.nlbeginchat = begin
}

func (this *BaseRequest) NaturalBeginChat() bool {
	return this.nlbeginchat
}

func (this *BaseRequest) SetNaturalEndChat(end bool) {
	this.nlendchat = end
}

func (this *BaseRequest) NaturalEndChat() bool {
	return this.nlendchat
}

func (this *BaseRequest) SetNaturalPauseChat(pause bool) {
	this.nlpausechat = pause
}

func (this *BaseRequest) NaturalPauseChat() bool {
	return this.nlpausechat
}

func (this *BaseRequest) SetNaturalResumeChat(resume bool) {
	this.nlresumechat = resume
}

func (this *BaseRequest) NaturalResumeChat() bool {
	return this.nlresumechat
}

func (this *BaseRequest) SetNaturalAlterChat(alter bool) {
	this.nlalterchat = alter
}

func (this *BaseRequest) NaturalAlterChat() bool {
	return this.nlalterchat
}

func (this *BaseRequest) SetNaturalChatTimeout(d time.Duration) {
	this.nlchattimeout = d
}

func (this *BaseRequest) NaturalChatTimeout() time.Duration {
	return this.nlchattimeout
}

func (this *BaseRequest) SetNaturalSummarize(summ value.Tristate) {
	this.nlsummarize = summ
}

func (this *BaseRequest) NaturalSummarize() value.Tristate {
	return this.nlsummarize
}

func (this *BaseRequest) SetNaturalChatId(chatId string) {
	this.nlchatid = chatId
}

func (this *BaseRequest) NaturalChatId() string {
	return this.nlchatid
}

func (this *BaseRequest) Format(durStyle util.DurationStyle, controls bool, prof bool, redact bool) map[string]interface{} {
	item := make(map[string]interface{}, 32)
	item["requestId"] = this.Id().String()
	item["requestTime"] = this.RequestTime().Format(util.DEFAULT_FORMAT)
	item["elapsedTime"] = util.FormatDuration(time.Since(this.RequestTime()), durStyle)
	if this.ServiceTime().IsZero() {
		item["executionTime"] = util.FormatDuration(0, durStyle)
	} else {
		item["executionTime"] = util.FormatDuration(time.Since(this.ServiceTime()), durStyle)
	}
	if this.timeout > time.Duration(0) {
		item["timeout"] = util.FormatDuration(this.timeout, durStyle)
	}
	item["state"] = this.State().StateName()
	item["scanConsistency"] = this.ScanConsistency()
	item["n1qlFeatCtrl"] = this.FeatureControls()
	if cId := this.ClientID().String(); cId != "" {
		item["clientContextID"] = cId
	}
	if stmt := this.Statement(); stmt != "" {
		if !redact || this.Sensitive() {
			item["statement"] = util.Redacted(this.RedactedStatement(), redact)
		} else {
			if natural.IsNaturalLanguageChatStatement(this.Type()) {
				item["statement"] = util.Redacted(this.RedactedStatement(), true)
			} else {
				sanstmt, _, err := sanitizer.SanitizeStatement(stmt, this.Namespace(), this.QueryContext(),
					this.executionContext != nil && this.executionContext.TxContext() != nil, false)
				if err == nil {
					item["sanitized_statement"] = sanstmt
				} else {
					item["statement"] = util.Redacted(this.RedactedStatement(), true)
				}
			}
		}
	}
	if this.Type() != "" {
		item["statementType"] = this.Type()
	}
	if this.QueryContext() != "" {
		item["queryContext"] = this.QueryContext()
	}
	if this.UseFts() {
		item["useFts"] = this.UseFts()
	}
	if this.UseCBO() {
		item["useCBO"] = this.UseCBO()
	}
	if this.UseReplica() == value.TRUE {
		item["useReplica"] = value.TristateToString(this.UseReplica())
	}
	if this.TxId() != "" {
		item["txid"] = this.TxId()
	}
	if !this.TransactionStartTime().IsZero() {
		item["transactionElapsedTime"] = util.FormatDuration(time.Since(this.TransactionStartTime()), durStyle)
		remTime := this.TxTimeout() - time.Since(this.TransactionStartTime())
		if remTime > 0 {
			item["transactionRemainingTime"] = util.FormatDuration(remTime, durStyle)
		}
	}
	if this.ThrottleTime() > time.Duration(0) {
		item["throttleTime"] = util.FormatDuration(this.ThrottleTime(), durStyle)
	}
	if this.CpuTime() > time.Duration(0) {
		item["cpuTime"] = util.FormatDuration(this.CpuTime(), durStyle)
	}
	if this.IoTime() > time.Duration(0) {
		item["ioTime"] = util.FormatDuration(this.IoTime(), durStyle)
	}
	if this.WaitTime() > time.Duration(0) {
		item["waitTime"] = util.FormatDuration(this.WaitTime(), durStyle)
	}
	p := this.FmtPhaseCounts()
	if p != nil {
		item["phaseCounts"] = p
	}
	p = this.FmtPhaseOperators()
	if p != nil {
		item["phaseOperators"] = p
	}
	p = this.FmtPhaseTimes(durStyle)
	if p != nil {
		item["phaseTimes"] = p
	}
	if usedMemory := this.UsedMemory(); usedMemory != 0 {
		item["usedMemory"] = usedMemory
	}
	if sessionMemory := this.SessionMemory(); sessionMemory != 0 {
		item["sessionMemory"] = sessionMemory
	}

	if p := this.Prepared(); p != nil {
		item["preparedName"] = p.Name()
		text := p.Text()
		if this.Sensitive() {
			text = redactUserStatement(this.reqType, text)
		}
		item["preparedText"] = util.Redacted(text, redact)
	}
	if credsString := datastore.CredsString(this.Credentials()); credsString != "" {
		item["users"] = util.Redacted(credsString, redact)
	}
	if remoteAddr := this.RemoteAddr(); remoteAddr != "" {
		item["remoteAddr"] = remoteAddr
	}
	if userAgent := this.UserAgent(); userAgent != "" {
		item["userAgent"] = userAgent
	}
	if memoryQuota := this.MemoryQuota(); memoryQuota != 0 {
		item["memoryQuota"] = memoryQuota
	}

	if prof {

		// system:active_requests and /admin/active_requests format requests other than the one doing
		// the reporting, and do so from a different goroutine: the request being formatted can complete -
		// and clean up its execution tree - whilst its plan is gathered or marshalled, so this is guarded
		// against the resulting faults and yields a null plan rather than failing the reporting request
		timings, p := gatherRequestPlan(this.Id().String(), this.GetTimings(), this.FmtOptimizerEstimates)
		if timings != nil {
			item["timings"] = util.InterfaceRedacted(value.ApplyDurationStyleToValue(durStyle, timings), redact)
			if p != nil {
				item["optimizerEstimates"] = value.NewValue(util.InterfaceRedacted(p, redact))
			}
		}
	}

	if controls {
		na := this.FormattedRedactedNamedArgs()
		if na != nil {
			item["namedArgs"] = util.InterfaceRedacted(na, redact)
		}
		pa := this.RedactedPositionalArgs()
		if pa != nil {
			item["positionalArgs"] = util.InterfaceRedacted(pa, redact)
		}
	}

	if n := this.Natural(); n != "" {
		item["naturalLanguagePrompt"] = util.Redacted(n, redact)
		if nt := this.NaturalTime(); nt != 0 {
			item["naturalLanguageProcessingTime"] = util.FormatDuration(nt, durStyle)
		}

		// include natural language context only for non-chat USING AI requests(one shot requests)
		if this.NaturalChatId() == "" && this.naturalContext != "" {
			item["naturalLanguageContext"] = util.Redacted(this.naturalContext, redact)
		}

		if this.naturalHint != "" {
			item["naturalLanguageHint"] = util.Redacted(this.naturalHint, redact)
		}
	}

	if this.NaturalChatId() != "" {
		item["chatId"] = this.NaturalChatId()
		// record the natural context for the chat that is being created but not for subsequent statements in the chat
		if this.Type() == natural.T_BEGINCHAT && this.naturalContext != "" {
			item["naturalLanguageContext"] = util.Redacted(this.naturalContext, redact)
		}
	}

	return item
}

func (this *BaseRequest) NaturalTime() time.Duration {
	return time.Duration(this.phaseStats[execution.NLPARSE].duration + this.phaseStats[execution.GETJWT].duration +
		this.phaseStats[execution.INFERSCHEMA].duration + this.phaseStats[execution.CHATCOMPLETIONSREQ].duration +
		this.phaseStats[execution.NLWAIT].duration)
}

// light-weight (lighter than a full parser) check if the statement starts with "USING AI"
// if it does, then extract the optional WITH clause and separate out the natural language request
var prefixuai = regexp.MustCompile("^[eE][xX][pP][lL][aA][iI][nN][[:space:]]+$|^[aA][dD][vV][iI][sS][eE][[:space:]]+$")

// uaiknowledgepattern must be tried before uaipattern in combinednaturalstatement: both match a
// "USING AI" prefix, but regexp's leftmost-first alternative selection means the longer,
// more-specific phrase has to come first or it is never reached.
var uaiknowledgepattern = "[Uu][Ss][Ii][Nn][Gg][[:space:]]+[Aa][Ii][[:space:]]+[Aa][Nn][Dd][[:space:]]+[Kk][Nn][Oo][Ww][Ll][Ee][Dd][Gg][Ee][[:space:]]+"
var uaipattern = "[Uu][Ss][Ii][Nn][Gg][[:space:]]+[Aa][Ii][[:space:]]+"
var with = regexp.MustCompile("[Ww][Ii][Tt][Hh][[:space:]]*{")
var forfts = regexp.MustCompile("^[Ff][Oo][Rr][[:space:]]+[Ff][Tt][Ss][[:space:]]+|" +
	"^[Ff][Oo][Rr][[:space:]]+[Ff][Ll][Ee][Xx][Ii][Nn][Dd][eE][xX][[:space:]]+")

var lineComment = regexp.MustCompile(`--(?:[^\+][^\n\r]*)?\n`)
var blockComment = regexp.MustCompile(`/\*(?:[^\+](?:[^\*]|\*+[^\*/])*)?\*+/`)

func stripComments(s string) string {
	s = blockComment.ReplaceAllString(s, "")
	s = lineComment.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

var beginchatpattern = "[bB][eE][gG][iI][nN][[:space:]]+[cC][hH][aA][tT][[:space:]]*"

var endchatpattern = "[eE][nN][dD][[:space:]]+[cC][hH][aA][tT][[:space:]]*"

var pausechatpattern = "[pP][aA][uU][sS][eE][[:space:]]+[cC][hH][aA][tT][[:space:]]*"

var resumechatpattern = "[rR][eE][sS][uU][mM][eE][[:space:]]+[cC][hH][aA][tT][[:space:]]*"

var alterchatpattern = "[aA][lL][tT][eE][rR][[:space:]]+[cC][hH][aA][tT][[:space:]]*"

var combinednaturalstatement = regexp.MustCompile((fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s", uaiknowledgepattern, uaipattern, beginchatpattern, endchatpattern, pausechatpattern, resumechatpattern, alterchatpattern)))

func (this *BaseRequest) ProcessNatural() errors.Error {
	s := this.Statement()
	if s == "" {
		return nil
	}

	s = stripComments(s)

	m := combinednaturalstatement.FindStringIndex(s)
	if m == nil {
		return nil
	}

	matchString := strings.ToLower(s[m[0]:m[1]])

	switch {
	case strings.HasPrefix(matchString, "using"):
		this.SetStatement("")
		this.SetNaturalUseKnowledge(strings.Contains(matchString, "knowledge"))
		return this.processNaturalUsingAi(m, s)

	case strings.HasPrefix(matchString, "begin"):
		this.SetNaturalBeginChat(true)
		this.SetNatural("")
		this.SetType(natural.T_BEGINCHAT)
		return this.processNaturalBeginChat(s[m[1]:])

	case strings.HasPrefix(matchString, "end"):
		this.SetNaturalEndChat(true)
		this.SetNatural("")
		this.SetType(natural.T_ENDCHAT)
		return this.processNaturalEndChat(s[m[1]:])

	case strings.HasPrefix(matchString, "pause"):
		this.SetNaturalPauseChat(true)
		this.SetNatural("")
		this.SetType(natural.T_PAUSECHAT)
		return this.processNaturalPauseChat(s[m[1]:])

	case strings.HasPrefix(matchString, "resume"):
		this.SetNaturalResumeChat(true)
		this.SetNatural("")
		this.SetType(natural.T_RESUMECHAT)
		return this.processNaturalResumeChat(s[m[1]:])

	case strings.HasPrefix(matchString, "alter"):
		this.SetNaturalAlterChat(true)
		this.SetNatural("")
		this.SetType(natural.T_ALTERCHAT)
		return this.processNaturalAlterChat(s[m[1]:])

	default:
		return errors.NewNaturalLanguageRequestError(errors.E_NL_UNRECOGNIZED_STATEMENT)
	}
}

func decodeJSONOpts(s string) (map[string]interface{}, errors.Error) {
	d := sys_json.NewDecoder(strings.NewReader(s))
	var opts map[string]interface{}
	if e := d.Decode(&opts); e != nil {
		return nil, errors.NewAdminEncodingError(e)
	}
	return opts, nil
}

// natural WITH-clause option sets: each natural language statement accepts only
// the keys listed here. A key outside a statement's set is rejected by
// applyNaturalWithOpts with E_NL_OPTION_NOT_ALLOWED. The provider/credential
// keys appear only on the two statements that invoke an LLM: USING AI
// (generation) and PAUSE CHAT (summarization). "knowledge" on BEGIN CHAT applies
// to the whole conversation; on USING AI it only takes effect for a one-shot
// request and is ignored on a conversational turn (one carrying a chatId).
var (
	usingAiWithOpts = map[string]bool{
		"keyspaces": true, "creds": true, "orgId": true, "execute": true,
		"output": true, "chatId": true, "hint": true, "vendor": true,
		"model": true, "config": true, "knowledge": true,
	}
	beginChatWithOpts = map[string]bool{"keyspaces": true, "timeout": true, "knowledge": true}
	pauseChatWithOpts = map[string]bool{
		"chatId": true, "summarize": true, "vendor": true, "model": true,
		"creds": true, "orgId": true, "config": true,
	}
	endChatWithOpts    = map[string]bool{"chatId": true}
	resumeChatWithOpts = map[string]bool{"chatId": true}
	alterChatWithOpts  = map[string]bool{"chatId": true, "timeout": true}
)

// applyNaturalWithOpts applies each option in opts to the request. A key that is
// not in allowed (the calling statement's permitted set) is rejected with
// E_NL_OPTION_NOT_ALLOWED; stmt is the statement label used in that error.
// Statement-specific post-validation (e.g. model-without-vendor, mandatory
// timeout) remains with each caller.
func (this *BaseRequest) applyNaturalWithOpts(opts map[string]interface{},
	allowed map[string]bool, stmt string) errors.Error {

	for k, v := range opts {
		if !allowed[k] {
			return errors.NewNaturalLanguageRequestError(errors.E_NL_OPTION_NOT_ALLOWED, k, stmt)
		}
		switch k {
		case "keyspaces":
			if a, ok := v.([]interface{}); ok {
				sb := strings.Builder{}
				for i := range a {
					if s, ok := a[i].(string); ok {
						if i > 0 {
							sb.WriteRune(',')
						}
						sb.WriteString(s)
					} else {
						return errors.NewAdminSettingTypeError(k, v)
					}
				}
				this.SetNaturalContext(sb.String())
				logging.Debugf("natural_context: %s", sb.String())
			} else if s, ok := v.(string); ok {
				this.SetNaturalContext(s)
				logging.Debugf("natural_context: %s", s)
			} else {
				return errors.NewAdminSettingTypeError(k, v)
			}
		case "creds":
			if err := this.parseNaturalCredsOpt(k, v); err != nil {
				return err
			}
		case "orgId":
			if s, ok := v.(string); ok {
				this.SetNaturalOrganizationId(s)
			} else {
				return errors.NewAdminSettingTypeError(k, v)
			}
		case "execute":
			if b, ok := v.(bool); ok {
				this.SetNaturalShowOnly(!b)
			} else {
				return errors.NewAdminSettingTypeError(k, v)
			}
		case "knowledge":
			if b, ok := v.(bool); ok {
				this.SetNaturalUseKnowledge(b)
			} else {
				return errors.NewAdminSettingTypeError(k, v)
			}
		case "output":
			if s, ok := v.(string); ok {
				this.SetNaturalOutput(s)
			} else {
				return errors.NewAdminSettingTypeError(k, v)
			}
		case "chatId":
			if s, ok := v.(string); ok {
				this.SetNaturalChatId(s)
			} else {
				return errors.NewAdminSettingTypeError(k, v)
			}
		case "hint":
			if s, ok := v.(string); ok {
				this.SetNaturalHint(s)
			} else {
				return errors.NewAdminSettingTypeError(k, v)
			}
		case "vendor":
			if s, ok := v.(string); ok {
				this.SetNaturalVendor(s)
			} else {
				return errors.NewAdminSettingTypeError(k, v)
			}
		case "model":
			if s, ok := v.(string); ok {
				this.SetNaturalModel(s)
			} else {
				return errors.NewAdminSettingTypeError(k, v)
			}
		case "config":
			if _, ok := v.(map[string]interface{}); !ok {
				return errors.NewAdminSettingTypeError(k, v)
			}
			this.SetNaturalConfig(value.NewValue(v))
		case "summarize":
			if b, ok := v.(bool); ok {
				this.SetNaturalSummarize(value.ToTristate(b))
			} else {
				return errors.NewAdminSettingTypeError(k, v)
			}
		case "timeout":
			if d, err := natural.ParseChatTimeout(v); err == nil {
				this.SetNaturalChatTimeout(d)
			} else {
				return errors.NewNaturalLanguageRequestError(errors.E_NL_INVALID_CHAT_TIMEOUT, err)
			}
		}
	}
	return nil
}

func (this *BaseRequest) processNaturalUsingAi(m []int, s string) errors.Error {

	if m == nil || len(m) < 2 {
		return nil
	}

	if m[0] != 0 {

		spref := s[:m[0]]
		sp := prefixuai.FindString(spref)
		if sp == "" {
			return errors.NewParseInvalidInput(fmt.Sprintf("Invalid prefix for USING AI: %s", truncateTo(spref, 20)))
		}
		if sp = strings.TrimSpace(strings.ToLower(sp)); sp == "advise" {
			this.SetNaturalAdvise(true)
		} else if sp == "explain" {
			this.SetNaturalExplain(true)
		}
	}
	s = s[m[1]:]

	m = with.FindStringIndex(s)
	if m == nil || len(m) < 2 {
		if m = forfts.FindStringIndex(s); m != nil && len(m) == 2 {
			this.SetNaturalOutput("ftssql")
			s = s[m[1]-1:]
		}
		this.SetNatural(strings.TrimSpace(strings.TrimSuffix(s, ";")))
		return nil
	}
	if m[0] != 0 {
		spref := s[:m[0]]
		if !forfts.MatchString(spref) {
			return errors.NewParseInvalidInput(fmt.Sprintf("Invalid prefix for WITH: %s",
				truncateTo(spref, 20)))
		}
		this.SetNaturalOutput("ftssql")
	}
	s = s[m[1]-1:]

	d := sys_json.NewDecoder(strings.NewReader(s))
	var opts map[string]interface{}
	if e := d.Decode(&opts); e != nil {
		return errors.NewAdminEncodingError(e)
	}

	if err := this.applyNaturalWithOpts(opts, usingAiWithOpts, "USING AI"); err != nil {
		return err
	}
	if this.NaturalModel() != "" && this.NaturalVendor() == "" {
		return errors.NewNaturalLanguageRequestError(errors.E_NL_MODEL_WITHOUT_VENDOR)
	}
	s = s[d.InputOffset():]
	this.SetNatural(strings.TrimSpace(strings.TrimSuffix(s, ";")))
	return nil
}

func truncateTo(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// parseChatWithClause parses the tail of a CHAT statement for a WITH clause.
// Returns the JSON string starting at '{' and nil error, ("", nil) if s is empty
// after trimming, or ("", error) on invalid input.
func parseChatWithClause(s, stmt string) (string, errors.Error) {
	s = strings.TrimSpace(strings.TrimSuffix(s, ";"))
	if s == "" {
		return "", nil
	}
	m1 := with.FindStringIndex(s)
	if m1 == nil || len(m1) < 2 {
		return "", errors.NewParseInvalidInput(fmt.Sprintf("invalid input after %s: '%s', expected WITH clause",
			stmt, truncateTo(s, 20)))
	}
	if m1[0] != 0 {
		return "", errors.NewParseInvalidInput(fmt.Sprintf("prefix for WITH not supported: %s",
			truncateTo(s[:m1[0]], 20)))
	}
	return s[m1[1]-1:], nil
}

func (this *BaseRequest) parseNaturalCredsOpt(k string, v interface{}) errors.Error {
	if m, ok := v.(map[string]interface{}); ok {
		var u, p string
		for mk, mv := range m {
			switch mk {
			case "user":
				if s, ok := mv.(string); ok {
					u = s
				} else {
					return errors.NewAdminSettingTypeError(mk, mv)
				}
			case "pass":
				if s, ok := mv.(string); ok {
					p = s
				} else {
					return errors.NewAdminSettingTypeError(mk, mv)
				}
			default:
				return errors.NewAdminUnknownSettingError(mk)
			}
		}
		if u == "" {
			return errors.NewMissingAttributesError("user")
		}
		if p == "" {
			return errors.NewMissingAttributesError("pass")
		}
		this.SetNaturalCred(fmt.Sprintf("%s:%s", u, p))
	} else if s, ok := v.(string); ok {
		if s == "" || !strings.Contains(s, ":") {
			return errors.NewParseInvalidInput("invalid creds format: expected user:pass")
		}
		this.SetNaturalCred(s)
	} else {
		return errors.NewAdminSettingTypeError(k, v)
	}
	return nil
}

func (this *BaseRequest) processNaturalBeginChat(s string) errors.Error {

	jsonStr, err := parseChatWithClause(s, "BEGIN CHAT")
	if err != nil || jsonStr == "" {
		return err
	}
	opts, e := decodeJSONOpts(jsonStr)
	if e != nil {
		return e
	}

	if err := this.applyNaturalWithOpts(opts, beginChatWithOpts, "BEGIN CHAT"); err != nil {
		return err
	}
	return nil
}

func (this *BaseRequest) processNaturalEndChat(s string) errors.Error {

	jsonStr, err := parseChatWithClause(s, "END CHAT")
	if err != nil || jsonStr == "" {
		return err
	}
	opts, e := decodeJSONOpts(jsonStr)
	if e != nil {
		return e
	}

	if err := this.applyNaturalWithOpts(opts, endChatWithOpts, "END CHAT"); err != nil {
		return err
	}
	return nil
}

func (this *BaseRequest) processNaturalPauseChat(s string) errors.Error {

	jsonStr, err := parseChatWithClause(s, "PAUSE CHAT")
	if err != nil || jsonStr == "" {
		return err
	}
	opts, e := decodeJSONOpts(jsonStr)
	if e != nil {
		return e
	}

	if err := this.applyNaturalWithOpts(opts, pauseChatWithOpts, "PAUSE CHAT"); err != nil {
		return err
	}
	if this.NaturalModel() != "" && this.NaturalVendor() == "" {
		return errors.NewNaturalLanguageRequestError(errors.E_NL_MODEL_WITHOUT_VENDOR)
	}
	return nil
}

func (this *BaseRequest) processNaturalResumeChat(s string) errors.Error {

	jsonStr, err := parseChatWithClause(s, "RESUME CHAT")
	if err != nil || jsonStr == "" {
		return err
	}
	opts, e := decodeJSONOpts(jsonStr)
	if e != nil {
		return e
	}

	if err := this.applyNaturalWithOpts(opts, resumeChatWithOpts, "RESUME CHAT"); err != nil {
		return err
	}
	return nil
}

func (this *BaseRequest) processNaturalAlterChat(s string) errors.Error {

	jsonStr, err := parseChatWithClause(s, "ALTER CHAT")
	if err != nil {
		return err
	}
	if jsonStr == "" {
		return errors.NewNaturalLanguageRequestError(errors.E_NL_MISSING_NL_PARAM, "timeout")
	}
	opts, e := decodeJSONOpts(jsonStr)
	if e != nil {
		return e
	}

	if err := this.applyNaturalWithOpts(opts, alterChatWithOpts, "ALTER CHAT"); err != nil {
		return err
	}
	if this.NaturalChatTimeout() == 0 {
		return errors.NewNaturalLanguageRequestError(errors.E_NL_MISSING_NL_PARAM, "timeout")
	}
	return nil
}

func (this *BaseRequest) GetLogContent() []interface{} {
	return this.logContent
}

func (this *BaseRequest) AddLogContent(text string) {
	if len(text) > 16384 {
		text = text[:16384]
	}
	if len(this.logContent) < 20 {
		this.logContent = append(this.logContent, text)
	} else {
		copy(this.logContent[10:], this.logContent[11:])
		this.logContent[19] = text
	}
}

func (this *BaseRequest) RemoveIndexDetails(b []byte) []byte {
	if this.ScanReportWait() > time.Duration(0) {
		var target interface{}
		if err := json.Unmarshal(b, &target); err == nil {
			removeFields(target, "#indexStats", "detailed")
			if b1, err := json.Marshal(target); err == nil {
				return b1
			}
		}
	}
	return b
}

func removeFields(s interface{}, p, f string) {
	switch av := s.(type) {
	case map[string]interface{}:
		for k, v := range av {
			if k == p {
				if v1, ok := v.(map[string]interface{}); ok {
					delete(v1, f)
				}
			} else {
				removeFields(v, p, f)
			}
		}
	case []interface{}:
		for _, v := range av {
			removeFields(v, p, f)
		}
	}

}
