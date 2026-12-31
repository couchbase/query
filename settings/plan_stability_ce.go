//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.
//
//go:build !enterprise

package settings

import (
	"github.com/couchbase/query/errors"
)

func PlanStabilityAvailable() bool {
	return false
}

func validatePlanStabilitySetting(val interface{}) (map[string]interface{}, errors.Error) {
	return nil, errors.NewSettingsEnterpriseOnly("Plan Stability")
}

func updatePlanStabilitySetting(requestId string, val interface{}) errors.Error {
	return errors.NewSettingsEnterpriseOnly("Plan Stability")
}

func UpdatePersistPlanStabilitySetting(requestId string, val interface{}) errors.Error {
	return errors.NewSettingsEnterpriseOnly("Plan Stability")
}

func RestorePlanStabilitySetting(requestId string, val interface{}) (bool, errors.Error) {
	return false, errors.NewSettingsEnterpriseOnly("Plan Stability")
}

func remapPlanStabilitySetting(psSetting interface{}) (map[string]interface{}, errors.Error) {
	return nil, errors.NewSettingsEnterpriseOnly("Plan Stability")
}

func DeleteUdfPrepared(udfName string) errors.Error {
	return nil
}
