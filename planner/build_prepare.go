//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

func (this *builder) VisitPrepare(stmt *algebra.Prepare) (interface{}, error) {
	var prep *plan.Prepared
	var err error

	name := stmt.Name()
	force := stmt.Force()
	text := planCache.GetText(stmt.Text(), stmt.Offset())
	if name == "" {
		var err errors.Error

		name, err = planCache.GetName(text, this.namespace, this.context)
		if err != nil {
			return nil, err
		}
	} else if planCache.IsPredefinedPrepareName(name) {
		return nil, errors.NewPredefinedPreparedNameError(name)
	}

	persist := stmt.Save()
	if persist && util.IsSensitivePrepared(stmt.Type(), text) {
		// the secrets are not written to the bucket (see prepareds.persistPrepared())
		persist = false
		this.context.dsContext.Warning(errors.NewPreparedNotSavedWarning(name))
	}
	planStability := this.context.IsPlanStabilityEnabled()

	if !force {
		var gpErr errors.Error

		prep, gpErr = planCache.GetPlan(name, text, this.namespace, this.context)
		if gpErr != nil {
			return nil, gpErr
		}

		// PREPARE SAVE of a statement prepared (and cached) without SAVE: build and save a new plan, as for
		// FORCE (the cached plan was not built to be saved) (MB-75477)
		if prep != nil && persist && !prep.Persist() {
			prep = nil
		}

		if prep != nil {
			json_bytes, err := prep.MarshalJSON()
			if err != nil {
				return nil, err
			}
			val := value.NewValue(json_bytes)
			err = val.SetField("encoded_plan", value.NewValue(prep.EncodedPlan()))
			if err != nil {
				return nil, err
			}
			return plan.NewQueryPlan(plan.NewPrepare(val, prep, false)), nil
		}
	}

	dks := this.context.DeltaKeyspaces()
	this.context.SetDeltaKeyspaces(nil)
	cons := this.context.ScanConsistency()
	this.context.SetScanConsistency(datastore.UNBOUNDED)
	prep, err, _ = BuildPrepared(stmt.Statement(), this.datastore, this.systemstore, this.namespace,
		false, true, persist || planStability, this.context)
	this.context.SetScanConsistency(cons)
	this.context.SetDeltaKeyspaces(dks)

	if err != nil {
		return nil, err
	}

	prep.SetName(name)
	prep.SetText(text)
	prep.SetType(stmt.Type())
	prep.SetIndexApiVersion(this.context.IndexApiVersion())
	prep.SetFeatureControls(this.context.FeatureControls())
	prep.SetNamespace(this.namespace)
	prep.SetQueryContext(this.context.QueryContext())
	prep.SetUseFts(this.context.UseFts())
	prep.SetUseCBO(this.context.UseCBO())
	prep.SetUserAgent(this.context.dsContext.UserAgent())
	prep.SetUsers(this.context.dsContext.Users())
	prep.SetRemoteAddr(this.context.dsContext.RemoteAddr())
	prep.SetPreparedTime(util.Now().ToTime())
	prep.SetPersist(persist)
	// no need to call SetAdHoc() here since this is a PREPARE statement
	prep.KeyspaceReferences()

	json_bytes, err := prep.MarshalJSON()
	if err != nil {
		return nil, err
	}
	str, err := prep.BuildEncodedPlan()
	if err != nil {
		return nil, err
	}

	prep.SetEncodedPlan(str)

	if persist || planStability {
		// MB-75517: under plan stability, a missing QUERY_METADATA resets plan stability (MB-75459), whichever
		// request finds it missing first: it is not created again here, with plan stability left on
		hasMetadata, err1 := hasQueryMetadata(false, this.context.RequestId(), "SAVE option of PREPARE or Plan Stability", true)
		if err1 != nil {
			return nil, err1
		} else if !hasMetadata {
			if planStability {
				planCache.HandleMissingQueryMetadata()
				return nil, errors.NewMissingQueryMetadataError("SAVE option of PREPARE or Plan Stability")
			}
			// PREPARE SAVE with plan stability off: create QUERY_METADATA, and wait until it serves reads
			// (MB-75506), as when plan stability is turned on
			err1 = planCache.EnsureQueryMetadata(this.context.RequestId())
			if err1 != nil {
				return nil, err1
			}
		}
	}

	val := value.NewValue(json_bytes)
	err = val.SetField("encoded_plan", value.NewValue(str))
	if err != nil {
		return nil, err
	}

	return plan.NewQueryPlan(plan.NewPrepare(val, prep, true)), nil
}
