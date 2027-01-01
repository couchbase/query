//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package http

import (
	"encoding/xml"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/tenant"
	"github.com/couchbase/query/value"
)

// Errors are valid XML (MB-77043) and warnings are written as warnings (MB-77044)
func TestErrorsAndWarningsXML(t *testing.T) {
	req := &httpRequest{}
	w := httptest.NewRecorder()
	newHttpRequest(req, w, httptest.NewRequest("GET", "/query/service?statement=select+1", nil), NewSyncPool(1024), 1024,
		"default")
	req.Error(errors.NewParseSyntaxError(nil, "bad <text>"))
	req.Warning(errors.NewWarning("a & b"))
	req.writeString("<query>")
	req.writeErrorsXML("", "")
	req.writeWarningsXML("", "")
	req.writeString("</query>")
	req.writer.noMoreData()

	type message struct {
		Code int    `xml:"code,attr"`
		Text string `xml:",chardata"`
	}
	var res struct {
		Errors   []message `xml:"errors>error"`
		Warnings []message `xml:"warnings>warning"`
	}
	body := w.Body.String()
	if err := xml.Unmarshal([]byte(body), &res); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if len(res.Errors) != 1 || res.Errors[0].Code != 3000 || !strings.Contains(res.Errors[0].Text, "bad <text>") {
		t.Errorf("errors: %+v", res.Errors)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0].Text, "a & b") {
		t.Errorf("warnings: %+v", res.Warnings)
	}
}

// Values from the request are escaped, and the elements of a transaction are closed
func TestRequestValuesXML(t *testing.T) {
	req := &httpRequest{}
	w := httptest.NewRecorder()
	newHttpRequest(req, w, httptest.NewRequest("GET", "/query/service?statement=select+1", nil), NewSyncPool(1024), 1024,
		"default")
	prepared := &plan.Prepared{}
	prepared.SetName("p<&>")
	req.SetPrepared(prepared)
	req.SetAutoExecute(value.TRUE)
	req.SetClientID("a&b<c")
	req.SetQueryContext("default:`a&b`")
	req.SetTxId("tx1")
	req.writeString("<query>")
	req.writeClientContextIDXML("")
	req.writePreparedXML("", "")
	req.writeControlsXML(true, "", "")
	req.writeString("</query>")
	req.writer.noMoreData()

	var res struct {
		ClientID     string `xml:"clientContextID"`
		Prepared     string `xml:"prepared"`
		QueryContext string `xml:"controls>queryContext"`
		TxId         string `xml:"controls>txid"`
		TxImplicit   string `xml:"controls>tximplicit"`
	}
	body := w.Body.String()
	if err := xml.Unmarshal([]byte(body), &res); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if res.ClientID != "a&b<c" || !strings.HasSuffix(res.Prepared, "p<&>") || res.QueryContext != "default:`a&b`" ||
		res.TxId != "tx1" || res.TxImplicit != "false" {
		t.Errorf("got %+v: %s", res, body)
	}
}

func TestBillingUnitsXML(t *testing.T) {
	tenant.Init(true)
	defer tenant.Init(false)
	if !tenant.IsServerless() {
		t.Skip("community edition")
	}
	req := &httpRequest{}
	w := httptest.NewRecorder()
	newHttpRequest(req, w, httptest.NewRequest("GET", "/query/service?statement=select+1", nil), NewSyncPool(1024), 1024,
		"default")
	req.AddTenantUnits(tenant.KV_RU, 7)
	req.refunded = true
	req.writeString("<query>")
	req.writeServerlessXML(true, "", "")
	req.writeString("</query>")
	req.writer.noMoreData()

	var res struct {
		Billing struct {
			Content string `xml:",innerxml"`
		} `xml:"billingUnits"`
		Refunded struct {
			Content string `xml:",innerxml"`
		} `xml:"refundedUnits"`
	}
	body := w.Body.String()
	if err := xml.Unmarshal([]byte(body), &res); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if !strings.Contains(res.Billing.Content, ">7<") || res.Refunded.Content != res.Billing.Content {
		t.Errorf("got %s", body)
	}
}
