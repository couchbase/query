//  Copyright 2017-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plannerbase

import (
	"fmt"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
)

const (
	FLTR_IS_JOIN              = 1 << iota // is this originally a join filter
	FLTR_IS_ONCLAUSE                      // is this an ON-clause filter for ANSI JOIN
	FLTR_IS_DERIVED                       // is this a derived filter
	FLTR_IS_UNNEST                        // is this ann unnest filter (inherited)
	FLTR_SELEC_DONE                       // calculation of selectivity is done
	FLTR_HAS_DEF_SELEC                    // has default selectivity
	FLTR_IN_INDEX_SPAN                    // used in index span
	FLTR_IN_HASH_JOIN                     // used as join filter for hash join
	FLTR_HAS_SUBQ                         // has subquery (or reference to non-inlined LET variable)
	FLTR_HAS_ADJ_ARR_SELEC                // has adjusted selectivity
	FLTR_PRIMARY_JOIN                     // join on meta id
	FLTR_DERIVED_EQJOIN                   // derived equi-join filter
	FLTR_ADJUST_JOIN_SELEC                // join selectivity adjusted
	FLTR_SAV_INDEX_SPAN                   // saved IN_INDEX_SPAN flag
	FLTR_HAS_ADJ_BIT_SELEC                // has adjusted bit-filter selectivity
	FLTR_NOT_PUSHABLE                     // ON-clause filter that is not pushable
	FLTR_HAS_AVG_DIST_SELEC               // has selectivity of (1/distinct)
	FLTR_HAS_ADJ_DIST_SELEC               // has adjusted selectivity of (1/distinct)
	FLTR_IS_VECTOR_FUNC                   // vector search function (ANN)
	FLTR_HAS_VOLATILE                     // has reference to volatile expression
	FLTR_HAS_NON_NOW_VOLATILE             // has reference to volatile expression not starting with NOW
	FLTR_HAS_UDF                          // has User-Defined Functions (UDF) references
	FLTR_ORIG_SUBQ                        // original expression has subquery (see SetOrigFlags())
	FLTR_ORIG_UDF                         // original expression has UDF references
	FLTR_ORIG_VOLATILE                    // original expression has volatile expression
	FLTR_ORIG_NON_NOW_VOL                 // original expression has volatile expression not starting with NOW
	FLTR_HAS_ADJ_RANGE_SELEC              // selectivity adjusted as part of a range pair (baseSelec saved)
)

const TEMP_PLAN_FLAGS = (FLTR_IN_INDEX_SPAN | FLTR_IN_HASH_JOIN)

type Filter struct {
	fltrExpr      expression.Expression // filter expression
	origExpr      expression.Expression // original filter expression
	onclauseTerm  expression.Expression // term of the ON-clause that the filter comes from
	keyspaces     map[string]string     // keyspace references
	origKeyspaces map[string]string     // original keyspace references
	fltrFlags     uint64                // filter flags
	selec         float64               // filter selectivity
	arrSelec      float64               // filter selectivity for array index
	adjSelec      float64               // selectivity adjustment
	baseSelec     float64               // selectivity before range pair adjustment (FLTR_HAS_ADJ_RANGE_SELEC)
	optBits       int32                 // keyspace references in bits
	eqfId         int32                 // equivalent filter id
	eqLeft        EqElem                // left-hand-side equivalent class element
	eqRight       EqElem                // right-hand-side equivalent class element
	origGroup     uint64                // non-zero: one of the filters split from one original predicate
}

type EqElem interface {
	HasLink(pos int32) bool
	SetLink(pos int32)
}

type Filters []*Filter

func NewFilter(fltrExpr, origExpr expression.Expression, keyspaces, origKeyspaces map[string]string,
	isOnclause bool, isJoin bool) *Filter {

	rv := &Filter{
		fltrExpr:      fltrExpr,
		origExpr:      origExpr,
		keyspaces:     keyspaces,
		origKeyspaces: origKeyspaces,
	}

	if isOnclause {
		rv.fltrFlags |= FLTR_IS_ONCLAUSE
	}
	if isJoin {
		rv.fltrFlags |= FLTR_IS_JOIN
	}
	if fltrExpr.HasVolatileExpr() {
		rv.fltrFlags |= FLTR_HAS_VOLATILE
		if fltrExpr.HasNonNowVolatileExpr() {
			rv.fltrFlags |= FLTR_HAS_NON_NOW_VOLATILE
		}
	}

	return rv
}

func (this *Filter) Copy() *Filter {
	rv := &Filter{
		fltrExpr:  expression.Copy(this.fltrExpr),
		origExpr:  expression.Copy(this.origExpr),
		optBits:   this.optBits,
		fltrFlags: this.fltrFlags,
		selec:     this.selec,
		arrSelec:  this.arrSelec,
		adjSelec:  this.adjSelec,
		baseSelec: this.baseSelec,
		eqLeft:    this.eqLeft,
		eqRight:   this.eqRight,
		eqfId:     this.eqfId,
		origGroup: this.origGroup,
	}

	rv.onclauseTerm = expression.Copy(this.onclauseTerm)

	rv.keyspaces = make(map[string]string, len(this.keyspaces))
	for key, value := range this.keyspaces {
		rv.keyspaces[key] = value
	}

	rv.origKeyspaces = make(map[string]string, len(this.origKeyspaces))
	for key, value := range this.origKeyspaces {
		rv.origKeyspaces[key] = value
	}

	return rv
}

func (this *Filter) EquivalentTo(other *Filter) bool {
	return expression.Equivalent(this.fltrExpr, other.fltrExpr) &&
		expression.Equivalent(this.origExpr, other.origExpr) &&
		len(this.keyspaces) == len(other.keyspaces) &&
		len(this.origKeyspaces) == len(other.origKeyspaces) &&
		this.optBits == other.optBits &&
		this.fltrFlags == other.fltrFlags
}

// The planner may split one predicate into several filters (e.g. NOT IN into one != per
// element). Only the first of them carries the original predicate (origExpr), the others have
// no origExpr. These filters share an origGroup, such that when the original predicate is used,
// the other filters split from it (which it implies) can be left out. An origGroup is unique
// within the planning of a statement (see planner.PrepareContext.NewOrigGroup()).
func (this *Filter) OrigGroup() uint64 {
	return this.origGroup
}

func (this *Filter) SetOrigGroup(origGroup uint64) {
	this.origGroup = origGroup
}

// For a filter split from an original predicate (see OrigGroup()), the flags for subqueries,
// UDFs and volatile expressions describe the filter's own term (fltrExpr) only, while its
// original expression may contain any of these from the other terms split from it. Record
// them for the original expression, see OrigExprExcluded().
func (this *Filter) SetOrigFlags(hasSubq, hasUdf bool) {
	if hasSubq {
		this.fltrFlags |= FLTR_ORIG_SUBQ
	}
	if hasUdf {
		this.fltrFlags |= FLTR_ORIG_UDF
	}
	if this.origExpr != nil && this.origExpr.HasVolatileExpr() {
		this.fltrFlags |= FLTR_ORIG_VOLATILE
		if this.origExpr.HasNonNowVolatileExpr() {
			this.fltrFlags |= FLTR_ORIG_NON_NOW_VOL
		}
	}
}

// Whether the original expression of a filter split from an original predicate cannot be
// used in place of the filter (in an index filter) since it contains a subquery, a UDF (for an
// inline filter evaluated by the indexer) or a volatile expression (all of them if allowNow is
// false, otherwise those not starting with NOW), even though the filter's own term does not.
// A filter that is not split has its original expression described by its own flags.
func (this *Filter) OrigExprExcluded(inline, allowNow bool) bool {
	if this.origGroup == 0 || this.origExpr == nil {
		return false
	}
	flags := this.fltrFlags
	if (flags&FLTR_ORIG_SUBQ) != 0 || (inline && (flags&FLTR_ORIG_UDF) != 0) {
		return true
	}
	if allowNow {
		return (flags & FLTR_ORIG_NON_NOW_VOL) != 0
	}
	return (flags & FLTR_ORIG_VOLATILE) != 0
}

func (this *Filter) IsOnclause() bool {
	return (this.fltrFlags & FLTR_IS_ONCLAUSE) != 0
}

func (this *Filter) IsJoin() bool {
	return (this.fltrFlags & FLTR_IS_JOIN) != 0
}

func (this *Filter) IsDerived() bool {
	return (this.fltrFlags & FLTR_IS_DERIVED) != 0
}

func (this *Filter) SetDerived() {
	this.fltrFlags |= FLTR_IS_DERIVED
}

func (this *Filter) IsUnnest() bool {
	return (this.fltrFlags & FLTR_IS_UNNEST) != 0
}

func (this *Filter) SetUnnest() {
	this.fltrFlags |= FLTR_IS_UNNEST
}

func (this *Filter) IsSelecDone() bool {
	return (this.fltrFlags & FLTR_SELEC_DONE) != 0
}

func (this *Filter) SetSelecDone() {
	this.fltrFlags |= FLTR_SELEC_DONE
}

func (this *Filter) HasDefSelec() bool {
	return (this.fltrFlags & FLTR_HAS_DEF_SELEC) != 0
}

func (this *Filter) SetDefSelec() {
	this.fltrFlags |= FLTR_HAS_DEF_SELEC
}

func (this *Filter) HasIndexFlag() bool {
	return (this.fltrFlags & FLTR_IN_INDEX_SPAN) != 0
}

func (this *Filter) HasHJFlag() bool {
	return (this.fltrFlags & FLTR_IN_HASH_JOIN) != 0
}

func (this *Filter) SetIndexFlag() {
	this.fltrFlags |= FLTR_IN_INDEX_SPAN
}

func (this *Filter) SetHJFlag() {
	this.fltrFlags |= FLTR_IN_HASH_JOIN
}

func (this *Filter) HasPlanFlags() bool {
	return (this.fltrFlags & TEMP_PLAN_FLAGS) != 0
}

func (this *Filter) SetSubq() {
	this.fltrFlags |= FLTR_HAS_SUBQ
}

// Whether the filter contains a subquery, or references a LET variable whose binding
// contains a subquery (such LET variables are not inlined, see Bindings.MappingsNoSubq()
// and expression.MarkLetSubqVariables()).
func (this *Filter) HasSubq() bool {
	return (this.fltrFlags & FLTR_HAS_SUBQ) != 0
}

func (this *Filter) SetAdjustedArrSelec() {
	this.fltrFlags |= FLTR_HAS_ADJ_ARR_SELEC
}

func (this *Filter) HasAdjustedArrSelec() bool {
	return (this.fltrFlags & FLTR_HAS_ADJ_ARR_SELEC) != 0
}

func (this *Filter) SetAdjustedBitSelec() {
	this.fltrFlags |= FLTR_HAS_ADJ_BIT_SELEC
}

func (this *Filter) UnsetAdjustedBitSelec() {
	this.fltrFlags &^= FLTR_HAS_ADJ_BIT_SELEC
}

func (this *Filter) HasAdjustedBitSelec() bool {
	return (this.fltrFlags & FLTR_HAS_ADJ_BIT_SELEC) != 0
}

func (this *Filter) SetPrimaryJoin() {
	this.fltrFlags |= FLTR_PRIMARY_JOIN
}

func (this *Filter) UnsetPrimaryJoin() {
	this.fltrFlags &^= FLTR_PRIMARY_JOIN
}

func (this *Filter) IsPrimaryJoin() bool {
	return (this.fltrFlags & FLTR_PRIMARY_JOIN) != 0
}

func (this *Filter) SetDerivedEqJoin() {
	this.fltrFlags |= FLTR_DERIVED_EQJOIN
}

func (this *Filter) IsDerivedEqJoin() bool {
	return (this.fltrFlags & FLTR_DERIVED_EQJOIN) != 0
}

func (this *Filter) SetAdjustJoinSelec() {
	this.fltrFlags |= FLTR_ADJUST_JOIN_SELEC
}

func (this *Filter) HasAdjustJoinSelec() bool {
	return (this.fltrFlags & FLTR_ADJUST_JOIN_SELEC) != 0
}

// A term of an ON-clause can be split into several filters, e.g. NOT (l.x = 1 OR r.y = 2), and only one of them has the term as its
// original expression.
func (this *Filter) SetOnclauseTerm(term expression.Expression) {
	this.onclauseTerm = term
}

func (this *Filter) SetNotPushable() {
	this.fltrFlags |= FLTR_NOT_PUSHABLE
}

func (this *Filter) NotPushable() bool {
	return (this.fltrFlags & FLTR_NOT_PUSHABLE) != 0
}

func (this *Filter) HasAvgDistSelec() bool {
	return (this.fltrFlags & FLTR_HAS_AVG_DIST_SELEC) != 0
}

func (this *Filter) SetAvgDistSelec() {
	this.fltrFlags |= FLTR_HAS_AVG_DIST_SELEC
}

func (this *Filter) UnsetAvgDistSelec() {
	this.fltrFlags &^= FLTR_HAS_AVG_DIST_SELEC
}

func (this *Filter) HasAdjustAvgDistSelec() bool {
	return (this.fltrFlags & FLTR_HAS_ADJ_DIST_SELEC) != 0
}

func (this *Filter) SetAdjustAvgDistSelec() {
	this.fltrFlags |= FLTR_HAS_ADJ_DIST_SELEC
}

func (this *Filter) SetVectorFunc() {
	this.fltrFlags |= FLTR_IS_VECTOR_FUNC
}

func (this *Filter) IsVectorFunc() bool {
	return (this.fltrFlags & FLTR_IS_VECTOR_FUNC) != 0
}

func (this *Filter) HasVolatileExpr() bool {
	return (this.fltrFlags & FLTR_HAS_VOLATILE) != 0
}

func (this *Filter) HasNonNowVolatileExpr() bool {
	return (this.fltrFlags & FLTR_HAS_NON_NOW_VOLATILE) != 0
}

func (this *Filter) SetUdf() {
	this.fltrFlags |= FLTR_HAS_UDF
}

func (this *Filter) HasUdf() bool {
	return (this.fltrFlags & FLTR_HAS_UDF) != 0
}

func (this *Filter) FltrExpr() expression.Expression {
	return this.fltrExpr
}

func (this *Filter) OrigExpr() expression.Expression {
	return this.origExpr
}

func (this *Filter) Keyspaces() map[string]string {
	return this.keyspaces
}

func (this *Filter) OrigKeyspaces() map[string]string {
	return this.origKeyspaces
}

func (this *Filter) OptBits() int32 {
	return this.optBits
}

func (this *Filter) SetOptBits(optBits int32) {
	this.optBits = optBits
}

func (this *Filter) Selec() float64 {
	return this.selec
}

func (this *Filter) SetSelec(selec float64) {
	this.selec = selec
	// a new selectivity replaces any earlier range pair adjustment
	this.fltrFlags &^= FLTR_HAS_ADJ_RANGE_SELEC
}

// set the selectivity resulting from a range pair adjustment, saving the
// unadjusted selectivity such that the adjustment can be undone (MB-76479)
func (this *Filter) SetRangeAdjSelec(selec float64) {
	if (this.fltrFlags & FLTR_HAS_ADJ_RANGE_SELEC) == 0 {
		this.baseSelec = this.selec
		this.fltrFlags |= FLTR_HAS_ADJ_RANGE_SELEC
	}
	this.selec = selec
}

// undo any range pair adjustment, restoring the selectivity of the filter by itself
func (this *Filter) ResetRangeAdjSelec() {
	if (this.fltrFlags & FLTR_HAS_ADJ_RANGE_SELEC) != 0 {
		this.selec = this.baseSelec
		this.fltrFlags &^= FLTR_HAS_ADJ_RANGE_SELEC
	}
}

func (this *Filter) ArraySelec() float64 {
	return this.arrSelec
}

func (this *Filter) SetArraySelec(arrSelec float64) {
	this.arrSelec = arrSelec
}

func (this *Filter) AdjSelec() float64 {
	return this.adjSelec
}

func (this *Filter) SetAdjSelec(adjSelec float64) {
	this.adjSelec = adjSelec
}

/*
Whether this ON-clause filter is part of the ON-clause given. SubsetOf() tells for most
filters, but not for one that is never TRUE: e.g. r.x != NULL is NULL, and SubsetOf() takes
only a constant to imply it. Nor does DNF of the whole ON-clause for a term derived from
r.x BETWEEN NULL AND 0, as DNF folds that ON-clause to FALSE. Such a filter would be taken
for one from the ON-clause of a later join, and applied after an outer join, where it drops
every outer document without a match (MB-76112). So look at each term of the ON-clause too.
*/
func (this *Filter) inOnclause(onclause expression.Expression) (bool, error) {
	if SubsetOf(onclause, this.fltrExpr) ||
		(this.origExpr != nil && SubsetOf(onclause, this.origExpr)) {
		return true, nil
	}

	terms := onclauseTerms(onclause, nil)
	for _, term := range terms {
		if sameTerm(term, this.fltrExpr) ||
			(this.origExpr != nil && sameTerm(term, this.origExpr)) ||
			(this.onclauseTerm != nil && sameTerm(term, this.onclauseTerm)) {
			return true, nil
		}
	}

	if this.origExpr != nil || !IsDerivedExpr(this.fltrExpr) {
		return false, nil
	}

	dnfExpr, err := dnfOnclause(onclause)
	if err != nil {
		return false, err
	}
	if SubsetOf(dnfExpr, this.fltrExpr) {
		return true, nil
	}

	// DNF folds the whole ON-clause to a constant if a term is never TRUE: then look in
	// the DNF of each term
	if dnfExpr.Value() == nil || len(terms) < 2 {
		return false, nil
	}
	for _, term := range terms {
		dnfTerm, err := dnfOnclause(term)
		if err != nil {
			return false, err
		}
		if SubsetOf(dnfTerm, this.fltrExpr) {
			return true, nil
		}
	}

	return false, nil
}

// FlattenAndNoDedup() doesn't look into an AND that is never TRUE, e.g. (r.x = 1 AND FALSE)
func onclauseTerms(expr expression.Expression, terms expression.Expressions) expression.Expressions {
	and, ok := expr.(*expression.And)
	if !ok {
		return append(terms, expr)
	}
	for _, op := range and.Operands() {
		terms = onclauseTerms(op, terms)
	}
	return terms
}

func dnfOnclause(expr expression.Expression) (expression.Expression, error) {
	dnfExpr := expr.Copy()
	dnf := NewDNF(dnfExpr, true, false)
	return dnf.Map(dnfExpr)
}

/*
Whether a term of an ON-clause is the given expression. EquivalentTo() takes any two
expressions with the same constant value to be equivalent, e.g. r.x != NULL and
p.y = NULL as both are NULL: compare such expressions as written instead.
*/
func sameTerm(term, expr expression.Expression) bool {
	// EquivalentTo() is always false with a volatile function
	if term.Value() != nil || expr.Value() != nil || term.HasVolatileExpr() {
		return term.String() == expr.String()
	}
	// and with a subquery
	return term.EquivalentTo(expr) || term.String() == expr.String()
}

func (this *Filter) IsPostjoinFilter(onclause expression.Expression, outer bool) bool {
	if onclause == nil {
		return true
	}
	if this.IsOnclause() {
		notPushable := this.NotPushable()
		// part of current ON-clause?
		in, err := this.inOnclause(onclause)
		if err != nil {
			return false
		} else if in {
			return notPushable
		}

		// Special handling of volatile function expression, which returns false for
		// EquivalentTo() (which is called by SubsetOf()) even for the same expr
		// (see FunctionBase.EquivalentTo()).
		// For such expression do not assume it is postjoin.
		if this.fltrExpr.HasVolatileExpr() {
			return false
		}

		// if it's not part of the current ON-clause, it must be specified
		// in an ON-clause for a later inner join (pushed), in which case
		// treat it as postjoin
		return true
	} else if this.IsJoin() {
		// join filter specified in the WHERE clause
		return true
	} else if outer {
		// selection filter on subservient side of an outer join is evaluated postjoin
		// if it is not part of the ON-clause
		return true
	}

	return false
}

// check whether the join filter is a single join filter involving any of the keyspaces provided
func (this *Filter) SingleJoinFilter(unnestKeyspaces map[string]bool) bool {
	for ks, _ := range this.keyspaces {
		if _, ok := unnestKeyspaces[ks]; !ok {
			return false
		}
	}

	return true
}

// get equivalent class filter info
func (this *Filter) EqLeft() EqElem {
	return this.eqLeft
}

func (this *Filter) EqRight() EqElem {
	return this.eqRight
}

func (this *Filter) EqfId() int32 {
	return this.eqfId
}

// setup equivalent class filter info
func (this *Filter) SetEqElems(left, right EqElem) {
	this.eqLeft = left
	this.eqRight = right
}

func (this *Filter) SetEqfId(eqfId int32) {
	this.eqfId = eqfId
}

// is this filter an equi-join filter involving the two EqElems passed in?
func (this *Filter) EquivalentEqJoin(left, right EqElem) bool {
	return this.eqLeft != nil && this.eqRight != nil &&
		((this.eqLeft == left && this.eqRight == right) ||
			(this.eqLeft == right && this.eqRight == left))
}

// Once a keyspace has been visited, join filters referring to this keyspace can remove
// this keyspace reference since it's now "available", and if there are no other
// keyspace references the join filter can be moved to filters
func MoveJoinFilters(keyspace string, baseKeyspace *BaseKeyspace) error {
	compact := false
	for i, jfl := range baseKeyspace.joinfilters {
		delete(jfl.keyspaces, keyspace)
		if len(jfl.keyspaces) == 1 {
			for ksName, _ := range jfl.keyspaces {
				if baseKeyspace.name != ksName {
					return errors.NewPlanInternalError(fmt.Sprintf("moveJoinFilters: keyspace mismatch: %s vs %s",
						baseKeyspace.name, ksName))
				}
				break
			}

			// move to filters
			baseKeyspace.filters = append(baseKeyspace.filters, jfl)
			baseKeyspace.joinfilters[i] = nil
			compact = true
		}
	}

	if compact == true {
		curlen := len(baseKeyspace.joinfilters)
		curlen = trimJoinFilters(baseKeyspace.joinfilters, curlen)
		newlen := curlen
		for i := 0; i < curlen; i++ {
			if i >= newlen {
				break
			}
			if baseKeyspace.joinfilters[i] == nil {
				if i < newlen-1 {
					baseKeyspace.joinfilters[i] = baseKeyspace.joinfilters[newlen-1]
				}
				baseKeyspace.joinfilters[newlen-1] = nil
				newlen = trimJoinFilters(baseKeyspace.joinfilters, newlen-1)
			}
		}
		baseKeyspace.joinfilters = baseKeyspace.joinfilters[:newlen]
	}

	return nil
}

// trim nil entries at the end of joinfilters slice
func trimJoinFilters(joinfilters Filters, curlen int) (newlen int) {
	newlen = curlen
	if newlen == 0 {
		return
	}

	for {
		if joinfilters[newlen-1] == nil {
			newlen--
			if newlen == 0 {
				return
			}
		} else {
			return
		}
	}
}

func (this Filters) Copy() Filters {
	filters := make(Filters, 0, len(this))
	for _, fl := range this {
		filters = append(filters, fl.Copy())
	}
	return filters
}

func (this Filters) ClearIndexFlag() {
	for _, fltr := range this {
		fltr.fltrFlags &^= FLTR_IN_INDEX_SPAN
	}
}

func (this Filters) ClearHashFlag() {
	for _, fltr := range this {
		fltr.fltrFlags &^= FLTR_IN_HASH_JOIN
	}
}

func (this Filters) ClearPlanFlags() {
	for _, fltr := range this {
		fltr.fltrFlags &^= TEMP_PLAN_FLAGS
	}
}

func (this Filters) SaveIndexFlag() {
	for _, fltr := range this {
		if (fltr.fltrFlags & FLTR_IN_INDEX_SPAN) != 0 {
			fltr.fltrFlags |= FLTR_SAV_INDEX_SPAN
		} else {
			fltr.fltrFlags &^= FLTR_SAV_INDEX_SPAN
		}
	}
}

func (this Filters) RestoreIndexFlag() {
	for _, fltr := range this {
		if (fltr.fltrFlags & FLTR_SAV_INDEX_SPAN) != 0 {
			fltr.fltrFlags |= FLTR_IN_INDEX_SPAN
			fltr.fltrFlags &^= FLTR_SAV_INDEX_SPAN
		} else {
			fltr.fltrFlags &^= FLTR_IN_INDEX_SPAN
		}
	}
}
