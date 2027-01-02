//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package util

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const _REDACTED_STRING = "****"

// Redact the literal string after the keyword PASSWORD, or all of them. With all, also a word after PASSWORD (the quotes were
// forgotten).
func redactPasswords(statement string, all bool) string {
	var buf strings.Builder
	buf.Grow(len(statement))

	var n int
	var r, pr rune
	quote := utf8.RuneError
	comment := utf8.RuneError
	var escaped, redact bool

	for i := 0; i < len(statement); i += n {
		r, n = utf8.DecodeRuneInString(statement[i:])
		if r == utf8.RuneError {
			// not valid UTF-8, or U+FFFD itself: keep the bytes
			if !redact || quote == utf8.RuneError {
				buf.WriteString(statement[i : i+n])
			}
			escaped = false
			continue
		}
		if escaped {
			if !redact {
				buf.WriteRune(r)
			}
			escaped = false
		} else if comment != utf8.RuneError {
			buf.WriteRune(r)
			if (comment == '/' && r == '/' && pr == '*') || (comment == '-' && (r == '\n' || r == '\r')) {
				comment = utf8.RuneError
			}
			pr = r
		} else if quote != utf8.RuneError {
			if r == '\\' || (r == quote && (r != '"' || redact) && strings.HasPrefix(statement[i+n:], string(r))) {
				// an escaped or doubled quote does not end the string
				escaped = true
				if !redact {
					buf.WriteRune(r)
				}
			} else if r == quote {
				quote = utf8.RuneError
				redact = false
				buf.WriteRune(r)
			} else if !redact {
				buf.WriteRune(r)
			}
		} else if r == '"' || r == '\'' || r == '`' {
			quote = r
			redact = redact || (all && r != '`')
			buf.WriteRune(r)
			if redact {
				buf.WriteString(_REDACTED_STRING)
			}
		} else if len(statement) > i+n &&
			((r == '/' && statement[i+n] == '*') || (r == '-' && statement[i+n] == '-')) {

			buf.WriteString(statement[i : i+2])
			n = 2
			comment = r
			pr = utf8.RuneError
		} else if i+8 < len(statement) && strings.ToLower(statement[i:i+8]) == "password" &&
			!isNameChar(statement[i+8]) && (i == 0 || !isNameChar(statement[i-1])) {
			buf.WriteString(statement[i : i+8])
			i += 7
			redact = true
		} else {
			if redact && !unicode.IsSpace(r) && r != '=' && r != ':' {
				redact = false
				if all && r != '$' && r != '@' && r != '?' {
					// the quotes were forgotten: redact the word
					buf.WriteString(_REDACTED_STRING)
					if w := strings.IndexAny(statement[i:], " \t\r\n'\"`"); w >= 0 {
						n = w
					} else {
						n = len(statement) - i
					}
					continue
				}
			}
			buf.WriteRune(r)
		}
	}
	return buf.String()
}

func isNameChar(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// with white space or comments between the words
var _USER_STATEMENT = regexp.MustCompile(`(?is)\b(create|alter|upsert)(\s|/\*.*?\*/|--[^\r\n]*)+user\b`)

// the secrets are not only after PASSWORD (e.g. the keys of a cloud provider): all strings are redacted
var _CREDENTIALSTORE_STATEMENT = regexp.MustCompile(`(?is)\b(create|alter)(\s|/\*.*?\*/|--[^\r\n]*)+credentialstore\b`)

// Whether the text has a statement with a password or another secret
func IsSensitiveStatement(statement string) bool {
	return _USER_STATEMENT.MatchString(statement) || _CREDENTIALSTORE_STATEMENT.MatchString(statement)
}

func isSecretType(reqType string) bool {
	switch reqType {
	case "CREATE_USER", "ALTER_USER", "CREATE_CREDENTIALSTORE", "ALTER_CREDENTIALSTORE":
		return true
	}
	return false
}

// Whether a statement of this type has a password or another secret. The text alone may have the words in a string or a comment: it
// is only used if the type does not tell, i.e. not known yet (or the statement can't be parsed), or not that of the user statement.
func IsSensitive(reqType string, statement string) bool {
	if isSecretType(reqType) {
		return true
	}
	switch reqType {
	case "", "PREPARE", "EXPLAIN", "ADVISE", "EXECUTE_FUNCTION":
		return IsSensitiveStatement(statement)
	}
	return false
}

// A user or credential store statement together with its secret, e.g. in a string passed to a function or in the body of a
// function: white space may be escaped (\n), and the secret a separate string. Rather too much than too little.
var _STATEMENT_WITH_SECRET = regexp.MustCompile(`(?is)(\b|\\[nrt])(create|alter|upsert)(\s|\\[nrt]|/\*.*?\*/|--[^\r\n]*)+` +
	`(user\b.*password.*["']|credentialstore\b.*with)`)

// As IsSensitive(), and for the other types whether the text has such a statement with its secret. Not for each request: it
// scans the text.
func IsSensitivePrepared(reqType string, statement string) bool {
	return IsSensitive(reqType, statement) || _STATEMENT_WITH_SECRET.MatchString(statement)
}

// For a prepared statement: which string has the secret is only known for the user statement itself. In others (e.g. EXPLAIN or
// EXECUTE FUNCTION) the statement may be in a string.
func RedactSensitivePrepared(reqType string, statement string) string {
	return RedactSensitiveStatement(statement, !isSecretType(reqType))
}

// For a statement that can't be parsed: a missing quote or a wrong keyword may leave the secret anywhere, so all the text after
// the USER or CREDENTIALSTORE keyword is redacted.
func RedactUnparsedStatement(statement string) string {
	end := -1
	for _, re := range []*regexp.Regexp{_USER_STATEMENT, _CREDENTIALSTORE_STATEMENT} {
		if loc := re.FindStringIndex(statement); loc != nil && (end == -1 || loc[1] < end) {
			end = loc[1]
		}
	}
	if end == -1 {
		return redactPasswords(statement, true)
	} else if strings.TrimSpace(statement[end:]) == "" {
		return statement
	}
	return statement[:end] + " " + _REDACTED_STRING
}

// All strings are redacted with all, and if the text is not that of the user statement (EXECUTE ... USING)
func RedactSensitiveStatement(statement string, all bool) string {
	return redactPasswords(statement, all || !_USER_STATEMENT.MatchString(statement) ||
		_CREDENTIALSTORE_STATEMENT.MatchString(statement))
}
