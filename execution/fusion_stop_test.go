//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"testing"
	"time"

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/value"
)

// like a subquery: runs until the operator is stopped
type untilStopped struct {
	expression.Expression
	started  chan bool
	deadline time.Time
}

func (this *untilStopped) Evaluate(item value.Value, context expression.Context) (value.Value, error) {
	ctx := context.(*opContext)
	this.deadline = ctx.GetReqDeadline()
	stopped := make(chan bool, 1)
	ctx.Park(func(stop bool) { stopped <- stop }, false)
	defer ctx.Resume(false)
	this.started <- true
	<-stopped
	return value.EMPTY_ARRAY_VALUE, nil
}

// arguments are evaluated under other contexts, stop of the operator must reach them
func TestReciprocalFusionStop(t *testing.T) {
	for _, action := range []opAction{_ACTION_STOP, _ACTION_PAUSE} {
		deadline := time.Now().Add(time.Minute)
		context := &Context{}
		context.SetReqDeadline(deadline)
		ctx := NewOpContext(context)
		started := make(chan bool, 2)
		arg1 := &untilStopped{Expression: expression.NewIdentifier("a"), started: started}
		arg2 := &untilStopped{Expression: expression.NewIdentifier("b"), started: started}
		expr := expression.NewReciprocalFusion(expression.NewConstant(map[string]interface{}{}), arg1, arg2)

		done := make(chan error, 1)
		go func() {
			_, err := expr.Evaluate(value.NewValue(map[string]interface{}{}), ctx)
			done <- err
		}()
		<-started
		<-started
		ctx.base.SendAction(action)
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("action %v: %v", action, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("action %v: arguments not stopped", action)
		}
		if !arg1.deadline.Equal(deadline) || !arg2.deadline.Equal(deadline) {
			t.Errorf("action %v: request deadline not set", action)
		}
		if ctx.base.externalStop != nil {
			t.Errorf("action %v: still parked", action)
		}
	}
}
