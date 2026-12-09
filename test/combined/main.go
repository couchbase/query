//  Copyright 2024-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"os/signal"
	"path"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/couchbase/query/logging"
	log_resolver "github.com/couchbase/query/logging/resolver"
)

var configFile = flag.String("config", CONFIG, "Comma-separated list of configuration file paths to load")

var DB *Database

var InitialQueries []*Query
var Queries []*Query
var IgnoredErrors map[int]bool

var Iterations uint64 = math.MaxUint64

var Notifications map[string]any
var LastNotification = time.Now()
var lastFailure time.Time
var failureCount int

var DataFiles []string

func init() {
	setLogger()
}

func setLogger() {
	logger, _ := log_resolver.NewLogger("golog")
	if logger == nil {
		fmt.Printf("Unable to create logger")
		os.Exit(1)
	}
	logging.SetLogger(logger)
	logging.SetLevel(logging.INFO)
	logging.RedirectStdlibLog()
}

// to keep the maintenance overhead as low as possible, we just use the JSON directly rather than building and populating
// native types from the configuration, even though this is less efficient at run time
func loadConfig(config map[string]any, configFile string) (map[string]any, error) {
	f, err := os.Open(configFile)
	if err != nil {
		logging.Errorf("Error opening config.json: %v", err)
		return nil, err
	}
	var c map[string]any
	d := json.NewDecoder(f)
	for d.More() {
		if err = d.Decode(&c); err != nil {
			f.Close()
			logging.Errorf("Error reading config: %v", err)
			return nil, err
		}
	}
	if c == nil {
		logging.Warnf("Empty config")
	}
	f.Close()
	config = mergeMaps(config, c)
	logging.Infof("Configuration loaded from: %s", configFile)
	return config, nil
}

// Two objects are merged on a field-by-field basis; two arrays are combined.  All others/other combinations add or replace.
func mergeMaps(dst map[string]any, src map[string]any) map[string]any {
	for k, v := range src {
		switch t := v.(type) {
		case map[string]any:
			if existing, ok := dst[k].(map[string]any); ok {
				dst[k] = mergeMaps(existing, t)
			} else {
				dst[k] = t
			}
		case []any:
			if existing, ok := dst[k].([]any); ok {
				dst[k] = append(existing, t...)
			} else {
				dst[k] = t
			}
		default:
			dst[k] = t
		}
	}
	return dst
}

func processConfig(config map[string]any) error {
	var err error
	if lf, ok := config["logfile"].(string); ok {
		f, err := os.OpenFile(lf, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0644)
		if err != nil {
			logging.Errorf("Failed to create/open log file \"%s\": %v", lf, err)
		} else {
			logging.Infof("Redirecting output to \"%s\".", lf)
			var old *os.File
			old, os.Stderr = os.Stderr, f
			setLogger()
			os.Stderr = old
		}
	}

	if ll, ok := config["loglevel"]; ok {
		if ls, ok := ll.(string); ok {
			if l, ok, filter := logging.ParseLevel(ls); ok {
				logging.SetLevel(l)
				if l == logging.DEBUG && filter != "" {
					logging.SetDebugFilter(filter)
				}
			}
		}
	}

	if v, ok := config["database"]; !ok {
		err := fmt.Errorf("Invalid configuration: \"database\" element missing.")
		logging.Errorf("%v", err)
		return err
	} else {
		if database, ok := v.(map[string]any); !ok {
			err := fmt.Errorf("Invalid configuration: \"database\" element is not an object.")
			logging.Errorf("%v", err)
			return err
		} else {
			DB, err = NewDatabase(database)
			if err != nil {
				logging.Errorf("Failed to load database definition: %v", err)
				return err
			}
		}
	}

	if v, ok := config["runtime"]; !ok {
		err := fmt.Errorf("Invalid configuration: \"runtime\" element missing.")
		logging.Errorf("%v", err)
		return err
	} else {
		if rt, ok := v.(map[string]any); !ok {
			err := fmt.Errorf("Invalid configuration: \"runtime\" element is not an object.")
			logging.Errorf("%v", err)
			return err
		} else {
			if n, ok := rt["iterations"].(float64); ok {
				Iterations = uint64(n)
			}
		}
	}

	if v, ok := config["notifications"]; ok {
		if m, ok := v.(map[string]any); !ok {
			err := fmt.Errorf("Invalid configuration: \"notifications\" element is not an object.")
			logging.Errorf("%v", err)
			return err
		} else {
			Notifications = make(map[string]any)
			for k, v := range m {
				if k[0] != '#' {
					Notifications[k] = v
				}
			}
		}
	}
	return nil
}

// loads queries from "location" (if present) and invoked database random query generation if need be
func getQueries(config map[string]any) error {
	if Queries == nil {
		Queries = make([]*Query, 0, 100)
	} else {
		Queries = Queries[:0]
	}
	stmts, ok := config["statements"].(map[string]any)
	if !ok {
		err := fmt.Errorf("Invalid configuration: \"statements\" field not found or is not an object.")
		logging.Errorf("%v", err)
		return err
	}

	loc, ok := stmts["location"].(string)
	if ok {
		if qs, err := LoadQueries(loc); err != nil {
			return err
		} else {
			Queries = append(Queries, qs...)
		}
	} else {
		logging.Debugf("\"location\" not found or is not a string.")
	}

	loc, ok = stmts["initial_statements"].(string)
	if ok {
		if qs, err := LoadQueries(loc); err != nil {
			return err
		} else {
			InitialQueries = append(InitialQueries, qs...)
		}
	} else {
		logging.Debugf("\"initial_statements\" not found or is not a string.")
	}

	rs, ok := stmts["random_statements"].(map[string]any)
	if ok {
		// Directly adds to the Queries list so generated entries can be used as sub-queries by subsequent generations
		DB.generateQueries(NewRandomRange(rs, 0).get())
	} else {
		logging.Debugf("\"random_statements\" not found or is not an object.")
	}

	loc, ok = stmts["templates"].(string)
	if ok {
		if templates, err := LoadTemplates(loc); err != nil {
			return err
		} else {
			DB.generateQueriesFromTemplates(templates)
		}
	} else {
		logging.Debugf("\"templates\" not found or is not a string.")
	}

	IgnoredErrors = make(map[int]bool)
	ie, ok := stmts["ignore_errors"].([]any)
	if ok {
		for i := range ie {
			if f, ok := ie[i].(float64); ok {
				IgnoredErrors[int(f)] = true
			}
		}
	} else {
		logging.Debugf("\"ignore_errors\" not found or is not an array.")
	}

	if len(Queries) == 0 {
		logging.Fatalf("No queries.")
		return fmt.Errorf("No queries.")
	}
	return nil
}

func sigHandler() {
	sig_chan := make(chan os.Signal, 2)
	signal.Notify(sig_chan, syscall.SIGPROF, syscall.SIGUSR1, syscall.SIGTERM)
	defer signal.Stop(sig_chan)

	for {
		s := <-sig_chan
		logging.DumpAllStacks(logging.INFO, fmt.Sprintf("Signal received: %v", s))
		if s == syscall.SIGTERM {
			logging.Fatalf("Exiting on receipt of SIGTERM.")
			os.Exit(1)
		}
	}
}

func main() {
	defer func() {
		e := recover()
		if e != nil {
			logging.Fatalf("Panic: %v\n%s\n", e, debug.Stack())
		}
	}()

	go sigHandler()

	if runtime.GOOS != "linux" {
		logging.Fatalf("This programme must be run on (Debian based) Linux.")
		os.Exit(-1)
	}

	flag.Parse()

	configFiles := strings.Split(*configFile, ",")

	force := false
	var waitTime time.Duration // no wait on first pass
	for iter := uint64(1); iter < Iterations; iter++ {
		time.Sleep(waitTime)
		// once a day sent a notification as a heartbeat
		if time.Since(LastNotification) >= time.Hour*24 {
			notify(fmt.Sprintf("Test iteration %d starting.", iter))
		}
		// report on the previous iteration's encryption-at-rest initialisation/disablement, if it failed, regardless
		// of whether the iteration itself succeeded or failed
		checkEncryptionNotification()
		waitTime = _ITERATION_INTERVAL
		DataFiles = nil
		DB = nil
		Queries = nil
		// load the config every time so that changes are dynamically picked up
		// merge the listed configuration files, in order
		c := make(map[string]any, 5)
		for _, cf := range configFiles {
			var err error
			c, err = loadConfig(c, cf)
			if c == nil {
				reportRunFailure(iter, "Failed to load config.", err)
				return
			}
		}

		if err := processConfig(c); err != nil {
			reportRunFailure(iter, "Invalid configuration.", err)
			return
		}

		if err := DB.addRandomKeyspaces(); err != nil {
			reportRunFailure(iter, "Failed to add random keyspaces.", err)
			continue
		}

		if err := DB.addJoins(); err != nil {
			reportRunFailure(iter, "Failed to add joins.", err)
			continue
		}

		logging.Debuga(func() string {
			b, _ := json.MarshalIndent(DB, "  ", "  ")
			return "Database:\n" + string(b)
		})

		if err := getQueries(c); err != nil {
			reportRunFailure(iter, "Failed to get queries.", err)
			continue
		}

		logging.Infof("Loaded/generated %d queries.", len(Queries))
		if logging.LogLevel() == logging.DEBUG {
			for i := range Queries {
				logging.Debugf("%s", Queries[i].SQL(""))
			}
		}

		if installServer(c, force) != nil {
			force = true
			continue
		}
		force = false
		if err := configureInstance(c); err != nil {
			reportRunFailure(iter, "Failed to configure the instance.", err)
			continue
		}
		// apply the Query node settings and capture the node quota baseline before any statements are issued
		DB.configureQueryNode()
		captureNodeQuotaBaseline()

		// plan stability issues never fail the iteration - they are included in its report, which is always e-mailed
		var psErrs []any
		usePlanStability := planStabilityThisIteration(c, iter)

		// the previous iteration's plan stability clean-up failed: retry it before this iteration's set-up
		if planStabilityCleanupPending {
			if err := disablePlanStability(); err != nil {
				psErrs = append(psErrs, fmt.Sprintf("Plan stability clean-up from a previous iteration failed again; "+
					"not enabling it for this iteration: %v", err))
				usePlanStability = false
			}
		}

		// determine whether this iteration should run with encryption at rest enabled, and locate/create the key
		// to use if so; failures here never fail the iteration - they are reported by e-mail once it completes
		Encryption = setupEncryptionAtRest(c, iter)

		if DB.createIndexes {
			if err := addAdviseIndexes(); err != nil {
				reportRunFailure(iter, "Failed to advise query.", err)
				continue
			}
		}

		if err := DB.create(); err != nil {
			reportRunFailure(iter, "Failed to create the database.", err)
			continue
		}
		if err := DB.populate(); err != nil {
			reportRunFailure(iter, "Failed to populate the database.", err)
			continue
		}
		logging.Debugf("KV+GSI breathing space...")
		time.Sleep(_INIT_WAIT)
		if err := RunPrepSQL(); err != nil {
			reportRunFailure(iter, "Failed to run the preparatory SQL.", err)
			continue
		}

		// plan stability is only turned on once all set-up (indexes, ADVISE, preparatory SQL) is done, so that only the
		// test statements have their plans persisted; if enabling fails the test is run anyway
		if usePlanStability {
			if err := enablePlanStability(); err != nil {
				psErrs = append(psErrs, err.Error())
			}
		}

		err := RunTest(c)

		// turn plan stability off and clear system:prepareds once the test run completes, successful or not
		if usePlanStability {
			if psErr := disablePlanStability(); psErr != nil {
				psErrs = append(psErrs, psErr.Error())
			}
		}

		if err != nil {
			reportRunFailure(iter, append([]any{"Failed to run the test.", err}, psErrs...)...)
			if strings.Contains(err.Error(), "Interrupted") {
				break
			}
			continue
		}

		logging.Infof("Iteration %v complete.", iter)
		report := psErrs
		for i := range Queries {
			b, _ := json.MarshalIndent(Queries[i], "  ", "  ")
			if Queries[i].reportAsFailed() {
				logging.Errorf("%v", string(b))
				report = append(report, b)
			} else {
				logging.Infof("%v", string(b))
			}
		}

		if err := checkNodeQuotaUsage(); err != nil {
			logging.Errorf("%v", err)
			report = append(report, err.Error())
		}

		if len(report) > 0 {
			reportRunFailure(iter, report...)
		}

		cleanupTempDataFiles()
	}
	checkEncryptionNotification()
	logging.Infof("Test complete.")
	LastNotification = time.Time{} // force final notification always
	notify("Testing complete.")
}

func reportRunFailure(iter uint64, args ...any) {
	logging.Fatalf("Iteration %d failed ======================================================", iter)

	files := make([]string, 10)
	if DB != nil {
		b, _ := json.MarshalIndent(DB, "  ", "  ")
		if f, err := os.Create(path.Join(os.TempDir(), "DB.json")); err == nil {
			if _, err = f.Write(b); err == nil {
				files = append(files, f.Name())
			} else {
				logging.Errorf("Failed to write DB.json: %v", err)
			}
			f.Close()
		} else {
			logging.Errorf("Failed to write DB.json: %v", err)
		}
	}
	files = append(files, DataFiles...)

	cbc, err := runCBCollectInfo()
	if err == nil {
		files = append(files, cbc)
	} else {
		files = append(files, "/opt/couchbase/var/lib/couchbase/logs/query.log")
	}

	cbqr, err := runCBQueryReportGen()
	if err == nil {
		files = append(files, cbqr)
	} else {
		logging.Errorf("Failure when running cbqueryreportgen: %v", err)
	}

	content := make([]any, len(args)+1, len(args)+3)
	content[0] = fmt.Sprintf("Iteration %d failed.", iter)
	copy(content[1:], args)

	// fold in any as-yet-unreported encryption at rest failure for this same iteration, rather than sending a
	// separate e-mail for it
	if Encryption != nil && Encryption.iteration == iter {
		if ec := encryptionFailureContent(); ec != nil {
			content = append(content, ec...)
			Encryption.reported = true
		}
	}

	if len(files) > 0 {
		zip := path.Join(os.TempDir(), fmt.Sprintf("iter_%d_failure_%d.zip", iter, time.Now().Unix()))
		if err := createZip(zip, files...); err != nil {
			logging.Errorf("Failed to create zip of diagnostic data: %v", err)
		} else {
			content = append(content, fmt.Sprintf("Diagnostic data: %s", zip))
			logging.Infof("Diagnostic data gathered in: %s", zip)
			for _, file := range files {
				os.Remove(file)
			}
		}
	}

	// To prevent spamming of test failures, exit if there have been more than 10 failures have occurred too frequently
	exit := false
	if !lastFailure.IsZero() && time.Since(lastFailure) < time.Hour {
		failureCount++
		lastFailure = time.Now()

		if failureCount >= 10 {
			content = append(content, fmt.Sprintf("Combined test exiting after %d failures. Please check the logs and analyze.",
				failureCount))
			exit = true
		}
	} else {
		failureCount = 1
		lastFailure = time.Now()
	}

	notify(content...)

	if exit {
		logging.Fatalf("Combined test exiting after %d failures.", failureCount)
		os.Exit(1)
	}
}

// runs the initial preparatory SQL statements (if any)
func RunPrepSQL() error {
	if len(InitialQueries) == 0 {
		logging.Infof("No preparatory SQL.")
		return nil
	}
	logging.Infof("Running preparatory SQL.")
	for i := range InitialQueries {
		if err := InitialQueries[i].Execute(nil); err != nil {
			return err
		}
	}
	return nil
}

var advreg = regexp.MustCompile(`ON\s+([^\s(]+)\s*\((.*)\)`)

func runAdvise(qry string) error {
	createCov := rand.Intn(10) >= 3
	extractAdvise := func(respBody io.ReadCloser) error {
		dec := json.NewDecoder(respBody)
		tok, err := dec.Token()
		if err != nil {
			return err
		}

		if r, ok := tok.(json.Delim); !ok || r != json.Delim('{') {
			return fmt.Errorf("Unexpected JSON content: missing opening '{'.")
		}

		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return err
			}
			tn, ok := tok.(string)
			if !ok {
				return fmt.Errorf("Invalid type for field name: %T", tn)
			}
			switch tn {
			case "results":
				tok, err = dec.Token()
				if err != nil {
					return err
				}
				if r, ok := tok.(json.Delim); !ok || r != json.Delim('[') {
					return fmt.Errorf("Unexpected JSON content: missing opening '['.")
				}
				nesting := 1
				inrec := false
				rec := 0

				incov := false
				cov := 0
				for {
					if nesting == 0 {
						break
					}

					tok, err = dec.Token()
					if err != nil {
						return fmt.Errorf("JSON decode token failed: (%T) %v", err, err)
					}

					if jd, ok := tok.(json.Delim); ok {
						if jd == json.Delim('{') || jd == json.Delim('[') {
							nesting++
							if inrec {
								rec++
							}

							if incov {
								cov++
							}
						} else if jd == json.Delim('}') || jd == json.Delim(']') {
							// don't have to care about mis-matching closing tokens; Token() will raise an error if invalid/missing
							nesting--
							if inrec {
								rec--
							}

							if incov {
								cov--
							}
						}
						continue
					}

					if rec == 0 {
						inrec = false
					}

					if cov == 0 {
						incov = false
					}

					tn, ok := tok.(string)
					if !ok {
						return fmt.Errorf("Invalid type for field name: %T", tn)
					}
					if tn == "recommended_indexes" { // handles subquery section as well, following the createCov flag again
						inrec = true
					} else if tn == "covering_indexes" { // assumes advise returns  "covering_indexes" and "indexes" sections only
						if inrec {
							incov = true
						}
					} else if tn == "index_statement" {
						tok, err = dec.Token()
						if err != nil {
							return fmt.Errorf("JSON decode token failed: (%T) %v", err, err)
						}
						tn, ok := tok.(string)
						if !ok {
							return fmt.Errorf("Invalid type for index statement: %T", tn)
						}
						if incov {
							if createCov {
								if err := addIndextoKeyspaceFromCreateStmt(tn); err != nil {
									return err
								}
							}
						} else {
							if !createCov {
								if err := addIndextoKeyspaceFromCreateStmt(tn); err != nil {
									return err
								}
							}
						}
					}

				}
			default:
				// all other fields are streamed and discarded
				nesting := 0
				for {
					tok, err = dec.Token()
					if err != nil {
						return fmt.Errorf("JSON decode token failed: (%T) %v", err, err)
					}
					if jd, ok := tok.(json.Delim); ok {
						if jd == json.Delim('{') || jd == json.Delim('[') {
							nesting++
						} else if jd == json.Delim('}') || jd == json.Delim(']') {
							// don't have to care about mis-matching closing tokens; Token() will raise an error if invalid/missing
							nesting--
						}
					}
					if nesting == 0 {
						break
					}
				}
			}
		}
		return nil
	}

	advq := fmt.Sprintf("ADVISE %s", qry)
	err := executeSQLProcessingResults(advq, nil, extractAdvise)
	if err != nil {
		return err
	}
	return nil
}

func addIndextoKeyspaceFromCreateStmt(crtidx string) error {
	m := advreg.FindStringSubmatch(crtidx)
	if m != nil {
		p := parsePath(m[1])
		k := DB.keyspaceByParts(p)
		if k == nil {
			return fmt.Errorf("keyspace in Advisor returned statement not found: %v", k)
		}
		k.addIndex(m[2])
	}
	return nil
}

func addAdviseIndexes() error {
	for i := range Queries {
		// If required, this is the place to add probability of running advise for a query
		qry := Queries[i].SQL("")
		if err := runAdvise(qry); err != nil {
			return err
		}
	}
	return nil
}
