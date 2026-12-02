//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package http

import (
	"bytes"
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/couchbase/query/server"
	"github.com/couchbase/query/value"
)

// bufferedWriter doesn't flush a write of more than 2*_HTTP_CONN_BUFFER bytes, as net/http sends it to the connection
// without one. This holds that to be so, over HTTP/1.1 and HTTP/2: should a Go upgrade buffer more, a client would get
// such a write only with the next one, and this fails.
func TestLargeWriteSentWithoutFlush(t *testing.T) {
	const size = 2*_HTTP_CONN_BUFFER + 1
	data := bytes.Repeat([]byte("x"), size)

	for _, h2 := range []bool{false, true} {
		name := "HTTP/1.1"
		if h2 {
			name = "HTTP/2"
		}
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			srv := httptest.NewUnstartedServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
				w.WriteHeader(nethttp.StatusOK)

				// a first write that is flushed, as the response header is, then the large one, which isn't
				w.Write([]byte("{"))
				w.(nethttp.Flusher).Flush()
				w.Write(data)
				<-release
			}))
			defer srv.Close()
			defer close(release)
			if h2 {
				srv.EnableHTTP2 = true
				srv.StartTLS()
			} else {
				srv.Start()
			}

			client := srv.Client()
			client.Timeout = 10 * time.Second
			resp, err := client.Get(srv.URL)
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			defer resp.Body.Close()
			if h2 != (resp.ProtoMajor == 2) {
				t.Fatalf("protocol %v", resp.Proto)
			}

			got := make(chan error, 1)
			go func() {
				_, err := io.ReadFull(resp.Body, make([]byte, 1+size))
				got <- err
			}()
			select {
			case err := <-got:
				if err != nil {
					t.Fatalf("read: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("a %d byte write didn't reach the client without a flush", size)
			}
		})
	}
}

// Rows of the same size never grow the response buffer past the size the pool takes back: the flush before a row
// that wouldn't fit counts the separator and prefix written before the row too
func TestResultBufferDoesNotGrow(t *testing.T) {
	const bufSize = 16 << 10
	for _, pretty := range []bool{false, true} {
		for size := 2; size <= 9000; size++ {
			rec := httptest.NewRecorder()
			rv := &httpRequest{}
			rv.resp = rec
			rv.req = httptest.NewRequest("POST", "/", nil)
			rv.format = JSON
			server.NewBaseRequest(&rv.BaseRequest)
			if pretty {
				rv.prefix, rv.indent = PRETTY_PREFIX, PRETTY_INDENT
			} else {
				rv.prefix, rv.indent = NO_PRETTY_PREFIX, NO_PRETTY_INDENT
			}
			NewBufferedWriter(&rv.writer, rv, NewSyncPool(bufSize))
			rv.writer.releaseExternal() // as ServeHTTP does, handing the writer to the results
			if c := rv.writer.buffer.Cap(); c != bufSize {
				t.Fatalf("a new buffer has capacity %d, expected %d", c, bufSize)
			}

			// a row of size bytes: a string of size-2 characters and its quotes
			row := value.NewAnnotatedValue(value.NewValue(strings.Repeat("x", size-2)))
			rows := 2*bufSize/size + 3
			for i := 0; i < rows; i++ {
				if !rv.Result(row) {
					t.Fatalf("pretty %v, rows of %d bytes: row %d failed", pretty, size, i)
				}
				if c := rv.writer.buffer.Cap(); c != bufSize {
					t.Fatalf("pretty %v, rows of %d bytes: the buffer grew to %d at row %d", pretty, size, c, i)
				}
			}
		}
	}
}
