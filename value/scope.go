//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package value

import (
	"encoding/binary"
	"io"
	"maps"
	"unsafe"

	atomic "github.com/couchbase/go-couchbase/platform"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/util"
)

const _DEFAULT_OBJECT_SIZE = 2

/*
ScopeValue provides alias scoping for subqueries, ranging, LETs,
projections, etc. It is a type struct that inherits Value and
has a parent Value.
*/
type ScopeValue struct {
	Value
	parent Value
	refCnt int32
	nested bool

	// set (atomically) by Copy() of a nested scope: the copy shares the elements,
	// so recycle() must not recycle them
	contentShared int32
}

var scopePool util.LocklessPool
var nestedPool util.LocklessPool

func init() {
	util.NewLocklessPool(&scopePool, func() unsafe.Pointer {
		return unsafe.Pointer(&ScopeValue{})
	})
	util.NewLocklessPool(&nestedPool, func() unsafe.Pointer {
		return unsafe.Pointer(&ScopeValue{Value: objectValue(make(map[string]any, _DEFAULT_OBJECT_SIZE))})
	})
}

func newScopeValue(nested bool) *ScopeValue {
	var rv *ScopeValue

	if nested {
		rv = (*ScopeValue)(nestedPool.Get())
		// keep the pooled fields map, already cleared in recycle()
		*rv = ScopeValue{Value: rv.Value, refCnt: 1, nested: true}
	} else {
		rv = (*ScopeValue)(scopePool.Get())
		*rv = ScopeValue{refCnt: 1}
	}
	return rv
}

func NewScopeValue(val map[string]any, parent Value) *ScopeValue {
	rv := newScopeValue(false)
	rv.Value = objectValue(val)
	rv.parent = parent
	if parent != nil {
		parent.Track()
	}
	rv.nested = false
	return rv
}

// shorthand for a scope value that is going to contain nested annotated values
func NewNestedScopeValue(parent Value) *ScopeValue {
	rv := newScopeValue(true)
	rv.parent = parent
	if parent != nil {
		parent.Track()
	}
	rv.nested = true
	return rv
}

func (this *ScopeValue) MarshalJSON() ([]byte, error) {
	val := objectValue(this.Fields())
	return val.MarshalJSON()
}

func (this *ScopeValue) WriteXML(order []string, w io.Writer, prefix, indent string, fast bool) error {
	if this.parent == nil {
		return this.Value.WriteXML(order, w, prefix, indent, fast)
	}
	val := objectValue(this.Fields())
	return val.WriteXML(order, w, prefix, indent, false)
}

func (this *ScopeValue) WriteJSON(order []string, w io.Writer, prefix, indent string, fast bool) error {
	if this.parent == nil {
		return this.Value.WriteJSON(order, w, prefix, indent, fast)
	}
	val := objectValue(this.Fields())
	return val.WriteJSON(order, w, prefix, indent, false)
}

func (this *ScopeValue) WriteSpill(w io.Writer, buf []byte) error {
	free := false
	if buf == nil {
		buf = _SPILL_POOL.Get()
		free = true
	}
	buf = buf[:6]
	buf[0] = _SPILL_TYPE_VALUE_SCOPE
	if this.nested {
		buf[1] = 1
	} else {
		buf[1] = 0
	}
	binary.BigEndian.PutUint32(buf[2:], uint32(this.refCnt))
	_, err := w.Write(buf)
	if err == nil {
		err = writeSpillValue(w, this.Value, buf)
		if err == nil {
			err = writeSpillValue(w, this.parent, buf)
		}
	}
	if free {
		_SPILL_POOL.Put(buf)
	}
	return err
}

func (this *ScopeValue) ReadSpill(trackMem func(int64) error, r io.Reader, buf []byte) error {
	free := false
	if buf == nil {
		buf = _SPILL_POOL.Get()
		free = true
	}
	buf = buf[:5]
	_, err := r.Read(buf)
	if err == nil {
		this.nested = (buf[0] != 0)
		this.refCnt = int32(binary.BigEndian.Uint32(buf[1:]))
		var v any
		v, err = readSpillValue(trackMem, r, buf)
		if err == nil && v != nil {
			this.Value = v.(Value)
		} else {
			this.Value = nil
		}
		if err == nil {
			v, err = readSpillValue(trackMem, r, buf)
			if err == nil && v != nil {
				this.parent = v.(Value)
			} else {
				this.parent = nil
			}
		}
	}
	if free {
		_SPILL_POOL.Put(buf)
	}
	return err
}

/*
Return the wrapped value as it is, rather than through its own unwrap(),
which would box a scalar again.
*/
func (this *ScopeValue) unwrap() Value {
	return unwrapValue(this.Value)
}

func (this *ScopeValue) Copy() Value {
	rv := newScopeValue(false)
	if this.Value != nil {
		// the copy shares the elements: mark them as shared so that recycle() does not
		// recycle them. An atomic flag rather than replacing this.Value (with a
		// copiedObjectValue), so that concurrent Copy() of a shared scope (e.g. a parent)
		// does not race; only nested scopes recycle their elements. Load first, so that
		// a row copied repeatedly (UNNEST, joins) doesn't write the flag every time.
		if this.nested && atomic.LoadInt32(&this.contentShared) == 0 {
			atomic.StoreInt32(&this.contentShared, 1)
		}
		rv.Value = this.Value.Copy()
	}
	rv.parent = this.parent
	if p := this.parent; p != nil {
		p.Track()
	}

	rv.nested = false
	return rv
}

func (this *ScopeValue) CopyForUpdate() Value {
	rv := newScopeValue(this.nested)
	rv.Value = this.Value.CopyForUpdate()
	if p := this.parent; p != nil {
		// share the parent, as Copy() does: nothing writes through a scope's parent, and a
		// (shallow) copy of it would share its elements without holding references to them
		rv.parent = p
		p.Track()
	}
	rv.nested = this.nested
	if this.nested {
		fields := rv.Value.(objectValue)
		for _, v := range fields {
			switch v := v.(type) {
			case *ScopeValue:
				if v.RefCnt() == 1 {
					v.Track()
				}
			case *annotatedValue:
				if v.RefCnt() == 1 {
					v.Track()
				}
			}
		}
	}
	return rv
}

func (this *ScopeValue) SetField(field string, val any) error {
	err := this.Value.SetField(field, val)
	if err == nil {
		v, ok := val.(Value)
		if ok {
			v.Track()
		}
	}
	return err
}

/*
Implements scoping. Checks field of the value in the receiver
into result, and if valid returns the result.  If the parent
is not nil call Field on the parent and return that. Else a
missingField is returned. It searches itself and then the
parent for the input parameter field.
*/
func (this *ScopeValue) Field(field string) (Value, bool) {
	result, ok := this.Value.Field(field)
	if ok {
		return result, true
	}

	if p := this.parent; p != nil {
		return p.Field(field)
	}

	return missingField(field), false
}

func (this *ScopeValue) Fields() map[string]any {
	if parent := this.parent; parent == nil {
		return this.Value.Fields()
	} else {
		p := parent.Fields()
		v := this.Value.Fields()
		rv := make(map[string]any, len(p)+len(v))

		maps.Copy(rv, p)
		maps.Copy(rv, v)

		return rv
	}
}

func (this *ScopeValue) FieldNames(buffer []string) []string {
	return sortedNames(this.Fields(), buffer)
}

/*
Return the immediate scope.
*/
func (this *ScopeValue) GetValue() Value {
	return this.Value
}

/*
Return the parent scope.
*/
func (this *ScopeValue) Parent() Value {
	return this.parent
}

func (this *ScopeValue) ResetParent(newParent Value) Value {
	var p Value
	p, this.parent = this.parent, newParent
	if this.parent != nil {
		this.parent.Track()
	}
	if p != nil {
		p.Recycle()
	}
	return p
}

/*
Return the immediate map.
*/
func (this *ScopeValue) Map() map[string]any {
	return this.Value.(objectValue)
}

func (this *ScopeValue) Track() {
	atomic.AddInt32(&this.refCnt, 1)
}

func (this *ScopeValue) Recycle() {
	this.recycle(-1)
}

func (this *ScopeValue) recycle(lvl int32) {

	// do no recycle if other scope values are using this value
	refcnt := atomic.AddInt32(&this.refCnt, lvl)
	if refcnt > 0 {
		return
	}
	if refcnt < 0 {

		// TODO enable
		// panic("scope value already recycled")
		logging.Infof("scope value already recycled")
		return
	}
	if p := this.parent; p != nil {
		this.parent = nil
		p.Recycle()
	}
	if this.nested {
		// we must respect that the content type may be restricting recycling
		var fields objectValue
		switch v := this.Value.(type) {
		case copiedObjectValue:
			// no longer produced: Copy() returns a non-nested scope and marks its source
			// with contentShared. Kept because without it fields would stay nil, and the
			// scope would go back to the pool without its map.
			fields = v.objectValue
		case objectValue:
			fields = v
			// do this here to avoid calling recycle on values where it is a no-op
			if atomic.LoadInt32(&this.contentShared) == 0 {
				for _, v := range fields {
					switch v := v.(type) {
					case *ScopeValue:
						v.recycle(-2)
					case *annotatedValue:
						v.recycle(-2)
					}
				}
			}
		}

		// pool the map
		clear(fields)
		this.Value = fields
		nestedPool.Put(unsafe.Pointer(this))
	} else {
		this.Value.Recycle()
		this.Value = nil
		scopePool.Put(unsafe.Pointer(this))
	}
}

func (this *ScopeValue) RefCnt() int32 {
	return this.refCnt
}

func (this *ScopeValue) Size() uint64 {
	// parent values are a possibly unique case in that they can be large but are often shared a lot so counting more than once
	// really bloats the quota figures, so we don't count them at all
	return this.Value.Size()
}
