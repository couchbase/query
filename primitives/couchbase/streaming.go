//  Copyright 2021-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

// package couchbase provides low level access to the KV store and the orchestrator
package couchbase

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/util"
)

// Use this client for reading from streams that should be open for an extended duration.
var HTTPClientForStreaming = &http.Client{Transport: HTTPTransport, Timeout: 0}
var clientForStreaming *http.Client

// This version of doHTTPRequest is for requests where the response connection is held open
// for an extended duration since line is a new and significant output.
//
// The ordinary version of this method expects the results to arrive promptly, and
// therefore use an HTTP client with a timeout. This client is not suitable
// for streaming use.
func doHTTPRequestForStreaming(req *http.Request) (*http.Response, error) {
	var err error
	var res *http.Response

	// we need a client that ignores certificate errors, since we self-sign
	// our certs
	if clientForStreaming == nil && req.URL.Scheme == "https" {
		var tr *http.Transport

		if skipVerify {
			tr = &http.Transport{
				TLSClientConfig:     &tls.Config{},
				MaxIdleConnsPerHost: MaxIdleConnsPerHost,
			}

			tr.TLSClientConfig.InsecureSkipVerify = skipVerify
		} else {
			// Handle cases with cert
			cfg, err := ClientConfigForX509(caFile, certFile, keyFile, privateKeyPassphrase)
			if err != nil {
				return nil, err
			}

			tr = &http.Transport{
				TLSClientConfig:     cfg,
				MaxIdleConnsPerHost: MaxIdleConnsPerHost,
			}
		}

		clientForStreaming = &http.Client{Transport: tr, Timeout: 0}

	} else if clientForStreaming == nil {
		clientForStreaming = HTTPClientForStreaming
	}

	for i := 1; i <= HTTP_MAX_RETRY; i++ {
		res, err = clientForStreaming.Do(req)
		if err != nil && isHttpConnError(err) {
			// exclude first and last
			if i > 1 && i < HTTP_MAX_RETRY {
				time.Sleep(HTTP_RETRY_PERIOD)
			}
			continue
		}
		break
	}

	if err != nil {
		return nil, err
	}

	return res, err
}

func (c *Client) ProcessStream(path string, callb func(any) error, data any) error {
	return c.processStream(c.BaseURL, path, c.ah, callb, data)
}

// Based on code in http://src.couchbase.org/source/xref/trunk/goproj/src/github.com/couchbase/indexing/secondary/dcp/pools.go#309
func (c *Client) processStream(baseURL *url.URL, path string, authHandler AuthHandler, callb func(any) error,
	data any) error {

	var requestUrl string

	if q := strings.Index(path, "?"); q > 0 {
		requestUrl = baseURL.Scheme + "://" + baseURL.Host + path[:q] + "?" + path[q+1:]
	} else {
		requestUrl = baseURL.Scheme + "://" + baseURL.Host + path
	}

	req, err := http.NewRequest("GET", requestUrl, nil)
	if err != nil {
		return err
	}

	req.Header.Set("User-Agent", USER_AGENT)

	err = maybeAddAuth(req, authHandler)
	if err != nil {
		return err
	}

	res, err := doHTTPRequestForStreaming(req)
	if err != nil {
		return err
	}

	defer res.Body.Close()
	if res.StatusCode != 200 {
		bod, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("HTTP error %v getting %q: %s",
			res.Status, requestUrl, bod)
	}

	reader := bufio.NewReader(res.Body)
	for {
		bs, err := reader.ReadBytes('\n')
		if err != nil {
			return err
		}
		if len(bs) == 1 && bs[0] == '\n' {
			continue
		}

		err = json.Unmarshal(bs, data)
		if err != nil {
			return err
		}
		err = callb(data)
		if err != nil {
			return err
		}
	}
	return nil
}

// Bucket auto-updater gets the latest version of the bucket config from
// the server. If the configuration has changed then updated the local
// bucket information. If the bucket has been deleted then notify anyone
// who is holding a reference to this bucket

const MAX_RETRY_COUNT = 5
const DISCONNECT_PERIOD = 120 * time.Second
const STREAM_RETRY_PERIOD = 100 * time.Millisecond
const UPDATER_RESTART_BACKOFF = 500 * time.Millisecond

type NotifyFn func(bucket string, err error)
type StreamingFn func(bucket *Bucket, msgPrefix string) bool
type PoolStreamingFn func(externalCatalogsManifestUid uint64, msgPrefix string) bool

// Use TCP keepalive to detect half close sockets
var updaterTransport http.RoundTripper = &http.Transport{
	Proxy: http.ProxyFromEnvironment,
	Dial: (&net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}).Dial,
}

var updaterHTTPClient = &http.Client{Transport: updaterTransport}

func doHTTPRequestForUpdate(req *http.Request) (*http.Response, error) {

	var err error
	var res *http.Response

	for i := 1; i <= HTTP_MAX_RETRY; i++ {
		res, err = updaterHTTPClient.Do(req)
		if err != nil && isHttpConnError(err) {
			// exclude first and last
			if i > 1 && i < HTTP_MAX_RETRY {
				time.Sleep(HTTP_RETRY_PERIOD)
			}
			continue
		}
		break
	}

	if err != nil {
		return nil, err
	}

	return res, err
}

var updaterId atomic.Int32

func (b *Bucket) RunBucketUpdater2(streamingFn StreamingFn, notify NotifyFn) bool {

	b.Lock()
	rv := !b.closed
	if b.updater != nil {
		b.updater.Close()
		b.updater = nil
	}
	b.Unlock()
	if rv {
		go func() {
			id := updaterId.Add(1) & 0xffff
			name := b.GetName()
			abName := name
			if len(abName) > 8 {
				abName = abName[0:4] + abName[len(abName)-4:]
			} else {
				abName = abName + "________"
			}
			msgPrefix := fmt.Sprintf("[%p:%.8s:%s:%04x] Updater:", b, abName, b.GetAbbreviatedUUID(), id)
			err := b.UpdateBucket2(msgPrefix, streamingFn)
			if err != nil {
				if err.Code() == errors.E_UPDATER_EP_NOT_FOUND {
					// ns_server confirmed (404) that the bucket streaming endpoint is
					// gone - this is a genuine deletion, so tear things down
					if notify != nil {
						notify(name, err)
					}

					// MB-49772 get rid of the deleted bucket
					p := b.pool
					b.Close()
					p.Lock()
					if _, ok := p.BucketMap[name]; ok {
						p.BucketMap[name] = nil
						delete(p.BucketMap, name)
					}
					p.Unlock()
				} else {
					// transient failure (e.g. repeated 5xx / connection errors) - the
					// bucket may still exist, so don't treat retry exhaustion as a
					// deletion; just restart the updater instead of tearing down
					// the keyspace.
					//
					// some failure paths in UpdateBucket2 (auth errors, no healthy
					// nodes, non-connection HTTP errors, TLS mapping errors) return
					// immediately without any internal retry/backoff, so without a
					// floor here a persistent instance of one of those would restart
					// in a tight, unthrottled loop
					logging.Errorf("%s (%s) exited with: %v; restarting updater in %v", msgPrefix, name, err, UPDATER_RESTART_BACKOFF)
					time.Sleep(UPDATER_RESTART_BACKOFF)
					b.RunBucketUpdater2(streamingFn, notify)
				}
			}
		}()
	}
	return rv
}

func (b *Bucket) replaceConnPools2(with []*connectionPool, bucketLocked bool) {
	if !bucketLocked {
		b.Lock()
		defer b.Unlock()
	}
	old := b.connPools
	b.connPools = unsafe.Pointer(&with)
	if old != nil {
		for _, pool := range *(*[]*connectionPool)(old) {
			if pool != nil && pool.inUse == false {
				pool.Close()
			}
		}
	}
	return
}

func (b *Bucket) UpdateBucket2(msgPrefix string, streamingFn StreamingFn) errors.Error {
	var failures int
	var returnErr error
	var updater io.ReadCloser

	defer func() {
		log := false
		b.Lock()
		if b.updater == updater {
			b.updater = nil
			log = true
		}
		b.Unlock()
		// the stream body is ours to close on every exit, including
		// when streamingFn asks to stop
		if updater != nil {
			updater.Close()
		}
		if log {
			logging.Debugf("%s Resetting b.updater (%p) on exit", msgPrefix, updater)
		}
	}()

	for {

		if failures == MAX_RETRY_COUNT {
			return errors.NewUpdaterMaxErrors(b.GetName(), returnErr)
		}

		nodes := b.Nodes()
		if len(nodes) < 1 {
			return errors.NewUpdaterNoHealthyNodesFound(b.GetName())
		}

		streamUrl := b.pool.client.BaseURL.JoinPath("/pools/default/bucketsStreaming/", uriAdj(b.GetName())).String()
		logging.Infof("%s Streaming %s", msgPrefix, util.URLWithoutUserInfo(streamUrl))
		logging.Debuga(func() string {
			p := "<nil>"
			if updater != nil {
				p = fmt.Sprintf("%p", updater)
			}
			return fmt.Sprintf("%s updater:%s failures:%d", msgPrefix, p, failures)
		})
		req, err := http.NewRequest("GET", streamUrl, nil)
		if err != nil {
			logging.Infof("%s Error creating request: %v", msgPrefix, err)
			return errors.NewUpdaterStreamingError(b.GetName(), err)
		}
		req.Header.Set("User-Agent", USER_AGENT)

		// Lock here to avoid having pool closed under us.
		b.RLock()
		err = maybeAddAuth(req, b.pool.client.ah)
		b.RUnlock()
		if err != nil {
			logging.Infof("%s Error setting request auth: %v", msgPrefix, err)
			return errors.NewUpdaterAuthError(b.GetName(), err)
		}

		res, err := doHTTPRequestForUpdate(req)
		if err != nil {
			if isConnError(err) {
				failures++
				if failures < MAX_RETRY_COUNT {
					logging.Infof("%s %v (Retrying %v)", msgPrefix, err, failures)
					time.Sleep(time.Duration(failures) * STREAM_RETRY_PERIOD)
				} else {
					returnErr = errors.NewUpdaterStreamingError(b.GetName(), err)
				}
				continue
			}
			return errors.NewUpdaterStreamingError(b.GetName(), err)
		} else if res.StatusCode == http.StatusNotFound {
			// bucket has been removed, shut down
			logging.Infof("%s Streaming endpoint not found. Exiting.", msgPrefix)
			res.Body.Close()
			return errors.NewUpdaterEndpointNotFoundError(b.GetName())
		} else if res.StatusCode != http.StatusOK {
			bod, _ := io.ReadAll(io.LimitReader(res.Body, 512))
			logging.Errorf("%s Status %v - %s", msgPrefix, res.StatusCode, bod)
			res.Body.Close()
			returnErr = errors.NewUpdaterFailedToConnectToHost(b.GetName(), res.StatusCode, bod)
			failures++
			if failures < MAX_RETRY_COUNT {
				logging.Infof("%s Retrying %v", msgPrefix, failures)
				time.Sleep(time.Duration(failures) * STREAM_RETRY_PERIOD)
			}
			continue
		}

		b.Lock()
		if b.updater != updater {
			// another updater is running and we should exit cleanly
			b.Unlock()
			res.Body.Close()
			logging.Infof("%s New updater found", msgPrefix)
			return nil
		} else if b.closed {
			b.Unlock()
			res.Body.Close()
			logging.Infof("%s Bucket closed", msgPrefix)
			return nil
		}
		b.updater = res.Body
		updater = b.updater
		b.Unlock()

		dec := json.NewDecoder(res.Body)

		for {
			b.RLock()
			changed := b.updater != updater
			closed := b.closed
			b.RUnlock()
			if changed || closed {
				res.Body.Close()
				logging.Infof("%s Stopping (changed:%v,closed:%v)", msgPrefix, changed, closed)
				return nil
			}

			tmpb := &Bucket{}
			err := dec.Decode(&tmpb)

			b.RLock()
			changed = b.updater != updater
			closed = b.closed
			b.RUnlock()
			if changed || closed {
				logging.Infof("%s Stopping (changed:%v,closed:%v)", msgPrefix, changed, closed)
				return nil
			}

			if err != nil {
				logging.Debugf("%s Decode error: %v", msgPrefix, err)
				returnErr = err
				res.Body.Close()
				break
			}

			// if we got here, reset failure count
			failures = 0

			cfg, err := getKVPoolConfig(b.pool.client)
			if err != nil {
				returnErr = err
				res.Body.Close()
				break
			}

			b.Lock()

			// mark all the old connection pools for deletion
			pools := b.getConnPools(true /* already locked */)
			for _, pool := range pools {
				if pool != nil {
					pool.inUse = false
				}
			}

			renew := b.healthChanged(tmpb.NodesJSON)
			newcps := make([]*connectionPool, len(tmpb.VBSMJson.ServerList))
			fresh := make([]bool, len(newcps)) // pools in newcps not taken from b.connPools
			for i := range newcps {
				// get the old connection pool and check if it is still valid
				pool := b.connPoolForServer(tmpb.VBSMJson.ServerList[i], true /* bucket already locked */)
				if pool != nil && pool.inUse == false && cfg.matchesPool(tmpb.VBSMJson.ServerList[i], pool) && !renew[tmpb.VBSMJson.ServerList[i]] {
					// the node still has a pool built the way mkConnPool would build it now: reuse it
					newcps[i] = pool
					pool.inUse = true
					continue
				}
				// else create a new pool
				hostport := tmpb.VBSMJson.ServerList[i]
				newcps[i], err = b.mkConnPool(hostport, cfg)
				if err != nil {
					releaseNewConnPools(newcps[:i], fresh)
					b.Unlock()
					return errors.NewUpdaterMappingError(b.GetName(), err)
				}
				fresh[i] = true
			}

			b.replaceConnPools2(newcps, true /* bucket already locked */)

			tmpb.ah = b.ah

			// a new map is a new version, as refresh() counts it: operations that compare the version they started
			// with (e.g. on a timeout) find the map moved and retry on it, rather than give up, when the map that
			// moved their v-bucket came streamed rather than by a refresh (which then finds nothing changed)
			if b.vBucketServerMap != nil && b.changedVBServerMap(&tmpb.VBSMJson) {
				b.Version++
			}
			b.vBucketServerMap = unsafe.Pointer(&tmpb.VBSMJson)
			b.nodeList = unsafe.Pointer(&tmpb.NodesJSON)
			b.Unlock()

			if streamingFn != nil {
				if !streamingFn(tmpb, msgPrefix) {
					return nil
				}
			}
			logging.Debugf("%s Got new configuration", msgPrefix)

		}
		// we are here because of an error
		failures++
		if failures < MAX_RETRY_COUNT {
			logging.Infof("%s Retrying %v", msgPrefix, failures)
			time.Sleep(time.Duration(failures) * STREAM_RETRY_PERIOD)
		}
		continue

	}
	return nil
}

func (p *Pool) streamingURI() (string, errors.Error) {
	for _, pool := range p.client.Info.Pools {
		if pool.Name == "default" {
			if pool.StreamingURI == "" {
				break
			}
			return pool.StreamingURI, nil
		}
	}
	return "", errors.NewUpdaterStreamingError("pool", fmt.Errorf("no streaming URI for pool"))
}

func (p *Pool) RunPoolUpdater2(streamingFn PoolStreamingFn, notify NotifyFn) {
	p.Lock()
	rv := !p.closed
	if p.updater != nil {
		p.updater.Close()
		p.updater = nil
	}
	p.Unlock()
	if !rv {
		// this Pool instance has been superseded/closed (e.g. by reload2 swapping
		// in a new Pool) - don't start or restart an updater for it, or an
		// orphaned Pool would keep reopening streaming connections forever
		return
	}
	go func() {
		id := updaterId.Add(1) & 0xffff
		msgPrefix := fmt.Sprintf("[%p:pool:%04x] Updater:", p, id)
		err := p.UpdatePool2(msgPrefix, streamingFn)
		if err != nil {
			if notify != nil {
				notify("default", err)
			}
			// unlike the bucket updater, there's no "confirmed deletion" signal
			// worth distinguishing here - the notify callback is informational
			// only (logging), so it's always safe to just keep the pool watcher
			// alive by restarting it, as long as this Pool instance is still the
			// live one (checked again on re-entry above). A backoff floor still
			// applies since some failure paths in UpdatePool2 (auth errors,
			// non-connection HTTP errors) return immediately with no internal
			// retry/backoff.
			logging.Errorf("%s exited with: %v; restarting updater in %v", msgPrefix, err, UPDATER_RESTART_BACKOFF)
			time.Sleep(UPDATER_RESTART_BACKOFF)
			p.RunPoolUpdater2(streamingFn, notify)
		}
	}()
}

func (p *Pool) UpdatePool2(msgPrefix string, streamingFn PoolStreamingFn) errors.Error {
	var failures int
	var returnErr error
	var updater io.ReadCloser

	defer func() {
		log := false
		p.Lock()
		if p.updater == updater {
			p.updater = nil
			log = true
		}
		p.Unlock()
		// the stream body is ours to close on every exit, including
		// when streamingFn asks to stop
		if updater != nil {
			updater.Close()
		}
		if log {
			logging.Debugf("%s Resetting p.updater (%p) on exit", msgPrefix, updater)
		}
	}()

	for {
		if failures == MAX_RETRY_COUNT {
			return errors.NewUpdaterMaxErrors("pool", returnErr)
		}

		streamURI, qErr := p.streamingURI()
		if qErr != nil {
			return qErr
		}

		streamUrl := p.client.BaseURL.Scheme + "://" + p.client.BaseURL.Host + streamURI
		logging.Infof("%s Streaming %s", msgPrefix, streamUrl)

		req, goErr := http.NewRequest("GET", streamUrl, nil)
		if goErr != nil {
			return errors.NewUpdaterStreamingError("pool", goErr)
		}
		req.Header.Set("User-Agent", USER_AGENT)

		goErr = maybeAddAuth(req, p.client.ah)
		if goErr != nil {
			return errors.NewUpdaterAuthError("pool", goErr)
		}

		res, goErr := doHTTPRequestForUpdate(req)
		if goErr != nil {
			if isConnError(goErr) {
				failures++
				if failures < MAX_RETRY_COUNT {
					logging.Infof("%s %v (Retrying %v)", msgPrefix, goErr, failures)
					time.Sleep(time.Duration(failures) * STREAM_RETRY_PERIOD)
				} else {
					returnErr = errors.NewUpdaterStreamingError("pool", goErr)
				}
				continue
			}
			return errors.NewUpdaterStreamingError("pool", goErr)
		} else if res.StatusCode == http.StatusNotFound {
			logging.Infof("%s Streaming endpoint not found. Exiting.", msgPrefix)
			res.Body.Close()
			return errors.NewUpdaterEndpointNotFoundError("pool")
		} else if res.StatusCode != http.StatusOK {
			bod, _ := io.ReadAll(io.LimitReader(res.Body, 512))
			logging.Errorf("%s Status %v - %s", msgPrefix, res.StatusCode, bod)
			res.Body.Close()
			returnErr = errors.NewUpdaterFailedToConnectToHost("pool", res.StatusCode, bod)
			failures++
			if failures < MAX_RETRY_COUNT {
				logging.Infof("%s Retrying %v", msgPrefix, failures)
				time.Sleep(time.Duration(failures) * STREAM_RETRY_PERIOD)
			}
			continue
		}

		p.Lock()
		if p.updater != updater {
			p.Unlock()
			res.Body.Close()
			logging.Infof("%s New updater found", msgPrefix)
			return nil
		} else if p.closed {
			p.Unlock()
			res.Body.Close()
			logging.Infof("%s Pool closed", msgPrefix)
			return nil
		}
		p.updater = res.Body
		updater = p.updater
		p.Unlock()

		dec := json.NewDecoder(res.Body)
		for {
			p.RLock()
			changed := p.updater != updater
			closed := p.closed
			p.RUnlock()
			if changed || closed {
				res.Body.Close()
				logging.Infof("%s Stopping (changed:%v,closed:%v)", msgPrefix, changed, closed)
				return nil
			}
			tmpPool := &Pool{}
			err := dec.Decode(tmpPool)

			p.RLock()
			changed = p.updater != updater
			closed = p.closed
			p.RUnlock()
			if changed || closed {
				logging.Infof("%s Stopping (changed:%v,closed:%v)", msgPrefix, changed, closed)
				return nil
			}

			if err != nil {
				logging.Debugf("%s Decode error: %v", msgPrefix, err)
				returnErr = err
				res.Body.Close()
				break
			}

			failures = 0

			if streamingFn != nil {
				if !streamingFn(tmpPool.ExternalCatalogsManifestUid, msgPrefix) {
					return nil
				}
			}
			logging.Debugf("%s Got new pool configuration", msgPrefix)
		}
		failures++
		if failures < MAX_RETRY_COUNT {
			logging.Infof("%s Retrying %v", msgPrefix, failures)
			time.Sleep(time.Duration(failures) * STREAM_RETRY_PERIOD)
		}
		continue
	}
	return nil
}
