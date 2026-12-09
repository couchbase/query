//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package main

import (
	"fmt"

	"github.com/couchbase/query/logging"
)

// true from an attempt to enable plan stability until disablePlanStability() succeeds
var planStabilityCleanupPending bool

// Determines, from the "planStability" configuration element, whether this iteration should run its test statements
// with plan stability enabled in ad hoc mode.
//
// "planStability": { "every": N } means every Nth iteration is run with plan stability enabled.  It is off when the
// element (or its "every" field) is absent, or "every" is 0 or less.
func planStabilityThisIteration(config map[string]any, iter uint64) bool {
	ps, ok := config["planStability"].(map[string]any)
	if !ok {
		return false
	}
	every, ok := ps["every"].(float64)
	if !ok || every < 1 {
		return false
	}
	return iter%uint64(every) == 0
}

// Turns on plan stability in ad hoc mode so every ad hoc statement gets its own persisted plan.  Must only be called
// once all set-up (index creation, ADVISE, preparatory SQL etc.) is complete, just before the test statements are run.
func enablePlanStability() error {
	// set even if the UPDATE fails: it may still have taken effect (e.g. a timeout), so clean-up is still required
	planStabilityCleanupPending = true
	logging.Infof("Plan stability: enabling (ad_hoc mode).")
	if err := executeSQLWithoutResults(`UPDATE system:settings SET plan_stability.mode = "ad_hoc"`, nil, true); err != nil {
		err = fmt.Errorf("Failed to enable plan stability: %v", err)
		logging.Errorf("%v", err)
		return err
	}
	return nil
}

// Turns plan stability off and removes all entries from system:prepareds (including the persisted plans) so the next
// iteration starts clean.
func disablePlanStability() error {
	logging.Infof("Plan stability: disabling and clearing system:prepareds.")
	if err := executeSQLWithoutResults(`UPDATE system:settings SET plan_stability.mode = "off"`, nil, true); err != nil {
		err = fmt.Errorf("Failed to disable plan stability: %v", err)
		logging.Errorf("%v", err)
		return err
	}
	if err := executeSQLWithoutResults("DELETE FROM system:prepareds", nil, false); err != nil {
		err = fmt.Errorf("Failed to delete from system:prepareds after disabling plan stability: %v", err)
		logging.Errorf("%v", err)
		return err
	}
	planStabilityCleanupPending = false
	return nil
}
