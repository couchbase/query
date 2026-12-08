# Copyright 2024-Present Couchbase, Inc.
#
# Use of this software is governed by the Business Source License included in
# the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
# file, in accordance with the Business Source License, use of this software
# will be governed by the Apache License, Version 2.0, included in the file
# licenses/APL2.txt.

echo "Validating error description information"
TMP=/tmp/$$.ed
# one pass over both files: a grep per error code is slow where starting a process is slow
awk 'FNR == NR { if (/ErrorCode =/ && $1 !~ /_RETIRED|_UNUSED|E_OK/) codes[$1]; next }
     { for (c in codes) if (index($0, c)) delete codes[c] }
     END { for (c in codes) print " - missing description for: " c }' \
  ../errors/codes.go ../errors/messages.go | sort > $TMP
TOT=`wc -l $TMP|awk '{print $1}'`
cat $TMP
rm -f $TMP
echo "Done.  ${TOT} missing description(s)."
echo go build finderr.go
go build finderr.go
