//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression_test

import (
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/value"
)

// one per execution, as opposed to the expression, which is shared
type execContext struct {
	expression.Context
	namedArgs map[string]value.Value
	vectors   sync.Map
}

func newExecContext(args map[string]interface{}) *execContext {
	rv := &execContext{Context: expression.NewIndexContext(), namedArgs: make(map[string]value.Value, len(args))}
	for n, v := range args {
		rv.namedArgs[n] = value.NewValue(v)
	}
	return rv
}

func (this *execContext) GetQueryVector(expr expression.Expression) *expression.QueryVector {
	if v, ok := this.vectors.Load(expr); ok {
		return v.(*expression.QueryVector)
	}
	return nil
}

func (this *execContext) CacheQueryVector(expr expression.Expression, queryVec *expression.QueryVector) {
	this.vectors.Store(expr, queryVec)
}

// counts the query vectors built, not for use by multiple goroutines
type countingContext struct {
	*execContext
	builds int
}

func (this *countingContext) CacheQueryVector(expr expression.Expression, queryVec *expression.QueryVector) {
	this.builds++
	this.execContext.CacheQueryVector(expr, queryVec)
}

func array(vals ...interface{}) []interface{} { return vals }

func doc(fields map[string]interface{}) value.Value { return value.NewValue(fields) }

func field(name string) expression.Expression { return expression.NewIdentifier(name) }

// stands for algebra.NamedParameter, which would bring the datastores into this test
type namedParam struct {
	*expression.Identifier
	name string
}

func param(name string) expression.Expression {
	return &namedParam{expression.NewIdentifier("$" + name), name}
}

func (this *namedParam) Copy() expression.Expression             { return param(this.name) }
func (this *namedParam) Static() expression.Expression           { return this }
func (this *namedParam) StaticNoVariable() expression.Expression { return this }

func (this *namedParam) Evaluate(item value.Value, context expression.Context) (value.Value, error) {
	switch context := context.(type) {
	case *execContext:
		return context.namedArgs[this.name], nil
	case *countingContext:
		return context.namedArgs[this.name], nil
	}
	return nil, fmt.Errorf("no value for named parameter $%s", this.name)
}

func checkEval(t *testing.T, what string, expr expression.Expression, item value.Value, context expression.Context,
	expected interface{}) {

	t.Helper()
	rv, err := expr.Evaluate(item, context)
	if err != nil {
		t.Errorf("%s: %v", what, err)
	} else if exp := value.NewValue(expected); !exp.EquivalentTo(rv) {
		t.Errorf("%s: expected %v, got %v", what, exp, rv)
	}
}

func checkInvalidQueryVector(t *testing.T, what string, expr expression.Expression, item value.Value,
	context expression.Context) {

	t.Helper()
	rv, err := expr.Evaluate(item, context)
	if e, ok := err.(errors.Error); !ok || e.Code() != errors.E_INVALID_QUERY_VECTOR {
		t.Errorf("%s: expected error %v, got value %v error %v", what, errors.E_INVALID_QUERY_VECTOR, rv, err)
	}
}

// MB-76526 an invalid query vector is reported by any execution, whatever the documents before
func TestVectorDistanceInvalidQueryVector(t *testing.T) {
	operands := expression.Expressions{field("v"), param("q"), expression.NewConstant("l2_squared")}
	good := doc(map[string]interface{}{"v": array(1.0, 2.0)})
	noVector := doc(map[string]interface{}{"v": nil})
	badVector := doc(map[string]interface{}{"v": array(1.0, "x")})

	for _, expr := range []expression.Expression{
		expression.NewVectorDistance(operands),
		expression.NewApproxVectorDistance(operands.Copy()),
	} {
		context := newExecContext(map[string]interface{}{"q": array(1.0, 4.0)})
		checkEval(t, "valid", expr, good, context, 4)
		checkEval(t, "document without vector", expr, noVector, context, nil)
		checkEval(t, "document with invalid vector", expr, badVector, context, nil)
		checkEval(t, "different dimension", expr, doc(map[string]interface{}{"v": array(1.0)}), context, nil)

		for _, q := range []interface{}{"x", nil, array(1.0, "x"), array(1e300, 1.0)} {
			context = newExecContext(map[string]interface{}{"q": q})
			checkEval(t, "document without vector", expr, noVector, context, nil)
			checkInvalidQueryVector(t, "invalid query vector", expr, good, context)
			checkInvalidQueryVector(t, "invalid query vector again", expr, good, context)
		}
	}
}

// MB-76526 each execution uses its own dimension
func TestIsVectorExecutions(t *testing.T) {
	expr := expression.NewIsVector(expression.Expressions{field("v"), param("dim"), expression.NewConstant("float32")})
	item := doc(map[string]interface{}{"v": array(1.0, 2.0)})
	two := newExecContext(map[string]interface{}{"dim": 2})
	three := newExecContext(map[string]interface{}{"dim": 3})
	for i := 0; i < 2; i++ {
		checkEval(t, "dimension 2", expr, item, two, true)
		checkEval(t, "dimension 3", expr, item, three, false)
	}
}

// MB-76526 the dense query vector is built once per execution, and again only when it changes
func TestVectorDistanceExecutions(t *testing.T) {
	item := doc(map[string]interface{}{"v": array(3.0, 4.0)})
	for _, m := range []struct {
		metric string
		first  interface{} // distance to [3, 4]
		second interface{} // distance to [0, 2]
	}{{"l2", 0, math.Sqrt(13)}, {"l2_squared", 0, 13}, {"dot", -25, -8}, {"cosine", 0, 1 - math.Sqrt(64)/10}} {
		operands := expression.Expressions{field("v"), param("q"), expression.NewConstant(m.metric)}
		for _, expr := range []expression.Expression{
			expression.NewVectorDistance(operands),
			expression.NewApproxVectorDistance(operands.Copy()),
		} {
			first := &countingContext{execContext: newExecContext(map[string]interface{}{"q": array(3.0, 4.0)})}
			second := &countingContext{execContext: newExecContext(map[string]interface{}{"q": array(0.0, 2.0)})}
			for i := 0; i < 3; i++ {
				checkEval(t, m.metric+" first execution", expr, item, first, m.first)
				checkEval(t, m.metric+" second execution", expr, item, second, m.second)
			}
			if first.builds != 1 || second.builds != 1 {
				t.Errorf("%s: expected one build per execution, got %d and %d", m.metric, first.builds, second.builds)
			}
		}
	}

	// not a constant or a parameter, e.g. a WITH alias in a correlated subquery
	expr := expression.NewVectorDistance(expression.Expressions{field("v"), field("q"), expression.NewConstant("dot")})
	context := &countingContext{execContext: newExecContext(nil)}
	for i, e := range []struct {
		q        []interface{}
		expected interface{}
		builds   int
	}{{array(1, 1), -7, 1}, {array(1, 1), -7, 1}, {array(1, 2), -11, 2}, {array(1), nil, 3}, {array(1, 1), -7, 4},
		{array(1, 1, 1), nil, 5}} {
		checkEval(t, "varying", expr, doc(map[string]interface{}{"v": array(3.0, 4.0), "q": e.q}), context, e.expected)
		if context.builds != e.builds {
			t.Errorf("document %d: expected %d builds, got %d", i, e.builds, context.builds)
		}
	}
}

// MB-76526 executions of the same prepared statement at the same time; run with -race
func TestVectorDistanceConcurrent(t *testing.T) {
	const _DIMS = 200
	zeros := make([]interface{}, _DIMS)
	ones := make([]interface{}, _DIMS)
	twos := make([]interface{}, _DIMS)
	for i := range zeros {
		zeros[i], ones[i], twos[i] = 0.0, 1.0, 2.0
	}
	operands := expression.Expressions{field("v"), param("q"), expression.NewConstant("l2_squared")}
	for round := 0; round < 20; round++ {
		for _, expr := range []expression.Expression{
			expression.NewVectorDistance(operands.Copy()),
			expression.NewApproxVectorDistance(operands.Copy()),
		} {
			contexts := []*execContext{
				newExecContext(map[string]interface{}{"q": ones}),
				newExecContext(map[string]interface{}{"q": twos}),
			}
			expected := []int{_DIMS, 4 * _DIMS}
			start := make(chan struct{})
			var wg sync.WaitGroup
			for g := 0; g < 8; g++ {
				wg.Add(1)
				go func(n int) {
					defer wg.Done()
					item := doc(map[string]interface{}{"v": zeros})
					<-start
					for i := 0; i < 5; i++ {
						checkEval(t, "concurrent", expr, item, contexts[n], expected[n])
					}
				}(g % 2)
			}
			close(start)
			wg.Wait()
		}
	}
}

func BenchmarkVectorDistance(b *testing.B) {
	const _DIMS = 1024
	v := make([]interface{}, _DIMS)
	for i := range v {
		v[i] = float64(i) / _DIMS
	}
	item := doc(map[string]interface{}{"v": v, "q": v})
	context := newExecContext(map[string]interface{}{"q": v})
	for _, metric := range []string{"l2_squared", "cosine"} {
		for name, q := range map[string]expression.Expression{"param": param("q"), "variable": field("q")} {
			expr := expression.NewVectorDistance(expression.Expressions{field("v"), q, expression.NewConstant(metric)})
			b.Run(metric+"/"+name, func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					if _, err := expr.Evaluate(item, context); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
