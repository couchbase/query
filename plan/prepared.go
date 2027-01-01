//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plan

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	goerrors "errors"
	"fmt"
	"io/ioutil"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

const (
	_PLAN_VERSION_DUMMY          = -1                   // unused, e.g. for SubqueryPlans
	_PLAN_VERSION_ORDER_OFFSET   = util.PLAN_VERSION_72 // Order with Offset behavioral change
	_PLAN_VERSION_PLAN_STABILITY = util.PLAN_VERSION_85 // Plan stability
)

type Prepared struct {
	Operator
	signature       value.Value
	name            string
	encoded_plan    string
	text            string
	reqType         string
	indexApiVersion int
	featureControls uint64
	namespace       string
	queryContext    string
	tenant          string
	useFts          bool
	useCBO          bool
	persist         atomic.Bool // MB-75478: changed on a cached plan (QUERY_METADATA cleanup)
	adHoc           bool
	inlineUdf       bool
	restored        bool
	keyspaceRefs    []string
	autoPrepared    bool      // plan was cached by auto prepare rather than an explicit PREPARE
	preparedTime    time.Time // time the plan was generated
	optimHints      *algebra.OptimHints

	indexScanKeyspaces map[string]bool
	indexers           []idxVersion // for reprepare checking
	keyspaceMetas      []ksVersion
	metadataLock       sync.RWMutex // for indexers, keyspaceMetas: the first execution of a subquery adds to them
	subqueryPlans      *algebra.SubqueryPlans
	txPrepareds        map[string]*Prepared
	udfSubqPlans       json.RawMessage
	udfText            string // MB-75480: the UDF body the subquery plans are for, before planning
	planVersion        int
	errCount           atomic.Int32 // MB-75478: updated by concurrent executions (Verify())
	fatalError         atomic.Bool

	userAgent  string
	users      string
	remoteAddr string
	reprepared bool
	countScan  bool
	txPlan     bool // planned with the keyspaces that the transaction has changed
	sync.RWMutex
}

type idxVersion struct {
	indexer datastore.Indexer
	version uint64
}

type ksVersion struct {
	ksMeta          datastore.KeyspaceMetadata
	version         uint64
	externalVersion uint64
}

func NewPrepared(operator Operator, signature value.Value, indexScanKeyspaces map[string]bool,
	optimHints *algebra.OptimHints, subqueryPlans *algebra.SubqueryPlans) *Prepared {

	var planVersion int
	if operator != nil {
		// only set planVersion if a valid plan is provided
		planVersion = util.PLAN_VERSION
	}
	p := &Prepared{
		Operator:           operator,
		signature:          signature,
		optimHints:         optimHints,
		indexScanKeyspaces: indexScanKeyspaces,
		planVersion:        planVersion,
		subqueryPlans:      subqueryPlans,
	}
	p.countScan = p.hasCountScan()
	return p
}

// remapCache is only used when remap is true; it may be nil
func NewPreparedFromEncodedPlan(prepared_stmt string, remap bool, remapCache *RemapCache) (*Prepared, []byte,
	errors.Error) {
	prepared := NewPrepared(nil, nil, nil, nil, nil)
	decoded, err := base64.StdEncoding.DecodeString(prepared_stmt)
	if err != nil {
		return prepared, nil, errors.NewPreparedDecodingError(err)
	}
	var buf bytes.Buffer
	buf.Write(decoded)
	reader, err := gzip.NewReader(&buf)
	if err != nil {
		return prepared, nil, errors.NewPreparedDecodingError(err)
	}
	prepared_bytes, err := ioutil.ReadAll(reader)
	if err != nil {
		return prepared, nil, errors.NewPreparedDecodingError(err)
	}
	err = prepared.unmarshalInternal(prepared_bytes, remap, remapCache)
	if err != nil {
		return prepared, prepared_bytes, errors.NewUnrecognizedPreparedError(err)
	}

	return prepared, nil, nil
}

func (this *Prepared) MarshalJSON() ([]byte, error) {
	return json.Marshal(this.MarshalBase(nil))
}

func (this *Prepared) MarshalBase(f func(map[string]any)) map[string]any {
	r := make(map[string]any, 20)
	this.marshalInternal(r)
	if f != nil {
		f(r)
	}
	return r
}

func (this *Prepared) marshalInternal(r map[string]any) {
	if !this.inlineUdf {
		r["operator"] = this.Operator
		r["signature"] = this.signature
		r["reqType"] = this.reqType
		r["text"] = this.text
	}
	r["name"] = this.name
	r["encoded_plan"] = this.EncodedPlan()
	r["indexApiVersion"] = this.indexApiVersion
	r["featureControls"] = this.featureControls
	r["namespace"] = this.namespace
	r["queryContext"] = this.queryContext
	r["planPreparedTime"] = this.preparedTime.Format(util.DEFAULT_FORMAT)

	if this.userAgent != "" {
		if this.reprepared {
			r["creatingUserAgent"] = this.userAgent
		} else {
			r["userAgent"] = this.userAgent
		}
	}
	if this.users != "" {
		r["users"] = this.users
	}
	if this.remoteAddr != "" {
		r["remoteAddr"] = this.remoteAddr
	}
	if this.useFts {
		r["useFts"] = this.useFts
	}
	if this.useCBO {
		r["useCBO"] = this.useCBO
	}
	if this.persist.Load() {
		r["persist"] = true
	}
	if this.adHoc {
		r["adHocStatement"] = this.adHoc
	}
	if this.inlineUdf {
		r["inlineUdf"] = this.inlineUdf
		if len(this.udfSubqPlans) > 0 {
			r["udfSubqPlans"] = this.udfSubqPlans
		}
	}
	if this.restored {
		r["restored"] = this.restored
	}
	if this.autoPrepared {
		r["autoPrepared"] = this.autoPrepared
	}
	if len(this.indexScanKeyspaces) > 0 {
		r["indexScanKeyspaces"] = this.IndexScanKeyspaces()
	}
	if this.optimHints != nil {
		r["optimizer_hints"] = this.optimHints
	}
	if len(this.keyspaceRefs) > 0 {
		r["keyspaceReferences"] = this.keyspaceRefs
	}
	if subqueryPlans := this.GetSubqueryPlans(false); subqueryPlans != nil {
		r["subqueryPlans"] = subqueryPlans.MarshalPlans(true, this.name, marshalSubqueryPlan)
	}
}

func (this *Prepared) UnmarshalJSON(body []byte) error {
	return this.unmarshalInternal(body, false, nil)
}

func (this *Prepared) unmarshalInternal(body []byte, remap bool, remapCache *RemapCache) error {
	var _unmarshalled struct {
		Operator           json.RawMessage `json:"operator"`
		Signature          json.RawMessage `json:"signature"`
		Name               string          `json:"name"`
		EncodedPlan        string          `json:"encoded_plan"`
		Text               string          `json:"text"`
		ReqType            string          `json:"reqType"`
		ApiVersion         int             `json:"indexApiVersion"`
		FeatureControls    uint64          `json:"featureControls"`
		Namespace          string          `json:"namespace"`
		QueryContext       string          `json:"queryContext"`
		UseFts             bool            `json:"useFts"`
		UseCBO             bool            `json:"useCBO"`
		Persist            bool            `json:"persist"`
		AdHoc              bool            `json:"adHocStatement"`
		InlineUdf          bool            `json:"inlineUdf"`
		Restored           bool            `json:"restored"`
		AutoPrepared       bool            `json:"autoPrepared"`
		IndexScanKeyspaces map[string]any  `json:"indexScanKeyspaces"`
		Version            int             `json:"planVersion"`
		OptimHints         json.RawMessage `json:"optimizer_hints"`
		PreparedTime       string          `json:"planPreparedTime"`
		UserAgent          string          `json:"userAgent"`
		CreatingUserAgent  string          `json:"creatingUserAgent"`
		Users              string          `json:"users"`
		RemoteAddr         string          `json:"remoteAddr"`
		KeyspaceRefs       []string        `json:"keyspaceReferences"`
		SubqPlans          map[string]struct {
			PlanOp             json.RawMessage `json:"plan"`
			IndexScanKeyspaces map[string]bool `json:"indexScanKeyspaces"`
			SubqText           string          `json:"subquery"`
		} `json:"subqueryPlans"`
		UdfSubqPlans json.RawMessage `json:"udfSubqPlans"`
	}

	var op_type struct {
		Operator string `json:"#operator"`
	}

	err := json.Unmarshal(body, &_unmarshalled)
	if err != nil {
		return err
	}

	if _unmarshalled.ApiVersion < datastore.INDEX_API_MIN {
		_unmarshalled.ApiVersion = datastore.INDEX_API_MIN
	} else if _unmarshalled.ApiVersion > datastore.INDEX_API_MAX {
		_unmarshalled.ApiVersion = datastore.INDEX_API_MAX
	}
	this.name = _unmarshalled.Name
	this.encoded_plan = _unmarshalled.EncodedPlan
	this.indexApiVersion = _unmarshalled.ApiVersion
	this.featureControls = _unmarshalled.FeatureControls
	this.namespace = _unmarshalled.Namespace
	this.queryContext = _unmarshalled.QueryContext
	this.useFts = _unmarshalled.UseFts
	this.useCBO = _unmarshalled.UseCBO
	this.persist.Store(_unmarshalled.Persist)
	this.adHoc = _unmarshalled.AdHoc
	this.inlineUdf = _unmarshalled.InlineUdf
	this.restored = _unmarshalled.Restored
	this.autoPrepared = _unmarshalled.AutoPrepared
	this.planVersion = _unmarshalled.Version
	this.keyspaceRefs = _unmarshalled.KeyspaceRefs
	this.udfSubqPlans = _unmarshalled.UdfSubqPlans

	if _unmarshalled.PreparedTime != "" {
		prepTime, err := time.Parse(util.DEFAULT_FORMAT, _unmarshalled.PreparedTime)
		if err != nil {
			return err
		}
		this.preparedTime = prepTime
	} else {
		// MB-65207 empty planPreparedTime field causes unmarshal to fail
		this.preparedTime = util.Now().ToTime()
	}

	if _unmarshalled.UserAgent != "" {
		this.userAgent = _unmarshalled.UserAgent
	}
	if _unmarshalled.CreatingUserAgent != "" {
		this.userAgent = _unmarshalled.CreatingUserAgent
		this.reprepared = true
	}
	this.users = _unmarshalled.Users
	this.remoteAddr = _unmarshalled.RemoteAddr
	if len(_unmarshalled.IndexScanKeyspaces) > 0 {
		this.indexScanKeyspaces = make(map[string]bool, len(_unmarshalled.IndexScanKeyspaces))
		for ks, v := range _unmarshalled.IndexScanKeyspaces {
			this.indexScanKeyspaces[ks] = v.(bool)
		}
	}
	if len(_unmarshalled.OptimHints) > 0 {
		this.optimHints, err = unmarshalOptimHints(_unmarshalled.OptimHints)
		if err != nil {
			return err
		}
	}

	// entries for inline UDF only have UDF subquery plans
	if !this.inlineUdf {
		// MB-65750 json.RawMessage is not a []byte to NewValue(), which would make the signature
		// a string holding its JSON: pass it as []byte so that it is parsed
		if len(_unmarshalled.Signature) > 0 {
			this.signature = value.NewValue([]byte(_unmarshalled.Signature))
		}
		this.reqType = _unmarshalled.ReqType
		this.text = _unmarshalled.Text

		err = json.Unmarshal(_unmarshalled.Operator, &op_type)
		if err != nil {
			return err
		}

		var subqMap map[string]*subqPlanInfo
		var subqPlans *algebra.SubqueryPlans
		hasSubq := false
		if len(_unmarshalled.SubqPlans) > 0 {
			hasSubq = true
			subqPlans = algebra.NewSubqueryPlans()
			subqMap = make(map[string]*subqPlanInfo, len(_unmarshalled.SubqPlans))
			for _, planP := range _unmarshalled.SubqPlans {
				subqText := planP.SubqText
				if subqText == "" {
					return errors.NewPlanInternalError("prepared.unmarshalInternal: missing subquery text")
				}
				subqMap[subqText] = &subqPlanInfo{
					op:   planP.PlanOp,
					isks: planP.IndexScanKeyspaces,
				}
			}
		}

		planContext := newPlanContext(subqMap, subqPlans, remap, remapCache, this.planVersion)
		this.Operator, err = MakeOperator(op_type.Operator, _unmarshalled.Operator, planContext)
		if err != nil {
			return err
		}

		if hasSubq {
			this.subqueryPlans = subqPlans
		}

		if remap {
			// query plan from restored QUERY_METADATA bucket
			this.restored = true
		}
	}

	this.countScan = this.hasCountScan()
	return nil
}

func (this *Prepared) Signature() value.Value {
	return this.signature
}

func (this *Prepared) Name() string {
	return this.name
}

func (this *Prepared) SetName(name string) {
	this.name = name
}

func (this *Prepared) Text() string {
	return this.text
}

// Whether the statement has a password or another secret: it is in the text, the plan and the encoded plan
func (this *Prepared) Sensitive() bool {
	return util.IsSensitivePrepared(this.reqType, this.text)
}

// For the logs: all strings are redacted, the statement may be in one (an argument of a function)
func (this *Prepared) RedactedText() string {
	if !this.Sensitive() {
		return this.text
	}
	return util.RedactSensitiveStatement(this.text, true)
}

func (this *Prepared) SetText(text string) {
	this.text = text
}

func (this *Prepared) AutoPrepared() bool {
	return this.autoPrepared
}

func (this *Prepared) SetAutoPrepared(autoPrepared bool) {
	this.autoPrepared = autoPrepared
}

func (this *Prepared) Type() string {
	return this.reqType
}

func (this *Prepared) SetType(reqType string) {
	this.reqType = reqType
}

func (this *Prepared) IndexApiVersion() int {
	return this.indexApiVersion
}

func (this *Prepared) SetIndexApiVersion(indexApiVersion int) {
	this.indexApiVersion = indexApiVersion
}

func (this *Prepared) FeatureControls() uint64 {
	return this.featureControls
}

func (this *Prepared) SetFeatureControls(featureControls uint64) {
	this.featureControls = featureControls
}

func (this *Prepared) Namespace() string {
	return this.namespace
}

func (this *Prepared) SetNamespace(namespace string) {
	this.namespace = namespace
}

func (this *Prepared) QueryContext() string {
	return this.queryContext
}

func (this *Prepared) SetQueryContext(queryContext string) {
	this.queryContext = queryContext
	if queryContext != "" {
		path := algebra.ParseQueryContext(queryContext)
		if len(path) > 1 {
			this.tenant = path[1]
		}
	}
}

func (this *Prepared) SetUserAgent(userAgent string) {
	this.userAgent = userAgent
}

func (this *Prepared) UserAgent() string {
	return this.userAgent
}

func (this *Prepared) SetUsers(users string) {
	this.users = users
}

func (this *Prepared) Users() string {
	return this.users
}

func (this *Prepared) SetRemoteAddr(remoteAddr string) {
	this.remoteAddr = remoteAddr
}

func (this *Prepared) RemoteAddr() string {
	return this.remoteAddr
}

func (this *Prepared) SetReprepared(reprepared bool) {
	this.reprepared = reprepared
}

func (this *Prepared) Reprepared() bool {
	return this.reprepared
}

// OwnStrings makes the prepared statement keep its own copy of the strings that come from
// the request. They can be zero-copy slices of the request body, and a cached plan would
// otherwise keep the whole body (including every parameter sent with it) alive.
func (this *Prepared) OwnStrings() {
	this.name = strings.Clone(this.name)
	this.text = strings.Clone(this.text)
	this.namespace = strings.Clone(this.namespace)
	this.queryContext = strings.Clone(this.queryContext)
	this.tenant = strings.Clone(this.tenant)

	// a client can send an encoded plan with the request only when encoded plans are enabled
	if util.IsFeatureEnabled(util.GetN1qlFeatureControl(), util.N1QL_ENCODED_PLAN) {
		this.encoded_plan = strings.Clone(this.encoded_plan)
	}
}

func (this *Prepared) Tenant() string {
	return this.tenant
}

func (this *Prepared) UseFts() bool {
	return this.useFts
}

func (this *Prepared) SetUseFts(useFts bool) {
	this.useFts = useFts
}

func (this *Prepared) UseCBO() bool {
	return this.useCBO
}

func (this *Prepared) SetUseCBO(useCBO bool) {
	this.useCBO = useCBO
}

func (this *Prepared) Persist() bool {
	return this.persist.Load()
}

func (this *Prepared) SetPersist(persist bool) {
	this.persist.Store(persist)
}

func (this *Prepared) AdHoc() bool {
	return this.adHoc
}

func (this *Prepared) SetAdHoc(adHoc bool) {
	this.adHoc = adHoc
}

func (this *Prepared) IsInlineUdf() bool {
	return this.inlineUdf
}

func (this *Prepared) SetInlineUdf() {
	this.inlineUdf = true
}

func (this *Prepared) IsRestored() bool {
	return this.restored
}

// encoded_plan can be rebuilt (e.g. when a new subquery plan is added) while the prepared
// statement is in use, access it under lock
func (this *Prepared) EncodedPlan() string {
	this.RLock()
	rv := this.encoded_plan
	this.RUnlock()
	return rv
}

func (this *Prepared) SetEncodedPlan(encoded_plan string) {
	this.Lock()
	this.encoded_plan = encoded_plan
	this.Unlock()
}

// only valid once the plan has been verified; reprepare() only verifies with N1QL_IGNORE_IDXR_META bit set
func (this *Prepared) HasSeqScan() bool {
	this.metadataLock.RLock()
	defer this.metadataLock.RUnlock()
	for _, idx := range this.indexers {
		if idx.indexer.Name() == datastore.SEQ_SCAN {
			return true
		}
	}
	return false
}

func (this *Prepared) BuildEncodedPlan() (string, error) {
	var b bytes.Buffer

	r := make(map[string]any, 5)
	r["planVersion"] = this.planVersion
	this.marshalInternal(r)
	// unset any previously generated encoded_plan
	delete(r, "encoded_plan")
	json_bytes, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	w := gzip.NewWriter(&b)
	w.Write(json_bytes)
	w.Close()
	str := base64.StdEncoding.EncodeToString(b.Bytes())
	this.SetEncodedPlan(str)
	return str, nil
}

func (this *Prepared) RebuildRestoredPlan() error {
	if !this.restored {
		return nil
	}
	this.restored = false
	_, err := this.BuildEncodedPlan()
	return err
}

func (this *Prepared) MismatchingEncodedPlan(encoded_plan string) bool {
	return this.EncodedPlan() != encoded_plan
}

func (this *Prepared) OptimHints() *algebra.OptimHints {
	return this.optimHints
}

func (this *Prepared) SetIndexScanKeyspaces(ik map[string]bool) {
	this.indexScanKeyspaces = ik
}

func (this *Prepared) IndexScanKeyspaces() (rv map[string]any) {
	if len(this.indexScanKeyspaces) > 0 {
		rv = make(map[string]any, len(this.indexScanKeyspaces))
		for ks, v := range this.indexScanKeyspaces {
			rv[ks] = v
		}
	}
	return rv
}

func (this *Prepared) addIndexer(indexer datastore.Indexer) errors.Error {
	indexer.Refresh()
	version := indexer.MetadataVersion()
	noChanges := util.IsFeatureEnabled(util.GetN1qlFeatureControl(), util.N1QL_IGNORE_IDXR_META)
	this.metadataLock.Lock()
	defer this.metadataLock.Unlock()
	for i, idx := range this.indexers {
		if idx.indexer.Name() == indexer.Name() &&
			datastore.IndexerQualifiedKeyspacePath(idx.indexer) == datastore.IndexerQualifiedKeyspacePath(indexer) {
			this.indexers[i].indexer = indexer
			// any indexer metadata version change and we return false for force a re-prepare
			rv := noChanges || this.indexers[i].version == version
			this.indexers[i].version = version
			if !rv {
				return errors.NewPlanVerificationError(fmt.Sprintf("Metadata version changed for the indexer: %s", indexer.Name()), nil)
			}
			return nil
		}
	}
	this.indexers = append(this.indexers, idxVersion{indexer, version})
	return nil
}

func (this *Prepared) addKeyspaceMetadata(ksMeta datastore.KeyspaceMetadata) {
	version, externalVersion := ksMeta.MetadataVersion()
	this.metadataLock.Lock()
	defer this.metadataLock.Unlock()
	for i, ks := range this.keyspaceMetas {
		if ks.ksMeta.MetadataId() == ksMeta.MetadataId() {
			this.keyspaceMetas[i].ksMeta = ksMeta
			this.keyspaceMetas[i].version = version
			this.keyspaceMetas[i].externalVersion = externalVersion
			return
		}
	}
	this.keyspaceMetas = append(this.keyspaceMetas, ksVersion{ksMeta, version, externalVersion})
}

func (this *Prepared) MetadataCheck() bool {
	this.metadataLock.RLock()
	defer this.metadataLock.RUnlock()

	// check that metadata is the same for the indexers involved
	for _, idx := range this.indexers {
		idx.indexer.Refresh()
		if idx.indexer.MetadataVersion() != idx.version {
			return false
		}
	}

	// now check that metadata is good for the namespaces involved
	// if the bucket has been deleted, the version is expected to be different
	for _, ks := range this.keyspaceMetas {
		v, ev := ks.ksMeta.MetadataVersion()
		if v != ks.version || ev != ks.externalVersion {
			return false
		}
	}
	return true
}

// verify prepared+subquery plans
func (this *Prepared) Verify() errors.Error {
	err := this.Operator.verify(this)
	if err == nil {
		subqueryPlans := this.GetSubqueryPlans(false)
		if subqueryPlans != nil {
			// Verify subquery plans
			verifyF := func(key *algebra.Select, options uint32, plan, isk any) (errors.Error, bool) {
				var subqerr errors.Error
				if qp, ok := plan.(*QueryPlan); ok {
					subqerr = qp.PlanOp().verify(this)
				}
				return subqerr, false
			}
			err, _ = subqueryPlans.ForEach(nil, uint32(0), true, verifyF)
		}
	}
	// once set, the fatal error indicator stays set
	if err != nil && !this.fatalError.Load() {
		if isFatalVerificationError(err) {
			this.fatalError.Store(true)
		} else {
			this.errCount.Add(1)
		}
	}
	return err
}

func (this *Prepared) HasCountScan() bool {
	return this.countScan
}

func (this *Prepared) hasCountScan() bool {
	if operatorHasCountScan(this.Operator) {
		return true
	}
	subqueryPlans := this.GetSubqueryPlans(false)
	if subqueryPlans != nil {
		found := false
		subqueryPlans.ForEach(nil, uint32(0), true, func(key *algebra.Select, options uint32, plan, isk any) (errors.Error, bool) {
			if qp, ok := plan.(*QueryPlan); ok && operatorHasCountScan(qp.PlanOp()) {
				found = true
			}
			return nil, false
		})
		if found {
			return true
		}
	}
	return false
}

func operatorHasCountScan(op Operator) bool {
	switch o := op.(type) {
	case *CountScan:
		return true
	case *Sequence:
		for _, child := range o.children {
			if operatorHasCountScan(child) {
				return true
			}
		}
	case *Authorize:
		return operatorHasCountScan(o.child)
	case *Parallel:
		return operatorHasCountScan(o.child)
	case *With:
		return operatorHasCountScan(o.child)
	case *UnionAll:
		for _, child := range o.children {
			if operatorHasCountScan(child) {
				return true
			}
		}
	case *ExceptAll:
		return operatorHasCountScan(o.first) || operatorHasCountScan(o.second)
	case *IntersectAll:
		return operatorHasCountScan(o.first) || operatorHasCountScan(o.second)
	case *NLJoin:
		return operatorHasCountScan(o.child)
	case *NLNest:
		return operatorHasCountScan(o.child)
	case *HashJoin:
		return operatorHasCountScan(o.child)
	case *HashNest:
		return operatorHasCountScan(o.child)
	case *Merge:
		return operatorHasCountScan(o.update) || operatorHasCountScan(o.delete) || operatorHasCountScan(o.insert)
	}
	return false
}

func isFatalVerificationError(err errors.Error) bool {
	if err.Code() == errors.W_PLAN_VERIFY {
		if err1, ok := err.GetICause().(errors.Error); ok {
			err = err1
		}
	}
	switch err.Code() {
	case errors.E_CB_BUCKET_NOT_FOUND, errors.E_CB_SCOPE_NOT_FOUND, errors.E_CB_KEYSPACE_NOT_FOUND,
		errors.E_BUCKET_UUID_CHANGE, errors.E_SCOPE_UUID_CHANGE, errors.E_COLLECTION_UUID_CHANGE:
		return true
	}
	return false
}

func (this *Prepared) addKeyspaceReference(keyspace datastore.Keyspace) {
	if keyspace == nil {
		return
	}
	ksRef := keyspace.QualifiedName()
	for _, ks := range this.keyspaceRefs {
		if ks == ksRef {
			return
		}
	}
	this.keyspaceRefs = append(this.keyspaceRefs, ksRef)
}

func (this *Prepared) KeyspaceReferences() {
	this.Operator.keyspaceReferences(this)
	subqueryPlans := this.GetSubqueryPlans(false)
	if subqueryPlans != nil {
		keyspaceRefsF := func(key *algebra.Select, options uint32, plan, isk any) (errors.Error, bool) {
			if qp, ok := plan.(*QueryPlan); ok {
				qp.PlanOp().keyspaceReferences(this)
			}
			return nil, true
		}
		subqueryPlans.ForEach(nil, uint32(0), true, keyspaceRefsF)
	}
}

func (this *Prepared) GetKeyspaceReferences() []string {
	return this.keyspaceRefs
}

func (this *Prepared) ErrorCount() int {
	return int(this.errCount.Load())
}

func (this *Prepared) SetErrorCount(errCount int) {
	this.errCount.Store(int32(errCount))
}

func (this *Prepared) HasFatalError() bool {
	return this.fatalError.Load()
}

func (this *Prepared) SetFatalError(fatalError bool) {
	this.fatalError.Store(fatalError)
}

func (this *Prepared) HasVerificationError() bool {
	return this.fatalError.Load() || this.errCount.Load() > 0
}

func (this *Prepared) PlanVersion() int {
	return this.planVersion
}

func (this *Prepared) SetInlineUdfPlanVersion() {
	this.planVersion = util.PLAN_VERSION
}

func (this *Prepared) SetDummyPlanVersion() {
	this.planVersion = _PLAN_VERSION_DUMMY
}

// Subquery plans of prepared statement
func (this *Prepared) GetSubqueryPlans(init bool) *algebra.SubqueryPlans {
	this.RLock()
	subqueryPlans := this.subqueryPlans
	this.RUnlock()

	if subqueryPlans == nil && init {
		this.Lock()
		subqueryPlans = this.subqueryPlans
		if subqueryPlans == nil {
			subqueryPlans = algebra.NewSubqueryPlans()
			this.subqueryPlans = subqueryPlans
		}
		this.Unlock()
	}
	return subqueryPlans
}

const (
	_TX_PREPAREDS = 16 // transaction plans kept: one for each set of changed keyspaces
)

func (this *Prepared) SetTxPrepared(txPrepared *Prepared, hashCode string) {
	if hashCode == "" {
		return
	}
	this.Lock()
	defer this.Unlock()
	if _, ok := this.txPrepareds[hashCode]; !ok && len(this.txPrepareds) >= _TX_PREPAREDS {
		// make room, any will do
		for h, _ := range this.txPrepareds {
			delete(this.txPrepareds, h)
			break
		}
	}
	if this.txPrepareds == nil {
		this.txPrepareds = make(map[string]*Prepared, 4)
	}
	this.txPrepareds[hashCode] = txPrepared
}

func (this *Prepared) RemoveTxPrepared(txPrepared *Prepared, hashCode string) {
	this.Lock()
	if this.txPrepareds[hashCode] == txPrepared {
		delete(this.txPrepareds, hashCode)
	}
	this.Unlock()
}

// The statement, and so its subqueries, are planned with the keyspaces that the transaction has changed

func (this *Prepared) SetTxPlan(txPlan bool) {
	this.txPlan = txPlan
}

func (this *Prepared) IsTxPlan() bool {
	return this.txPlan
}

func (this *Prepared) GetTxPrepared(deltaKeyspaces map[string]bool) (*Prepared, string) {
	hashCode := this.txHashCode(deltaKeyspaces)
	if hashCode == "" {
		if this.Type() != "DELETE" {
			return this, ""
		}
		hashCode = "(delete)"
	}

	this.RLock()
	defer this.RUnlock()
	prepared, _ := this.txPrepareds[hashCode]
	return prepared, hashCode
}

func (this *Prepared) TxPrepared() (rv map[string]any, rvp map[string]any) {
	if len(this.txPrepareds) == 0 {
		return
	}
	this.RLock()
	defer this.RUnlock()
	rv = make(map[string]any, len(this.txPrepareds))
	rvp = make(map[string]any, len(this.txPrepareds))
	i := 1
	for _, p := range this.txPrepareds {
		plan := p.EncodedPlan()
		isks := p.IndexScanKeyspaces()
		if plan != "" && len(isks) > 0 {
			key := "p" + strconv.Itoa(i)
			i++
			rv[key] = map[string]any{
				"plan":               plan,
				"indexScanKeyspaces": isks,
			}
			b, _ := json.Marshal(p.Operator)
			rvp[key] = map[string]any{
				"plan":               b,
				"indexScanKeyspaces": isks,
			}
		}
	}
	return
}

// The keyspaces of the statement that the transaction has changed

func (this *Prepared) txHashCode(deltaKeyspaces map[string]bool) string {
	var names []string
	for ks, _ := range this.indexScanKeyspaces {
		if _, ok := deltaKeyspaces[ks]; ok {
			names = append(names, ks)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

func (this *Prepared) SetPreparedTime(time time.Time) {
	this.preparedTime = time
}

func (this *Prepared) PreparedTime() time.Time {
	return this.preparedTime
}

// Generates subquery plan information for all subquery plans stored in the Prepared object
// for its system:prepareds entry
func (this *Prepared) GetSubqueryPlansEntry() map[string]any {
	subqueryPlans := this.GetSubqueryPlans(false)

	if subqueryPlans != nil {
		index := 1
		rv := make(map[string]any, 0)

		// Iterate through the subquery plans and create the entry
		verifyF := func(key *algebra.Select, options uint32, splan, isk any) (errors.Error, bool) {
			var sqOperator Operator

			if qp, ok := splan.(*QueryPlan); ok {
				sqOperator = qp.PlanOp()
			}

			entryKey := "sq" + strconv.Itoa(index)
			entry := map[string]any{
				"plan":     value.NewMarshalledValue(sqOperator),
				"subquery": key.String(),
			}

			// process index scan keyspaces since value.Value creation not supported for map[string]bool type
			if i, ok := isk.(map[string]bool); ok {
				if len(i) > 0 {
					isksEntry := make(map[string]any, len(i))

					for ks, v := range i {
						isksEntry[ks] = v
					}
					entry["indexScanKeyspaces"] = isksEntry
				}
			}

			rv[entryKey] = entry
			index++

			return nil, false
		}

		subqueryPlans.ForEach(nil, uint32(0), true, verifyF)

		return rv
	}

	return nil
}

// when plan stability is on, for inline UDFs, we store marshalled subquery plans in the *Prepared,
// such that if subuqery plans is needed we unmarshal each time to ensure there is sharing of the
// subquery plans generated.

func (this *Prepared) SetupUdfSubqPlans(expr expression.Expression, subqPlans *algebra.SubqueryPlans, lock bool) error {
	// for UDF, we put marshalled plans for the subqueries in the prepared cache
	marshalSubqPlans := subqPlans.MarshalPlans(lock, this.name, marshalSubqueryPlan)
	r := map[string]any{
		"udfExpr":          expr,
		"planVersion":      util.PLAN_VERSION,
		"udfSubqueryPlans": marshalSubqPlans,
	}
	if this.udfText != "" {
		r["udfText"] = this.udfText
	}
	udfSubqPlans, err := json.Marshal(r)
	if err != nil {
		return err
	}
	this.udfSubqPlans = udfSubqPlans
	return nil
}

// MB-75480: the UDF body (expression, before planning) the UDF subquery plans are for; udfExpr, the expression
// after planning, differs from the body (e.g. covered expressions)
func (this *Prepared) SetUdfText(udfText string) {
	this.udfText = udfText
}

// MB-75480: whether the UDF subquery plans were generated for the given UDF expression (body, before planning):
// an entry left from another body of the UDF (e.g. before CREATE OR REPLACE FUNCTION) must not be used
func (this *Prepared) IsUdfExpr(expr expression.Expression) (bool, error) {
	var _unmarshalled struct {
		UdfText string `json:"udfText"`
	}
	err := json.Unmarshal(this.udfSubqPlans, &_unmarshalled)
	if err != nil {
		return false, err
	}
	return _unmarshalled.UdfText != "" && _unmarshalled.UdfText == expr.String(), nil
}

// MB-75515: the subquery plans of an inline UDF entry (the plans saved, or cached, for the UDF), set in subqPlans
// for the subqueries of the UDF expression they were generated for (udfExpr, the expression after planning), which
// is set as the expression of subqPlans, and is the expression to run: SubqueryPlans are keyed by the *Select of
// each subquery, so plans are only found for the subqueries of that very expression (not of another parse of
// the UDF body). The plans are matched to the subqueries by their text (as saved, see marshalSubqueryPlan());
// if a subquery of the expression has no plan, IsUdfEntryMismatch() holds for the error returned.
func (this *Prepared) GetUdfSubqPlans(lock bool, subqPlans *algebra.SubqueryPlans) error {
	var _unmarshalled struct {
		UdfExpr      string `json:"udfExpr"`
		UdfText      string `json:"udfText"`
		PlanVersion  int    `json:"planVersion"`
		UdfSubqPlans map[string]struct {
			PlanOp             json.RawMessage `json:"plan"`
			IndexScanKeyspaces map[string]bool `json:"indexScanKeyspaces"`
			SubqText           string          `json:"subquery"`
		} `json:"udfSubqueryPlans"`
	}

	err := json.Unmarshal(this.udfSubqPlans, &_unmarshalled)
	if err != nil {
		return err
	}

	// plain Parse() is enough (not ParseUdf() and setting the UDF parameters as variables, as for the UDF body to
	// plan): the expression is not planned, its subqueries run the plans of the entry (matched below), and the
	// UDF parameters are bound when it is evaluated, as for the UDF body
	udfExpr, err := parser.Parse(_unmarshalled.UdfExpr)
	if err != nil {
		return err
	}
	// the body the plans are for (MB-75480), kept if the entry is saved again (see SetupUdfSubqPlans())
	if this.udfText == "" {
		this.udfText = _unmarshalled.UdfText
	}

	type subqPlan struct {
		plan *QueryPlan
		isks map[string]bool
	}
	plans := make(map[string]subqPlan, len(_unmarshalled.UdfSubqPlans))
	for _, subqPlanInfo := range _unmarshalled.UdfSubqPlans {
		// get the plan
		var op_type struct {
			Operator string `json:"#operator"`
		}

		err = json.Unmarshal(subqPlanInfo.PlanOp, &op_type)
		if err != nil {
			return err
		}

		planContext := newPlanContext(nil, nil, false, nil, _unmarshalled.PlanVersion)
		op, err := MakeOperator(op_type.Operator, subqPlanInfo.PlanOp, planContext)
		if err != nil {
			return err
		}

		// the text as printed once parsed, as for the subqueries of the expression (the saved text, printed
		// before, may differ, e.g. in white space)
		subq, err := parser.Parse(subqPlanInfo.SubqText)
		if err != nil {
			return err
		}
		if _, ok := subq.(*algebra.Subquery); !ok {
			return errors.NewPlanInternalError(fmt.Sprintf("GetUdfSubqPlans: unexpected expr type %T", subq))
		}
		plans[subq.String()] = subqPlan{NewQueryPlan(op), subqPlanInfo.IndexScanKeyspaces}
	}

	// the subqueries of the expression, as listed when the plans are generated (see opContext.SubqueryPlans())
	subqueries, err := expression.ListSubqueries(expression.Expressions{udfExpr}, true)
	if err != nil {
		return err
	}
	matched := 0
	for _, sq := range subqueries {
		subq, ok := sq.(*algebra.Subquery)
		if !ok {
			continue
		}
		p, ok := plans[subq.String()]
		if !ok {
			return fmt.Errorf("%w: no plan for subquery %s", errUdfEntryMismatch, subq.String())
		}
		// identical subqueries share a plan, as when the plans are saved
		subqPlans.Set(subq.Select(), udfExpr, p.plan, p.isks, lock)
		matched++
	}
	if matched == 0 {
		return fmt.Errorf("%w: no subquery", errUdfEntryMismatch)
	}

	return nil
}

var errUdfEntryMismatch = goerrors.New("inline UDF entry does not match its expression")

// MB-75515: the error returned by GetUdfSubqPlans() when the plans of the entry do not match the subqueries of its
// expression: the entry can not be used, and is to be generated again
func IsUdfEntryMismatch(err error) bool {
	return goerrors.Is(err, errUdfEntryMismatch)
}

func marshalSubqueryPlan(r map[string]any, subselect *algebra.Select, planP, isksP any,
	prepName string) string {

	qp, _ := planP.(*QueryPlan)
	indexScanKeyspaces, _ := isksP.(map[string]bool)
	r["plan"] = qp.PlanOp()
	if len(indexScanKeyspaces) > 0 {
		r["indexScanKeyspaces"] = indexScanKeyspaces
	}
	// the text needs to match what gets generated from Subquery.String()
	var text string
	if subselect.IsCorrelated() {
		text = "correlated (" + subselect.String() + ")"
	} else {
		text = "(" + subselect.String() + ")"
	}
	r["subquery"] = text
	str, _ := util.UUIDV5(prepName, text)
	return str
}
