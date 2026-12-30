//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"encoding/base64"
	"strings"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

///////////////////////////////////////////////////
//
// Base64Encode
//
///////////////////////////////////////////////////

/*
This represents the function BASE64_ENCODE(expr). It returns the
base64-encoding of expr.
*/
type Base64Encode struct {
	UnaryFunctionBase
}

func NewBase64Encode(operand Expression) Function {
	rv := &Base64Encode{}
	rv.Init("base64_encode", operand)

	rv.expr = rv
	return rv
}

/*
Visitor pattern.
*/
func (this *Base64Encode) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *Base64Encode) Type() value.Type { return value.STRING }

/*
NULL is encoded.
*/
func (this *Base64Encode) PropagatesNull() bool { return false }

func (this *Base64Encode) Evaluate(item value.Value, context Context) (value.Value, error) {
	arg, err := this.operands[0].Evaluate(item, context)
	if err != nil {
		return nil, err
	} else if arg.Type() == value.MISSING {
		return value.MISSING_VALUE, nil
	}
	arg.Actual()                  // force unwrapping of parsed values
	bytes, _ := arg.MarshalJSON() // Ignore errors from BINARY values
	str := base64.StdEncoding.EncodeToString(bytes)
	return value.NewValue(str), nil
}

/*
Factory method pattern.
*/
func (this *Base64Encode) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewBase64Encode(operands[0])
	}
}

///////////////////////////////////////////////////
//
// Base64Decode
//
///////////////////////////////////////////////////

/*
This represents the function BASE64_DECODE(expr). It returns the
base64-decoding of expr.
*/
type Base64Decode struct {
	UnaryFunctionBase
}

func NewBase64Decode(operand Expression) Function {
	rv := &Base64Decode{}
	rv.Init("base64_decode", operand)

	rv.expr = rv
	return rv
}

/*
Visitor pattern.
*/
func (this *Base64Decode) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *Base64Decode) Type() value.Type { return value.STRING }

func (this *Base64Decode) Evaluate(item value.Value, context Context) (value.Value, error) {
	arg, err := this.operands[0].Evaluate(item, context)
	if err != nil {
		return nil, err
	} else if arg.Type() == value.MISSING {
		return value.MISSING_VALUE, nil
	} else if arg.Type() != value.STRING {
		return value.NULL_VALUE, nil
	}

	str, err := base64.StdEncoding.DecodeString(arg.ToString())
	if err != nil {
		return value.NULL_VALUE, nil
	} else {
		return value.NewValue(str), nil
	}
}

/*
Factory method pattern.
*/
func (this *Base64Decode) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewBase64Decode(operands[0])
	}
}

///////////////////////////////////////////////////
//
// Meta
//
///////////////////////////////////////////////////

/*
This represents the Meta function META(expr).
*/
type Meta struct {
	FunctionBase
}

func NewMeta(operands ...Expression) Function {
	rv := &Meta{}
	rv.Init("meta", operands...)

	if len(operands) > 0 {
		if ident, ok := operands[0].(*Identifier); ok {
			ident.SetKeyspaceAlias(true)
		}
	}

	rv.expr = rv
	return rv
}

/*
Visitor pattern.
*/
func (this *Meta) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *Meta) Type() value.Type { return value.OBJECT }

func (this *Meta) Evaluate(item value.Value, context Context) (value.Value, error) {
	val := item

	if len(this.operands) > 0 {
		arg, err := this.operands[0].Evaluate(item, context)
		if err != nil {
			return nil, err
		}

		val = arg
	}

	if val == nil {
		return _NIL_VALUE, nil
	}

	if val.Type() == value.MISSING {
		return val, nil
	}

	switch val := val.(type) {
	case value.AnnotatedValue:
		return value.NewValue(val.GetMetaMap()), nil
	default:
		return value.NULL_VALUE, nil
	}
}

func (this *Meta) Indexable() bool {
	return true
}

func (this *Meta) CoveredBy(keyspace string, exprs Expressions, options CoveredOptions) Covered {
	if len(this.operands) > 0 {
		alias := NewIdentifier(keyspace)
		if !this.operands[0].DependsOn(alias) {

			// MB-22561: skip the rest of the expression if different keyspace
			return CoveredSkip
		}
	}

	for _, expr := range exprs {
		if this.EquivalentTo(expr) {
			return CoveredTrue
		}
	}

	return CoveredFalse
}

func (this *Meta) MinArgs() int { return 0 }

func (this *Meta) MaxArgs() int { return 1 }

/*
Factory method pattern.
*/
func (this *Meta) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewMeta(operands...)
	}
}

///////////////////////////////////////////////////
//
// Self
//
///////////////////////////////////////////////////

/*
This represents the Meta function SELF(). It makes the
result into a valid json value after removing the object
mapper.
*/
type Self struct {
	NullaryFunctionBase
}

var SELF = NewSelf()

func NewSelf() Function {
	rv := &Self{}
	rv.Init("self")
	rv.expr = rv
	return rv
}

/*
Visitor pattern.
*/
func (this *Self) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitSelf(this)
}

/*
It returns a JSON value.
*/
func (this *Self) Type() value.Type { return value.JSON }

/*
Returns the input item.
*/
func (this *Self) Evaluate(item value.Value, context Context) (value.Value, error) {
	if item == nil {
		item = value.NewAnnotatedValue(value.EMPTY_OBJECT_VALUE)
	}
	item.Track()
	return item, nil
}

func (this *Self) Indexable() bool {
	return true
}

func (this *Self) CoveredBy(keyspace string, exprs Expressions, options CoveredOptions) Covered {
	// MB-58246: if in the covering check of a subquery return CoveredSkip
	// Because otherwise, if * is in the subquery
	// outer queries can be mistakenly marked as non-covered
	// Even when there is a covering index
	if options.InSubqueryTraversal() {
		return CoveredSkip
	}

	return CoveredFalse
}

func (this *Self) SurvivesGrouping(groupKeys Expressions, allowed *value.ScopeValue) (
	bool, Expression) {
	for _, key := range groupKeys {
		if this.EquivalentTo(key) {
			return true, nil
		}
	}

	return false, nil
}

/*
Factory method pattern.
*/
func (this *Self) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function { return SELF }
}

///////////////////////////////////////////////////
//
// Uuid
//
///////////////////////////////////////////////////

/*
This represents the Meta function UUID(). It returns
a version 4 Universally Unique Identifier.
*/
type Uuid struct {
	NullaryFunctionBase
}

func NewUuid() Function {
	rv := &Uuid{}
	rv.Init("uuid")
	rv.setVolatile()
	rv.expr = rv
	return rv
}

/*
Visitor pattern.
*/
func (this *Uuid) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *Uuid) Type() value.Type { return value.STRING }

/*
Generate a Version 4 UUID as specified in RFC 4122, wrap it in a value
and return it. The UUID() function may return an error, if so return
a nil value UUID with the error.
*/
func (this *Uuid) Evaluate(item value.Value, context Context) (value.Value, error) {
	u, err := util.UUIDV4()
	if err != nil {
		return nil, err
	}
	return value.NewValue(u), nil
}

/*
Factory method pattern.
*/
func (this *Uuid) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewUuid()
	}
}

///////////////////////////////////////////////////
//
// Version
//
///////////////////////////////////////////////////

/*
This represents the Meta function VERSION(). It returns
the current version of N1QL.
*/
type Version struct {
	NullaryFunctionBase
}

func NewVersion() Function {
	rv := &Version{}
	rv.Init("version")
	rv.expr = rv
	return rv
}

/*
Visitor pattern.
*/
func (this *Version) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *Version) Type() value.Type { return value.STRING }

/*
Return the current server version, wrapped in a value.
*/
func (this *Version) Evaluate(item value.Value, context Context) (value.Value, error) {
	return _VERSION_VALUE, nil
}

var _VERSION_VALUE = value.NewValue(util.VERSION)

func (this *Version) Value() value.Value {
	return _VERSION_VALUE
}

func (this *Version) Indexable() bool {
	return false
}

/*
Factory method pattern.
*/
func (this *Version) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewVersion()
	}
}

///////////////////////////////////////////////////
//
// MinVersion
//
///////////////////////////////////////////////////

/*
This represents the function MIN_VERSION(). It returns
the current minimum supported version of N1QL.
*/
type MinVersion struct {
	NullaryFunctionBase
}

func NewMinVersion() Function {
	rv := &MinVersion{}
	rv.Init("min_version")
	rv.expr = rv
	return rv
}

/*
Visitor pattern.
*/
func (this *MinVersion) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *MinVersion) Type() value.Type { return value.STRING }

/*
Return the current minimum version, wrapped in a value.
*/
func (this *MinVersion) Evaluate(item value.Value, context Context) (value.Value, error) {
	return _MIN_VERSION_VALUE, nil
}

var _MIN_VERSION_VALUE = value.NewValue(util.MIN_VERSION)

func (this *MinVersion) Value() value.Value {
	return _MIN_VERSION_VALUE
}

func (this *MinVersion) Indexable() bool {
	return false
}

/*
Factory method pattern.
*/
func (this *MinVersion) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewMinVersion()
	}
}

///////////////////////////////////////////////////
//
// CurrentUser
//
///////////////////////////////////////////////////

type CurrentUser struct {
	NullaryFunctionBase
	operator bool
}

func NewCurrentUser() Function {
	rv := &CurrentUser{}
	rv.Init("current_user")
	rv.operator = false
	rv.expr = rv
	return rv
}

func (this *CurrentUser) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *CurrentUser) Type() value.Type { return value.ARRAY }

func (this *CurrentUser) Evaluate(item value.Value, context Context) (value.Value, error) {
	if context == nil {
		return nil, errors.NewNilEvaluateParamError("context")
	}
	authUsers := context.Credentials().AuthenticatedUsers
	for _, user := range authUsers {
		parts := strings.Split(user, ":")
		return value.NewValue(parts[len(parts)-1]), nil
	}
	return value.NULL_VALUE, nil
}

func (this *CurrentUser) Static() Expression {
	return this
}

func (this *CurrentUser) StaticNoVariable() Expression {
	return this
}

func (this *CurrentUser) SetOperator() {
	this.operator = true
}

func (this *CurrentUser) Operator() string {
	if this.operator {
		return "current user"
	}
	return ""
}

/*
Factory method pattern.
*/
func (this *CurrentUser) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function { return NewCurrentUser() }
}

///////////////////////////////////////////////////
//
// CurrentUsers
//
///////////////////////////////////////////////////

/*
This represents the array function CURRENT_USERS(). It
returns the authenticated users of the query as an array
of strings.
*/
type CurrentUsers struct {
	NullaryFunctionBase
}

func NewCurrentUsers() Function {
	rv := &CurrentUsers{}
	rv.Init("current_users")
	rv.expr = rv
	return rv
}

/*
Visitor pattern.
*/
func (this *CurrentUsers) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *CurrentUsers) Type() value.Type { return value.ARRAY }

func (this *CurrentUsers) Evaluate(item value.Value, context Context) (value.Value, error) {
	if context == nil {
		return nil, errors.NewNilEvaluateParamError("context")
	}
	authUsers := context.Credentials().AuthenticatedUsers
	arr := make([]interface{}, len(authUsers))
	for i, user := range authUsers {
		arr[i] = user
	}
	arrVal := value.NewValue(arr)
	return arrVal, nil
}

func (this *CurrentUsers) Static() Expression {
	return this
}

func (this *CurrentUsers) StaticNoVariable() Expression {
	return this
}

/*
Factory method pattern.
*/
func (this *CurrentUsers) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function { return NewCurrentUsers() }
}

///////////////////////////////////////////////////
//
// DsVersion
//
///////////////////////////////////////////////////

/*
This represents the Meta function DS_VERSION(). It returns
the current version of the server, a string like "4.7.0-1544-enterprise".
*/
type DsVersion struct {
	NullaryFunctionBase
}

func NewDsVersion() Function {
	rv := &DsVersion{}
	rv.Init("ds_version")
	rv.expr = rv
	return rv
}

/*
Visitor pattern.
*/
func (this *DsVersion) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *DsVersion) Type() value.Type { return value.STRING }

/*
Return the current server version, wrapped in a value.
*/
func (this *DsVersion) Evaluate(item value.Value, context Context) (value.Value, error) {
	if context == nil {
		return nil, errors.NewNilEvaluateParamError("context")
	}
	version := context.DatastoreVersion()
	return value.NewValue(version), nil
}

func (this *DsVersion) Indexable() bool {
	return false
}

/*
Factory method pattern.
*/
func (this *DsVersion) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewDsVersion()
	}
}
