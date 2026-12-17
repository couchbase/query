//  Copyright 2019-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

//go:build enterprise && go1.10

package javascript

import (
	goerrors "errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/couchbase/eventing-ee/evaluator/defs"
	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/functions"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/server/http/router"
	"github.com/couchbase/query/tenant"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

// we won't let a javascript function execute more than 2 minutes
const _MAX_TIMEOUT = 120000
const _MAX_LEVELS = 128

type javascript struct {
}

type javascriptBody struct {
	varNames []string
	library  string
	object   string
	prefix   string
	libName  string
	text     string // Internal JS functions have the function's JS code stored
}

type evaluatorDesc struct {
	threads       atomic.Int32 // number of runners in the pool
	available     atomic.Int32 // runners not running a UDF; below zero when UDF calls are waiting for one
	minAvailable  atomic.Int32 // fewest free runners since the last shrink check. Indicates how busy the pool got
	amending      atomic.Bool  // set while the pool is growing or shrinking, so only one resize runs at a time
	lastNoRoom    atomic.Int64 // time of the last "could not grow" log; logged at most once a minute so retries do not flood logs
	name          string
	engine        defs.Engine
	evaluator     defs.Evaluator
	libStore      defs.LibStore
	configured    bool         // if engine has successfully been set up at Init(). NOT an indication that runners have been created
	engineStarted atomic.Bool  // if the engine has been started, so the evaluator object can be used. It then has at least 1 runner
	started       atomic.Bool  // if the pool has been filled to its start size, so UDFs can be executed. Set on the first UDF call
	startLock     sync.Mutex   // to make sure only one caller starts the engine or fills the pool
	startFailTime time.Time    // when the engine last failed to start; the backoff of _START_BACKOFF is measured from it
	startFailErr  errors.Error // the error from that failure; returned without retrying during the backoff
	growFailTime  time.Time    // when a growth last added no runners; the backoff of _GROW_BACKOFF is measured from it
	growFailErr   interface{}  // why that growth failed; returned without retrying during the backoff
}

var external evaluatorDesc
var internal evaluatorDesc
var tenants map[string]*evaluatorDesc
var tenantsLock sync.RWMutex

// under strict overcommit, this lock serializes the commit check and the runner creation that follows it,
// across all engines, so that two engines cannot spend the same commit headroom
var commitLock sync.Mutex

// - indexing issues: identify functions as deterministic and not running N1QL code

// TODO TENANT cleanup tenant runners

// Initializes external and internal JS UDF engines. Does not initialize the engines with runner pools.
// Runner pools are initialized only on demand i.e on the first JS UDF execution for that engine. This is to prevent
// unnecessarily initializing runner pools with runners when there are no JS UDF workloads.
func Init(router router.Router, jsevaluatorPath string) {
	functions.FunctionsNewLanguage(functions.JAVASCRIPT, &javascript{})

	// TODO for serverless the global engine is there to service couchbase provided global libraries
	// we may decide to disable it completely

	// Create the engine for external JS functions
	external.engine = defs.SingleInstance
	external.name = "external jsevaluator"

	globalCfg := defs.GlobalConfig{
		GlobalManagePermission: "cluster.n1ql.udf_external!manage",
		ScopeManagePermission:  "cluster.collection[%s].n1ql.udf_external!manage",

		// Restrictions on JavaScript code in the function body
		// should be enabled in all currently supported cluster deployment models
		JsRestrictionsEnabled:   true,
		ProcessIsolationEnabled: true, // tenant.IsServerless(),
	}

	// set the path to the jsevaluator binary
	if jsevaluatorPath != "" {
		globalCfg.EvaluatorExecPath = jsevaluatorPath
	}

	configErr := defs.ConfigureGlobalConfig(globalCfg)
	if (configErr != defs.Error{}) {
		logging.Infof("Global config error: %v", configErr)
		return
	}

	// Configure the engine with a single runner. The runner pool is only filled to its start size on demand, on the
	// first JavaScript UDF call. It is set to 1 rather than 0 because with 0, js-evaluator falls back to its default
	// worker count, which could be higher than 1 and could create more runners than needed.
	engConfig := defs.StaticEngineConfig{
		WorkerCount:    1,
		FeatureBitmask: uint32(8),
		IsIpV6:         util.IPv6,
		SysLogCallback: func(level, ts string, msg string, ctx interface{}) {
			logging.Infof("jsevaluator: %s", msg)
		},
	}

	dynConfig := defs.DynamicEngineConfig{
		LogLevel: 4,
	}

	err := external.engine.Configure(engConfig, dynConfig)
	if err.Err == nil {
		if router != nil {
			handle := external.engine.UIHandler()
			router.MapPrefix(handle.Path(), handle.Handler(), "GET", "POST", "DELETE")
		}
		external.configured = true
		logging.Infof("Configured jsevaluator for %v: runners start on first use", external.name)
	} else {
		logging.Errorf("Unable to configure javascript evaluator client, err : %v", err.Err)
	}
	if tenant.IsServerless() {
		tenants = make(map[string]*evaluatorDesc)
		tenant.RegisterResourceManager(manageTenant)
	} else {
		internal.name = "internal javascript"
		internal.engine, internal.libStore, err = newEngine(internal.name)
		internal.configured = err.Err == nil && internal.libStore != nil
	}

	// Start the background routine that appropriately shrinks the engines' runner pools
	go shrinkPools()
}

// Creates and configures an internal JS engine. Does not initialize the engine's runner pool.
// Runner pools are initialized only on demand i.e on the first JS UDF execution for that engine. This is to prevent
// unnecessarily initializing runner pools with runners when there are no JS UDF workloads.
func newEngine(desc string) (defs.Engine, defs.LibStore, defs.Error) {
	// Configure the engine with a single runner. The runner pool is only filled to its start size on demand, on the
	// first JavaScript UDF call. It is set to 1 rather than 0 because with 0, js-evaluator falls back to its default
	// worker count, which could be higher than 1 and could create more runners than needed.
	engConfig := defs.StaticEngineConfig{
		WorkerCount:    1,
		FeatureBitmask: uint32(8),
		IsIpV6:         util.IPv6,
		SysLogCallback: func(level, ts string, msg string, ctx interface{}) {
			logging.Infof("jsevaluator for %v: %s", desc, msg)
		},
	}

	dynConfig := defs.DynamicEngineConfig{
		LogLevel: 4,
	}

	engine, err := defs.NewEngine()
	if (err != defs.Error{}) {
		logging.Errorf("Unable to create new Engine for %v", desc)
		return nil, nil, err
	}

	err = engine.Configure(engConfig, dynConfig)
	if err.Err != nil {
		logging.Errorf("Unable to configure javascript evaluator client for %v, err : %v", desc, err.Err)
		return engine, nil, err
	}

	libStore := engine.GetLibStore()

	if libStore == nil {
		logging.Errorf("Failed to prime evaluator for %v: libStore is nil", desc)
	} else {
		logging.Infof("Configured jsevaluator for %v: runners start on first use", desc)
	}
	return engine, libStore, err
}

// Starts the engine and obtains the evaluator. It must be called before using the engine, and does nothing if the
// engine is already ready.
//
// evaluatorOnly specifies whether the runner pool should also be initialized after starting the engine:
//   - true: the caller only needs the evaluator, not runners. The pool is left with the single runner that starting
//     the engine creates. FunctionStatements() sets it to true, as it runs no UDF.
//   - false: the caller needs runners, so the pool is initialized to its start size. Execute() sets it to false, as
//     running a UDF needs a runner. Uses the vm.overcommit_memory setting to determine how many runners to initialize
//     the pool with
func (this *evaluatorDesc) start(evaluatorOnly bool) errors.Error {
	if this.started.Load() || (evaluatorOnly && this.engineStarted.Load()) {
		return nil
	}

	if !this.configured {
		return errors.NewFunctionsDisabledError(this.name)
	}

	this.startLock.Lock()
	defer this.startLock.Unlock()

	if this.started.Load() || (evaluatorOnly && this.engineStarted.Load()) {
		return nil
	}

	// Back off after a failed start: until _START_BACKOFF has passed, return the last error without trying again.
	// Each attempt tries to create a runner in js-evaluator and writes logs, so retrying on every call would flood both.
	engineStarted := this.engineStarted.Load()
	if !engineStarted && this.startFailErr != nil && time.Since(this.startFailTime) < _START_BACKOFF {
		return this.startFailErr
	}

	mode := overcommitMode()

	// The number of runners the pool should have when this call returns.
	// If evaluatorOnly is true, this is 1: the runner engine.Start() creates. Init() configures the engine with 1 runner,
	// so starting it creates exactly 1.
	// If evaluatorOnly is false, this is the pool's start size, which depends on the vm.overcommit_memory setting.
	target := int32(1)
	if !evaluatorOnly {
		target = _START_RUNNERS
		if mode == _OVERCOMMIT_NEVER {
			target = _START_RUNNERS_COMMIT_LIMITED
		}
	}

	// The number of runners to create: the target minus the runners already in the pool. There are none before the
	// engine has started, and 1 if an earlier call started it with evaluatorOnly.
	threads := this.threads.Load()
	want := target - threads

	if mode == _OVERCOMMIT_NEVER {
		// Hold the lock shared by all engines while checking for free memory and creating the runners, so that
		// another engine cannot spend the same commit headroom
		commitLock.Lock()
		defer commitLock.Unlock()

		want = runnersThatFit(mode, want)
		if want == 0 && !engineStarted {
			return this.startFailed("not enough memory commit left to start runners (vm.overcommit_memory = 2)")
		}
	}

	// Start the engine and obtain the evaluator, unless an earlier call already did
	if !engineStarted {
		err := this.engine.Start()
		if err.Err != nil {
			return this.startFailed(evaluatorErrorText(err))
		}

		evaluator := this.engine.Fetch()
		if evaluator == nil {
			return this.startFailed("unable to retrieve javascript evaluator")
		}

		this.evaluator = evaluator

		// Init() configured the engine with 1 runner, so starting the engine with engine.Start() created exactly 1.
		// Add this 1 runner to the pool's count (threads), and subtract it from the number of runners still to be created (want),
		// so that engine.InflatePoolBy() below creates only the rest.
		threads++
		want--
	}

	// Grow the pool to its initial size by inflating it with the runners still to be created. Nothing is left to create
	// when evaluatorOnly is true, as engine.Start() has already created the only runner needed, or under strict
	// overcommit when no more runners fit in memory.
	var inflateErr defs.Error
	if want > 0 {
		var added int
		added, inflateErr = this.engine.InflatePoolBy(int(want))
		if added > 0 {
			threads += int32(added)
		}
	}

	this.threads.Store(threads)
	this.available.Store(threads)
	this.minAvailable.Store(threads)
	this.startFailErr = nil
	this.engineStarted.Store(true)
	if !evaluatorOnly {
		this.started.Store(true)
	}

	// The early return above means evaluatorOnly is true only when this call started the engine
	var action string
	switch {
	case evaluatorOnly:
		action = "Started js evaluator"
	case !engineStarted:
		action = "Started runner pool and js evaluator"
	default:
		action = "Started runner pool of js evaluator"
	}

	if threads < target {
		logging.Infof("%v for %v below its target of %v runners. Runner pool has %v runners.", action, this.name, target,
			threads)

		if hasEvaluatorError(inflateErr) {
			logging.Infof("Error while starting js evaluator for %v: %v", this.name, evaluatorErrorText(inflateErr))
		}
	} else {
		logging.Infof("%v for %v. Runner pool has %v runners.", action, this.name, threads)
	}

	return nil
}

// Records a failed start, logs it and returns the error.
func (this *evaluatorDesc) startFailed(reason interface{}) errors.Error {
	this.startFailTime = time.Now()
	this.startFailErr = errors.NewEvaluatorLoadingError(this.name, reason)
	logging.Errorf("Unable to start jsevaluator for %v: %v", this.name, reason)
	return this.startFailErr
}

// Grows the pool by a batch of runners.
// When in strict overcommit mode, the number of runners added to the pool is limited to what memory allows.
func (this *evaluatorDesc) grow() interface{} {
	if !this.amending.CompareAndSwap(false, true) {
		return nil
	}
	defer this.amending.Store(false)

	// Back off after a failed growth: until _GROW_BACKOFF has passed, return the last failure without trying again.
	// This avoids repeatedly trying to add runners before whatever made the growth fail has had time to recover.
	if this.growFailErr != nil && time.Since(this.growFailTime) < _GROW_BACKOFF {
		return this.growFailErr
	}

	threads := this.threads.Load()
	want := growStep(threads)
	if want <= 0 {
		return nil
	}

	var added int
	var reason interface{}
	if mode := overcommitMode(); mode == _OVERCOMMIT_NEVER {
		// Hold the lock shared by all engines while checking for free memory and creating the runners, so that
		// another engine cannot spend the same commit headroom
		commitLock.Lock()

		n := runnersThatFit(mode, want)
		if n == 0 {
			reason = "not enough memory commit left to add runners (vm.overcommit_memory = 2)"
			this.logGrowFailure(
				fmt.Sprintf("Unable to add %v target runners to js evaluator for %v. Runner pool has %v runners.", want,
					this.name, threads),
				fmt.Sprintf("Error while adding runners to js evaluator for %v: %v", this.name, reason))
		} else {
			added, reason = this.inflateBy(n)
		}

		commitLock.Unlock()
	} else {
		added, reason = this.inflateBy(want)
	}

	if added > 0 {
		this.growFailErr = nil
		return nil
	}

	if reason != nil {
		this.growFailTime = time.Now()
		this.growFailErr = reason
	}
	return reason
}

func (this *evaluatorDesc) inflateBy(n int32) (int, interface{}) {
	if n <= 0 {
		return 0, nil
	}

	newThreads, inflateErr := this.engine.InflatePoolBy(int(n))

	if newThreads > 0 {
		totThreads := this.threads.Add(int32(newThreads))
		this.available.Add(int32(newThreads))

		// The new runners are free, so add them to minAvailable too, as if they had been in the pool all along.
		this.minAvailable.Add(int32(newThreads))

		logging.Infof("Added %v of %v target runners to js evaluator for %v. Runner pool now has %v runners.", newThreads,
			n, this.name, totThreads)

		if hasEvaluatorError(inflateErr) {
			// some runners were added, so the growth still counts as a success
			this.logGrowFailure(fmt.Sprintf("Error while adding runners to js evaluator for %v: %v", this.name,
				evaluatorErrorText(inflateErr)))
		}

		return newThreads, nil
	}

	// No runners were added. Report it as a failure even if js-evaluator gave no error.
	// javascript.Execute() uses the failure to fail a nested UDF call that holds most of the busy runners, which would otherwise
	// wait for a free one until it times out.
	errorText := evaluatorErrorText(inflateErr)
	this.logGrowFailure(
		fmt.Sprintf("Unable to add %v target runners to js evaluator for %v. Runner pool has %v runners.", n, this.name,
			this.threads.Load()),
		fmt.Sprintf("Error while adding runners to js evaluator for %v: %v", this.name, errorText))

	return 0, errorText
}

// Logs a failure to grow the pool at most once a minute
func (this *evaluatorDesc) logGrowFailure(lines ...string) {
	now := time.Now().Unix()
	last := this.lastNoRoom.Load()

	if now-last >= 60 && this.lastNoRoom.CompareAndSwap(last, now) {
		for _, line := range lines {
			logging.Warnf("%s", line)
		}
	}
}

// Records the fewest free runners seen since the last shrink check
func (this *evaluatorDesc) noteAvailable(available int32) {
	for {
		m := this.minAvailable.Load()
		if available >= m || this.minAvailable.CompareAndSwap(m, available) {
			return
		}
	}
}

// Removes runners the pool no longer needs, keeping twice its recent peak use and never going below its minimum
// size. Under strict overcommit it removes them all at once to give the memory back. Otherwise it removes at most
// _SHRINK_STEP per call, so the pool winds down gradually and a returning burst has fewer runners to regrow.
func (this *evaluatorDesc) shrink() {
	if !this.started.Load() {
		return
	}

	if !this.amending.CompareAndSwap(false, true) {
		return
	}

	defer func() {
		this.amending.Store(false)

		if e := recover(); e != nil {
			logging.Errorf("Panic while shrinking the jsevaluator runner pool for %v: %v", this.name, e)
		}
	}()

	mode := overcommitMode()
	floor := int32(_START_RUNNERS)
	if mode == _OVERCOMMIT_NEVER {
		floor = _START_RUNNERS_COMMIT_LIMITED
	}

	threads := this.threads.Load()
	available := this.available.Load()

	// The shrink is based on the pool's peak use since the last check, or its current use if that is higher. so that
	// a burst that has just started keeps its runners. The peak is then reset for the next check.
	minAvail := min(this.minAvailable.Swap(available), available)
	target := shrinkTarget(threads, minAvail, floor)

	if threads <= target {
		return
	}

	n := threads - target
	if mode != _OVERCOMMIT_NEVER {
		n = min(n, _SHRINK_STEP)
	}

	dropped, _ := this.engine.DeflatePoolBy(int(n))
	if dropped <= 0 {
		return
	}

	totThreads := this.threads.Add(-int32(dropped))
	this.available.Add(-int32(dropped))

	// The removed runners were free, so take them off minAvailable too, as if they had never been in the pool.
	this.minAvailable.Add(-int32(dropped))

	logging.Infof("Removed %v of %v target runners from js evaluator for %v. Runner pool now has %v runners.", dropped,
		n, this.name, totThreads)
}

// Periodically shrinks pools that are mostly idle
func shrinkPools() {
	ticker := time.NewTicker(_SHRINK_INTERVAL)

	defer func() {
		ticker.Stop()

		// cannot panic and die
		if e := recover(); e != nil {
			logging.Errorf("Panic in the jsevaluator runner pool shrinker: %v. Restarting.", e)
			go shrinkPools()
		}
	}()

	for range ticker.C {
		external.shrink()
		internal.shrink()

		if tenants != nil {
			// TODO TENANT: a tenant can be removed and its engine shut down while it is being shrunk here (or while a
			// request grows its pool); js-evaluator then panics on its nil evaluator. shrink() recovers, but using a
			// tenant should be made safe against its engine being shut down.
			tenantsLock.RLock()
			descs := make([]*evaluatorDesc, 0, len(tenants))
			for _, desc := range tenants {
				descs = append(descs, desc)
			}
			tenantsLock.RUnlock()
			for _, desc := range descs {
				desc.shrink()
			}
		}
	}
}

func hasEvaluatorError(err defs.Error) bool {
	return err.Err != nil || err.Details != nil
}

func evaluatorErrorText(err defs.Error) interface{} {
	switch {
	case err.Details != nil:
		return err.Details
	case err.Err != nil:
		return fmt.Sprintf("%v %v", err.Message, err.Err)
	default:
		return "could not allocate threads, but no error received"
	}
}

func manageTenant(bucket string) {
	tenantsLock.Lock()
	desc := tenants[bucket]
	delete(tenants, bucket)
	tenantsLock.Unlock()
	if desc != nil {
		// TODO TENANT: the tenant can still be in use while its engine is shut down, and Shutdown() sets js-evaluator's
		// evaluator to nil. Shrinking, growing or filling the tenant's runner pool then panics, and its UDF executions,
		// EXPLAIN FUNCTION and library loads fail. Using a tenant should be made safe against its engine being shut down,
		// here or in js-evaluator.
		desc.engine.Shutdown()
		logging.Infof("Unloading jsevaluator tenant %v", bucket)
	}
}

func getEvaluator(name functions.FunctionName) (*evaluatorDesc, errors.Error) {
	var tenant string
	var err defs.Error

	path := name.Path()

	// yawser! a global UDF in serverless! Administrator must be up to something!
	if len(path) == 2 {
		tenant = "#internal"
	} else {
		tenant = path[1]
	}
	tenantsLock.RLock()
	desc := tenants[tenant]
	tenantsLock.RUnlock()
	if desc != nil {
		return desc, nil
	}

	// not there
	tenantsLock.Lock()

	// somebody created in the interim?
	desc = tenants[tenant]
	if desc != nil {
		tenantsLock.Unlock()
		return desc, nil
	}
	desc = &evaluatorDesc{}
	desc.engine, desc.libStore, err = newEngine(tenant)
	if err.Err != nil {
		tenantsLock.Unlock()
		if err.Details != nil {
			return nil, errors.NewEvaluatorLoadingError(tenant, err.Details)
		} else {
			errorText := fmt.Errorf("%v %v", err.Message, err.Err)
			return nil, errors.NewEvaluatorLoadingError(tenant, errorText.Error())
		}
	}
	desc.configured = true
	desc.name = tenant
	tenants[tenant] = desc
	tenantsLock.Unlock()
	return desc, nil
}

func (this *javascript) CheckAuthorize(name string, context functions.Context) bool {
	return true
}

// Returns a map of:
// Embedded: slice of strings. The Embedded query strings inside the JS UDF
// Dynamic:  slice of uint. The line numbers of Dynamic N1QL queries inside the JS UDF
func (this *javascript) FunctionStatements(name functions.FunctionName, body functions.FunctionBody,
	context functions.Context) (interface{}, errors.Error) {
	var evaluator *evaluatorDesc

	funcName := name.Name()
	funcBody, ok := body.(*javascriptBody)

	if !ok {
		return nil, errors.NewInternalFunctionError(goerrors.New("Wrong language being executed!"), funcName)
	}

	// Get the evaluator
	if funcBody.text == "" {
		evaluator = &external
	} else if tenant.IsServerless() {
		var err errors.Error
		evaluator, err = getEvaluator(name)
		if evaluator == nil {
			return nil, err
		}
	} else {
		evaluator = &internal
	}
	if err := evaluator.start(true); err != nil {
		return nil, err
	}

	var library string

	if funcBody.text == "" {
		// External JS UDF
		library = funcBody.libName
		funcName = funcBody.object

		// if nested paths are not specified, just use the unformalized library
		if library == "" {
			library = funcBody.library
		}
	} else {
		// N1QL managed JS UDF
		// If the function body's text has not already been loaded, load it
		library = nameToLibrary(name)
		_, isLoaded, _ := evaluator.libStore.Read(library)

		if !isLoaded {
			err1 := body.Load(name)
			if err1 != nil {
				return nil, err1
			}
		}

	}

	// Note: Since AllStatements() does not invoke a js runner - runner management is not necessary

	queries, err := evaluator.evaluator.AllStatements(library, funcName, functions.NewUdfBasicContext(context, funcBody.prefix))

	if err.Err != nil {
		if err.Details != nil {
			return nil, errors.NewFunctionStatementsError(fmt.Sprintf("(%v:%v)", library, funcName), funcName, err.Details)
		}

		return nil, errors.NewFunctionStatementsError(fmt.Sprintf("(%v:%v)", library, funcName), funcName,
			fmt.Sprintf("%v:%v", err.Err, err.Message))

	}

	rv := make(map[string]interface{}, 2)

	// slice of strings-  embedded query strings inside the UDF
	rv["embedded"] = queries.Embedded

	// slice of uint- the line numbers of Dynamic N1QL queries inside the UDF
	rv["dynamic"] = queries.Dynamic
	return rv, nil
}

func (this *javascript) Execute(name functions.FunctionName, body functions.FunctionBody, modifiers functions.Modifier,
	values []value.Value, context functions.Context) (value.Value, errors.Error) {

	var args []interface{}
	var evaluator *evaluatorDesc

	funcName := name.Name()
	funcBody, ok := body.(*javascriptBody)

	if !ok {
		return nil, errors.NewInternalFunctionError(goerrors.New("Wrong language being executed!"), funcName)
	}

	if funcBody.text == "" {
		evaluator = &external
	} else if tenant.IsServerless() {
		var err errors.Error
		evaluator, err = getEvaluator(name)
		if evaluator == nil {
			return nil, err
		}
	} else {
		evaluator = &internal
	}
	if err := evaluator.start(false); err != nil {
		return nil, err
	}

	if funcBody.varNames != nil && len(values) != len(funcBody.varNames) {
		return nil, errors.NewArgumentsMismatchError(funcName)
	}
	for i, _ := range values {
		args = append(args, values[i].Actual())
	}

	// the runners take timeouts in milliseconds
	timeout := int(context.GetTimeout().Milliseconds())
	if timeout == 0 || timeout > _MAX_TIMEOUT {
		timeout = _MAX_TIMEOUT
	}
	opts := defs.Options{
		SideEffects: (modifiers & functions.READONLY) == 0,
		Timeout:     uint32(timeout),
	}

	// Take a runner for this execution from the count of free runners, and give it back when the execution finishes.
	// 'available' is then the number of runners still free. When it is negative, no runner was free for this execution:
	// it waits in js-evaluator for one, and the value counts the executions waiting, this one included, as a negative
	// number.
	available := evaluator.available.Add(-1)
	defer evaluator.available.Add(1)
	evaluator.noteAvailable(available)
	levels := context.IncRecursionCount(1)
	defer context.IncRecursionCount(-1)
	if levels > _MAX_LEVELS {
		return nil, errors.NewFunctionExecutionNestedError(levels, funcName)
	}

	// Grow the runner pool when few runners are free; available is the number of runners left free
	// after this UDF execution took one. Growth is synchronous: this execution waits for it.
	// Once the pool is at its maximum size, it is not grown and UDF executions wait in js-evaluator
	// for a runner to be free.
	var errorText interface{}
	threads := evaluator.threads.Load()

	if available <= growThreshold(threads) && threads < _MAX_THREAD_COUNT {
		errorText = evaluator.grow()
	}

	// The pool could not grow. An execution that finds no runner free waits in js-evaluator until another execution
	// finishes and frees one. Usually that is fine: the busy runners belong to other requests, which finish on their
	// own, so the wait ends soon.
	//
	// A nested request is different. Each nesting level holds its runner while it waits for the level below, so the
	// request's own outer levels cannot finish until this execution does; only runners held by other requests can come
	// free for it. When the request itself holds most of the runners in use, it is mostly waiting on itself: few
	// runners can become free for it, so it is likely to stall until it times out. That is the case worth failing
	// early for.
	//
	// 'available' is the number of free runners left after this execution took one. When it is negative, there was no
	// free runner for this execution, so it waits in js-evaluator for one. When it is zero or more, this execution got
	// a runner and runs at once, so it cannot stall and is never failed here.
	if errorText != nil && available < 0 && levels > int((evaluator.threads.Load()-available)/2) {
		return nil, errors.NewEvaluatorInflatingError(evaluator.name, fmt.Errorf("%v", errorText))
	}

	var res interface{}
	var err defs.Error
	var library string

	if funcBody.text == "" {
		library = funcBody.libName
		funcName = funcBody.object

		// if nested paths are not specified, just use the unformalized library
		if library == "" {
			library = funcBody.library
		}
	} else {

		// If the function body's text has not already been loaded, load it
		library = nameToLibrary(name)
		_, isLoaded, _ := evaluator.libStore.Read(library)

		if !isLoaded {
			err1 := body.Load(name)
			if err1 != nil {
				return nil, err1
			}
		}

	}

	context.Park(nil, true)
	res, err = evaluator.evaluator.Evaluate(library, funcName, opts, args, functions.NewUdfContext(context, funcBody.prefix,
		name.Key()))
	context.Resume(true)

	// TODO TENANT
	context.RecordJsCU(time.Millisecond, 10*1024)
	switch {
	case err.Err == nil:
	case err.IsNestedErr:
		return nil, errors.NewInnerFunctionExecutionError(fmt.Sprintf("(%v:%v)", library, funcName),
			funcName, fmt.Errorf("%v", err.Message))
	case err.Details != nil:
		return nil, errors.NewFunctionExecutionError(fmt.Sprintf("(%v:%v)", library, funcName),
			funcName, err.Details)
	default:
		return nil, errors.NewFunctionExecutionError(fmt.Sprintf("(%v:%v)", library, funcName),
			funcName, fmt.Errorf("%v %v", err.Err, err.Message))
	}
	return value.NewValue(res), nil
}

func NewJavascriptBody(library, object, text string) (functions.FunctionBody, errors.Error) {
	return NewJavascriptBodyWithDetails(library, object, "", "", text)
}

func NewJavascriptBodyWithDetails(library, object, prefix, libName, text string) (functions.FunctionBody, errors.Error) {
	var evalName string
	enabled := false

	if text == "" {
		enabled = external.configured
		evalName = external.name
	} else if tenant.IsServerless() {
		enabled = tenants != nil
		evalName = "tenant evaluator"
	} else {
		enabled = internal.configured
		evalName = internal.name
	}
	if !enabled {
		return nil, errors.NewFunctionsDisabledError(evalName)
	}
	return &javascriptBody{library: library, object: object, prefix: prefix, libName: libName, text: text}, nil
}

func (this *javascriptBody) SetVarNames(vars []string) errors.Error {
	this.varNames = vars
	return nil
}

func (this *javascriptBody) SetStorage(context functions.Context, path []string) errors.Error {
	// If it is an Internal JS function
	if this.text != "" {
		return nil
	}

	var storageContext string

	if len(path) == 4 {
		storageContext = path[1] + "/" + path[2]
	}
	this.prefix = ""
	this.libName = this.library
	if context.IsTracked() && len(path) == 4 {
		this.prefix = storageContext
	}

	// check if nested library path is used
	firstSlash := strings.IndexByte(this.library, '/')
	switch firstSlash {
	case -1:

		// nothing, all good
		return nil
	case 0:

		// absolute paths are forbidden
	default:

		// relative path, adjust and allow
		if strings.HasPrefix(this.library, "./") && strings.IndexByte(this.library[2:], '/') < 0 {
			this.libName = this.library[2:]
			this.prefix = storageContext
			return nil
		} else if !context.IsTracked() && strings.HasPrefix(this.library, storageContext+"/") &&
			strings.IndexByte(this.library[len(storageContext)+1:], '/') < 0 {

			// for tenant scenarios, no nested path is allowed
			// for scope functions, only the function scope is allowed
			return nil
		}
	}
	return errors.NewFunctionLibraryPathError(this.library)
}

func (this *javascriptBody) Lang() functions.Language {
	return functions.JAVASCRIPT
}

func (this *javascriptBody) Body(object map[string]interface{}) {
	object["#language"] = "javascript"

	if this.varNames != nil {
		vars := make([]value.Value, len(this.varNames))
		for v, _ := range this.varNames {
			vars[v] = value.NewValue(this.varNames[v])
		}
		object["parameters"] = vars
	}

	if this.text != "" { // If is an Internal JS function
		object["text"] = this.text
	} else {
		object["library"] = this.library
		object["object"] = this.object

		if this.prefix != "" {
			object["prefix"] = this.prefix
		}
		if this.libName != "" {
			object["libName"] = this.libName
		}
	}
}

func (this *javascriptBody) Indexable() value.Tristate {

	// for now
	return value.FALSE
}

func (this *javascriptBody) SwitchContext() value.Tristate {
	return value.NONE
}

func (this *javascriptBody) IsExternal() bool {
	return true
}

func (this *javascriptBody) Privileges() (*auth.Privileges, errors.Error) {
	return nil, nil
}

func (this *javascriptBody) Test(name functions.FunctionName) errors.Error {

	// avoid overwriting any existing entry
	id := "test_" + nameToLibrary(name)
	err := this.load(name, id)
	this.unload(name, id)
	return err
}

func (this *javascriptBody) Load(name functions.FunctionName) errors.Error {
	return this.load(name, nameToLibrary(name))
}

func (this *javascriptBody) Unload(name functions.FunctionName) {
	this.unload(name, nameToLibrary(name))
}

func (this *javascriptBody) DeleteUdfPrepared(name functions.FunctionName) {
}

func (this *javascriptBody) load(name functions.FunctionName, id string) errors.Error {
	var evaluator *evaluatorDesc

	if this.text == "" {
		return nil
	}

	if tenant.IsServerless() {
		var err errors.Error

		evaluator, err = getEvaluator(name)
		if err != nil {
			return err
		}
	} else {
		evaluator = &internal
	}

	err := evaluator.libStore.Load(id, this.text)

	switch {
	case err.Err == nil:
		return nil
	case err.Details != nil:
		return errors.NewFunctionLoadingError(name.Name(), err.Details)
	default:
		errorText := fmt.Errorf("%v %v", err.Message, err.Err)
		return errors.NewFunctionLoadingError(name.Name(), errorText.Error())
	}
}

func (this *javascriptBody) unload(name functions.FunctionName, id string) {
	var evaluator *evaluatorDesc

	if this.text == "" {
		return
	}
	if tenant.IsServerless() {
		var err errors.Error

		evaluator, err = getEvaluator(name)
		if err != nil {
			return
		}
	} else {
		evaluator = &internal
	}
	evaluator.libStore.Unload(id)
}

func nameToLibrary(name functions.FunctionName) string {
	return algebra.PathFromParts(name.Path()...)
}
