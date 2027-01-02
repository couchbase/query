//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"fmt"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/plan"
	base "github.com/couchbase/query/plannerbase"
	"github.com/couchbase/query/util"
)

type dynamicKey struct {
	variable *expression.Identifier
	pairs    *expression.Pairs
}

func (this *builder) buildDynamicScan(node *algebra.KeyspaceTerm,
	id, pred expression.Expression, arrays map[datastore.Index]*indexEntry,
	primaryKey expression.Expressions, formalizer *expression.Formalizer) (
	op plan.SecondaryScan, sargLength int, err error) {

	// Prevent infinite recursion
	if this.skipDynamic {
		return nil, 0, nil
	}

	skipDynamic := this.skipDynamic
	defer func() { this.skipDynamic = skipDynamic }()
	this.skipDynamic = true

	var index datastore.Index
	var dk *dynamicKey
	var otherKeys expression.Expressions
	alias := expression.NewIdentifier(node.Alias())
	alias.SetKeyspaceAlias(true)

	subset, err := this.context.ReplaceParameters(pred, false)
	if err != nil {
		return nil, 0, err
	}

outer:
	for i, e := range arrays {
		if e.cond != nil && !base.SubsetOf(subset, e.cond) {
			continue
		}

		for j, k := range e.keys {
			if dk = toDynamicKey(alias, pred, k); dk != nil {
				index = i
				otherKeys = append(append(otherKeys, e.keys[:j]...), e.keys[j+1:]...)
				break outer
			}
		}
	}

	if index == nil {
		return nil, 0, nil
	}

	newPred, err := DynamicFor(pred, this.dynamicAliases(node.Alias(), dk.pairs), dk.variable, dk.pairs, otherKeys)
	if err != nil || newPred.EquivalentTo(pred) {
		return nil, 0, err
	}

	baseKeyspaces := base.CopyBaseKeyspaces(this.baseKeyspaces)
	_, err = this.processPredicateBase(newPred, baseKeyspaces, false)
	if err != nil {
		return nil, 0, err
	}
	baseKeyspace, ok := baseKeyspaces[node.Alias()]
	if !ok {
		return nil, 0, errors.NewPlanInternalError(fmt.Sprintf("buildDynamicScan: missing baseKeyspace %s", node.Alias()))
	}
	err = CombineFilters(baseKeyspace, true)
	if err != nil {
		return nil, 0, err
	}
	return this.buildTermScan(node, baseKeyspace, id, []datastore.Index{index}, primaryKey, formalizer)
}

// The aliases whose fields are in the index. PAIRS(self), or PAIRS({items}), also has the fields of nested
// objects, thus those of an UNNEST over a path of the keyspace, or of items.
func (this *builder) dynamicAliases(keyspace string, pairs *expression.Pairs) map[string]bool {
	aliases := map[string]bool{keyspace: true}
	alias := expression.NewIdentifier(keyspace)
	alias.SetKeyspaceAlias(true)
	if this.from != nil {
		self := pairs.Operand().EquivalentTo(alias)
		named := aliasNamed(pairs.Operand())
		unnests := collectInnerUnnests(this.from, _UNNEST_POOL.Get())
		defer _UNNEST_POOL.Put(unnests)
		for _, unnest := range unnests {
			from, _, err := expression.PathString(unnest.Expression())
			if err == nil && aliases[from] && (self || from != keyspace ||
				expression.IsCovered(unnest.Expression(), keyspace, named, false)) {
				aliases[unnest.Alias()] = true
			}
		}
	}
	return aliases
}

func toDynamicKey(alias *expression.Identifier, pred, key expression.Expression) *dynamicKey {
	if all, ok := key.(*expression.All); ok {
		variable := _DEFAULT_PAIRS_VARIABLE
		pairs, ok := all.Array().(*expression.Pairs)

		if !ok {
			if array, ok := all.Array().(*expression.Array); ok && len(array.Bindings()) == 1 {
				binding := array.Bindings()[0]

				if variable, ok = array.ValueMapping().(*expression.Identifier); ok &&
					variable.Identifier() == binding.Variable() {

					pairs, _ = binding.Expression().(*expression.Pairs)
				}
			}
		}

		if pairs != nil {
			scope := pairs.Operand()
			if scope.EquivalentTo(alias) ||
				expression.IsCovered(pred, alias.Identifier(), aliasNamed(scope), false) {

				return &dynamicKey{
					variable: variable,
					pairs:    pairs,
				}
			}
		}
	}

	return nil
}

func aliasNamed(expr expression.Expression) expression.Expressions {
	oc, ok := expr.(*expression.ObjectConstruct)
	if !ok {
		return _EMPTY_EXPRESSIONS
	}

	mapping := oc.Mapping()
	if len(mapping) == 0 {
		return _EMPTY_EXPRESSIONS
	}

	names := _NAMES_POOL.Get()
	defer _NAMES_POOL.Put(names)

	// Skip duplicate names
	for name, _ := range mapping {
		names[name.String()]++
	}

	rv := make(expression.Expressions, 0, len(mapping))
	for name, val := range mapping {
		str := name.String()
		if names[str] == 1 && str == expression.NewConstant(val.Alias()).String() {
			rv = append(rv, val)
		}
	}

	return rv
}

var _EMPTY_EXPRESSIONS = expression.Expressions{}
var _NAMES_POOL = util.NewMapPool[string, int](64)
var _DEFAULT_PAIRS_VARIABLE = expression.NewIdentifier("p")
