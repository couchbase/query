//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of the
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package external

import (
	go_context "context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/iceberg-go"
	"github.com/apache/iceberg-go/catalog"
	icesql "github.com/apache/iceberg-go/catalog/sql"
)

const (
	planFilesTestFiles       = 3
	planFilesTestRowsPerFile = 200000 // iceberg-go reads up to 128K rows per batch
)

// expiringCtx is a context whose deadline the test ends on demand, so a scan
// can be timed out at a chosen point instead of after a guessed duration.
type expiringCtx struct {
	go_context.Context
	once sync.Once
	done chan struct{}
}

func newExpiringCtx() *expiringCtx {
	return &expiringCtx{Context: go_context.Background(), done: make(chan struct{})}
}

func (c *expiringCtx) expire() { c.once.Do(func() { close(c.done) }) }

func (c *expiringCtx) Done() <-chan struct{} { return c.done }

func (c *expiringCtx) Err() error {
	select {
	case <-c.done:
		return go_context.DeadlineExceeded
	default:
		return nil
	}
}

// makePlanFilesTestTable creates a SQL-catalog table with several data files,
// each spanning more than one Arrow record batch, and returns the catalog path.
func makePlanFilesTestTable(t *testing.T) string {
	ctx := go_context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "catalog.db")

	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	cat, err := icesql.NewCatalog("sql", db, icesql.SQLite, iceberg.Properties{"warehouse": "file://" + dir})
	if err != nil {
		t.Fatalf("NewCatalog: %v", err)
	}
	if err := cat.CreateNamespace(ctx, catalog.ToIdentifier("ns"), nil); err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}
	sc := iceberg.NewSchema(0,
		iceberg.NestedField{ID: 1, Name: "id", Type: iceberg.PrimitiveTypes.Int64, Required: false})
	tbl, err := cat.CreateTable(ctx, catalog.ToIdentifier("ns", "t"), sc)
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}

	arrowSchema := arrow.NewSchema([]arrow.Field{{Name: "id", Type: arrow.PrimitiveTypes.Int64, Nullable: true}}, nil)
	for f := 0; f < planFilesTestFiles; f++ {
		bldr := array.NewInt64Builder(memory.DefaultAllocator)
		for i := 0; i < planFilesTestRowsPerFile; i++ {
			bldr.Append(int64(f*planFilesTestRowsPerFile + i))
		}
		col := bldr.NewArray()
		rec := array.NewRecordBatch(arrowSchema, []arrow.Array{col}, planFilesTestRowsPerFile)
		arrTbl := array.NewTableFromRecords(arrowSchema, []arrow.RecordBatch{rec})
		tx := tbl.NewTransaction()
		if err := tx.AppendTable(ctx, arrTbl, planFilesTestRowsPerFile, nil); err != nil {
			t.Fatalf("AppendTable: %v", err)
		}
		if tbl, err = tx.Commit(ctx); err != nil {
			t.Fatalf("Commit: %v", err)
		}
		arrTbl.Release()
		rec.Release()
		col.Release()
		bldr.Release()
	}
	return dbPath
}

func newPlanFilesTestScanner(t *testing.T, dbPath string) *Scanner {
	ctx := go_context.Background()
	s, err := NewScanner(ctx, ScanOptions{
		Database: "ns", Table: "t", SourceType: "SQL", URI: dbPath, CaseSensitive: true,
	}, nil)
	if err != nil {
		t.Fatalf("NewScanner: %v", err)
	}
	if err := s.LoadTable(ctx); err != nil {
		t.Fatalf("LoadTable: %v", err)
	}
	if files, err := planFilesWithRecovery(s.table.Scan(), ctx); err != nil || len(files) != planFilesTestFiles {
		t.Fatalf("expected %d data files, got %d (err %v)", planFilesTestFiles, len(files), err)
	}
	return s
}

// drainPlanFilesScan reads both channels until closed, calling onRow after each
// row, and returns the row count and the first error received.
func drainPlanFilesScan(rows <-chan map[string]interface{}, errs <-chan error, onRow func(n int)) (int, error) {
	count := 0
	var scanErr error
	for rows != nil || errs != nil {
		select {
		case _, ok := <-rows:
			if !ok {
				rows = nil
				continue
			}
			count++
			if onRow != nil {
				onRow(count)
			}
		case e, ok := <-errs:
			if !ok {
				errs = nil
				continue
			}
			if e != nil && scanErr == nil {
				scanErr = e
			}
		}
	}
	return count, scanErr
}

// TestPlanFilesScanDeadline checks that when the scan's deadline passes while
// ScanAndConvertWithPlanFiles is reading, the scan ends with both channels
// closed and nothing on errorChan, so the caller in iceberg.go reports
// "Iceberg scan timed out" from ctx.Err() rather than a generic scan error.
// MB-75816: a deadline that ended before the first record batch used to send
// iceberg-go's "context deadline exceeded" to errorChan.
func TestPlanFilesScanDeadline(t *testing.T) {
	const total = planFilesTestFiles * planFilesTestRowsPerFile
	dbPath := makePlanFilesTestTable(t)

	cases := []struct {
		name     string
		expireAt int // rows received before the deadline ends; 0 = right after the scan starts
	}{
		{"before first batch", 0},
		{"mid batch", 10},
		{"later file", planFilesTestRowsPerFile + 10},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Each iteration is a fresh race between the deadline and iceberg-go's
			// readers; repeat so a wrong path is likely to show up.
			for pass := 0; pass < 5; pass++ {
				s := newPlanFilesTestScanner(t, dbPath)
				ctx := newExpiringCtx()

				rows, errs := s.ScanAndConvertWithPlanFiles(ctx)
				if tc.expireAt == 0 {
					// Planning is synchronous, so the deadline now ends while the
					// reader goroutine is opening the first data file.
					ctx.expire()
				}

				doneCh := make(chan struct{})
				var n int
				var err error
				go func() {
					defer close(doneCh)
					n, err = drainPlanFilesScan(rows, errs, func(n int) {
						if n == tc.expireAt {
							ctx.expire()
						}
					})
				}()
				select {
				case <-doneCh:
				case <-time.After(time.Minute):
					t.Fatalf("pass %d: scan did not stop after the deadline", pass)
				}
				s.Close()

				if err != nil {
					t.Fatalf("pass %d: deadline after %d rows sent an error to errorChan: %v", pass, n, err)
				}
				if n >= total {
					t.Fatalf("pass %d: read all %d rows; the deadline did not stop the scan", pass, n)
				}
			}
		})
	}
}

// TestPlanFilesScanFullRead checks that a scan with no deadline returns every
// row of every planned file and no error.
func TestPlanFilesScanFullRead(t *testing.T) {
	const total = planFilesTestFiles * planFilesTestRowsPerFile
	dbPath := makePlanFilesTestTable(t)
	s := newPlanFilesTestScanner(t, dbPath)
	defer s.Close()

	ctx, cancel := go_context.WithTimeout(go_context.Background(), 2*time.Minute)
	defer cancel()
	rows, errs := s.ScanAndConvertWithPlanFiles(ctx)
	n, err := drainPlanFilesScan(rows, errs, nil)
	if err != nil {
		t.Fatalf("scan error after %d rows: %v", n, err)
	}
	if n != total {
		t.Fatalf("got %d rows, want %d", n, total)
	}
}
