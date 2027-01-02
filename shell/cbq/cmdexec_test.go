//  Copyright 2015-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package main

import (
	"bufio"
	"bytes"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/couchbase/godbc/n1ql"
	"github.com/couchbase/query/shell/cbq/command"
	"github.com/couchbase/query/shell/liner"
)

var Server = "http://localhost:8091"

func execline(line string, t *testing.T) {
	var liner, _ = liner.NewLiner(false)
	defer liner.Close()

	var b bytes.Buffer
	w := bufio.NewWriter(&b)
	command.SetOutput(w, true)

	errC, errS := dispatch_command(line, true, liner)
	w.Flush()
	if errC != 0 {
		t.Errorf("Error :: %v, %s", line, command.HandleError(errC, errS))
	} else {
		t.Log("Ran command ", line, " successfully.")
		t.Logf("%s", b.String())
	}
	b.Reset()
}

func TestExecuteInput(t *testing.T) {
	//Test comments
	line := "--This is a comment"
	execline(line, t)

	line = "#This is a comment"
	execline(line, t)

	//Test shell command execution. Also test if command is case insensitive.
	line = "\\Echo \\\\serverversion This is select ()"
	execline(line, t)

}

// This function tests both the n1ql execution function
// and the write helper method to write the output of the
// query. For this test, we will use the dummy bucket shellTest.

func execn1ql(line string, t *testing.T) bool {

	var liner, _ = liner.NewLiner(false)
	defer liner.Close()

	var b bytes.Buffer
	w := bufio.NewWriter(&b)
	command.SetOutput(w, true)

	dBn1ql, err := n1ql.OpenExtended(Server, "test")
	n1ql.SetUsernamePassword("Administrator", "password")
	if err != nil {
		// If the test cannot connect to a server
		// don't execute the TestExecN1QLStmt method.
		testconn := false
		t.Logf("Cannot connect to %v", Server)
		return testconn
	} else {
		//Successfully logged into the server
		//For the case where server url is valid
		//sql.Open will not throw an error. Hence ping
		//the server and see if it returns an error.

		err = dBn1ql.Ping()

		if err != nil {
			testconn := false
			t.Logf("Cannot connect to %v", Server)
			return testconn
		}

		errC, errS := ExecN1QLStmt(line, dBn1ql)
		w.Flush()
		if errC != 0 {
			t.Errorf("Error executing statement : %v", line)
			t.Error(command.HandleError(errC, errS))
		} else {
			t.Log("Ran command ", line, " successfully.")
			t.Logf("%s", b.String())
		}
	}
	b.Reset()
	return true
}

func TestExecN1QLStmt(t *testing.T) {
	//Run the tests against couchbase only if CBSOURCE
	//environment variable is set to true.

	line := "\\SET -scan_consistency REQUEST_PLUS"
	execshell(line, t)

	line = "create primary index on shellTest"
	testconn := execn1ql(line, t)
	if testconn == true {
		t.Log("Testing N1QL statements")

		//test to check output where all values are missing.
		//test for MB-17509
		line = "SELECT feature_name, IFNAN(story_point[2],story_point[1]) as point FROM shellTest ORDER BY feature_name"
		execn1ql(line, t)

		line = "SELECT RAW (feature_name) as point FROM shellTest ORDER BY feature_name"
		execn1ql(line, t)

		line = "SELECT element (feature_name) as point FROM shellTest ORDER BY feature_name"
		execn1ql(line, t)

		//Insert data into shellTest
		line = "insert into shellTest values (\"1\", {\"name\" : \"Mission Peak\" , \"distance\" : 6}), (\"2\", {\"name\" : " +
			"\"Black Mountain\", \"Location\" : \"Santa Clara County\", \"distance\" : 17})"
		execn1ql(line, t)

		//select from bucket where
		line = "Select name, distance from shellTest"
		execn1ql(line, t)

		//upsert data
		line = "upsert into shellTest values (\"1\", {\"name\" : \"Mission Peak\" , \"Location\" : \"Fremont\", " +
			"\"distance\" : 6.5})"
		execn1ql(line, t)

		//query using named and positional parameters
		line = "\\SET -args [6]"
		execshell(line, t)

		line = "\\SET -$max_distance 15"
		execshell(line, t)

		line = "\\echo -$max_distance -args"
		execshell(line, t)

		line = "select * from shellTest where distance > $1 and distance < $max_distance"
		execn1ql(line, t)

		//prepared statement
		line = "prepare test from select * from shellTest where distance > $1 and distance < $max_distance"
		execn1ql(line, t)

		line = "execute test"
		execn1ql(line, t)

		//update
		line = "update shellTest set distance = 10 where name = \"Black Mountain\""
		execn1ql(line, t)

		//See the change in the results
		t.Log("Results change to incorporate update :: ")
		line = "execute test"
		execn1ql(line, t)

		line = "delete from shellTest"
		execn1ql(line, t)

		line = "drop primary index on shellTest"
		execn1ql(line, t)

		//Since the sample.txt file also contain n1ql statements,
		//run this test only if n1ql connection is possible.
		testFileCmd(t)

		//Test executing alias
		serverFlag = Server
		line = "\\\\serverversion"
		execline(line, t)

		//Test a sample N1QL command execution
		line = "select version()"
		execline(line, t)

	}
}

func testFileCmd(t *testing.T) {
	// \SOURCE
	//Also test if command is case insensitive.
	line := "\\SOurCE sample.txt"
	execshell(line, t)

}

func execshell(line string, t *testing.T) {

	var liner, _ = liner.NewLiner(false)
	defer liner.Close()

	var b bytes.Buffer
	w := bufio.NewWriter(&b)
	command.SetOutput(w, true)

	errC, errS := ExecShellCmd(line, liner)
	w.Flush()
	if errC != 0 {
		if strings.HasPrefix(line, "\\Sample") {
			t.Logf("Expected Error :: %v, %s", line, command.HandleError(errC, errS))
		} else {
			t.Errorf("Error :: %v, %s", line, command.HandleError(errC, errS))
		}
	} else {
		if strings.HasPrefix(line, "\\Sample") {
			t.Errorf("Expected error for command %v. It doesnt exist.", line)
		} else {
			t.Log("Ran command ", line, " successfully.")
			t.Logf("%s", b.String())
		}

	}
	b.Reset()
}

func TestExecShellCmd(t *testing.T) {
	//Test shell commands
	// Command doesnt exist.
	line := "\\Sample"
	execshell(line, t)

	// \ALIAS
	line = "\\alias tempcommand select * from `beer-sample`"
	execshell(line, t)

	// \ECHO
	line = "\\ECHO \\\\tempcommand histfile histsize \\\"test\\\""
	execshell(line, t)

}

// MB-77016: spaces in quotes are not changed
func TestTrimSpaceInStr(t *testing.T) {
	for in, expected := range map[string]string{
		`\set  -$code   "AB  12"`:       `\set -$code "AB  12"`,
		`\set -$code "A\"  B"   "C  D"`: `\set -$code "A\"  B" "C  D"`,
		`\set -$code 'AB  12'  1`:       `\set -$code 'AB  12' 1`,
		"\\alias  a  `x  y`  z":         "\\alias a `x  y` z",
		`\echo  it's   a  test`:         `\echo it's a test`,
		`\echo \"a   b\"`:               `\echo \"a b\"`,
		"\\set -$code \"A\t\tB\"":       `\set -$code "A  B"`, // a tab can't be in a JSON string
		`\set -a  [1,   2]`:             `\set -a [1, 2]`,
		`\set -$n "日本  語"   x`:          `\set -$n "日本  語" x`,
	} {
		if res := trimSpaceInStr(in); res != expected {
			t.Errorf("%s: expected %s, got %s", in, expected, res)
		}
	}
}

// Statements in a file are sent complete
func TestReadAndExecStatements(t *testing.T) {
	for _, tc := range []struct{ file, expected string }{
		{"SELECT COUNT(*) AS cnt\nFROM\n  `imx1`;\nSELECT 2;\n", "SELECT COUNT(*) AS cnt\nFROM\n  `imx1`|SELECT 2"}, // MB-77017
		{"SELECT 1\nWHERE type =\n  \"hotel\";\n", "SELECT 1\nWHERE type =\n  \"hotel\""},
		{"SELECT \"a=\\\"b;\\\"\" AS h;\nSELECT 'it\\'s #1;' AS l;\nSELECT 2;", // MB-77025
			"SELECT \"a=\\\"b;\\\"\" AS h|SELECT 'it\\'s #1;' AS l|SELECT 2"},
		{"SELECT 'c:\\\\';\nSELECT 'a''b;';", "SELECT 'c:\\\\'|SELECT 'a''b;'"},
		{"-- one\n/* two; */\n\\ECHO three;\n", "\\ECHO three"}, // MB-77018
		{"-- one\nSELECT 1;\n# two\n\\ECHO x;", "-- one\nSELECT 1|\\ECHO x"},
		{"\\ECHO \\\"hi\\\";\nSELECT 1;\nSELECT 2;\n", "\\ECHO \\\"hi\\\"|SELECT 1|SELECT 2"}, // no escapes in a shell command
		{"-- c\n\\SET -$a \"c:\\\";\nSELECT 1;\n", "\\SET -$a \"c:\\\"|SELECT 1"},
		{"SELECT 1 LIMIT\n5;\nSELECT 2\nFROM\n  t;", "SELECT 1 LIMIT\n5|SELECT 2\nFROM\n  t"}, // one character on the last line
		{"SELECT 1 LIMIT\n5# five\n;\nSELECT 2;", "SELECT 1 LIMIT\n5|SELECT 2"},
		{"SELECT (1 -- c\n);\nSELECT 1\n/* c */;\n", "SELECT (1 -- c\n)|SELECT 1\n/* c */"},
		{"SELECT 1;\nSELECT 23", "SELECT 1|SELECT 23"},          // no newline at the end
		{"SELECT 1;\n\\;\nSELECT 2;\n", "SELECT 1|\\|SELECT 2"}, // runs the collected statements in batch mode
		{"SELECT 1;\n-- c\n \\ ;\n\\", "SELECT 1|\\"},
		{"SELECT a# c\nFROM t;\nSELECT b # c\n# d\nFROM t;", "SELECT a\nFROM t|SELECT b \nFROM t"}, // the newline separates the words
		{"SELECT /* c *//* d */ 1;\nSELECT /* c */* FROM t;\nSELECT 2;", "SELECT /* c *//* d */ 1|SELECT /* c */* FROM t|SELECT 2"},
	} {
		f, err := os.CreateTemp(t.TempDir(), "in")
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(tc.file)
		f.Close()

		var b bytes.Buffer
		w := bufio.NewWriter(&b)
		command.SetOutput(w, true)
		prevFile, prevQuiet, prevNoService := command.FILE_INPUT, command.QUIET, noQueryService
		command.FILE_INPUT, command.QUIET, noQueryService = f.Name(), false, true
		l, _ := liner.NewLiner(false)
		readAndExec(l)
		l.Close()
		command.FILE_INPUT, command.QUIET, noQueryService = prevFile, prevQuiet, prevNoService
		w.Flush()

		for stmt := range strings.SplitSeq(tc.expected, "|") {
			if !strings.Contains("\n"+b.String(), "\n"+stmt+"\n") {
				t.Errorf("%q: expected %q in %q", tc.file, stmt, b.String())
			}
			// a shell command must not be sent with the comments before it
			if strings.HasPrefix(stmt, "\\") && regexp.MustCompile(`(?m)(^--.*|\*/)\n+\\`).MatchString(b.String()) {
				t.Errorf("%q: comment before the command in %q", tc.file, b.String())
			}
		}
	}
}

// A comment that is not followed by a statement is not sent
func TestReadAndExecOnlyComments(t *testing.T) {
	for _, file := range []string{"/* c */\n", "/* c */", "/* c */;\n", "/* c\n d */ \n\n", "/* c */ # d\n", "/* c */# d\n", "-- c\n", "-- c",
		"# c\n", "/* c */ -- d\n", "/* c", "\n \n", ";;\n"} {

		name := t.TempDir() + "/in"
		if err := os.WriteFile(name, []byte(file), 0600); err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		w := bufio.NewWriter(&b)
		command.SetOutput(w, true)
		prevFile, prevQuiet, prevNoService := command.FILE_INPUT, command.QUIET, noQueryService
		command.FILE_INPUT, command.QUIET, noQueryService = name, false, true
		l, _ := liner.NewLiner(false)
		readAndExec(l)
		l.Close()
		command.FILE_INPUT, command.QUIET, noQueryService = prevFile, prevQuiet, prevNoService
		w.Flush()
		if b.Len() != 0 {
			t.Errorf("%q: unexpected output %q", file, b.String())
		}
	}
}

// With -advise comments are removed, but the words around them are not joined
func TestReadAndExecAdvise(t *testing.T) {
	name := t.TempDir() + "/in"
	if err := os.WriteFile(name, []byte("SELECT a/* c */FROM t# d\nWHERE b-- e\n= 1;"), 0600); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	w := bufio.NewWriter(&b)
	command.SetOutput(w, true)
	prevFile, prevQuiet, prevNoService := command.FILE_INPUT, command.QUIET, noQueryService
	prevAdvise, prevInput := adviseFlag, inputFlag
	command.FILE_INPUT, command.QUIET, noQueryService, adviseFlag, inputFlag = name, false, true, true, name
	l, _ := liner.NewLiner(false)
	readAndExec(l)
	l.Close()
	command.FILE_INPUT, command.QUIET, noQueryService = prevFile, prevQuiet, prevNoService
	adviseFlag, inputFlag = prevAdvise, prevInput
	w.Flush()
	if expected := "SELECT a FROM t\nWHERE b\n= 1"; !strings.Contains(b.String(), expected) {
		t.Errorf("expected %q in %q", expected, b.String())
	}
}
