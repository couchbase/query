#!/bin/bash

# Copyright 2014-Present Couchbase, Inc.
#
# Use of this software is governed by the Business Source License included in
# the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
# file, in accordance with the Business Source License, use of this software
# will be governed by the Apache License, Version 2.0, included in the file
# licenses/APL2.txt.

#
# To build the enterprise version, launch this  AS './build.sh -tags enterprise'
# To build the enterprise version with latest updates, launch this  AS './build.sh -u -tags enterprise'
# Add -cover to build with Go code coverage (go_coverage build tag + go build -cover):
#   1. Build: './build.sh -cover -tags enterprise'
#      needs github.com/couchbase/gocoverage at ../../../../../gocoverage (-s clones and links it)
#   2. Run: export GOCOVERDIR=/tmp/qcov before starting cbq-engine (or cluster_run, so the
#      cbq-engine it spawns inherits it). Counters are flushed every 2 minutes and on
#      SIGTERM/SIGINT; anything since the last flush is lost on SIGKILL.
#   3. Report:
#        go tool covdata percent -i=$GOCOVERDIR [-pkg=github.com/couchbase/query/planner]
#        go tool covdata textfmt -i=$GOCOVERDIR -o /tmp/qcov.out
#        grep -vE '/yaccpar:|\.y:' /tmp/qcov.out > /tmp/qcov1.out   # drop goyacc line directives
#        go tool cover -func=/tmp/qcov1.out
#        go tool cover -html=/tmp/qcov1.out -o /tmp/qcov.html
#   4. Rebuild without -cover ('./build.sh -tags enterprise') to go back to normal binaries
# Add -vuln to run govulncheck on cbq-engine (requires govulncheck in PATH)
#   go install golang.org/x/vuln/cmd/govulncheck@latest
# Add -s to fix standalone build issues. Keep indexer generated files in ~/devbld
# Note standalone build requires libraries from installed server, make sure installed server is
# compatible with source that is being built

DEF_VERSION="local_build"
if [ -f /opt/couchbase/VERSION.txt ]
then
  DEF_VERSION=`head -1 /opt/couchbase/VERSION.txt|sed 's/-.*/-local_build/'`
elif [ -f "/Applications/Couchbase Server.app/Contents/Resources/couchbase-core/VERSION.txt" ]
then
  DEF_VERSION=`head -1 "/Applications/Couchbase Server.app/Contents/Resources/couchbase-core/VERSION.txt"\
    |sed 's/-.*/-local_build/'`
fi

cwd1=`pwd`
PRODUCT_VERSION=${PRODUCT_VERSION:-$DEF_VERSION}
export PRODUCT_VERSION

args=""

enterprise=0
uflag=
sflag=0
fflag=1
vflag=0
vulnflag=0
coverflag=0
tags=
while [ $# -gt 0 ]; do
  case $1 in
    -tags)
      shift
      [[ "$1" == "enterprise" ]] && enterprise=1
      tags="$1,udf_query"
      ;;
    -u) uflag=-u ;;
    -s) sflag=1 ;;
    -S) sflag=2 ;;
    -nofmt) fflag=0 ;;
    -vet) vflag=1 ;;
    -vuln) vulnflag=1 ;;
    -cover) coverflag=1 ;;
    *) args="$args $1" ;;
  esac
  shift
done

if [[ $coverflag != 0 ]]; then
  tags="${tags:+$tags,}go_coverage"
  # via GOFLAGS so that go vet (which rejects -cover) ignores it
  export GOFLAGS="$GOFLAGS -cover"
fi
[[ -n $tags ]] && args="$args -tags $tags"

set -- $args

GIT=`which git`

cbranch=`$GIT rev-parse --abbrev-ref HEAD`
# prefer the tracked upstream; otherwise only follow first parents so that an unpushed
# forward merge doesn't pick up the merged-in branch (e.g. origin/morpheus on totoro)
rbranch=`$GIT rev-parse --abbrev-ref --symbolic-full-name @{u} 2>/dev/null`
if [[ -z $rbranch ]]
then
  rbranch=`$GIT log -n 25 --first-parent --pretty=format:"%D"|\
    awk '/->/&&NF>=4{p=$4;exit}!/->/&&NF>0{p=$1;exit}END{if (length(p)>0) { gsub(",","",p); print p} }'`
fi
defbranch="master"
defbranch2="main"

# Source shared functions
source "$(dirname "$0")/build_util.sh"

function checkout_if_necessary {
  local current=`$GIT rev-parse --abbrev-ref HEAD 2>/dev/null`
  local commit=`$GIT log -n 1 --pretty=format:"%h" 2>/dev/null`

  if [[ -z $current ]]
  then
    # isn't a repo so can't check anything out
    return
  fi

  local report=""
  local res=""
  # if there is no subpath passed in then we'll report errors else remain silent
  report_errors=$1
  shift

  D=`echo ${PWD}|sed -E 's,.*github.com/couchbase/,,;s,.*golang.org,golang.org,'`
  #echo "checkout_if_necessary: [${PWD}] ${D} -> $@"

  while [[ $# > 0 ]]
  do
    branch=$1
    shift
    if [[ $branch == $current ]]
    then
      cmd1="$GIT pull"
      res=`$cmd1 2>&1`
      if [[ $res != "Already up to date." ]]
      then
        echo -e "${report}${D} -> ${cmd1}:\n${res}\n"
      fi
      return
    fi
    if [[ $branch == $commit ]]
    then
      return
    fi
    cmd1="$GIT checkout $branch"
    res=`$cmd1 2>&1`
    if [[ $res =~ "did not match any file" ]]
    then
      # try refreshing the repo
      ($GIT pull 2>/dev/null 1>/dev/null)  # no need to report status
      res=`$cmd1 2>&1`
    fi
    if [[ ! $res =~ "is now at" && ! $res =~ "Switched to a new branch" ]]
    then
      report="${report}${D} -> ${cmd1}:\n${res}\n"
    else
      return  # success
    fi
  done
  if [[ -z $report_errors && -n $report ]]
  then
    echo -e "$report"
    echo
  fi
}

function get_repo {
    local path=$1
    local mcommit=$2
    local subpath=$3
    local scommit=$4
    shift
    shift
    shift
    shift

    #echo "get_repo: $path $mcommit $subpath $scommit $@"

    if [ ! -d $GOPATH/src/$path ]
    then
        if [[ $path =~ "github.com" ]]
        then
            url="git@${path/\//:}.git"
        else
            url="https://${path}.git"
        fi
        $GIT clone $url $GOPATH/src/$path
    fi
    cd $GOPATH/src/$path
    checkout_if_necessary $subpath $mcommit $@
    if [[ $subpath != "" ]]
    then
        if [[ ! -d $subpath ]]
        then
            if [[ $path =~ "github.com" ]]
            then
                url="git@${path/\//:}.git"
            else
                url="https://${path}.git"
            fi
            $GIT clone -b $mcommit $url $subpath
        fi
        (cd $subpath; checkout_if_necessary "" $scommit $@)
    fi
    cd - >> /dev/null
}

function get_path_subpath_commit {
    #echo "get_path_subpath_commit: $@"
    local repo=$1
    local ipath=$2
    local vers=$3
    shift
    shift
    shift

    subpath=`echo $ipath|awk -F/ '{print $NF}'`
    tools=`echo $ipath|awk -F/ '{print $(NF-2)}'`
    if [[ $tools == "tools-common" ]]; then
        tag=`echo $ipath|awk -F/ '{print $(NF-1)}'`
        gpath=`echo $ipath|awk -F/ '{print  $1 "/" $2 "/" $3}'`
        ver=$tag/$vers
        get_repo "$gpath" "$ver" "" "$ver" $ver
        return
    fi

    if [[ $subpath == $repo ]]; then
        subpath=""
        path=$ipath
    else
        path=`echo $ipath|sed -E 's,/[^/]+$,,'`
    fi

    if [[ $vers == "" ]]; then
         commit=$1
    else
         commit=`echo $vers|awk -F- '{print $NF}'`
    fi

    if [[ $subpath != "" ]]; then
         mcommit=$1
    else
         mcommit=$commit
    fi

    get_repo "$path" "$mcommit" "$subpath" "$commit" $@

}


function repo_by_gomod {
    #echo "repo_by_gomod: $@"
    local file=$1
    local repo=$2
    local subbranch=$3
    shift
    shift
    shift

    C=`grep replace $file | grep "../${repo}" | grep -v "module" | grep -v "${repo}-"`
    if [[ -n "$C" ]]
    then
        opath=`echo $C| awk '{print $2}'`
        get_path_subpath_commit "$repo" "$opath" "" $@
    else
        grepo=$repo
        if [[ $subbranch != "" ]]; then
            grepo="${repo}/${subbranch}"
        fi
        C=`grep -w "${grepo}" $file | grep -v module | grep -v replace | grep -v indirect| grep -v "${repo}-"`
        bpath=`echo $repo|awk -F/ '{print $1}'`
        if [ -z "$C" ]; then
            C=`grep -w "${grepo}" $file | grep -v module | grep -v replace | grep indirect| grep -v "${repo}-"`
        fi
        if [[ -z "$C" ]]
        then
            C="github.com/couchbase/${repo} $4"
        fi
        gpath=`echo $C| awk '{print $1}'`
	vers=`echo $C| awk '{print $2}'|awk -F- '{print $NF}'`
	if [[ $@ == "" ]]; then
	     # use go.mod version
             get_path_subpath_commit "$repo" "$gpath" "$vers" "" "$vers"
	else
             get_path_subpath_commit "$repo" "$gpath" "$vers" $@
	fi
    fi
}


function repo_setup {
    repo_by_gomod go.mod query "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod query-ee "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod indexing "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod bhive "" $cbranch $rbranch $defbranch2
    repo_by_gomod go.mod go-couchbase "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod gocbcrypto "" $cbranch $rbranch $defbranch2
    repo_by_gomod go.mod gocoverage "" $cbranch $rbranch $defbranch2
    repo_by_gomod go.mod logstats "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod gomemcached "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod cbauth "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod godbc "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod goutils "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod go_json "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod gometa "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod eventing-ee "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod n1fty "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod regulator "" $cbranch $rbranch $defbranch2
    repo_by_gomod go.mod sigar "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod cbgt "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod cbft "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod hebrew "" $cbranch $rbranch $defbranch
    repo_by_gomod go.mod cbftx "" $cbranch $rbranch $defbranch
}

function DevStandaloneSetup {

    repo_setup

    # go.mod replaces these with ../../../../../<repo>: link $GOPATH/../<repo> to the sibling,
    # when there is one (-s doesn't clone cbftx, which the build doesn't read). -n replaces
    # an existing link instead of following it and creating <repo>/<repo> inside the sibling,
    # as runs before -n did: such a link, recognised by its target, is removed.
    ( dir=`echo $cwd1 |awk -F/ '{print  $(NF-4) "/" $(NF-3) "/" $(NF-2) "/" $(NF-1)}'`;
      cd $GOPATH/..;
      for r in cbgt cbft cbftx hebrew gocoverage
      do
        if [[ -d $dir/$r ]]
        then
          ln -s -f -n $dir/$r $r
          if [[ -L $dir/$r/$r && $(readlink "$dir/$r/$r") == "$dir/$r" ]]
          then
            rm -f "$dir/$r/$r"
          fi
        fi
      done
      cd $cwd1)

    # OpenSSL setup
    OPENSSL_BUILD_DIR="$GOPATH/src/couchbasedeps/openssl"
    if [[ -d ~/devbld ]]; then
        OPENSSL_BUILD_DIR=~/devbld
    fi

    if [[ -d ~/devbld/$OPENSSL_VERSION ]]; then
        if [[ ! -L $GOPATH/src/couchbasedeps/openssl/$OPENSSL_VERSION ]]; then
            mkdir -p "$GOPATH/src/couchbasedeps/openssl"
            ln -s ~/devbld/$OPENSSL_VERSION "$GOPATH/src/couchbasedeps/openssl/$OPENSSL_VERSION"
        fi
    elif [[ ! -d "$GOPATH/src/couchbasedeps/openssl/$OPENSSL_VERSION" ]]; then
        echo -e "OpenSSL $OPENSSL_VERSION not found, downloading and building to $OPENSSL_BUILD_DIR..."
        mkdir -p "$OPENSSL_BUILD_DIR"
        cd "$OPENSSL_BUILD_DIR"
        curl -L https://github.com/openssl/openssl/releases/download/$OPENSSL_VERSION/$OPENSSL_VERSION.tar.gz | tar -xz
        cd $OPENSSL_VERSION
        ./Config --prefix=$PWD/openssl-local --openssldir=$PWD/openssl-local/ssl no-shared
        make build_libs
        cd $cwd1

        if [[ $OPENSSL_BUILD_DIR == ~/devbld ]]; then
            mkdir -p "$GOPATH/src/couchbasedeps/openssl"
            ln -s $OPENSSL_BUILD_DIR/$OPENSSL_VERSION "$GOPATH/src/couchbasedeps/openssl/$OPENSSL_VERSION"
        fi
    fi

    # indexer generated files
    if [[ -f ~/devbld/protoc-gen-go ]]
    then
            ln -sf ~/devbld/protoc-gen-go $GOPATH/bin
	    (cd ../indexing/secondary/protobuf/query; protoc -I. --plugin=protoc-gen-go=$GOPATH/bin/protoc-gen-go query.proto --go_out=. --go_opt=paths=source_relative)
    fi

    if [[ (! -f ../indexing/secondary/protobuf/query/query.pb.go) ]]
    then
        base=
        if [[ -d ~/devbld ]]
        then
            base=~/devbld
        elif [[ -d ~/code/devbld ]]
        then
            base=~/code/devbld
        fi
        if [[ -n "${base}" ]]
        then
            if [[ -f $base/$cbranch.query.pb.go ]]
            then
                cp $base/$cbranch.query.pb.go ../indexing/secondary/protobuf/query/query.pb.go
            elif [[ -f $base/query.pb.go ]]
            then
                cp $base/query.pb.go ../indexing/secondary/protobuf/query/query.pb.go
            fi
        fi
    fi
    # eventing-ee generated files
    if [[ ( ! -L $GOPATH/lib ) ]]; then
    if [[ -d $GOPATH/lib ]]
    then
    rm -rf $GOPATH/lib
    fi
    if [[ "Linux" = `uname` ]]
    then
    ln -s /opt/couchbase/lib $GOPATH/lib
    elif [[ "Darwin" = `uname` ]]
    then
    ln -s "/Applications/Couchbase Server.app/Contents/Resources/couchbase-core/lib" $GOPATH/lib
    fi
    fi
    if [[ ! -f ../eventing-ee/evaluator/impl/gen/parser/dynamic_config_schema.go ]]
    then
         (cd ../eventing-ee/evaluator/impl/gen/convertschema; go run generate.go  ../../parser/dynamic_config_schema.json DynamicConfigSchema ../parser/dynamic_config_schema.go)
    fi
    if [[ ! -f ../eventing-ee/evaluator/impl/v8wrapper/process_manager/gen/flatbuf/payload_generated.h ]]; then
	    (cd ../eventing-ee/evaluator/impl/v8wrapper/process_manager/gen; flatc -c -o flatbuf ../flatbuf/payload.fbs; flatc -g -o . ../flatbuf/payload.fbs)
    fi
}

OPENSSL_VERSION=$(get_openssl_version)

if [[ ( ( ! -d ../../../../../cbft || -h ../../../../../cbft ) && "$GOPATH" != "") || ( $sflag != 0) ]]; then
    if [[ $sflag == 1 ]]; then
        DevStandaloneSetup
    fi
    export CGO_CFLAGS="-I$GOPATH/src/github.com/couchbase/eventing-ee/evaluator/worker/include -I$GOPATH/src/github.com/couchbase/sigar/include -I$GOPATH/src/couchbasedeps/openssl/$OPENSSL_VERSION/include $CGO_FLAGS"
    export CGO_LDFLAGS="-L$GOPATH/lib $CGO_LDFLAGS"
    export LD_LIBRARY_PATH=$GOPATH/lib:${LD_LIBRARY_PATH}
fi

cd $cwd1
echo cd parser/n1ql
cd parser/n1ql
./build.sh $*
cd ../..

if [[ ($fflag != 0) ]]
then
  echo go fmt ./...
  go fmt ./...
  if [[ $enterprise == 1 ]]; then
    (echo go fmt ../query-ee/...; cd ../query-ee; go fmt ./...)
  fi
fi

if [[ ($vflag != 0) ]]
then
  echo go vet $* ./...
  go vet $* ./...
  if [ $? -ne 0 ]
  then
    exit 1
  fi
  if [[ $enterprise == 1 ]]; then
    (echo go vet $* ../query-ee/...; cd ../query-ee; go vet $* ./...)
    if [ $? -ne 0 ]
    then
      exit 1
    fi
  fi
fi

if [[ ($vulnflag != 0) ]]
then
  echo govulncheck $* ./server/cbq-engine/...
  govulncheck $* ./server/cbq-engine/...
  if [ $? -ne 0 ]
  then
    exit 1
  fi
fi

echo cd server/cbq-engine
cd server/cbq-engine
./build.sh $*
if [ $? -ne 0 ]
then
  exit 1
fi
if [[ "Darwin" = `uname` ]]; then
    lpath=`otool -l cbq-engine |grep LC_RPATH -A 2 | grep "/Applications/Couchbase Server.app/Contents/Resources/couchbase-core/lib"`
    if [[ -z "$lpath" ]]; then
       install_name_tool -add_rpath /Applications/Couchbase\ Server.app/Contents/Resources/couchbase-core/lib cbq-engine
    fi
fi
cd ../..

echo cd shell/cbq
cd shell/cbq
./build.sh $*
if [ $? -ne 0 ]
then
  exit 1
fi
cd ../..

echo cd tutorial
cd tutorial
./build.sh $*
if [ $? -ne 0 ]
then
  exit 1
fi
cd ..

echo cd finderr
cd finderr
./build.sh $*
if [ $? -ne 0 ]
then
  exit 1
fi
cd ..

echo go install  $* ./...
go install $* ./...
