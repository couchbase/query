//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package http

import (
	go_errors "errors"
	"fmt"
	"io"
	"io/ioutil"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/couchbase/cbauth"
	json "github.com/couchbase/go_json"
	adt "github.com/couchbase/goutils/go-cbaudit"
	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/distributed"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/execution"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/logging/resolver"
	"github.com/couchbase/query/memory"
	"github.com/couchbase/query/natural"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/prepareds"
	"github.com/couchbase/query/server"
	"github.com/couchbase/query/settings"
	"github.com/couchbase/query/tenant"
	"github.com/couchbase/query/timestamp"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

type httpRequest struct {
	server.BaseRequest
	resp        http.ResponseWriter
	req         *http.Request
	consistency scanConfigImpl

	writer       bufferedWriter
	httpRespCode int
	resultCount  int
	resultSize   int

	prefix   string
	indent   string
	refunded bool

	elapsedTime            time.Duration
	executionTime          time.Duration
	transactionElapsedTime time.Duration
	admissionWaitTime      time.Duration

	stmtCnt  int
	consCnt  int
	jsonArgs jsonArgs // ESCAPE analysis workaround
	urlArgs  urlArgs  // ESCAPE analysis workaround

	logger logging.Logger

	format Format
}

const _DEFAULT_SERVERLESS_REQUEST_TIMEOUT = time.Second * 120

var zeroScanVectorSource = &ZeroScanVectorSource{}

func newHttpRequest(rv *httpRequest, resp http.ResponseWriter, req *http.Request, bp BufferPool, size int, namespace string) {

	var httpArgs httpRequestArgs
	var err errors.Error

	// This is literally when we become aware of the request
	reqTime := time.Now()

	// Limit body size in case of denial-of-service attack
	req.Body = http.MaxBytesReader(resp, req.Body, int64(size))

	if req.Method != "GET" && req.Method != "POST" {
		err = errors.NewServiceErrorHTTPMethod(req.Method)
	}

	rv.format, err = contentNegotiation(resp, req, JSON, XML)

	if err == nil {
		const (
			URL_CONTENT  = "application/x-www-form-urlencoded"
			JSON_CONTENT = "application/json"
		)
		content_type := util.HeaderGet(req.Header, "Content-Type")
		if content_type == "" {
			content_type = URL_CONTENT
		}

		if strings.HasPrefix(content_type, JSON_CONTENT) {
			err = newJsonArgs(req, &rv.jsonArgs)
			httpArgs = &rv.jsonArgs
		} else {
			err = newUrlArgs(req, &rv.urlArgs)
			httpArgs = &rv.urlArgs
		}
	}

	rv.resp = resp
	rv.req = req
	server.NewBaseRequest(&rv.BaseRequest)
	rv.SetRequestTime(reqTime)

	// for GET method, only readonly access
	if req.Method == "GET" {
		rv.SetReadonly(value.TRUE)
	}

	userAgent := req.UserAgent()
	cbUserAgent := util.HeaderGet(req.Header, "CB-User-Agent")
	if cbUserAgent != "" {
		userAgent = userAgent + " (" + cbUserAgent + ")"
	}
	rv.SetUserAgent(userAgent)
	rv.SetRemoteAddr(req.RemoteAddr)

	if tenant.IsServerless() {
		rv.SetTimeout(_DEFAULT_SERVERLESS_REQUEST_TIMEOUT)
	}

	if err == nil {
		format := rv.format
		err = httpArgs.processParameters(rv)
		if err == nil && format != rv.format {
			// re-negoatiate the content type
			rv.format, err = contentNegotiation(resp, req, rv.format)
		}
	}

	if server.AwrCB.Active() && rv.MemoryQuota() == 0 && memory.NodeQuota() == 0 {
		rv.SetMemoryQuota(util.GiB * util.GiB) // force memory accounting but impose no practical limit
	}

	// update the logger with the request Id once it is known
	if rv.logger != nil {
		if rl, ok := rv.logger.(logging.RequestLogger); ok {
			rl.SetRequestId(rv.Id().String())
		}
		rv.logger.Infoa(func() string {
			name := tenant.EncodeNodeName(distributed.RemoteAccess().WhoAmI())
			return fmt.Sprintf("Request received at %v on %v", reqTime.Format(logging.SHORT_TIMESTAMP_FORMAT), name)
		})
	}

	if err == nil {
		err = rv.ProcessNatural()
	}

	if err == nil {
		if rv.stmtCnt == 0 {
			if rv.Natural() == "" {
				err = errors.NewServiceErrorMissingValue("statement or prepared")
			} else {
				// natural_context is required unless the request is a turn in a
				// chat session (natural_chatid), which takes its keyspaces from
				// the chat; on a chat turn a supplied natural_context is ignored
				// and not validated (see serviceNaturalRequest). Beyond that the
				// request picks a path by which credentials it carries: the
				// Capella iQ path (natural_cred and natural_orgid, both required
				// together) or the direct path (natural_config). If neither
				// path's params are present, fail here.
				missingForNatural := []string{}
				if rv.NaturalContext() == "" && rv.NaturalChatId() == "" {
					missingForNatural = append(missingForNatural, "\"natural_context\"")
				}

				if natural.IsCapellaPath(rv.NaturalCred(), rv.NaturalOrganizationId()) {
					// Capella iQ path intended. Both credentials are mandatory;
					// name whichever is missing so the caller gets a clear error
					// here rather than a confusing failure deep inside iQ.
					missingForNatural = append(missingForNatural,
						natural.CapellaMissingCreds(rv.NaturalCred(), rv.NaturalOrganizationId())...)
				} else if rv.NaturalConfig() == nil {
					missingForNatural = append(missingForNatural, natural.MissingNaturalConfigParam)
				}
				if len(missingForNatural) > 0 {
					missingParams := strings.Join(missingForNatural, ",")
					err = errors.NewNaturalLanguageRequestError(errors.E_NL_MISSING_NL_PARAM, missingParams)
				}
			}
		} else if rv.stmtCnt > 1 {
			err = errors.NewServiceErrorMultipleValues("statement and prepared")
		}
	}

	var creds *auth.Credentials
	var err1 errors.Error

	if err == nil {
		// handle parameters that can't be handled dynamically
		// get credentials even in case of error - for auditing and logging

		// Creds check
		creds, err1 = httpArgs.getCredentials()

		if err1 == nil {
			creds.HttpRequest = req
			rv.SetCredentials(creds)

			// This means we got creds. Now we need to see if they are authorized users.
			err1 = datastore.GetDatastore().Authorize(nil, creds)
			if err1 != nil || len(creds.AuthenticatedUsers) == 0 {

				// This means the users associated with the input credentials do not have authorization.
				// Throw an error
				err1 = errors.NewAdminAuthError(err1, "cause: Failure to authenticate user")
			}
		}
		err = err1
	}

	if creds == nil {
		rv.SetCredentials(&auth.Credentials{HttpRequest: req})
	}

	if err == nil {
		rv.SetNamedArgs(httpArgs.getNamedArgs())
		if rv.consCnt > 0 {
			defaultNamespace := rv.Namespace()
			if defaultNamespace == "" {
				defaultNamespace = namespace
			}
			err = getScanConfiguration(rv.TxId(), &rv.consistency, httpArgs, defaultNamespace)
			if err == nil {
				rv.SetScanConfiguration(&rv.consistency)
			}
		} else {
			getEmptyScanConfiguration(&rv.consistency)
			rv.SetScanConfiguration(&rv.consistency)
		}
	}

	NewBufferedWriter(&rv.writer, rv, bp)

	if err != nil {
		rv.Fail(err)
	}
	// start - temporary logging of requests
	dfn := func() string {
		u, _, _ := cbauth.ExtractCredsGeneric(req.Header)
		data := make(map[string]interface{}, 7)
		data["user"] = u
		if prepared := rv.Prepared(); prepared != nil {
			data["prepared"] = prepared.Name()
		}
		data["request"] = rv.Id().String()
		data["statement"] = rv.EventStatement()
		data["natural"] = rv.Natural()
		data["query_context"] = rv.QueryContext()
		sensitive := rv.Sensitive()
		namedArgs := httpArgs.getFormattedNamedArgs()
		for k, v := range namedArgs {
			if sensitive || server.SensitiveArg(v) {
				namedArgs[k] = server.REDACTED_VALUE
			}
		}
		data["named_args"] = namedArgs
		data["client_context_id"] = rv.ClientContextId()
		// only include fields not already processed in args
		a := make(map[string]interface{})
		if rv.jsonArgs.req != nil {
			for i := 0; i < rv.jsonArgs.args.count; i++ {
				if _, ok := data[rv.jsonArgs.args.parms[i].name]; !ok && rv.jsonArgs.args.parms[i].name != "creds" {
					a[rv.jsonArgs.args.parms[i].name] = logArg(rv.jsonArgs.args.parms[i].val, sensitive)
				}
			}
		} else {
			for param, val := range req.Form {
				if _, ok := data[param]; !ok && param != "creds" {
					a[param] = logArg(val, sensitive)
				}
			}
		}
		data["args"] = a
		b, _ := json.Marshal(data)
		return string(b)
	}
	logging.Tracea(dfn)
	if rv.logger != nil {
		rv.logger.Infoa(dfn)
	}
	// end - temporary logging of requests
	rv.jsonArgs = jsonArgs{}
	rv.urlArgs = urlArgs{}
	rv.Output().AddPhaseTime(execution.SETUP, time.Since(reqTime))
}

// a parameter may be the text of a statement with a secret
func logArg(val any, sensitive bool) any {
	switch val := val.(type) {
	case string:
		sensitive = sensitive || util.IsSensitiveStatement(val)
	case []string:
		sensitive = sensitive || slices.ContainsFunc(val, util.IsSensitiveStatement)
	case []any:
		rv := make([]any, len(val))
		for i := range val {
			rv[i] = logArg(val[i], sensitive)
		}
		return rv
	case value.Value:
		sensitive = sensitive || server.SensitiveArg(val)
	}
	if sensitive {
		return server.REDACTED_VALUE
	}
	return val
}

// For audit.Auditable interface.
// Nodename is dependent on the protocol and not the base request
func (this *httpRequest) EventNodeName() string {
	ret := distributed.RemoteAccess().WhoAmI()
	if ret == "" {
		ret = "local_node"
	}
	return ret
}

func handleStatement(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	statement, err := httpArgs.getStringVal(parm, val)
	if err == nil {
		if rv.Natural() != "" {
			return errors.NewServiceErrorMultipleValues("natural and statement")
		} else {
			rv.SetStatement(statement)
			rv.IncrementStatementCount()
		}
	}
	return err
}

func handleEncodedPlan(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	return httpArgs.storeDirect(_ENCODED_PLAN, parm, val)
}

func handlePrepared(rv *httpRequest, httpArgs httpRequestArgs, parm string, val any) errors.Error {
	var phaseTime time.Duration

	log := rv.logger
	if log == nil {
		log = logging.NULL_LOG
	}

	if rv.Natural() != "" {
		return errors.NewServiceErrorMultipleValues("natural and prepared")
	}

	planStabilityMode := settings.GetPlanStabilityMode()
	planStabilityErrorPolicy := settings.GetPlanStabilityErrorPolicy()
	prepared_name, prepared, err := getPrepared(httpArgs, rv.QueryContext(), parm, val, &phaseTime,
		planStabilityMode, planStabilityErrorPolicy, rv.ScanConsistency(), log)

	// MB-18841 (encoded_plan processing affects latency)
	// MB-19509 (encoded_plan may corrupt cache)
	// MB-19659 (spurious 4080 on multi node reprepare)
	// MB-27355 / MB-27778 (distrubute plans / deprecate encoded_plan)
	// If an encoded_plan has been supplied, only decode it
	// when the prepared statement can't be found, for backwards
	// compatibility with older SDKs
	if util.IsFeatureEnabled(util.GetN1qlFeatureControl(), util.N1QL_ENCODED_PLAN) &&
		err != nil && err.Code() == errors.E_NO_SUCH_PREPARED {
		encoded_plan, plan_err := httpArgs.getString(_ENCODED_PLAN, "")
		if plan_err == nil && encoded_plan != "" && encoded_plan != prepareds.EmptyPlan {

			// in serverless mode, use of encoded plan is not allowed
			if tenant.IsServerless() {
				return errors.NewEncodedPlanUseNotAllowedError()
			}

			var decoded_plan *plan.Prepared

			// Monitoring API: we only need to track the prepared
			// statement if we couldn't do it in getPrepared()
			// the plan stability error policy applies to a plan supplied by the client
			decoded_plan, plan_err, _ = prepareds.DecodePreparedWithContext(prepared_name, rv.QueryContext(), encoded_plan,
				(prepared == nil), &phaseTime, true, false, planStabilityMode != settings.PS_MODE_OFF, false,
				planStabilityMode, planStabilityErrorPolicy, log)
			if plan_err != nil {
				err = plan_err
			} else if decoded_plan != nil {
				prepared = decoded_plan
				err = nil
			}
		}
		if err == nil && plan_err != nil {
			err = plan_err
		}
	}
	if prepared != nil {
		if phaseTime != 0 {
			rv.Output().AddPhaseTime(execution.REPREPARE, phaseTime)
		}
		rv.SetPrepared(prepared)
		rv.IncrementStatementCount()
	}
	return err
}

func handlePositionalArgs(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	positionalArgs, err := httpArgs.getPositionalArgs(parm, val)
	if err == nil {
		rv.SetPositionalArgs(positionalArgs)
	}
	return err
}

func handleNamespace(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	namespace, err := httpArgs.getStringVal(parm, val)
	if err == nil {
		rv.SetNamespace(namespace)
	}
	return err
}

func handleTimeout(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	var timeout time.Duration

	t, err := httpArgs.getStringVal(parm, val)
	if err == nil && t != "" {
		timeout, err = newDuration(t)
		if err == nil {
			rv.SetTimeout(timeout)
		}
	}
	return err
}

func handleMaxParallelism(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	max_parallelism, err := httpArgs.getIntVal(parm, val)
	if err == nil {
		rv.SetMaxParallelism(max_parallelism)
	}
	return err
}

func handleScanCap(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	scan_cap, err := httpArgs.getInt64Val(parm, val)
	if err == nil {
		rv.SetScanCap(scan_cap)
	}
	return err
}

func handlePipelineCap(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	pipeline_cap, err := httpArgs.getInt64Val(parm, val)
	if err == nil {
		rv.SetPipelineCap(pipeline_cap)
	}
	return err
}

func handlePipelineBatch(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	pipeline_batch, err := httpArgs.getIntVal(parm, val)
	if err == nil {
		rv.SetPipelineBatch(pipeline_batch)
	}
	return err
}

func handleReadonly(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	readonly, err := httpArgs.getTristateVal(parm, val)
	if err == nil {
		if rv.req.Method == "GET" && readonly == value.FALSE {
			err = errors.NewServiceInvalidValueError("false", READONLY, " This cannot be used with HTTP GET method.")
		} else {
			rv.SetReadonly(readonly)
		}
	}
	return err
}

func handleMetrics(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	metrics, err := httpArgs.getTristateVal(parm, val)
	if err == nil {
		rv.SetMetrics(metrics)
	}
	return err
}

func handleFormat(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	format_field, err := httpArgs.getStringVal(parm, val)
	if err == nil && format_field != "" {
		format := newFormat(format_field)
		switch format {
		case UNDEFINED_FORMAT:
			err = errors.NewServiceErrorUnrecognizedValue(FORMAT, format_field)
		case JSON:
			rv.format = format
		case XML:
			rv.format = format
		default:
			err = errors.NewServiceErrorNotImplemented(FORMAT, format_field)
		}
	}
	return err
}

func handleSignature(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	signature, err := httpArgs.getTristateVal(parm, val)
	if err == nil {
		rv.SetSignature(signature)
	}
	return err
}

func handleCompression(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	compression_field, err := httpArgs.getStringVal(parm, val)
	if err == nil && compression_field != "" {
		compression := newCompression(compression_field)
		if compression == UNDEFINED_COMPRESSION {
			err = errors.NewServiceErrorUnrecognizedValue(COMPRESSION, compression_field)
		} else if compression != NONE {
			err = errors.NewServiceErrorNotImplemented(COMPRESSION, compression_field)
		}
	}
	return err
}

func handleEncoding(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	encoding_field, err := httpArgs.getStringVal(parm, val)
	if err == nil && encoding_field != "" {
		encoding := newEncoding(encoding_field)
		if encoding == UNDEFINED_ENCODING {
			err = errors.NewServiceErrorUnrecognizedValue(ENCODING, encoding_field)
		} else if encoding != UTF8 {
			err = errors.NewServiceErrorNotImplemented(ENCODING, encoding_field)
		}
	}
	return err
}

func handlePretty(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	pretty, err := httpArgs.getTristateVal(parm, val)
	if err == nil {
		rv.SetPretty(pretty)
	}
	return err
}

func handleAutoPrepare(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	autoPrepare, err := httpArgs.getTristateVal(parm, val)
	if err == nil {
		if rv.AutoExecute() == value.TRUE {
			return errors.NewServiceErrorMultipleValues("auto_execute and auto_prepare")
		} else {
			rv.SetAutoPrepare(autoPrepare)
		}
	}
	return err
}

func handleAutoExecute(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	autoExecute, err := httpArgs.getTristateVal(parm, val)
	if err == nil {
		if rv.AutoPrepare() == value.TRUE {
			return errors.NewServiceErrorMultipleValues("auto_execute and auto_prepare")
		} else {
			rv.SetAutoExecute(autoExecute)
		}
	}
	return err
}

func handleCreds(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	return httpArgs.storeDirect(_CREDS, parm, val)
}

func handleConsistency(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	rv.consCnt++
	err := httpArgs.storeDirect(_SCAN_CONSISTENCY, parm, val)
	if err == nil {
		if s, serr := httpArgs.getString(_SCAN_CONSISTENCY, "NOT_SET"); serr == nil {
			if level := newScanConsistency(s); level != server.UNDEFINED_CONSISTENCY {
				rv.consistency.scan_level = level
				rv.SetScanConfiguration(&rv.consistency)
			}
		}
	}
	return err
}

func handleScanWait(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	rv.consCnt++
	return httpArgs.storeDirect(_SCAN_WAIT, parm, val)
}

func handleScanVector(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	rv.consCnt++
	return httpArgs.storeDirect(_SCAN_VECTOR, parm, val)
}

func handleScanVectors(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	rv.consCnt++
	return httpArgs.storeDirect(_SCAN_VECTORS, parm, val)
}

func handleClientContextID(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	client_id, err := httpArgs.getStringVal(parm, val)
	if err != nil {
		return err
	}
	client_id, err = getClientID(client_id)
	if err == nil {
		rv.SetClientID(client_id)
	}
	return err
}

func handleControls(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	controls, err := getControlsRequest(httpArgs, parm, val)
	if err == nil {
		rv.SetControls(controls)
	}
	return err
}

func handleProfile(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	prof, err := getProfileRequest(httpArgs, parm, val)
	if err == nil {
		rv.SetProfile(prof)
	}
	return err
}

func handleN1QLFeatCtrl(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	n1qlFeatureControl, err := httpArgs.getUint64Val(parm, val)
	if err == nil {
		rv.SetFeatureControls(n1qlFeatureControl)
	}
	return err
}

func handleMaxIndexAPI(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	indexApiVer, err := httpArgs.getIntVal(parm, val)
	if err == nil {
		rv.SetIndexApiVersion(indexApiVer)
	}
	return err
}

func handleQueryContext(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	queryContext, err := httpArgs.getStringVal(QUERY_CONTEXT, val)
	if err == nil {
		err = algebra.ValidateQueryContext(queryContext)
		if err == nil {
			rv.SetQueryContext(queryContext)
		}
	}
	return err
}

func handleUseFts(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	useFts, err := httpArgs.getTristateVal(parm, val)
	if err == nil {
		rv.SetUseFts(useFts == value.TRUE)
	}
	return err
}

func handleMemoryQuota(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	memoryQuota, err := httpArgs.getUint64Val(parm, val)
	if err == nil {
		rv.SetMemoryQuota(memoryQuota)
	}
	return err
}

func handleUseCBO(rv *httpRequest, httpsArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	useCBO, err := httpsArgs.getTristateVal(parm, val)
	if err == nil {
		rv.SetUseCBO(useCBO == value.TRUE)
	}
	return err
}

func handleTxId(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	txid, err := httpArgs.getStringVal(parm, val)
	if err == nil {
		rv.SetTxId(txid)
	}
	return err
}

func handleTxImplicit(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	tximplicit, err := httpArgs.getTristateVal(parm, val)
	if err == nil {
		rv.SetTxImplicit(tximplicit == value.TRUE)
	}

	return err
}

func handleTxStmtNum(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	txstmtnum, err := httpArgs.getInt64Val(parm, val)
	if err == nil {
		rv.SetTxStmtNum(txstmtnum)
	}
	return err
}

func handleTxTimeout(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	var timeout time.Duration

	t, err := httpArgs.getStringVal(parm, val)
	if err == nil && t != "" {
		timeout, err = newDuration(t)
		if err == nil {
			rv.SetTxTimeout(timeout)
		}
	}

	return err
}

func handleDurabilityLevel(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	dLevel, err := httpArgs.getStringVal(parm, val)

	if err == nil {
		if l := datastore.DurabilityNameToLevel(dLevel); l >= 0 {
			rv.SetDurabilityLevel(l)
		} else {
			err = errors.NewServiceErrorBadValue(fmt.Errorf("%s is invalid", parm), parm)
		}
	}

	return err
}

func handleDurabilityTimeout(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	var timeout time.Duration

	t, err := httpArgs.getStringVal(parm, val)
	if err == nil && t != "" {
		timeout, err = newDuration(t)
		if err == nil {
			rv.SetDurabilityTimeout(timeout)
		}
	}
	return err
}

func handleTxData(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	txData, err := httpArgs.getTxData(parm, val)
	if err == nil && len(txData) > 0 {
		rv.SetTxData(txData)
	}
	return err
}

func handleKvTimeout(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	var timeout time.Duration

	t, err := httpArgs.getStringVal(parm, val)
	if err == nil && t != "" {
		timeout, err = newDuration(t)
		if err == nil {
			rv.SetKvTimeout(timeout)
		}
	}

	return err
}

const _MAX_SCAN_REPORT_WAIT = time.Second * 15

func handleScanReportWait(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	var timeout time.Duration

	t, err := httpArgs.getStringVal(parm, val)
	if err == nil && t != "" {
		timeout, err = newDuration(t)
		if err == nil {
			if timeout < 0 || timeout > _MAX_SCAN_REPORT_WAIT {
				return errors.NewServiceErrorBadValue(fmt.Errorf("%s is invalid, duration must be positive and less than or equal to 15 seconds", parm), parm)
			}
			rv.SetScanReportWait(timeout)
		}
	}

	return err
}

func handleAtrCollection(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	s, err := httpArgs.getStringVal(parm, val)
	if err == nil && s != "" {
		rv.SetAtrCollection(s)
	}

	return err
}

func handleNumAtrs(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	n, err := httpArgs.getUint64Val(parm, val)
	if err == nil {
		if n <= 0 || n >= (1<<16) {
			err = errors.NewServiceErrorBadValue(go_errors.New("number of Atrs is invalid"), parm)
		} else {
			rv.SetNumAtrs(int(n))
		}
	}
	return err
}

func handlePreserveExpiry(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	preserveExpiry, err := httpArgs.getTristateVal(parm, val)
	if err == nil {
		rv.SetPreserveExpiry(preserveExpiry == value.TRUE)
	}
	return err
}

func handleErrorLimit(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	limit, err := httpArgs.getIntVal(parm, val)
	if err == nil {
		rv.SetErrorLimit(limit)
	}
	return err
}

func handleSortProjection(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	sp, err := httpArgs.getTristateVal(parm, val)
	if err == nil {
		if sp == value.FALSE {
			rv.SetSortProjection(false)
		} else {
			rv.SetSortProjection(true)
		}
	}
	return err
}

func handleLogLevel(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	v, err := httpArgs.getStringVal(parm, val)
	if err != nil {
		return err
	}
	l, ok, filter := logging.ParseLevel(v)
	if !ok {
		i := strings.Index(v, ":")
		if i != -1 {
			lgr, err := resolver.NewLogger(strings.ToLower(v[:i]))
			if err != nil {
				return errors.NewServiceErrorBadValue(errors.NewServiceErrorUnrecognizedValue("logger", v), parm)
			}
			rv.logger = lgr
			if rl, ok := rv.logger.(logging.RequestLogger); ok {
				rl.SetRequestId(rv.Id().String())
			}
			l, ok, filter = logging.ParseLevel(v[i+1:])
		}
	}
	if !ok {
		return errors.NewServiceErrorBadValue(errors.NewServiceErrorUnrecognizedValue("loglevel", v), parm)
	}
	if l == logging.NONE {
		rv.logger = nil
	}
	if rv.logger == nil {
		if l != logging.NONE {
			rv.logger, _ = resolver.NewLogger("builtin")
			if rl, ok := rv.logger.(logging.RequestLogger); ok {
				rl.SetRequestId(rv.Id().String())
			}
		} else {
			return nil
		}
	}
	rv.SetLogLevel(l)
	if filterLogger, ok := rv.logger.(interface{ SetDebugFilter(string) }); ok {
		filterLogger.SetDebugFilter(filter)
	}
	return nil
}

func handleUseReplica(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	ur, err := httpArgs.getStringVal(parm, val)

	if err != nil {
		return err
	}

	urs, ok := value.ParseTristateString(ur)

	if !ok {
		return errors.NewServiceErrorBadValue(errors.NewServiceErrorUnrecognizedValue("use_replica", ur), parm)
	}

	rv.SetUseReplica(urs)

	return nil
}

// For audit.Auditable interface.
func (this *httpRequest) ElapsedTime() float64 {
	return this.elapsedTime.Seconds()
}

// For audit.Auditable interface.
func (this *httpRequest) ExecutionTime() float64 {
	return this.executionTime.Seconds()
}

// For audit.Auditable interface.
func (this *httpRequest) TransactionElapsedTime() float64 {
	return this.transactionElapsedTime.Seconds()
}

// For audit.Auditable interface.
func (this *httpRequest) EventResultCount() int {
	return this.resultCount
}

// For audit.Auditable interface.
func (this *httpRequest) EventResultSize() int {
	return this.resultSize
}

// For audit.Auditable interface.
func (this *httpRequest) EventErrorCount() int {
	return this.GetErrorCount()
}

// For audit.Auditable interface.
func (this *httpRequest) EventErrorMessage() []errors.Error {
	return this.Errors()
}

// For audit.Auditable interface.
func (this *httpRequest) EventWarningCount() int {
	return this.GetWarningCount()
}

// For audit.Auditable interface.
func (this *httpRequest) EventStatus() string {
	state := this.State()
	if state == server.COMPLETED {
		if this.GetErrorCount() == 0 {
			state = server.SUCCESS
		} else {
			state = server.ERRORS
		}
	}

	return state.StateName()
}

// For audit.Auditable interface.
func (this *httpRequest) EventGenericFields() adt.GenericFields {
	return adt.GetAuditBasicFields(this.req)
}

// for audit.Auditable interface.
func (this *httpRequest) EventRemoteAddress() string {
	return this.req.RemoteAddr
}

// for audit.Auditable interface.
func (this *httpRequest) EventLocalAddress() string {
	ctx := this.req.Context()
	if ctx != nil {
		addr, ok := ctx.Value(http.LocalAddrContextKey).(net.Addr)
		if ok && addr != nil {
			return addr.String()
		}
	}
	return ""
}

func (this *httpRequest) SetLogLevel(level logging.Level) {
	if this.logger != nil {
		this.logger.SetLevel(level)
	}
}

func (this *httpRequest) LogLevel() logging.Level {
	if this.logger != nil {
		return this.logger.Level()
	}
	return logging.NONE
}

// for audit.Auditable interface.
func (this *httpRequest) TransactionRemainingTime() string {
	if !this.TransactionStartTime().IsZero() && this.Type() != "COMMIT" && this.Type() != "ROLLBACK" {
		remTime := this.TxTimeout() - time.Since(this.TransactionStartTime())
		if remTime > 0 {
			return util.FormatDuration(remTime, this.DurationStyle())
		}
	}
	return ""
}

func (this *httpRequest) SetAdmissionWaitTime(d time.Duration) {
	this.admissionWaitTime = d
}

func (this *httpRequest) AdmissionWaitTime() time.Duration {
	return this.admissionWaitTime
}

func (this *httpRequest) IncrementStatementCount() {
	this.stmtCnt++
}

const ( // Request argument names
	MAX_PARALLELISM    = "max_parallelism"
	SCAN_CAP           = "scan_cap"
	PIPELINE_CAP       = "pipeline_cap"
	PIPELINE_BATCH     = "pipeline_batch"
	READONLY           = "readonly"
	METRICS            = "metrics"
	NAMESPACE          = "namespace"
	TIMEOUT            = "timeout"
	ARGS               = "args"
	PREPARED           = "prepared"
	ENCODED_PLAN       = "encoded_plan"
	STATEMENT          = "statement"
	FORMAT             = "format"
	ENCODING           = "encoding"
	COMPRESSION        = "compression"
	SIGNATURE          = "signature"
	PRETTY             = "pretty"
	SCAN_CONSISTENCY   = "scan_consistency"
	SCAN_WAIT          = "scan_wait"
	SCAN_VECTOR        = "scan_vector"
	SCAN_VECTORS       = "scan_vectors"
	CREDS              = "creds"
	CLIENT_CONTEXT_ID  = "client_context_id"
	PROFILE            = "profile"
	CONTROLS           = "controls"
	N1QL_FEAT_CTRL     = "n1ql_feat_ctrl"
	MAX_INDEX_API      = "max_index_api"
	AUTO_PREPARE       = "auto_prepare"
	AUTO_EXECUTE       = "auto_execute"
	QUERY_CONTEXT      = "query_context"
	USE_FTS            = "use_fts"
	MEMORY_QUOTA       = "memory_quota"
	USE_CBO            = "use_cbo"
	TXID               = "txid"
	TXIMPLICIT         = "tximplicit"
	TXSTMTNUM          = "txstmtnum"
	TXTIMEOUT          = "txtimeout"
	TXDATA             = "txdata"
	DURABILITY_LEVEL   = "durability_level"
	DURABILITY_TIMEOUT = "durability_timeout"
	KVTIMEOUT          = "kvtimeout"
	SCANREPORTWAIT     = "scanreport_wait"
	ATRCOLLECTION      = "atrcollection"
	NUMATRS            = "numatrs"
	PRESERVE_EXPIRY    = "preserve_expiry"
	ERROR_LIMIT        = "error_limit"
	SORT_PROJECTION    = "sort_projection"
	LOGLEVEL           = "loglevel"
	USE_REPLICA        = "use_replica"
	DURATION_STYLE     = "duration_style"
	NATURAL            = "natural"
	NATURAL_CRED       = "natural_cred"
	NATURAL_ORGID      = "natural_orgid"
	NATURAL_CONTEXT    = "natural_context"
	NATURAL_HINT       = "natural_hint"
	NATURAL_OUTPUT     = "natural_output"
	NATURAL_EXECUTE    = "natural_execute"
	NATURAL_CHATID     = "natural_chatid"
	NATURAL_VENDOR     = "natural_vendor"
	NATURAL_MODEL      = "natural_model"
	NATURAL_CONFIG     = "natural_config"
)

type argHandler struct {
	fn      func(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error
	initial bool
}

var _PARAMETERS = map[string]*argHandler{
	N1QL_FEAT_CTRL: {handleN1QLFeatCtrl, true},
	MAX_INDEX_API:  {handleMaxIndexAPI, true},
	QUERY_CONTEXT:  {handleQueryContext, true},
	NAMESPACE:      {handleNamespace, true},
	ENCODED_PLAN:   {handleEncodedPlan, true},
	TXID:           {handleTxId, true},

	STATEMENT:         {handleStatement, false},
	PREPARED:          {handlePrepared, false},
	CREDS:             {handleCreds, false},
	ARGS:              {handlePositionalArgs, false},
	TIMEOUT:           {handleTimeout, false},
	SCAN_CONSISTENCY:  {handleConsistency, true},
	SCAN_WAIT:         {handleScanWait, false},
	SCAN_VECTOR:       {handleScanVector, false},
	SCAN_VECTORS:      {handleScanVectors, false},
	MAX_PARALLELISM:   {handleMaxParallelism, false},
	SCAN_CAP:          {handleScanCap, false},
	PIPELINE_CAP:      {handlePipelineCap, false},
	PIPELINE_BATCH:    {handlePipelineBatch, false},
	READONLY:          {handleReadonly, false},
	METRICS:           {handleMetrics, false},
	FORMAT:            {handleFormat, false},
	ENCODING:          {handleEncoding, false},
	COMPRESSION:       {handleCompression, false},
	SIGNATURE:         {handleSignature, false},
	PRETTY:            {handlePretty, false},
	CLIENT_CONTEXT_ID: {handleClientContextID, false},
	PROFILE:           {handleProfile, false},
	CONTROLS:          {handleControls, false},
	AUTO_PREPARE:      {handleAutoPrepare, false},
	AUTO_EXECUTE:      {handleAutoExecute, false},
	USE_FTS:           {handleUseFts, false},
	MEMORY_QUOTA:      {handleMemoryQuota, false},
	USE_CBO:           {handleUseCBO, false},
	TXIMPLICIT:        {handleTxImplicit, false},
	TXSTMTNUM:         {handleTxStmtNum, false},
	TXTIMEOUT:         {handleTxTimeout, false},
	TXDATA:            {handleTxData, false},
	DURABILITY_LEVEL:  {handleDurabilityLevel, false},
	//	DURABILITY_TIMEOUT: {handleDurabilityTimeout, false},
	KVTIMEOUT:       {handleKvTimeout, false},
	SCANREPORTWAIT:  {handleScanReportWait, false},
	ATRCOLLECTION:   {handleAtrCollection, false},
	NUMATRS:         {handleNumAtrs, false},
	PRESERVE_EXPIRY: {handlePreserveExpiry, false},
	ERROR_LIMIT:     {handleErrorLimit, false},
	SORT_PROJECTION: {handleSortProjection, false},
	LOGLEVEL:        {handleLogLevel, false},
	USE_REPLICA:     {handleUseReplica, false},
	DURATION_STYLE:  {handleDurationStyle, false},

	// accept query written in Natural Language
	NATURAL:         {handleNatural, false},
	NATURAL_CRED:    {handleNaturalCred, false},
	NATURAL_ORGID:   {handleNaturalOrgId, false},
	NATURAL_CONTEXT: {handleNaturalContext, false},
	NATURAL_HINT:    {handleNaturalHint, false},
	NATURAL_OUTPUT:  {handleNaturalOutput, false},
	NATURAL_EXECUTE: {handleNaturalExecute, false},
	NATURAL_CHATID:  {handleNaturalChatId, false},
	NATURAL_VENDOR:  {handleNaturalVendor, false},
	NATURAL_MODEL:   {handleNaturalModel, false},
	NATURAL_CONFIG:  {handleNaturalConfig, false},
}

// common storage for the httpArgs implementations
const (
	_ENCODED_PLAN = int(iota)
	_CREDS
	_SCAN_CONSISTENCY
	_SCAN_WAIT
	_SCAN_VECTOR
	_SCAN_VECTORS

	_DIRECT_MAX
)

type directAccess [_DIRECT_MAX]interface{}

type parmValue struct {
	name string
	val  interface{}
	fn   func(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error
}

// this is a bit of a hack because golang doesn't allow map constants (can't size an array at compile time based on a map)
// and is a bit clumsy with statically allocated slice buffers
// remember to resize initialArray and argsArray approriately if _PARAMETERS changes
type parmList interface {
	add(name string, val interface{}, fn func(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error)
	slice() []parmValue
}

type initialArray struct {
	count int
	parms [10]parmValue
}

func (ia *initialArray) slice() []parmValue {
	return ia.parms[0:ia.count]
}

func (ia *initialArray) add(name string, val interface{}, fn func(rv *httpRequest, httpArgs httpRequestArgs, parm string,
	val interface{}) errors.Error) {

	ia.parms[ia.count].name = name
	ia.parms[ia.count].val = val
	ia.parms[ia.count].fn = fn
	ia.count++
}

type argsArray struct {
	count int
	parms [30]parmValue
}

func (aa *argsArray) slice() []parmValue {
	return aa.parms[0:aa.count]
}

func (aa *argsArray) add(name string, val interface{}, fn func(rv *httpRequest, httpArgs httpRequestArgs, parm string,
	val interface{}) errors.Error) {

	aa.parms[aa.count].name = name
	aa.parms[aa.count].val = val
	aa.parms[aa.count].fn = fn
	aa.count++
}

func getPrepared(a httpRequestArgs, queryContext string, parm string, val interface{},
	phaseTime *time.Duration, planStabilityMode settings.PlanStabilityMode,
	planStabilityErrorPolicy settings.PlanStabilityErrorPolicy, scanConsistency datastore.ScanConsistency,
	log logging.Log) (string, *plan.Prepared, errors.Error) {

	prepared_name, err := a.getPreparedName(parm, val)
	if err != nil || prepared_name == "" {
		log.Debugf("%v %v", parm, err)
		return "", nil, err
	}

	// Monitoring API: track prepared statement access
	prepared, err := prepareds.GetPreparedWithContext(prepared_name, queryContext, nil,
		prepareds.OPT_TRACK|prepareds.OPT_REMOTE|prepareds.OPT_VERIFY, phaseTime,
		planStabilityMode, planStabilityErrorPolicy, scanConsistency, log)
	if err != nil || prepared == nil {
		log.Debugf("%v %v", prepared_name, err)
		return prepared_name, nil, err
	}

	// built only if it is logged: the redaction scans the text
	log.Debuga(func() string { return fmt.Sprintf("%v: %v", prepared_name, prepared.RedactedText()) })
	return prepared_name, prepared, err
}

func getEmptyScanConfiguration(rv *scanConfigImpl) {
	rv.scan_level = newScanConsistency("NOT_SET")
	rv.scan_vector_source = zeroScanVectorSource
}

func getScanConfiguration(txId string, rv *scanConfigImpl, a httpRequestArgs, namespace string) errors.Error {
	scan_consistency_field, err := a.getString(_SCAN_CONSISTENCY, "NOT_SET")
	if err != nil {
		return err
	}

	scan_level := newScanConsistency(scan_consistency_field)
	if scan_level == server.UNDEFINED_CONSISTENCY {
		return errors.NewServiceErrorUnrecognizedValue(SCAN_CONSISTENCY, scan_consistency_field)
	}

	t, err := a.getString(_SCAN_WAIT, util.ZERO_DURATION_STR)
	if err != nil {
		return err
	}
	scan_wait, err := newDuration(t)
	if err != nil {
		return err
	}

	scan_vector, err := a.getScanVector()
	if err != nil {
		return err
	}

	scan_vectors, err := a.getScanVectors()
	if err != nil {
		return err
	}

	var scan_vector_source timestamp.ScanVectorSource
	if scan_vector == nil {
		if scan_vectors == nil {
			if scan_level == server.AT_PLUS && scan_vector == nil && scan_vectors == nil {
				return errors.NewServiceErrorMissingValue(SCAN_VECTOR)
			}
			scan_vector_source = zeroScanVectorSource
		} else {
			scan_vector_source = newMultipleScanVectorSource(namespace, scan_vectors)
		}
	} else {
		if scan_vectors == nil {
			scan_vector_source = &singleScanVectorSource{scan_vector: scan_vector}
		} else {
			// Not both scan_vector and scan_vectors.
			return errors.NewServiceErrorMultipleValues("scan_vector and scan_vectors")
		}
	}

	rv.scan_level = scan_level
	rv.scan_wait = scan_wait
	rv.scan_vector_source = scan_vector_source
	return nil
}

const MAX_CLIENTID = 64

// Ensure that client context id is no more than 64 characters.
// Also ensure that client context id does not contain characters that would
// break json syntax.
func getClientID(client_id string) (string, errors.Error) {
	if len(client_id) > MAX_CLIENTID {
		id_trunc := make([]byte, MAX_CLIENTID)
		copy(id_trunc[:], client_id)
		client_id = string(id_trunc)
	}
	l := len(client_id)
	for i := 0; i < l; i++ {
		switch client_id[i] {
		case '"', '\\':
			return client_id, errors.NewServiceErrorClientID(client_id)
		default:
			continue
		}
	}
	return client_id, nil
}

const versionTag = "version="

var version = "; " + versionTag + util.VERSION

var ver = make([]int, 3)
var minVer = make([]int, 3)

func init() {
	v := util.VERSION
	n := strings.Index(v, "-")
	if n != -1 {
		v = v[:n]
	}
	parts := strings.Split(v, ".")
	for i := 0; i < len(parts) && i < 3; i++ {
		ver[i], _ = strconv.Atoi(parts[i])
	}
	parts = strings.Split(util.MIN_VERSION, ".")
	for i := 0; i < len(parts) && i < 3; i++ {
		minVer[i], _ = strconv.Atoi(parts[i])
	}
}

func contentNegotiation(resp http.ResponseWriter, req *http.Request, responseFormats ...Format) (Format, errors.Error) {

	desiredContent := util.HeaderGet(req.Header, "Accept")

	if len(responseFormats) == 0 {
		responseFormats = append(responseFormats, JSON)
	}

	// if no media type specified, default to current version
	if desiredContent == "" || desiredContent == "*/*" {
		resp.Header().Set("Content-Type", responseFormats[0].Encoding()+version)
		return responseFormats[0], nil
	}

	// find first acceptable type for the response
	accept := strings.Split(desiredContent, ",")
	for i := range accept {
		versionIndex := strings.Index(accept[i], ";")
		if versionIndex == -1 {
			versionIndex = len(accept[i])
		}
		enc := strings.TrimSpace(accept[i][:versionIndex])
		if enc == "*/*" {
			resp.Header().Set("Content-Type", responseFormats[0].Encoding()+version)
			return responseFormats[0], nil
		}
		for _, f := range responseFormats {
			if f.Encoding() == enc && (versionIndex >= len(accept[i]) || validateContentVersion(accept[i][versionIndex+1:])) {
				resp.Header().Set("Content-Type", f.Encoding()+version)
				return f, nil
			}
		}
	}
	return UNDEFINED_FORMAT, errors.NewServiceErrorMediaType(desiredContent)
}

func validateContentVersion(version string) bool {
	version = strings.TrimSpace(version)
	if !strings.HasPrefix(version, versionTag) {
		return false
	}
	parts := strings.Split(version[len(versionTag):], ".")
	r := make([]int, 3)
	for i := 0; i < 3 && i < len(parts); i++ {
		r[i], _ = strconv.Atoi(strings.TrimSpace(parts[i]))
	}

	for i := 0; i < 3; i++ {
		if r[i] < minVer[i] {
			return false
		} else if r[i] > ver[i] {
			break
		}
	}
	for i := 0; i < 3; i++ {
		if r[i] > ver[i] {
			return false
		} else if r[i] < ver[i] {
			break
		}
	}
	return true
}

// httpRequestArgs is an interface for getting the arguments in a http request
type httpRequestArgs interface {
	processParameters(rv *httpRequest) errors.Error
	storeDirect(int, string, interface{}) errors.Error
	getString(int, string) (string, errors.Error)
	getIntVal(field string, v interface{}) (int, errors.Error)
	getInt64Val(field string, v interface{}) (int64, errors.Error)
	getUint64Val(field string, v interface{}) (uint64, errors.Error)
	getStringVal(field string, v interface{}) (string, errors.Error)
	getValue(parm string, val interface{}) (value.Value, errors.Error)
	getTristateVal(field string, v interface{}) (value.Tristate, errors.Error)
	getPreparedName(field string, v interface{}) (string, errors.Error)
	getNamedArgs() map[string]value.Value
	getFormattedNamedArgs() map[string]value.Value
	getPositionalArgs(parm string, val interface{}) (value.Values, errors.Error)
	getCredentials() (*auth.Credentials, errors.Error)
	getScanVector() (timestamp.Vector, errors.Error)
	getScanVectors() (map[string]timestamp.Vector, errors.Error)
	getTxData(parm string, val interface{}) ([]byte, errors.Error)
}

// urlArgs is an implementation of httpRequestArgs that reads
// request arguments from a url-encoded http request
type urlArgs struct {
	req     *http.Request
	initial initialArray
	named   map[string]value.Value
	direct  directAccess
}

func newUrlArgs(req *http.Request, urlArgs *urlArgs) errors.Error {
	var named map[string]value.Value

	e := req.ParseForm()
	if e != nil {
		return errors.NewServiceErrorBadValue(go_errors.New("unable to parse form"), "request form")
	}

	for arg, val := range req.Form {
		newArg := util.TrimSpace(arg)

		// ignore empty parameters
		if newArg == "" {
			delete(req.Form, arg)
			continue
		}
		if newArg[0] == '$' || newArg[0] == '@' {
			delete(req.Form, arg)

			// If there already exists an entry in named parameter map for the argument then the argument value has been set
			// multiple times in the request using a different prefix - either @|$
			_, ok := named[newArg[1:]]
			if ok {
				return errors.NewServiceErrorMultipleValues(arg)
			}

			switch len(val) {
			case 0:
				//This is an error - there _has_ to be a value for a named argument
				return errors.NewServiceErrorMissingValue(fmt.Sprintf("named argument %s", arg))
			case 1:
				named = addNamedArg(named, newArg[1:], value.NewValue([]byte(util.TrimSpace(val[0]))))
			default:
				return errors.NewServiceErrorMultipleValues("'" + newArg[1:] + "'")
			}
			continue
		}

		lowerArg := strings.ToLower(newArg)
		pType := _PARAMETERS[lowerArg]
		if pType == nil {
			return errors.NewServiceErrorUnrecognizedParameter(lowerArg)
		} else if pType.initial {
			delete(req.Form, arg)
			urlArgs.initial.add(lowerArg, val, pType.fn)
		} else if arg != lowerArg {
			delete(req.Form, arg)
			req.Form[lowerArg] = val
		}
	}
	if req.Form[STATEMENT] == nil && req.Method == "POST" {
		bytes, err := ioutil.ReadAll(req.Body)
		if err != nil {
			return errors.NewServiceErrorBadValue(go_errors.New("unable to read body of request"), STATEMENT)
		}
		if len(bytes) > 0 {
			req.Form[STATEMENT] = []string{string(bytes)}
		}
	}

	urlArgs.req = req
	urlArgs.named = named
	return nil
}

func (this *urlArgs) processParameters(rv *httpRequest) errors.Error {
	var err errors.Error

	// certain parameters need to be handled before all others (eg query_context), because processing others depends on them
	for _, p := range this.initial.slice() {
		err = p.fn(rv, this, p.name, p.val)
		if err != nil {
			return err
		}
	}
	for parm, val := range this.req.Form {
		err = _PARAMETERS[parm].fn(rv, this, parm, val)
		if err != nil {
			break
		}
	}
	return err
}

func (this *urlArgs) storeDirect(f int, parm string, val interface{}) errors.Error {
	s, err := this.checkFormValue(parm, val)
	if err == nil {
		this.direct[f] = s
	}
	return err
}

// A named argument is an argument of the form: $|@<identifier>=json_value
func (this *urlArgs) getNamedArgs() map[string]value.Value {
	return this.named
}

func (this *urlArgs) getFormattedNamedArgs() map[string]value.Value {
	fnamedArgs := make(map[string]value.Value, len(this.named))
	for k, v := range this.named {
		if server.IsSpecialNamedParam(k) {
			fnamedArgs[k] = server.REDACTED_VALUE
		} else {
			fnamedArgs[k] = v
		}
	}
	return fnamedArgs
}

func getJsonDecoder(r io.Reader) (*json.Decoder, errors.Error) {
	if r == nil {
		return nil, errors.NewServiceErrorDecodeNil()
	}
	return json.NewDecoder(r), nil
}

// Positional args are of the form: args=json_list
func (this *urlArgs) getPositionalArgs(parm string, val interface{}) (value.Values, errors.Error) {
	var positionalArgs value.Values

	args_field, err := this.checkFormValue(parm, val)
	if err != nil || args_field == "" {
		return positionalArgs, err
	}

	var args []interface{}

	e := json.Unmarshal([]byte(args_field), &args)
	if e != nil {
		return positionalArgs, errors.NewServiceErrorBadValue(go_errors.New("unable to parse args parameter as array"), ARGS)
	}

	positionalArgs = make([]value.Value, len(args))

	// Put each element of args into positionalArgs
	for i, arg := range args {
		positionalArgs[i] = value.NewValue(arg)
	}

	return positionalArgs, nil
}

func (this *urlArgs) getTxData(parm string, val interface{}) ([]byte, errors.Error) {
	txData, err := this.checkFormValue(parm, val)
	if err != nil {
		return nil, err
	}

	var target interface{}
	err1 := json.Unmarshal([]byte(txData), &target)
	if err1 != nil {
		return nil, errors.NewServiceErrorBadValue(err1, TXDATA)
	}

	if rval, ok := target.(map[string]interface{}); ok {
		if err1 := txDataValidation(rval); err1 != nil {
			return nil, errors.NewServiceErrorBadValue(err1, TXDATA)
		}
	} else {
		return nil, errors.NewServiceErrorBadValue(go_errors.New("txdata is invalid"), TXDATA)
	}

	return []byte(txData), nil
}

// Note: This function has no receiver, which makes it easier to test.
// The "json" input parameter should be a parsed JSON object structure, the output of a decoder.
func getScanVectorsFromJSON(json interface{}) (map[string]timestamp.Vector, errors.Error) {
	bucketMap, ok := json.(map[string]interface{})
	if !ok {
		return nil, errors.NewServiceErrorTypeMismatch(SCAN_VECTORS, "map of strings to vectors")
	}

	if len(bucketMap) == 0 {
		return nil, nil
	}
	out := make(map[string]timestamp.Vector)
	for k, v := range bucketMap {
		// Is it a sparse vector?
		mapVector, ok := v.(map[string]interface{})
		if ok {
			entries, err := makeSparseVector(mapVector)
			if err != nil {
				return nil, err
			}
			out[k] = entries
			continue
		}
		// Is it a full vector?
		arrayVector, ok := v.([]interface{})
		if ok {
			entries, err := makeFullVector(arrayVector)
			if err != nil {
				return nil, err
			}
			out[k] = entries
			continue
		}
		return nil, errors.NewServiceErrorTypeMismatch(k, "full or sparse vector")
	}

	return out, nil
}

// Note: This function has no receiver, which makes it easier to test.
// The "json" input parameter should be a parsed JSON object structure, the output of a decoder.
func getScanVectorFromJSON(json interface{}) (timestamp.Vector, errors.Error) {
	// Is it a sparse vector?
	mapVector, ok := json.(map[string]interface{})
	if ok {
		return makeSparseVector(mapVector)
	}

	// Is it a full vector?
	arrayVector, ok := json.([]interface{})
	if ok {
		return makeFullVector(arrayVector)
	}

	return nil, errors.NewServiceErrorTypeMismatch(SCAN_VECTOR, "full or sparse vector")
}

func (this *urlArgs) getScanVector() (timestamp.Vector, errors.Error) {
	scan_vector_data_field, err := this.formValue(_SCAN_VECTOR)

	if err != nil || scan_vector_data_field == "" {
		return nil, err
	}

	var target interface{}
	e := json.Unmarshal([]byte(scan_vector_data_field), &target)
	if e != nil {
		return nil, errors.NewServiceErrorBadValue(go_errors.New("unable to parse scan vector"), SCAN_VECTOR)
	}

	return getScanVectorFromJSON(target)
}

func (this *urlArgs) getScanVectors() (map[string]timestamp.Vector, errors.Error) {
	scan_vectors_data_field, err := this.formValue(_SCAN_VECTORS)

	if err != nil || scan_vectors_data_field == "" {
		return nil, err
	}

	var target interface{}
	e := json.Unmarshal([]byte(scan_vectors_data_field), &target)
	if e != nil {
		return nil, errors.NewServiceErrorBadValue(go_errors.New("unable to parse scan vectors"), SCAN_VECTORS)
	}

	return getScanVectorsFromJSON(target)
}

func (this *urlArgs) getIntVal(field string, v interface{}) (int, errors.Error) {
	val, err := this.getStringVal(field, v)
	if err == nil {
		res, e := strconv.Atoi(val)
		if e == nil {
			return res, nil
		}
		err = errors.NewServiceErrorBadValue(fmt.Errorf("%v is invalid", field), field)
	}
	return -1, err
}

func (this *urlArgs) getInt64Val(field string, v interface{}) (int64, errors.Error) {
	val, err := this.getStringVal(field, v)
	if err == nil {
		res, e := strconv.ParseInt(val, 10, 64)
		if e == nil {
			return res, nil
		}
		err = errors.NewServiceErrorBadValue(fmt.Errorf("%v is invalid", field), field)
	}
	return -1, err
}

func (this *urlArgs) getUint64Val(field string, v interface{}) (uint64, errors.Error) {
	val, err := this.getStringVal(field, v)
	if err == nil {
		res, e := strconv.ParseUint(val, 0, 64)
		if e == nil {
			return res, nil
		}
		err = errors.NewServiceErrorBadValue(fmt.Errorf("%v is invalid", field), field)
	}
	return 0, err
}

func (this *urlArgs) getStringVal(field string, v interface{}) (string, errors.Error) {
	values, ok := v.([]string)

	// this never happens
	if !ok {
		return "", errors.NewServiceErrorBadValue(go_errors.New("unexpected value type"), field)
	}
	switch len(values) {
	case 0:
		return "", nil
	case 1:
		return util.TrimSpace(values[0]), nil
	default:
		return "", errors.NewServiceErrorMultipleValues(field)
	}
}

// getValue returns a JSON-object request parameter as a value.Value. The form
// value is a JSON text which is parsed; an empty value yields (nil, nil).
func (this *urlArgs) getValue(parm string, val interface{}) (value.Value, errors.Error) {
	s, err := this.getStringVal(parm, val)
	if err != nil {
		return nil, err
	}
	if s == "" {
		return nil, nil
	}
	return value.NewValue([]byte(s)), nil
}

func (this *urlArgs) getString(f int, dflt string) (string, errors.Error) {
	value := dflt

	value_field, err := this.formValue(f)
	if err == nil && value_field != "" {
		value = value_field
	}
	return value, err
}

func (this *urlArgs) getTristateVal(field string, v interface{}) (value.Tristate, errors.Error) {
	tristate_value := value.NONE

	value_field, err := this.getStringVal(field, v)
	if err != nil {
		return tristate_value, err
	}
	if value_field == "" {
		return tristate_value, nil
	}
	bool_value, e := strconv.ParseBool(value_field)
	if e != nil {
		return tristate_value, errors.NewServiceErrorBadValue(go_errors.New("unable to parse tristate as a boolean"), field)
	}
	tristate_value = value.ToTristate(bool_value)
	return tristate_value, nil
}

func (this *urlArgs) getCredentials() (*auth.Credentials, errors.Error) {
	creds := auth.NewCredentials()
	creds_field, err := this.formValue(_CREDS)
	if err == nil && creds_field != "" {
		var creds_data []map[string]string
		e := json.Unmarshal([]byte(creds_field), &creds_data)
		if e != nil {
			err = errors.NewServiceErrorBadValue(go_errors.New("unable to parse creds"), CREDS)
		} else {
			for i := range creds_data {
				u, uok := creds_data[i]["user"]
				p, pok := creds_data[i]["pass"]
				if uok && pok {
					creds.Set(u, p)
				} else {
					err = errors.NewServiceErrorMissingValue("user or pass") // differs from jsonArgs; backward compatibility
					break
				}
			}
		}
	}
	return creds, err
}

func (this *urlArgs) getPreparedName(field string, v interface{}) (string, errors.Error) {
	value_field, err := this.getStringVal(field, v)
	if value_field == "" || err != nil {
		return "", err
	}

	// MB-25351: accept non quoted prepared names (much like the actual PREPARE statement)
	if value_field[0] == '"' {
		value_field = strings.Trim(value_field, "\"")
	}

	return value_field, nil
}

func (this *urlArgs) formValue(field int) (string, errors.Error) {
	v := this.direct[field]
	if v == nil {
		return "", nil
	}
	return v.(string), nil
}

func (this *urlArgs) checkFormValue(field string, val interface{}) (string, errors.Error) {
	values, ok := val.([]string)

	// this should never happen
	if !ok {
		return "", errors.NewServiceErrorBadValue(go_errors.New("unexpected value type"), field)
	}

	switch len(values) {
	case 0:
		return "", nil
	case 1:
		return util.TrimSpace(values[0]), nil
	default:
		return "", errors.NewServiceErrorMultipleValues(field)
	}
}

// jsonArgs is an implementation of httpRequestArgs that reads
// request arguments from a json-encoded http request
type jsonArgs struct {
	initial initialArray
	args    argsArray
	named   map[string]value.Value
	direct  directAccess
	req     *http.Request
	state   json.ScanState // ESCAPE analysis workaround
}

// create a jsonArgs structure from the given http request.
func newJsonArgs(req *http.Request, p *jsonArgs) errors.Error {
	var bytes []byte
	var err error

	if req.Method == "POST" {
		bytes, err = ioutil.ReadAll(req.Body)
		if err != nil {
			return errors.NewServiceErrorBadValue(go_errors.New("unable to read body of request"), "JSON request body")
		}
	}

	json.SetScanState(&p.state, bytes)
	p.state.SetImmutable()
	for {
		key, err := p.state.ScanKeys()
		if err != nil {
			return errors.NewServiceErrorBadValue(err, "getting key")
		}
		if key == nil {
			break
		}

		val, err := p.state.NextUnmarshaledValue()
		if err != nil {
			return errors.NewServiceErrorBadValue(err, "getting value")
		}
		newArg := util.TrimSpace(util.ByteToString(key))

		// ignore empty parameters
		if newArg == "" {
			continue
		}
		if newArg[0] == '$' || newArg[0] == '@' {

			// If there already exists an entry in named parameter map for the argument then the argument value has been set
			// multiple times in the request
			_, ok := p.named[newArg[1:]]
			if ok {
				return errors.NewServiceErrorMultipleValues(newArg)
			}

			p.named = addNamedArg(p.named, newArg[1:], value.NewValue(val))
			continue
		}
		lowerArg := strings.ToLower(newArg)
		pType := _PARAMETERS[lowerArg]
		if pType == nil {
			return errors.NewServiceErrorUnrecognizedParameter(newArg)
		} else if pType.initial {
			p.initial.add(lowerArg, val, pType.fn)
		} else {
			p.args.add(lowerArg, val, pType.fn)
		}
	}
	p.state.Release()
	p.req = req
	return nil
}

func (this *jsonArgs) processParameters(rv *httpRequest) errors.Error {
	var err errors.Error

	// certain parameters need to be handled before all others (eg query_context), because processing others depends on them
	for _, p := range this.initial.slice() {
		err = p.fn(rv, this, p.name, p.val)
		if err != nil {
			return err
		}
	}
	for _, p := range this.args.slice() {
		err = p.fn(rv, this, p.name, p.val)
		if err != nil {
			break
		}
	}
	return err
}

func (this *jsonArgs) storeDirect(f int, parm string, val interface{}) errors.Error {
	if val == nil {
		return errors.NewServiceErrorBadValue(go_errors.New("value is not specified"), parm)
	}
	this.direct[f] = val
	return nil
}

func (this *jsonArgs) getNamedArgs() map[string]value.Value {
	return this.named
}

func (this *jsonArgs) getFormattedNamedArgs() map[string]value.Value {
	fnamedArgs := make(map[string]value.Value, len(this.named))
	for k, v := range this.named {
		if server.IsSpecialNamedParam(k) {
			fnamedArgs[k] = server.REDACTED_VALUE
		} else {
			fnamedArgs[k] = v
		}
	}
	return fnamedArgs
}

func (this *jsonArgs) getPositionalArgs(parm string, val interface{}) (value.Values, errors.Error) {
	var positionalArgs value.Values

	args, type_ok := val.([]interface{})
	if !type_ok {
		return positionalArgs, errors.NewServiceErrorTypeMismatch(ARGS, "array")
	}

	positionalArgs = make([]value.Value, len(args))
	// Put each element of args into positionalArgs
	for i, arg := range args {
		positionalArgs[i] = value.NewValue(arg)
	}

	return positionalArgs, nil
}

func (this *jsonArgs) getTxData(parm string, val interface{}) (txData []byte, err errors.Error) {
	var err1 error
	if rval, ok := val.(map[string]interface{}); ok {
		err1 = txDataValidation(rval)
		if err1 == nil {
			txData, err1 = json.Marshal(rval)
			if err1 == nil {
				return txData, nil
			}
		}
	} else {
		err1 = go_errors.New("txdata is invalid")
	}

	return nil, errors.NewServiceErrorBadValue(err1, TXDATA)
}

func (this *jsonArgs) getCredentials() (*auth.Credentials, errors.Error) {
	creds := auth.NewCredentials()

	creds_field := this.direct[_CREDS]
	if creds_field == nil {
		return creds, nil
	}

	creds_items, arr_ok := creds_field.([]interface{})
	if !arr_ok {
		return nil, errors.NewServiceErrorTypeMismatch(CREDS, "array of { user, pass }")
	}

	var u string
	var p string
	for i := range creds_items {
		map_item, map_ok := creds_items[i].(map[string]interface{})
		if map_ok {
			v, uok := map_item["user"]
			if uok {
				u, uok = v.(string)
			}
			v, pok := map_item["pass"]
			if pok {
				p, pok = v.(string)
			}
			if uok && pok {
				creds.Set(u, p)
			} else {
				return nil, errors.NewServiceErrorTypeMismatch(CREDS, "array of { user, pass }")
			}
		} else {
			return nil, errors.NewServiceErrorTypeMismatch(CREDS, "array of { user, pass }")
		}
	}
	return creds, nil
}

func (this *jsonArgs) getScanVectors() (map[string]timestamp.Vector, errors.Error) {
	scan_vectors_data := this.direct[_SCAN_VECTORS]
	if scan_vectors_data == nil {
		return nil, nil
	}
	return getScanVectorsFromJSON(scan_vectors_data)
}

func (this *jsonArgs) getScanVector() (timestamp.Vector, errors.Error) {
	scan_vector_data := this.direct[_SCAN_VECTOR]
	if scan_vector_data == nil {
		return nil, nil
	}
	return getScanVectorFromJSON(scan_vector_data)
}

func makeVectorEntry(index int, args interface{}) (*scanVectorEntry, errors.Error) {
	data, is_map := args.(map[string]interface{})
	if !is_map {
		return nil, errors.NewServiceErrorTypeMismatch(SCAN_VECTOR, "array or map of { number, string }")
	}
	value, has_value := data["value"]
	if !has_value {
		return nil, errors.NewServiceErrorTypeMismatch(SCAN_VECTOR, "array or map of { number, string }")
	}
	value_val, is_number := value.(float64)
	if !is_number {
		return nil, errors.NewServiceErrorTypeMismatch(SCAN_VECTOR, "array or map of { number, string }")
	}
	guard, has_guard := data["guard"]
	if !has_guard {
		return nil, errors.NewServiceErrorTypeMismatch(SCAN_VECTOR, "array or map of { number, string }")
	}
	guard_val, guard_ok := guard.(string)
	if !guard_ok {
		return nil, errors.NewServiceErrorTypeMismatch(SCAN_VECTOR, "array or map of { number, string }")
	}
	return &scanVectorEntry{
		position: uint32(index),
		value:    uint64(value_val),
		guard:    guard_val,
	}, nil
}

func (this *jsonArgs) getTristateVal(field string, v interface{}) (value.Tristate, errors.Error) {
	value_tristate := value.NONE

	b, type_ok := v.(bool)
	if !type_ok {
		return value_tristate, errors.NewServiceErrorTypeMismatch(field, "boolean")
	}

	value_tristate = value.ToTristate(b)
	return value_tristate, nil
}

// helper function to get a int type argument
func (this *jsonArgs) getIntVal(field string, v interface{}) (int, errors.Error) {
	switch v := v.(type) {
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case float64:
		return int(v), nil
	case string:
		res, e := strconv.Atoi(v)
		if e == nil {
			return res, nil
		}
	}
	return -1, errors.NewServiceErrorBadValue(fmt.Errorf("%v is invalid", field), field)
}

// helper function to get a int64 type argument
func (this *jsonArgs) getInt64Val(field string, v interface{}) (int64, errors.Error) {
	switch v := v.(type) {
	case int:
		return int64(v), nil
	case int64:
		return v, nil
	case float64:
		return int64(v), nil
	case string:
		res, e := strconv.ParseInt(v, 10, 64)
		if e == nil {
			return res, nil
		}
	}
	return -1, errors.NewServiceErrorBadValue(fmt.Errorf("%v is invalid", field), field)
}

// helper function to get a uint64 type argument
func (this *jsonArgs) getUint64Val(field string, v interface{}) (uint64, errors.Error) {
	switch v := v.(type) {
	case int:
		if v >= 0 {
			return uint64(v), nil
		}
	case int64:
		if v >= 0 {
			return uint64(v), nil
		}
	case uint64:
		return v, nil
	case float64:
		if v >= 0 {
			return uint64(v), nil
		}
	case string:
		res, e := strconv.ParseUint(v, 0, 64)
		if e == nil {
			return res, nil
		}
	}
	return 0, errors.NewServiceErrorBadValue(fmt.Errorf("%v is invalid", field), field)
}

// helper function to get a string type argument
func (this *jsonArgs) getStringVal(field string, v interface{}) (string, errors.Error) {
	value, type_ok := v.(string)
	if !type_ok {
		return value, errors.NewServiceErrorTypeMismatch(field, "string")
	}
	return value, nil
}

// getValue returns a JSON-object request parameter as a value.Value. The body
// value is already decoded, so it is wrapped directly; nil yields (nil, nil).
func (this *jsonArgs) getValue(parm string, val interface{}) (value.Value, errors.Error) {
	if val == nil {
		return nil, nil
	}
	return value.NewValue(val), nil
}

// helper function to get a string type argument
func (this *jsonArgs) getString(f int, dflt string) (string, errors.Error) {
	value_field := this.direct[f]
	if value_field == nil {
		return dflt, nil
	}

	return value_field.(string), nil
}

func (this *jsonArgs) getPreparedName(field string, v interface{}) (string, errors.Error) {
	switch v := v.(type) {
	case string:
		return v, nil
	default:
		return "", errors.NewUnrecognizedPreparedError(fmt.Errorf("Invalid prepared stmt %v", v))
	}
}

type Encoding int

const (
	UTF8 Encoding = iota
	UNDEFINED_ENCODING
)

func newEncoding(s string) Encoding {
	switch strings.ToUpper(s) {
	case "UTF-8":
		return UTF8
	default:
		return UNDEFINED_ENCODING
	}
}

func (e Encoding) String() string {
	var s string
	switch e {
	case UTF8:
		s = "UTF-8"
	default:
		s = "UNDEFINED_ENCODING"
	}
	return s
}

type Format int

const (
	JSON Format = iota
	XML
	CSV
	TSV
	UNDEFINED_FORMAT
)

func newFormat(s string) Format {
	switch strings.ToUpper(s) {
	case "JSON":
		return JSON
	case "XML":
		return XML
	case "CSV":
		return CSV
	case "TSV":
		return TSV
	default:
		return UNDEFINED_FORMAT
	}
}

func (f Format) String() string {
	var s string
	switch f {
	case JSON:
		s = "JSON"
	case XML:
		s = "XML"
	case CSV:
		s = "CSV"
	case TSV:
		s = "TSV"
	default:
		s = "UNDEFINED_FORMAT"
	}
	return s
}

func (f Format) Encoding() string {
	switch f {
	case XML:
		return "application/xml"
	default:
		return "application/json"
	}
}

type Compression int

const (
	NONE Compression = iota
	ZIP
	RLE
	LZMA
	LZO
	UNDEFINED_COMPRESSION
)

func newCompression(s string) Compression {
	switch strings.ToUpper(s) {
	case "NONE":
		return NONE
	case "ZIP":
		return ZIP
	case "RLE":
		return RLE
	case "LZMA":
		return LZMA
	case "LZO":
		return LZO
	default:
		return UNDEFINED_COMPRESSION
	}
}

func (c Compression) String() string {
	var s string
	switch c {
	case NONE:
		s = "NONE"
	case ZIP:
		s = "ZIP"
	case RLE:
		s = "RLE"
	case LZMA:
		s = "LZMA"
	case LZO:
		s = "LZO"
	default:
		s = "UNDEFINED_COMPRESSION"
	}
	return s
}

// scanVectorEntry implements timestamp.Entry
type scanVectorEntry struct {
	position uint32
	value    uint64
	guard    string
}

func (this *scanVectorEntry) Position() uint32 {
	return this.position
}

func (this *scanVectorEntry) Value() uint64 {
	return this.value
}

func (this *scanVectorEntry) Guard() string {
	return this.guard
}

// scanVectorEntries implements timestamp.Vector
type scanVectorEntries struct {
	entries []timestamp.Entry
}

func (this *scanVectorEntries) Entries() []timestamp.Entry {
	return this.entries
}

// A scan vector entry is an array of length two: [number, string] holding a sequence number and a guard string.
func extractValues(arr []interface{}) (uint64, string, errors.Error) {
	if len(arr) != 2 {
		return 0, "", errors.NewServiceErrorScanVectorBadLength(arr)
	}
	// JSON parser maps numbers to float64 or int64.
	// Only integers are valid here.
	sequenceNum, found := arr[0].(int64)
	if !found || sequenceNum < 0 {
		return 0, "", errors.NewServiceErrorScanVectorBadSequenceNumber(arr[0])
	}
	uuid, found := arr[1].(string)
	if !found {
		return 0, "", errors.NewServiceErrorScanVectorBadUUID(arr[1])
	}
	return uint64(sequenceNum), uuid, nil
}

func makeSparseVector(args map[string]interface{}) (*scanVectorEntries, errors.Error) {
	entries := make([]timestamp.Entry, len(args))
	i := 0
	for key, arg := range args {
		index, err := strconv.Atoi(key)
		if err != nil {
			return nil, errors.NewServiceErrorBadValue(go_errors.New("Key value is not integer: "+key), SCAN_VECTOR)
		}
		array, ok := arg.([]interface{})
		if !ok {
			return nil, errors.NewServiceErrorTypeMismatch("scan vector entry", "two-element array")
		}
		sequenceNum, uuid, error := extractValues(array)
		if err != nil {
			return nil, error
		}
		entries[i] = &scanVectorEntry{
			position: uint32(index),
			value:    sequenceNum,
			guard:    uuid,
		}
		i = i + 1
	}
	return &scanVectorEntries{
		entries: entries,
	}, nil
}

func makeFullVector(args []interface{}) (*scanVectorEntries, errors.Error) {
	l := len(args)
	if l != SCAN_VECTOR_SIZE && l != SCAN_VECTOR_SIZE0 && l != SCAN_VECTOR_SIZE1 {
		return nil, errors.NewServiceErrorTypeMismatch(SCAN_VECTOR,
			fmt.Sprintf("array of (%d, %d, %d) entries", SCAN_VECTOR_SIZE0, SCAN_VECTOR_SIZE1, SCAN_VECTOR_SIZE))
	}
	entries := make([]timestamp.Entry, len(args))
	for i, arg := range args {
		array, ok := arg.([]interface{})
		if !ok {
			return nil, errors.NewServiceErrorTypeMismatch("entry of a full scan vector",
				"array of length 2")
		}
		sequenceNum, uuid, err := extractValues(array)
		if err != nil {
			return nil, err
		}
		entries[i] = &scanVectorEntry{
			position: uint32(i),
			value:    sequenceNum,
			guard:    uuid,
		}
	}
	return &scanVectorEntries{
		entries: entries,
	}, nil
}

const SCAN_VECTOR_SIZE0 = 64
const SCAN_VECTOR_SIZE1 = 128
const SCAN_VECTOR_SIZE = 1024

type scanConfigImpl struct {
	scan_level         server.ScanConsistency
	scan_wait          time.Duration
	scan_vector_source timestamp.ScanVectorSource
}

func (this *scanConfigImpl) ScanConsistency() datastore.ScanConsistency {
	if this == nil {
		return datastore.NOT_SET
	}
	switch this.scan_level {
	case server.NOT_SET:
		return datastore.NOT_SET
	case server.NOT_BOUNDED:
		return datastore.UNBOUNDED
	case server.REQUEST_PLUS, server.STATEMENT_PLUS:
		return datastore.SCAN_PLUS
	case server.AT_PLUS:
		return datastore.AT_PLUS
	default:
		return datastore.UNBOUNDED
	}
}

func (this *scanConfigImpl) SetScanConsistency(consistency datastore.ScanConsistency) interface{} {
	if this == nil {
		this = &scanConfigImpl{}
	}
	switch consistency {
	case datastore.NOT_SET:
		this.scan_level = server.NOT_SET
	case datastore.UNBOUNDED:
		this.scan_level = server.NOT_BOUNDED
	case datastore.SCAN_PLUS:
		this.scan_level = server.REQUEST_PLUS
	case datastore.AT_PLUS:
		this.scan_level = server.AT_PLUS
	}

	return this
}

func (this *scanConfigImpl) ScanWait() time.Duration {
	return this.scan_wait
}

func (this *scanConfigImpl) ScanVectorSource() timestamp.ScanVectorSource {
	return this.scan_vector_source
}

func newScanConsistency(s string) server.ScanConsistency {
	switch strings.ToUpper(s) {
	case "NOT_SET":
		return server.NOT_SET
	case "NOT_BOUNDED":
		return server.NOT_BOUNDED
	case "REQUEST_PLUS":
		return server.REQUEST_PLUS
	case "STATEMENT_PLUS":
		return server.STATEMENT_PLUS
	case "AT_PLUS":
		return server.AT_PLUS
	default:
		return server.UNDEFINED_CONSISTENCY
	}
}

// addNamedArgs is used by getNamedArgs implementations to add a named argument
func addNamedArg(args map[string]value.Value, name string, arg value.Value) map[string]value.Value {
	if args == nil {
		args = make(map[string]value.Value)
	}
	name = util.TrimSpace(name)
	args[name] = arg

	return args
}

// helper function to create a time.Duration instance from a given string.
func newDuration(s string) (time.Duration, errors.Error) {

	// handle empty REST parameters by returning a zero duration
	if s == "" {
		return time.Duration(0), nil
	}

	var err errors.Error
	d, e := util.ParseDurationStyle(s, util.DEFAULT)
	if e != nil {
		err = errors.NewServiceErrorBadValue(go_errors.New("Unable to parse duration: "+s), "duration")
	}
	return d, err
}

/*
   txdata is internal SDK query parameter object. No way to prevent REST API by setting.
   So validate the fields loosely so that random fields are not allowed.
   This is mainly for restore the suspended transaction. SDK should not allowed to control the
   behavior of the transaction. Also used for SDK transformed KV operations. Those are part of N1QL.
   Any additional fields must carefully thought through, so that future N1QL functionality will not impact.
   At present this approach may break backward compatibility (i.e. If N1QL decided move commit protocol different
   approach it makes impossible because it required document access. But due to performance reason it has been decided
   to keep this way. One alternative is read the documents xattr and replay on new approach). At the same time
   any additions should be evaluated keep this in mind.
   opaque is SDKs opaque data. No backward compatibility will be provided.
   txnMeta is generated by transactional library, skip the validation.
   (state, timeLeftMillis, config, numAtrs, durabilityLevel, kvTimeoutMs) are temporary and will be removed once SDK moved to
   query parameters.
*/

var validTxDataFields = map[string]bool{"id": true, "txn": true, "atmpt": true, "atr": true,
	"mutations": true, "bkt": true, "scp": true, "coll": true, "cas": true, "type": true,
	"kv": true, "scas": true, "txnMeta": false, "opaque": false,
	"state": true, "timeLeftMillis": true, "config": true, "numAtrs": true, "durabilityLevel": true, "kvTimeoutMs": true}

func txDataValidation(tgt interface{}) (err error) {

	return nil

	if obj, ok := tgt.(map[string]interface{}); ok {
		for s, v := range obj {
			mv, ok := validTxDataFields[s]
			if !ok {
				return fmt.Errorf("%s field is not allowed", s)
			} else if ok && mv {
				if err = txDataValidation(v); err != nil {
					return err
				}
			}
		}
	} else if av, ok := tgt.([]interface{}); ok {
		for _, v := range av {
			if err = txDataValidation(v); err != nil {
				return err
			}
		}
	}

	return nil
}

func getControlsRequest(a httpRequestArgs, parm string, val interface{}) (value.Tristate, errors.Error) {
	return a.getTristateVal(parm, val)
}

func handleDurationStyle(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	styleStr, err := httpArgs.getStringVal(parm, val)
	if err == nil {
		if style, ok := util.IsDurationStyle(styleStr); ok {
			rv.SetDurationStyle(style)
		}
	}
	return err
}

func handleNatural(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	natural, err := httpArgs.getStringVal(parm, val)
	if err == nil {
		if rv.Prepared() != nil {
			return errors.NewServiceErrorMultipleValues("prepared and natural")
		}

		if rv.Statement() != "" {
			return errors.NewServiceErrorMultipleValues("statement and natural")
		}
		rv.SetNatural(natural)
	}
	return err
}

func handleNaturalCred(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	naturalCred, err := httpArgs.getStringVal(parm, val)
	if err == nil {
		rv.SetNaturalCred(naturalCred)
	}
	return err
}

func handleNaturalOrgId(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	naturalOrgId, err := httpArgs.getStringVal(parm, val)
	if err == nil {
		rv.SetNaturalOrganizationId(naturalOrgId)
	}
	return err
}

func handleNaturalContext(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	naturalContext, err := httpArgs.getStringVal(parm, val)
	if err == nil {
		rv.SetNaturalContext(naturalContext)
	}
	return err
}

func handleNaturalHint(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	naturalHint, err := httpArgs.getStringVal(parm, val)
	if err == nil {
		rv.SetNaturalHint(naturalHint)
	}
	return err
}

func handleNaturalOutput(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	naturalOutput, err := httpArgs.getStringVal(parm, val)
	if err == nil {
		rv.SetNaturalOutput(naturalOutput)
	}
	return err
}

func handleNaturalExecute(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	naturalExecute, err := httpArgs.getTristateVal(parm, val)
	if err == nil {
		rv.SetNaturalShowOnly(naturalExecute != value.TRUE)
	}
	return err
}

func handleNaturalChatId(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	naturalChatId, err := httpArgs.getStringVal(parm, val)
	if err == nil {
		rv.SetNaturalChatId(naturalChatId)
	}
	return err
}

func handleNaturalConfig(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	naturalConfig, err := httpArgs.getValue(parm, val)
	if err == nil {
		rv.SetNaturalConfig(naturalConfig)
	}
	return err
}

func handleNaturalVendor(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	naturalVendor, err := httpArgs.getStringVal(parm, val)
	if err == nil {
		rv.SetNaturalVendor(naturalVendor)
	}
	return err
}

func handleNaturalModel(rv *httpRequest, httpArgs httpRequestArgs, parm string, val interface{}) errors.Error {
	naturalModel, err := httpArgs.getStringVal(parm, val)
	if err == nil {
		rv.SetNaturalModel(naturalModel)
	}
	return err
}
