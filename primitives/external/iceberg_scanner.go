//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of the
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package external

import (
	"bytes"
	go_context "context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cloud.google.com/go/storage"
	"database/sql"
	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/extensions"
	"github.com/apache/arrow-go/v18/arrow/ipc"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/arrow-go/v18/parquet"
	pqfile "github.com/apache/arrow-go/v18/parquet/file"
	"github.com/apache/arrow-go/v18/parquet/pqarrow"
	"github.com/apache/iceberg-go"

	"github.com/apache/iceberg-go/catalog"
	"github.com/apache/iceberg-go/catalog/glue"
	"github.com/apache/iceberg-go/catalog/rest"
	icesql "github.com/apache/iceberg-go/catalog/sql"
	iceio "github.com/apache/iceberg-go/io"
	_ "github.com/apache/iceberg-go/io/gocloud" // registers s3/gs/abfs FileIO schemes
	"github.com/apache/iceberg-go/table"
	icebergutils "github.com/apache/iceberg-go/utils"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/couchbase/cbauth"
	"github.com/couchbase/query/extparams"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/util"
	"github.com/iskorotkov/avro/v2/ocf"
	_ "github.com/lib/pq"
	_ "github.com/mattn/go-sqlite3"
	"github.com/scritchley/orc"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	gOption "google.golang.org/api/option"
)

const (
	_ICEBERG_RESULT_CHAN_PER_WORKER   = 100
	_ICEBERG_IDLE_CONNS_PER_HOST_CPUS = 4
)

var (
	_icebergTransportOnce sync.Once
	_icebergHTTPTransport *http.Transport
)

// _icebergIdleConnTimeout controls how long pooled connections to a given
// host (Glue, S3, GCS) are kept alive between queries before being closed,
// so back-to-back queries can reuse a warm connection instead of paying a
// fresh DNS+TCP+TLS handshake. Decoupled from IcebergScanTimeout, which
// governs the per-scan deadline and must not change.
const _icebergIdleConnTimeout = 30 * time.Minute

// icebergTransport returns a shared *http.Transport for all iceberg HTTP calls
// (REST catalogs, S3, GCS). Cloned from http.DefaultTransport with MaxIdleConnsPerHost
// set to 4*NumCPU so concurrent file downloads share idle sockets per endpoint.
// MaxIdleConns (the global cap across all hosts) is uncapped: this pool serves
// several distinct hosts at once (catalog, S3, GCS, ...), each already bounded
// by MaxIdleConnsPerHost, so a global ceiling inherited from
// http.DefaultTransport (100) would just silently clamp the per-host tuning
// above once a handful of hosts are active concurrently, with no benefit.
func icebergTransport() *http.Transport {
	_icebergTransportOnce.Do(func() {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.MaxIdleConnsPerHost = _ICEBERG_IDLE_CONNS_PER_HOST_CPUS * util.NumCPU()
		t.MaxIdleConns = 0
		t.IdleConnTimeout = _icebergIdleConnTimeout
		_icebergHTTPTransport = t
	})
	return _icebergHTTPTransport
}

type Scanner struct {
	catalog           catalog.Catalog
	table             *table.Table
	tableIdent        []string
	tableName         string
	databaseName      string
	snapshotID        *int64
	snapshotAsOf      *int64
	selectedFields    []string
	limit             int64
	filterExpr        iceberg.BooleanExpression
	variantPredicates []variantPredicate // extra row-group pruning for VARIANT sub-paths
	rowMatcher        rowMatcher         // Per-row filter evaluator for the parallel-files path
	awsConfig         *aws.Config
	sourceType        string             // Track which catalog source type we're using
	parallelScans     int                // Scan parallelism override (0 = use default 1)
	collectionCred    *cbauth.Credential // Credential for reading data files
	decimalToDouble   bool               // When true, decimal columns are converted to float64
	temporalToString  bool               // When true, TIMESTAMP/DATE/TIME columns render as ISO-8601 strings instead of raw epoch ints

	filesScanned int64 // Number of data files touched by the scan (atomic)
	bytesRead    int64 // Actual bytes read from storage across all files (atomic); for
	// range-read scans this reflects only the footer + pruned column chunks fetched,
	// not the full file size.
	bytesPlanned int64 // Sum of the touched files' on-disk size (atomic), i.e. what a
	// whole-file read would have transferred. Lets callers report "read X of Y" when
	// range-read pruning fetched less than the full file.

	totalRowGroups int64 // Sum, across all parquet files touched, of each file's row-group count (atomic)
	keptRowGroups  int64 // Sum, across all parquet files touched, of row groups NOT pruned (atomic)
	totalCols      int64 // Leaf column count of the file schema (atomic store; same for every file in a scan)
	selectedCols   int64 // Leaf column count actually projected (atomic store; same for every file in a scan)
}

// FilesScanned returns the number of data files touched by the most recent scan.
func (s *Scanner) FilesScanned() int64 { return atomic.LoadInt64(&s.filesScanned) }

// BytesRead returns the actual bytes read from storage across all files touched by
// the most recent scan. For range-read (column/row-group pruned) scans this is the
// footer + pruned column chunks actually fetched, which can be much smaller than the
// files' total size on disk.
func (s *Scanner) BytesRead() int64 { return atomic.LoadInt64(&s.bytesRead) }

// BytesPlanned returns the total on-disk size of the files touched by the most recent
// scan, i.e. what a whole-file read would have transferred. Compare against BytesRead
// to see how much a range-read scan pruned away.
func (s *Scanner) BytesPlanned() int64 { return atomic.LoadInt64(&s.bytesPlanned) }

// RowGroupStats returns how many of the parquet row groups touched by the most recent
// scan were kept vs. the total across all files (summed), i.e. what row-group pruning
// eliminated. Zero/zero when no parquet files with row-group stats were read.
func (s *Scanner) RowGroupStats() (kept, total int64) {
	return atomic.LoadInt64(&s.keptRowGroups), atomic.LoadInt64(&s.totalRowGroups)
}

// ColumnStats returns how many leaf columns were projected vs. the file schema's total,
// i.e. what column-projection pruning eliminated. Zero/zero when no parquet files were read.
func (s *Scanner) ColumnStats() (selected, total int64) {
	return atomic.LoadInt64(&s.selectedCols), atomic.LoadInt64(&s.totalCols)
}

type ScanOptions struct {
	Database           string
	Table              string
	SnapshotID         *int64
	SnapshotAsOf       *int64
	SelectedFields     []string
	CaseSensitive      bool
	Limit              int64
	AwsConfig          *aws.Config
	FilterExpr         iceberg.BooleanExpression
	VariantPredicates  []variantPredicate // extra row-group pruning for VARIANT sub-paths; see extractVariantPredicates
	SourceType         string
	URI                string
	Warehouse          string
	SigV4SigningRegion string
	SigV4SigningName   string
	Credential         string
	CatalogCred        *cbauth.Credential
	CollectionCred     *cbauth.Credential
	QuotaProjectID     string
	ParallelScans      int  // Scan parallelism override (defaults to 1 if not set)
	DecimalToDouble    bool // When true, Decimal128/256 columns are converted to float64 instead of string
	TemporalToString   bool // When true, TIMESTAMP/DATE/TIME columns render as ISO-8601 strings instead of raw epoch ints
	SQLDialect         string
	Branch             string // Nessie branch/ref; maps to rest.WithPrefix for NESSIE/NESSIE_REST
}

// NewAWSConfig creates an AWS config from credentials and region
// If region is empty, AWS SDK will auto-detect the region (works for AWS_GLUE)
func NewAWSConfig(accessKeyID, secretAccessKey, sessionToken, region string) (*aws.Config, error) {
	if accessKeyID == "" || secretAccessKey == "" {
		return nil, fmt.Errorf("access key ID and secret access key are required")
	}

	// Trim whitespace to prevent "invalid header field value" errors from
	// tokens that contain trailing newlines (common with copy-paste input).
	sessionToken = strings.TrimSpace(sessionToken)

	cfgProvider := credentials.NewStaticCredentialsProvider(accessKeyID, secretAccessKey, sessionToken)

	var cfg aws.Config
	var err error

	sharedHTTPClient := &http.Client{Transport: icebergTransport()}
	if region != "" {
		// Load config with explicit region
		cfg, err = awsconfig.LoadDefaultConfig(go_context.Background(),
			awsconfig.WithCredentialsProvider(cfgProvider),
			awsconfig.WithRegion(region),
			awsconfig.WithHTTPClient(sharedHTTPClient),
		)
	} else {
		// Load config without region (AWS SDK will auto-detect for AWS_GLUE)
		cfg, err = awsconfig.LoadDefaultConfig(go_context.Background(),
			awsconfig.WithCredentialsProvider(cfgProvider),
			awsconfig.WithHTTPClient(sharedHTTPClient),
		)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to load AWS config: %w", err)
	}

	return &cfg, nil
}

// IsAWSSource checks if the source type is AWS-based
func IsAWSSource(source string) bool {
	return source == extparams.CatalogSourceAWSGlue ||
		source == extparams.CatalogSourceAWSGlueRest ||
		source == extparams.CatalogSourceS3Tables
}

// GetAWSConfig creates AWS config from credential for AWS-based sources
// Returns nil config for non-AWS sources
// For AWS_GLUE_REST and S3_TABLES, region is required
// For AWS_GLUE, region is optional (AWS SDK auto-detects)
func GetAWSConfig(source string, cred *cbauth.Credential, sigV4SigningRegion string) (*aws.Config, error) {
	if !IsAWSSource(source) {
		return nil, nil
	}

	if cred == nil || cred.Type != "aws" || cred.AWS == nil {
		return nil, fmt.Errorf("AWS credential not found for source: %s", source)
	}

	awsCreds := cred.AWS
	region := sigV4SigningRegion
	if region == "" {
		region = awsCreds.Region
	}

	// For REST-based sources, region is required
	if (source == extparams.CatalogSourceAWSGlueRest || source == extparams.CatalogSourceS3Tables) && region == "" {
		return nil, fmt.Errorf("AWS region not found in catalog metadata or credential for source: %s", source)
	}

	return NewAWSConfig(awsCreds.AccessKeyID, awsCreds.SecretAccessKey, awsCreds.SessionToken, region)
}

// GetStorageAWSConfig builds an AWS config from the collection (storage) credential.
// Unlike GetAWSConfig it does not gate on IsAWSSource, so it works for any catalog
// source (NESSIE, REST, …) whose underlying storage is S3.
// Returns nil if the credential is not AWS type.
func GetStorageAWSConfig(cred *cbauth.Credential, sigV4SigningRegion string) (*aws.Config, error) {
	if cred == nil || cred.Type != "aws" || cred.AWS == nil {
		return nil, nil
	}
	c := cred.AWS
	region := sigV4SigningRegion
	if region == "" {
		region = c.Region
	}
	return NewAWSConfig(c.AccessKeyID, c.SecretAccessKey, c.SessionToken, region)
}

// biglakeTransport handles BigLake Metastore specifics:
//  1. Uses Google ADC or a provided token source for proper OAuth2 authentication
//  2. Injects X-Goog-User-Project header for GCP quota billing
type biglakeTransport struct {
	base        http.RoundTripper
	projectID   string
	tokenSource oauth2.TokenSource
}

func (t *biglakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	if t.projectID != "" {
		req.Header.Set("X-Goog-User-Project", t.projectID)
	}
	if t.tokenSource != nil {
		token, err := t.tokenSource.Token()
		if err != nil {
			return nil, fmt.Errorf("biglakeTransport: failed to get GCP access token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	}
	return t.base.RoundTrip(req)
}

// basicAuthTransport injects HTTP Basic Authentication on every request.
type basicAuthTransport struct {
	base     http.RoundTripper
	username string
	password string
}

func (t *basicAuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.SetBasicAuth(t.username, t.password)
	return t.base.RoundTrip(req)
}

// noRedirectTransport blocks HTTP redirects on Iceberg REST catalog requests.
// The catalog URI is checked once against the cluster URL allowlist before the
// catalog client is created (see LoadCatalogMetadata); if the client then
// followed a 3xx response, a malicious or compromised catalog server could
// redirect subsequent requests to a host outside that allowlist, bypassing
// the check entirely. iceberg-go's rest.Catalog builds its own *http.Client
// internally and does not expose http.Client.CheckRedirect, so redirects are
// blocked here instead: any 3xx response is turned into an error before it
// can reach the client's built-in redirect-following logic.
type noRedirectTransport struct {
	base http.RoundTripper
}

func (t *noRedirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return resp, err
	}
	loc := resp.Header.Get("Location")
	resp.Body.Close()
	return nil, fmt.Errorf("iceberg REST catalog request to %s was redirected (HTTP %d, Location=%q); redirects are blocked to prevent bypassing the URL allowlist", req.URL, resp.StatusCode, loc)
}

// restNoRedirect wraps base (or the shared iceberg HTTP transport, if base is
// nil) with noRedirectTransport and returns it as a rest.Option. Every
// rest.NewCatalog call site should include this so REST catalog clients never
// silently follow a redirect.
func restNoRedirect(base http.RoundTripper) rest.Option {
	if base == nil {
		base = icebergTransport()
	}
	return rest.WithCustomTransport(&noRedirectTransport{base: base})
}

// metadataFormatVersionTransport normalizes Iceberg REST LoadTable/CommitTable
// responses whose metadata declares format-version 2 while also carrying
// next-row-id, a field the spec reserves for format-version 3. AWS's Iceberg
// REST implementation — observed via both AWS_GLUE_REST (Glue Data Catalog)
// and S3_TABLES, which share the same underlying AWS REST catalog service —
// stamps next-row-id onto tables regardless of the format-version requested
// at create time, which iceberg-go v0.6.0 correctly rejects as spec-invalid
// at parse time. Every other field format-version 3 requires
// (last-sequence-number, sort-orders, partition-specs, last-partition-id,
// ...) is already present and identical between v2 and v3 metadata, so
// bumping the declared version in-flight is a safe, lossless correction
// rather than a workaround. Native AWS_GLUE (glue.NewCatalog, the classic
// Data Catalog API rather than the Iceberg REST protocol) has not shown this
// symptom, so it's left unwired here.
type metadataFormatVersionTransport struct {
	base http.RoundTripper
}

func (t *metadataFormatVersionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.StatusCode != http.StatusOK || resp.Body == nil {
		return resp, err
	}

	body, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	if readErr != nil {
		return resp, readErr
	}

	if fixed, changed := upgradeStaleV2Metadata(body); changed {
		logging.Debugf("iceberg REST %s %s: corrected metadata format-version 2 -> 3 (next-row-id already present)",
			req.Method, req.URL.Path)
		body = fixed
	}

	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Set("Content-Length", fmt.Sprintf("%d", len(body)))

	return resp, nil
}

// upgradeStaleV2Metadata inspects a LoadTable/CommitTable REST response body
// for a top-level "metadata" object with format-version 2 and a non-null
// next-row-id, rewriting format-version to 3 in place. Every other field
// (including large snapshot-id/sequence-number values) is round-tripped as
// json.RawMessage rather than decoded through interface{}, so no numeric
// precision is lost. Any parse failure or shape mismatch leaves body
// untouched and returns changed=false.
func upgradeStaleV2Metadata(body []byte) (fixed []byte, changed bool) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return body, false
	}
	rawMeta, ok := envelope["metadata"]
	if !ok {
		return body, false
	}
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(rawMeta, &meta); err != nil {
		return body, false
	}

	if fv, ok := meta["format-version"]; !ok || strings.TrimSpace(string(fv)) != "2" {
		return body, false
	}
	nextRowID, present := meta["next-row-id"]
	if !present || strings.TrimSpace(string(nextRowID)) == "null" {
		return body, false
	}

	meta["format-version"] = json.RawMessage("3")
	newMeta, err := json.Marshal(meta)
	if err != nil {
		return body, false
	}
	envelope["metadata"] = newMeta

	newBody, err := json.Marshal(envelope)
	if err != nil {
		return body, false
	}
	return newBody, true
}

// iceberg-go FileIO property keys for each storage backend.
const (
	_adlsSharedKeyAccountName = "adls.auth.shared-key.account.name"
	_adlsSharedKeyAccountKey  = "adls.auth.shared-key.account.key"
	_adlsSasTokenPrefix       = "adls.sas-token."
	_s3AccessKeyID            = "s3.access-key-id"
	_s3SecretAccessKey        = "s3.secret-access-key"
	_s3SessionToken           = "s3.session-token"
	_s3Region                 = "s3.region"
	_s3EndpointURL            = "s3.endpoint"
	_s3ForceVirtualAddressing = "s3.force-virtual-addressing"
	_gcsJSONKey               = "gcs.jsonkey"
	_gcsEndpoint              = "gcs.endpoint"
	_azureTokenFetchTimeout   = 30 * time.Second
	_azureADAuthority         = "https://login.microsoftonline.com"
	_azureIMDSEndpoint        = "http://169.254.169.254/metadata/identity/oauth2/token"
)

// restAuthExtras carries source-type-specific overrides that influence catalog auth.
// SigV4SigningRegion / SigV4SigningName let an AWS-credentialed REST catalog target
// a specific AWS service (e.g. "glue" or "s3tables"); QuotaProjectID adds the
// X-Goog-User-Project header on GCP-authenticated catalogs (required by BigLake).
type restAuthExtras struct {
	SigV4SigningRegion string
	SigV4SigningName   string
	QuotaProjectID     string
}

// buildRESTCatalogAuthOpts builds REST catalog options from any supported credential
// type. Used by REST/NESSIE_REST/UNITY_CATALOG so a REST catalog can be fronted by
// any auth scheme — bearer/basic/mTLS (http), Azure AD / Managed Identity OAuth
// bearer, AWS SigV4, or GCP service-account bearer. azureShared and azureSas are
// storage-protocol credentials and are not valid for REST catalog authentication.
func buildRESTCatalogAuthOpts(ctx go_context.Context, cred *cbauth.Credential, uri string, extra restAuthExtras) ([]rest.Option, error) {
	if cred == nil {
		return []rest.Option{restNoRedirect(nil)}, nil
	}
	switch cred.Type {
	case "http":
		return buildNessieHTTPAuthOpts(cred)

	case "azureAd":
		if cred.AzureAD == nil {
			return nil, fmt.Errorf("azureAd credential has no payload")
		}
		p := cred.AzureAD
		if p.TenantID == "" || p.ClientID == "" {
			return nil, fmt.Errorf("azureAd credential requires tenantId and clientId")
		}
		u, err := url.Parse(uri)
		if err != nil || u.Hostname() == "" {
			return nil, fmt.Errorf("invalid catalog URI %q for azureAd scope derivation", uri)
		}
		scope := "https://" + u.Hostname() + "/.default"
		token, err := fetchAzureADTokenForCatalog(p.TenantID, p.ClientID, p.ClientSecret, p.Endpoint, scope)
		if err != nil {
			return nil, err
		}
		logging.Debugf("buildRESTCatalogAuthOpts: Azure AD OAuth bearer (scope=%s)", scope)
		return []rest.Option{rest.WithOAuthToken(token), restNoRedirect(nil)}, nil

	case "azureManaged":
		if cred.AzureManaged == nil {
			return nil, fmt.Errorf("azureManaged credential has no payload")
		}
		p := cred.AzureManaged
		u, err := url.Parse(uri)
		if err != nil || u.Hostname() == "" {
			return nil, fmt.Errorf("invalid catalog URI %q for azureManaged resource derivation", uri)
		}
		resource := "https://" + u.Hostname() + "/"
		token, err := fetchAzureManagedTokenForCatalog(p.ManagedIdentityID, p.Endpoint, resource)
		if err != nil {
			return nil, err
		}
		logging.Debugf("buildRESTCatalogAuthOpts: Azure Managed Identity bearer (resource=%s)", resource)
		return []rest.Option{rest.WithOAuthToken(token), restNoRedirect(nil)}, nil

	case "aws":
		if cred.AWS == nil {
			return nil, fmt.Errorf("aws catalog credential has no payload")
		}
		c := cred.AWS
		region := extra.SigV4SigningRegion
		if region == "" {
			region = c.Region
		}
		cfg, err := NewAWSConfig(c.AccessKeyID, c.SecretAccessKey, c.SessionToken, region)
		if err != nil {
			return nil, fmt.Errorf("failed to build AWS config: %w", err)
		}
		// Default SigV4 lets iceberg-go infer the service from the URL host.
		// A caller can override by specifying SigV4SigningName (e.g. "glue",
		// "s3tables") so the same generic REST type can target service-specific
		// signing endpoints.
		if extra.SigV4SigningName != "" {
			logging.Debugf("buildRESTCatalogAuthOpts: AWS SigV4 (region=%s, service=%s)", region, extra.SigV4SigningName)
			return []rest.Option{rest.WithSigV4RegionSvc(region, extra.SigV4SigningName), rest.WithAwsConfig(*cfg), restNoRedirect(nil)}, nil
		}
		logging.Debugf("buildRESTCatalogAuthOpts: AWS SigV4 (region=%s)", region)
		return []rest.Option{rest.WithSigV4(), rest.WithAwsConfig(*cfg), restNoRedirect(nil)}, nil

	case "gcp":
		if cred.GCP == nil {
			return nil, fmt.Errorf("gcp catalog credential has no payload")
		}
		scopes := []string{"https://www.googleapis.com/auth/cloud-platform"}
		var ts oauth2.TokenSource
		if cred.GCP.AccessKeyID != "" && cred.GCP.SecretAccessKey != "" {
			ts = (&oauth2.Config{
				ClientID:     cred.GCP.AccessKeyID,
				ClientSecret: cred.GCP.SecretAccessKey,
				Endpoint:     google.Endpoint,
				Scopes:       scopes,
			}).TokenSource(ctx, &oauth2.Token{})
		} else {
			creds, err := google.CredentialsFromJSON(ctx, []byte(cred.GCP.JSONCredentials), scopes...)
			if err != nil {
				return nil, fmt.Errorf("failed to parse GCP service-account credential: %w", err)
			}
			if _, err := creds.TokenSource.Token(); err != nil {
				return nil, fmt.Errorf("failed to obtain GCP access token: %w", err)
			}
			ts = creds.TokenSource
		}
		ts = oauth2.ReuseTokenSource(nil, ts)
		logging.Debugf("buildRESTCatalogAuthOpts: GCP OAuth bearer (quotaProjectID=%q)", extra.QuotaProjectID)
		// Use a transport that refreshes the bearer token on each request rather
		// than capturing a single static token (which would expire mid-scan).
		// QuotaProjectID injects X-Goog-User-Project for BigLake-style quota routing.
		return []rest.Option{restNoRedirect(&biglakeTransport{
			base:        icebergTransport(),
			projectID:   extra.QuotaProjectID,
			tokenSource: ts,
		})}, nil

	default:
		return nil, fmt.Errorf("credential type %q is not valid for REST catalog authentication", cred.Type)
	}
}

// buildRESTStorageProps converts a collection credential into iceberg-go FileIO
// property keys (adls.*, s3.*, gcs.*). The returned map is forwarded to the REST
// catalog via rest.WithAdditionalProps so iceberg-go's LoadFSFunc picks up the
// right auth when opening data files. Catalogs that vend credentials (e.g. Unity
// Catalog, Polaris) supply these automatically in LoadTableResponse — these props
// are the fallback for catalogs that do not vend credentials.
func buildRESTStorageProps(cred *cbauth.Credential) (iceberg.Properties, error) {
	if cred == nil {
		return nil, nil
	}
	switch cred.Type {
	case "azureShared":
		if cred.AzureShared == nil {
			return nil, fmt.Errorf("azureShared credential has no payload")
		}
		p := cred.AzureShared
		if p.AccountName == "" || p.AccountKey == "" {
			return nil, fmt.Errorf("azureShared credential requires accountName and accountKey")
		}
		return iceberg.Properties{
			_adlsSharedKeyAccountName: p.AccountName,
			_adlsSharedKeyAccountKey:  p.AccountKey,
		}, nil
	case "azureSas":
		if cred.AzureSAS == nil {
			return nil, fmt.Errorf("azureSas credential has no payload")
		}
		p := cred.AzureSAS
		if p.AccountName == "" || p.SharedAccessSignature == "" {
			return nil, fmt.Errorf("azureSas credential requires accountName and sharedAccessSignature")
		}
		return iceberg.Properties{
			_adlsSasTokenPrefix + p.AccountName: p.SharedAccessSignature,
		}, nil
	case "azureAd", "azureManaged":
		// iceberg-go's createAzureBucket falls through to azidentity.NewDefaultAzureCredential
		// when no shared-key / sas-token / connection-string props are present.
		return nil, nil
	case "aws":
		if cred.AWS == nil {
			return nil, fmt.Errorf("aws credential has no payload")
		}
		c := cred.AWS
		props := iceberg.Properties{
			_s3AccessKeyID:     c.AccessKeyID,
			_s3SecretAccessKey: c.SecretAccessKey,
		}
		if tok := strings.TrimSpace(c.SessionToken); tok != "" {
			props[_s3SessionToken] = tok
		}
		if c.Region != "" {
			props[_s3Region] = c.Region
		}
		if c.Endpoint != "" {
			props[_s3EndpointURL] = c.Endpoint
		}
		return props, nil
	case "gcp":
		if cred.GCP == nil {
			return nil, fmt.Errorf("gcp credential has no payload")
		}
		props := iceberg.Properties{}
		if cred.GCP.JSONCredentials != "" {
			props[_gcsJSONKey] = cred.GCP.JSONCredentials
		}
		if cred.GCP.Endpoint != "" {
			props[_gcsEndpoint] = cred.GCP.Endpoint
		}
		return props, nil
	case "http", "couchbase":
		// Auth-only credential types — not used for storage; return nothing rather than erroring.
		return nil, nil
	default:
		return nil, fmt.Errorf("credential type %q is not a recognized storage credential", cred.Type)
	}
}

// fetchAzureADTokenForCatalog performs the OAuth2 client-credentials flow against
// Azure AD and returns an access token suitable for a Bearer Authorization header.
func fetchAzureADTokenForCatalog(tenantID, clientID, clientSecret, endpoint, scope string) (string, error) {
	authority := _azureADAuthority
	if endpoint != "" {
		authority = strings.TrimRight(endpoint, "/")
	}
	tokenURL := authority + "/" + tenantID + "/oauth2/v2.0/token"

	data := url.Values{
		"grant_type": {"client_credentials"},
		"client_id":  {clientID},
		"scope":      {scope},
	}
	if clientSecret != "" {
		data.Set("client_secret", clientSecret)
	}

	resp, err := (&http.Client{Timeout: _azureTokenFetchTimeout}).PostForm(tokenURL, data)
	if err != nil {
		return "", fmt.Errorf("Azure AD token fetch failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		body, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("Azure AD token endpoint returned HTTP %d: %s", resp.StatusCode, string(body))
	}
	var result struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		ErrorDesc   string `json:"error_description"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("Azure AD token response parse failed: %w", err)
	}
	if result.Error != "" {
		return "", fmt.Errorf("Azure AD token error %q: %s", result.Error, result.ErrorDesc)
	}
	return result.AccessToken, nil
}

// fetchAzureManagedTokenForCatalog acquires an access token from the Azure Instance
// Metadata Service (IMDS) using managed identity, optionally scoped to a specific client ID.
func fetchAzureManagedTokenForCatalog(managedIdentityID, customEndpoint, resource string) (string, error) {
	imdsBase := _azureIMDSEndpoint
	if customEndpoint != "" {
		imdsBase = strings.TrimRight(customEndpoint, "/")
	}
	params := url.Values{
		"api-version": {"2018-02-01"},
		"resource":    {resource},
	}
	if managedIdentityID != "" {
		params.Set("client_id", managedIdentityID)
	}
	req, err := http.NewRequest("GET", imdsBase+"?"+params.Encode(), nil)
	if err != nil {
		return "", fmt.Errorf("Azure Managed Identity IMDS request build failed: %w", err)
	}
	req.Header.Set("Metadata", "true")
	resp, err := (&http.Client{Timeout: _azureTokenFetchTimeout}).Do(req)
	if err != nil {
		return "", fmt.Errorf("Azure Managed Identity IMDS token fetch failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		body, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("Azure Managed Identity IMDS returned HTTP %d: %s", resp.StatusCode, string(body))
	}
	var result struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		ErrorDesc   string `json:"error_description"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("Azure Managed Identity IMDS response parse failed: %w", err)
	}
	if result.Error != "" {
		return "", fmt.Errorf("Azure Managed Identity IMDS error %q: %s", result.Error, result.ErrorDesc)
	}
	return result.AccessToken, nil
}

// sqlDialectFromURI derives the bun SQL dialect and Go driver name from the DSN URI
// enrichRESTCatalogError replaces the opaque ": " error that iceberg-go produces
// when the server returns a non-Iceberg error body (e.g. an AWS auth rejection in
// AWS JSON format). In that case errorResponse.Error() = Type+": "+Message = ": "
// because both fields are empty after JSON decode fails to find the "error" key.
// We unwrap to the sentinel (ErrForbidden / ErrUnauthorized) and add actionable context.
func enrichRESTCatalogError(err error, signingName, region string) error {
	if err.Error() != ": " {
		return err
	}
	hint := fmt.Sprintf("server returned an unrecognized error body (likely an auth/signing rejection) — check credentials, sigv4SigningRegion (%q) and sigv4SigningName (%q)", region, signingName)
	switch {
	case errors.Is(err, rest.ErrForbidden):
		return fmt.Errorf("forbidden: %s", hint)
	case errors.Is(err, rest.ErrUnauthorized):
		return fmt.Errorf("unauthorized: %s", hint)
	default:
		return fmt.Errorf("%s", hint)
	}
}

// scheme. An explicit override dialect (from the sqlDialect catalog parameter) takes
// precedence. Supported: postgres/postgresql → postgres (lib/pq), all else → sqlite
// (mattn/go-sqlite3).
func sqlDialectFromURI(uri, override string) (icesql.SupportedDialect, string, error) {
	if override != "" {
		d := icesql.SupportedDialect(strings.ToLower(override))
		switch d {
		case icesql.Postgres:
			return d, "postgres", nil
		case icesql.SQLite:
			return d, "sqlite3", nil
		default:
			return "", "", fmt.Errorf("unsupported sqlDialect '%s': valid values are postgres, sqlite", override)
		}
	}
	lower := strings.ToLower(uri)
	if strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		return icesql.Postgres, "postgres", nil
	}
	// sqlite: file path, sqlite://, or any non-postgres URI
	return icesql.SQLite, "sqlite3", nil
}

// injectSQLCredentials takes a DSN URI and an optional http/basic credential and
// returns a DSN with username and password injected.  If the credential is nil or
// the URI already carries user-info, the original DSN is returned unchanged.
func injectSQLCredentials(dsn string, cred *cbauth.Credential) (string, error) {
	if cred == nil {
		return dsn, nil
	}
	if cred.Type != "http" || cred.HTTP == nil {
		return "", fmt.Errorf("SQL catalog credential must be type 'http', got '%s'", cred.Type)
	}
	switch strings.ToLower(cred.HTTP.AuthScheme) {
	case "basic":
		// handled below
	case "bearer":
		return "", fmt.Errorf("SQL catalog does not support bearer token auth; use authScheme 'basic'")
	case "mtls":
		return "", fmt.Errorf("SQL catalog mTLS is not yet supported; use authScheme 'basic'")
	default:
		return "", fmt.Errorf("SQL catalog unsupported authScheme '%s'; use 'basic'", cred.HTTP.AuthScheme)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("failed to parse SQL DSN as URL: %w", err)
	}
	// Only inject if the URI doesn't already carry credentials
	if u.User == nil || u.User.Username() == "" {
		u.User = url.UserPassword(cred.HTTP.Username, cred.HTTP.Password)
	}
	return u.String(), nil
}

// buildNessieHTTPAuthOpts converts an HTTP credential into REST catalog options for Nessie.
// Supported auth schemes: "bearer", "basic", "mtls".
func buildNessieHTTPAuthOpts(cred *cbauth.Credential) ([]rest.Option, error) {
	if cred == nil || cred.Type != "http" || cred.HTTP == nil {
		return []rest.Option{restNoRedirect(nil)}, nil
	}
	h := cred.HTTP
	switch strings.ToLower(h.AuthScheme) {
	case "bearer":
		if h.Token == "" {
			return nil, fmt.Errorf("bearer auth scheme requires a non-empty token")
		}
		logging.Debugf("buildNessieHTTPAuthOpts: using bearer token authentication")
		return []rest.Option{rest.WithOAuthToken(h.Token), restNoRedirect(nil)}, nil

	case "basic":
		if h.Username == "" {
			return nil, fmt.Errorf("basic auth scheme requires a non-empty username")
		}
		logging.Debugf("buildNessieHTTPAuthOpts: using basic authentication (user=%s)", h.Username)
		return []rest.Option{restNoRedirect(&basicAuthTransport{
			base:     icebergTransport(),
			username: h.Username,
			password: h.Password,
		})}, nil

	case "mtls":
		tlsCfg, err := buildMTLSTLSConfig(h.Certificate, h.PrivateKey, h.Passphrase, h.RootCertificate, h.SkipVerify)
		if err != nil {
			return nil, fmt.Errorf("failed to build mTLS config: %w", err)
		}
		logging.Debugf("buildNessieHTTPAuthOpts: using mTLS authentication")
		// WithCustomTransport (which restNoRedirect uses) replaces the whole
		// transport, so the TLS config must be built into it directly rather
		// than via rest.WithTLSConfig (NewCatalog rejects setting both).
		return []rest.Option{restNoRedirect(&http.Transport{
			Proxy:           http.ProxyFromEnvironment,
			TLSClientConfig: tlsCfg,
		})}, nil

	default:
		logging.Warnf("buildNessieHTTPAuthOpts: unknown auth scheme '%s', using no authentication", h.AuthScheme)
		return []rest.Option{restNoRedirect(nil)}, nil
	}
}

// buildMTLSTLSConfig constructs a *tls.Config from PEM-encoded content strings.
// Certificate, PrivateKey, and RootCertificate are PEM content (not file paths).
func buildMTLSTLSConfig(certPEM, keyPEM, passphrase, rootCertPEM string, skipVerify bool) (*tls.Config, error) {
	tlsCfg := &tls.Config{InsecureSkipVerify: skipVerify}

	if rootCertPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(rootCertPEM)) {
			return nil, fmt.Errorf("failed to parse root certificate PEM")
		}
		tlsCfg.RootCAs = pool
	}

	if certPEM != "" && keyPEM != "" {
		keyBytes := []byte(keyPEM)
		if passphrase != "" {
			var err error
			keyBytes, err = decryptPEMKey(keyBytes, []byte(passphrase))
			if err != nil {
				return nil, fmt.Errorf("failed to decrypt private key: %w", err)
			}
		}
		cert, err := tls.X509KeyPair([]byte(certPEM), keyBytes)
		if err != nil {
			return nil, fmt.Errorf("failed to load mTLS key pair: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}

	return tlsCfg, nil
}

// decryptPEMKey decrypts a passphrase-protected PEM private key block.
func decryptPEMKey(keyPEM, passphrase []byte) ([]byte, error) {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, fmt.Errorf("failed to decode PEM block from private key")
	}
	//nolint:staticcheck // x509.DecryptPEMBlock is deprecated but still the standard approach
	if !x509.IsEncryptedPEMBlock(block) {
		return keyPEM, nil
	}
	decrypted, err := x509.DecryptPEMBlock(block, passphrase)
	if err != nil {
		return nil, fmt.Errorf("decryption failed: %w", err)
	}
	block.Bytes = decrypted
	block.Headers = nil
	return pem.EncodeToMemory(block), nil
}

func NewScanner(ctx go_context.Context, opts ScanOptions, cat catalog.Catalog) (*Scanner, error) {
	if opts.Database == "" {
		return nil, fmt.Errorf("database name is required")
	}
	if opts.Table == "" {
		return nil, fmt.Errorf("table name is required")
	}

	scanner := &Scanner{
		databaseName:     opts.Database,
		tableName:        opts.Table,
		tableIdent:       catalog.ToIdentifier(opts.Database + "." + opts.Table),
		snapshotID:       opts.SnapshotID,
		snapshotAsOf:     opts.SnapshotAsOf,
		selectedFields:   opts.SelectedFields,
		limit:            opts.Limit,
		awsConfig:        opts.AwsConfig,
		sourceType:       strings.ToUpper(opts.SourceType),
		parallelScans:    opts.ParallelScans,
		collectionCred:   opts.CollectionCred,
		decimalToDouble:  opts.DecimalToDouble,
		temporalToString: opts.TemporalToString,
	}

	if cat == nil {
		awsCfg := opts.AwsConfig
		sourceType := strings.ToUpper(opts.SourceType)
		if awsCfg == nil {
			switch sourceType {
			case "BIGLAKE_METASTORE", "NESSIE", "REST", "NESSIE_REST", "UNITY_CATALOG", "SQL":
			default:
				return nil, fmt.Errorf("AWS config is required for source type '%s'", opts.SourceType)
			}
		}
		var awsCfgVal aws.Config
		if awsCfg != nil {
			awsCfgVal = *awsCfg
		}
		var err error
		cat, err = createCatalog(ctx, opts, awsCfgVal)
		if err != nil {
			return nil, fmt.Errorf("failed to create catalog for source type '%s': %w", opts.SourceType, err)
		}
	}
	scanner.catalog = cat

	if opts.FilterExpr != nil {
		scanner.filterExpr = opts.FilterExpr
		logging.Debugf("Iceberg Scanner: using filter expression for pushdown")
	}
	scanner.variantPredicates = opts.VariantPredicates

	return scanner, nil
}

// createCatalog creates the appropriate iceberg catalog based on source type.
func createCatalog(ctx go_context.Context, opts ScanOptions, awsCfg aws.Config) (catalog.Catalog, error) {
	sourceType := strings.ToUpper(opts.SourceType)

	switch sourceType {
	case "AWS_GLUE", "":
		// Default: use native AWS Glue catalog
		logging.Debugf("createCatalog: creating AWS_GLUE catalog")
		return glue.NewCatalog(glue.WithAwsConfig(awsCfg)), nil

	case "AWS_GLUE_REST":
		// AWS Glue via Iceberg REST protocol with SigV4 signing (service=glue)
		if opts.URI == "" {
			return nil, fmt.Errorf("URI is required for AWS_GLUE_REST source type")
		}
		region := opts.SigV4SigningRegion
		if region == "" {
			region = awsCfg.Region
		}
		var glueRestOpts []rest.Option
		glueRestOpts = append(glueRestOpts,
			rest.WithAwsConfig(awsCfg),
			rest.WithSigV4RegionSvc(region, "glue"),
			restNoRedirect(&metadataFormatVersionTransport{base: icebergTransport()}),
		)
		// Forward storage credentials as iceberg-go FileIO props so that
		// scan.PlanFiles can read manifest files from S3 without falling back
		// to the EC2 IMDS credential chain. AWS Glue REST does not vend storage
		// credentials in LoadTableResponse, so they must be provided here.
		var storageProps iceberg.Properties
		if opts.CollectionCred != nil {
			props, err := buildRESTStorageProps(opts.CollectionCred)
			if err != nil {
				return nil, fmt.Errorf("AWS_GLUE_REST storage credential error: %w", err)
			}
			storageProps = props
		}
		// Force virtual-hosted-style S3 addressing. iceberg-go's S3 FileIO defaults
		// to path-style (s3.<region>.amazonaws.com/<bucket>/<key>), which AWS S3
		// answers with HTTP 301 PermanentRedirect on GetObject for manifest reads.
		// Virtual-hosted style (<bucket>.s3.<region>.amazonaws.com/<key>) is what
		// AWS expects. This prop is honored even when credentials come from the
		// context, since createS3Bucket reads addressing style from props.
		if storageProps == nil {
			storageProps = iceberg.Properties{}
		}
		storageProps[_s3ForceVirtualAddressing] = "true"
		glueRestOpts = append(glueRestOpts, rest.WithAdditionalProps(storageProps))
		logging.Debugf("createCatalog: creating AWS_GLUE_REST catalog, uri=%s, region=%s", opts.URI, region)
		cat, err := rest.NewCatalog(ctx, "glue-rest", opts.URI, glueRestOpts...)
		if err != nil {
			return nil, fmt.Errorf("failed to create AWS_GLUE_REST catalog: %w", err)
		}
		return cat, nil

	case "S3_TABLES":
		// S3 Tables via Iceberg REST protocol with SigV4 signing (service=s3tables)
		if opts.URI == "" {
			return nil, fmt.Errorf("URI is required for S3_TABLES source type")
		}
		region := opts.SigV4SigningRegion
		if region == "" {
			region = awsCfg.Region
		}
		signingName := opts.SigV4SigningName
		if signingName == "" {
			signingName = "s3tables"
		}

		var restOpts []rest.Option
		restOpts = append(restOpts,
			rest.WithAwsConfig(awsCfg),
			rest.WithSigV4RegionSvc(region, signingName),
			restNoRedirect(&metadataFormatVersionTransport{base: icebergTransport()}),
		)
		if opts.Warehouse != "" {
			restOpts = append(restOpts, rest.WithWarehouseLocation(opts.Warehouse))
		}

		logging.Debugf("createCatalog: creating S3_TABLES catalog, uri=%s, region=%s, signingName=%s, warehouse=%s",
			opts.URI, region, signingName, opts.Warehouse)
		cat, err := rest.NewCatalog(ctx, "s3-tables", opts.URI, restOpts...)
		if err != nil {
			return nil, fmt.Errorf("failed to create S3_TABLES catalog: %w", enrichRESTCatalogError(err, signingName, region))
		}
		return cat, nil

	case "BIGLAKE_METASTORE":
		if opts.URI == "" {
			return nil, fmt.Errorf("URI is required for BIGLAKE_METASTORE source type")
		}
		cred := opts.CatalogCred
		if cred == nil || cred.Type != "gcp" || cred.GCP == nil {
			return nil, fmt.Errorf("GCP credential not found in collection")
		}
		// Google BigLake Metastore via Iceberg REST protocol.
		// Authenticates using a service-account JSON credential (from the catalog's
		// attached GCP credential).  A custom transport injects a fresh OAuth2 bearer
		// token and the X-Goog-User-Project quota header on every request.
		var ts oauth2.TokenSource
		scopes := []string{"https://www.googleapis.com/auth/cloud-platform"}

		if cred.GCP.AccessKeyID != "" && cred.GCP.SecretAccessKey != "" {
			ts = (&oauth2.Config{
				ClientID:     cred.GCP.AccessKeyID,
				ClientSecret: cred.GCP.SecretAccessKey,
				Endpoint:     google.Endpoint,
				Scopes:       scopes,
			}).TokenSource(go_context.Background(), &oauth2.Token{})
		} else {
			credential, err := google.CredentialsFromJSON(ctx, []byte(cred.GCP.JSONCredentials), scopes...)
			if err != nil {
				return nil, fmt.Errorf("failed to parse GCP service-account credential: %w", err)
			}

			// Eagerly obtain a token to catch configuration errors before the first
			// catalog request is made (e.g. wrong scopes, invalid JSON key).
			if _, err := credential.TokenSource.Token(); err != nil {
				return nil, fmt.Errorf("failed to obtain GCP access token for BIGLAKE_METASTORE: %w", err)
			}
			ts = credential.TokenSource
		}

		// Wrap the token source so successive calls reuse a cached token until
		// it is close to expiry.
		ts = oauth2.ReuseTokenSource(nil, ts)

		var restOpts []rest.Option
		// biglakeTransport overrides Authorization on each request with a fresh
		// bearer token; do NOT also pass rest.WithOAuthToken because
		// sessionTransport.RoundTrip adds its default headers *before* calling our
		// transport, which would result in two Authorization headers being sent.
		restOpts = append(restOpts, restNoRedirect(&biglakeTransport{
			base:        icebergTransport(),
			projectID:   opts.QuotaProjectID,
			tokenSource: ts,
		}))
		if opts.Warehouse != "" {
			restOpts = append(restOpts, rest.WithWarehouseLocation(opts.Warehouse))
		}

		logging.Debugf("createCatalog: creating BIGLAKE_METASTORE catalog, uri=%s, warehouse=%s, quotaProjectID=%s",
			opts.URI, opts.Warehouse, opts.QuotaProjectID)
		cat, err := rest.NewCatalog(ctx, "biglake-metastore", opts.URI, restOpts...)
		if err != nil {
			return nil, fmt.Errorf("failed to create BIGLAKE_METASTORE catalog: %w", err)
		}
		return cat, nil

	case "NESSIE":
		// Nessie catalog via Iceberg REST protocol
		if opts.URI == "" {
			return nil, fmt.Errorf("URI is required for NESSIE source type")
		}

		// Validate URI format
		if !strings.HasPrefix(opts.URI, "http://") && !strings.HasPrefix(opts.URI, "https://") {
			return nil, fmt.Errorf("NESSIE URI must start with http:// or https://, got: %s", opts.URI)
		}

		var restOpts []rest.Option
		if opts.CatalogCred == nil {
			logging.Debugf("createCatalog: NESSIE using no authentication (public server)")
		}
		authOpts, authErr := buildNessieHTTPAuthOpts(opts.CatalogCred)
		if authErr != nil {
			return nil, fmt.Errorf("NESSIE catalog credential error: %w", authErr)
		}
		restOpts = append(restOpts, authOpts...)

		// Forward storage credentials as iceberg-go FileIO props so that
		// scan.PlanFiles can read manifest files from S3/GCS/ADLS without
		// falling back to the EC2 IMDS credential chain. Nessie does not vend
		// credentials in LoadTableResponse, so they must be provided here.
		if opts.CollectionCred != nil {
			props, err := buildRESTStorageProps(opts.CollectionCred)
			if err != nil {
				return nil, fmt.Errorf("NESSIE storage credential error: %w", err)
			}
			if len(props) > 0 {
				restOpts = append(restOpts, rest.WithAdditionalProps(props))
			}
		}

		// Warehouse is stored in the catalog definition (S3/GCS/ADLS storage root) but
		// must not be forwarded to Nessie's /v1/config endpoint — Nessie looks up warehouses
		// by pre-registered names, not by URI, and rejects unknown values with
		// "IllegalStateException: Warehouse '<uri>' is not known".

		if opts.Branch != "" {
			restOpts = append(restOpts, rest.WithPrefix(opts.Branch))
		}

		logging.Debugf("createCatalog: creating NESSIE catalog, uri=%s, warehouse=%s, branch=%s", opts.URI, opts.Warehouse, opts.Branch)

		// Add panic recovery in case there's a panic in rest.NewCatalog
		var cat catalog.Catalog
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					logging.Errorf("createCatalog: NESSIE catalog creation panicked: %v", r)
					err = fmt.Errorf("catalog creation panicked: %v", r)
				}
			}()
			cat, err = rest.NewCatalog(ctx, "nessie", opts.URI, restOpts...)
		}()

		if err != nil {
			logging.Errorf("createCatalog: NESSIE catalog creation failed - error type: %T, error value: %+v, error string: '%s'", err, err, err.Error())

			// Try to extract more info from REST error
			if restErr, ok := err.(interface{ Error() string }); ok {
				logging.Errorf("createCatalog: NESSIE REST error details: %s", restErr.Error())
			}

			// Check if this might be a wrong endpoint error
			if err.Error() == ": " || err.Error() == "" {
				logging.Errorf("createCatalog: Empty error suggests wrong API endpoint. Nessie Iceberg REST API is usually at '/iceberg' not '/api/v2'")
				logging.Errorf("createCatalog: Try changing URI from '%s' to 'http://localhost:19120/iceberg'", opts.URI)
			}

			return nil, fmt.Errorf("failed to create NESSIE catalog: %w", err)
		}
		logging.Debugf("createCatalog: NESSIE catalog created successfully")
		return cat, nil

	case "REST", "NESSIE_REST", "UNITY_CATALOG":
		// Generic Iceberg REST catalog. REST is the canonical name; NESSIE_REST
		// and UNITY_CATALOG are accepted aliases that share this implementation.
		// Catalog auth supports http (bearer/basic/mTLS), Azure AD, Azure
		// Managed Identity, AWS SigV4, and GCP OAuth. Optional sigv4SigningName
		// and quotaProjectId let a generic REST source substitute for the more
		// specialized AWS_GLUE_REST / S3_TABLES / BIGLAKE_METASTORE presets.
		// Storage credentials (collection cred) are forwarded as iceberg-go
		// FileIO props (adls.* / s3.* / gcs.*) as a fallback for catalogs that
		// don't vend credentials in LoadTableResponse.
		if opts.URI == "" {
			return nil, fmt.Errorf("URI is required for %s source type", opts.SourceType)
		}

		var restOpts []rest.Option
		authOpts, err := buildRESTCatalogAuthOpts(ctx, opts.CatalogCred, opts.URI, restAuthExtras{
			SigV4SigningRegion: opts.SigV4SigningRegion,
			SigV4SigningName:   opts.SigV4SigningName,
			QuotaProjectID:     opts.QuotaProjectID,
		})
		if err != nil {
			return nil, fmt.Errorf("%s catalog credential error: %w", opts.SourceType, err)
		}
		if authOpts != nil {
			restOpts = append(restOpts, authOpts...)
		}

		if opts.CollectionCred != nil {
			props, err := buildRESTStorageProps(opts.CollectionCred)
			if err != nil {
				return nil, fmt.Errorf("%s storage credential error: %w", opts.SourceType, err)
			}
			if len(props) > 0 {
				restOpts = append(restOpts, rest.WithAdditionalProps(props))
			}
		}

		// For pure REST and non-Nessie endpoints pass the warehouse through; for
		// NESSIE_REST the warehouse is stored in the catalog definition but must not be
		// forwarded — Nessie's /v1/config endpoint rejects S3 URIs as warehouse values.
		if opts.Warehouse != "" && sourceType != "NESSIE_REST" {
			restOpts = append(restOpts, rest.WithWarehouseLocation(opts.Warehouse))
		}

		if opts.Branch != "" && (sourceType == "NESSIE_REST") {
			restOpts = append(restOpts, rest.WithPrefix(opts.Branch))
		}

		// The catalog name is just a label iceberg-go uses for logging; preserve
		// the user's chosen alias so logs reflect intent.
		catName := "rest"
		switch sourceType {
		case "NESSIE_REST":
			catName = "nessie-rest"
		case "UNITY_CATALOG":
			catName = "unity-catalog"
		}
		logging.Debugf("createCatalog: creating %s catalog, uri=%s", opts.SourceType, opts.URI)
		cat, err := rest.NewCatalog(ctx, catName, opts.URI, restOpts...)
		if err != nil {
			return nil, fmt.Errorf("failed to create %s catalog: %w", opts.SourceType, err)
		}
		return cat, nil

	case "SQL":
		if opts.URI == "" {
			return nil, fmt.Errorf("URI (DSN connection string) is required for SQL source type")
		}
		dialect, driver, err := sqlDialectFromURI(opts.URI, opts.SQLDialect)
		if err != nil {
			return nil, err
		}
		dsn, err := injectSQLCredentials(opts.URI, opts.CatalogCred)
		if err != nil {
			return nil, fmt.Errorf("SQL catalog credential error: %w", err)
		}
		logging.Debugf("createCatalog: creating SQL catalog, dialect=%s", dialect)
		db, err := sql.Open(driver, dsn)
		if err != nil {
			return nil, fmt.Errorf("failed to open SQL connection for SQL catalog: %w", err)
		}
		cat, err := icesql.NewCatalog("sql", db, dialect, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to create SQL catalog: %w", err)
		}
		return cat, nil

	default:
		return nil, fmt.Errorf("unsupported source type: '%s'", opts.SourceType)
	}
}

func (s *Scanner) LoadTable(ctx go_context.Context) error {
	if s.catalog == nil {
		return fmt.Errorf("catalog not initialized")
	}

	// Use identifier slice as expected by iceberg-go
	tbl, err := s.catalog.LoadTable(ctx, s.tableIdent)
	if err != nil {
		if strings.Contains(err.Error(), "Lake Formation") {
			return fmt.Errorf("failed to load table %s.%s: insufficient Lake Formation permissions — "+
				"run: aws lakeformation grant-permissions --principal DataLakePrincipalIdentifier=<role-arn> "+
				"--permissions SELECT --resource '{\"Table\":{\"DatabaseName\":\"%s\",\"Name\":\"%s\"}}' "+
				"and ensure the IAM role has lakeformation:GetDataAccess: %w",
				s.databaseName, s.tableName, s.databaseName, s.tableName, err)
		}
		return fmt.Errorf("failed to load table %s.%s: %w", s.databaseName, s.tableName, err)
	}

	s.table = tbl

	// Log table info for debugging
	if s.table != nil {
		snapshot := s.table.CurrentSnapshot()
		if snapshot != nil {
			logging.Debugf("Iceberg table %s.%s loaded - current snapshot: %d, location: %s",
				s.databaseName, s.tableName, snapshot.SnapshotID, snapshot.ManifestList)
		} else {
			logging.Warnf("Iceberg table %s.%s loaded but has no current snapshot",
				s.databaseName, s.tableName)
		}
	}

	return nil
}

func (s *Scanner) Scan(ctx go_context.Context) (*table.Scan, error) {
	if s.table == nil {
		return nil, fmt.Errorf("table not loaded, call LoadTable first")
	}

	// Log table metadata to understand the structure
	metadata := s.table.Metadata()
	logging.Debugf("Iceberg Table Metadata: format_version=%d, table_uuid=%s",
		metadata.Version(), metadata.TableUUID())

	if snapshot := metadata.CurrentSnapshot(); snapshot != nil {
		logging.Debugf("Iceberg Current Snapshot: id=%d, manifest_list=%s",
			snapshot.SnapshotID, snapshot.ManifestList)

		if summary := snapshot.Summary; summary != nil {
			logging.Debugf("Iceberg Snapshot Summary: operation=%s, properties=%v",
				summary.Operation, summary.Properties)
		}
	} else {
		logging.Debugf("Iceberg Table: no current snapshot")
	}

	// Create scan object from table with appropriate options
	var opts []table.ScanOption

	opts = append(opts, table.WitMaxConcurrency(s.parallelScans))

	logging.Debugf("Iceberg scan options - Database: %s, Table: %s", s.databaseName, s.tableName)

	if s.filterExpr != nil {
		safeExpr := stripInvalidPredicates(s.table.Schema(), s.filterExpr, true)
		if _, isTrue := safeExpr.(iceberg.AlwaysTrue); !isTrue {
			logging.Debugf("Iceberg scan: applying row filter pushdown: %v", safeExpr)
			opts = append(opts, table.WithRowFilter(safeExpr))
		} else {
			logging.Debugf("Iceberg scan: all filters reference unknown schema fields, skipping pushdown")
		}
	}

	if s.snapshotID != nil {
		logging.Debugf("Iceberg scan with snapshot ID: %d", *s.snapshotID)
		opts = append(opts, table.WithSnapshotID(*s.snapshotID))
	}

	if s.snapshotAsOf != nil {
		// Convert timestamp to readable format
		timestamp := *s.snapshotAsOf
		logging.Debugf("Iceberg scan with snapshot as of timestamp: %d", timestamp)
		opts = append(opts, table.WithSnapshotAsOf(timestamp))
	}

	if s.limit > 0 {
		logging.Debugf("Iceberg scan with limit: %d", s.limit)
		opts = append(opts, table.WithLimit(s.limit))
	}

	scanObj := s.table.Scan(opts...)
	logging.Debugf("Iceberg Scan object created successfully for table %s.%s", s.databaseName, s.tableName)

	return scanObj, nil
}

// extractTopLevelParents extracts the top-level parent field names from projection paths.
// For example: ["x.y.z", "y1.z", "a.b", "c", "`address`.`city`"] -> {"x", "y1", "a", "c", "address"}
// This allows Arrow to filter at the parent column level while ObjectPopulate handles
// fine-grained nested field filtering.
//
// Note: This function is defined in the iceberg package, but it uses parseDottedPath
// from the value package. To avoid circular dependencies, we duplicate the parsing logic here.
func extractTopLevelParents(fields []string) []string {
	parents := make(map[string]bool)

	for _, field := range fields {
		if field == "" {
			continue
		}

		// Parse the dotted path to extract the first segment (top-level parent)
		// We need to handle backtick-quoted identifiers like `address`.`city`
		segments := parseDottedPathForExtract(field)
		if len(segments) == 0 {
			continue
		}

		// The first segment is the top-level parent column
		parents[segments[0]] = true
	}

	result := make([]string, 0, len(parents))
	for parent := range parents {
		result = append(result, parent)
	}

	return result
}

// parseDottedPathForExtract parses a dotted notation string into field segments,
// properly handling backticks. This is a simplified version of parseDottedPath
// to avoid circular dependency with the value package.
func parseDottedPathForExtract(path string) []string {
	if path == "" {
		return []string{}
	}

	var segments []string
	var currentSegment strings.Builder
	inBacktick := false
	escapeNext := false

	for i := 0; i < len(path); i++ {
		c := path[i]

		if escapeNext {
			currentSegment.WriteByte(c)
			escapeNext = false
			continue
		}

		if c == '\\' && inBacktick {
			escapeNext = true
			continue
		}

		if c == '`' {
			if inBacktick {
				// Closing backtick
				if currentSegment.Len() > 0 || (i > 0 && path[i-1] == '`') {
					segments = append(segments, currentSegment.String())
					currentSegment.Reset()
				}
				inBacktick = false
			} else {
				// Opening backtick
				if currentSegment.Len() > 0 {
					segments = append(segments, currentSegment.String())
					currentSegment.Reset()
				}
				inBacktick = true
			}
		} else if c == '.' && !inBacktick {
			// Dot outside of backticks is a separator
			if currentSegment.Len() > 0 {
				segments = append(segments, currentSegment.String())
				currentSegment.Reset()
			}
		} else {
			currentSegment.WriteByte(c)
		}
	}

	// Handle any remaining content
	if inBacktick {
		segments = append(segments, currentSegment.String())
	} else if currentSegment.Len() > 0 {
		segments = append(segments, currentSegment.String())
	}

	return segments
}

// CreateReader creates a reader for iterating over scan results
func (s *Scanner) CreateReader(ctx go_context.Context) (*Reader, error) {
	if s.table == nil {
		return nil, fmt.Errorf("table not loaded, call LoadTable first")
	}

	scan, err := s.Scan(ctx)
	if err != nil {
		return nil, err
	}

	// Record planned file count/size for observability. This path reads whole files
	// via ToArrowRecords (no range-read pruning), so planned size approximates actual
	// bytes read. Best-effort: a planning failure here doesn't block the actual scan.
	if fileTasks, ferr := planFilesWithRecovery(scan, ctx); ferr == nil {
		atomic.AddInt64(&s.filesScanned, int64(len(fileTasks)))
		for _, task := range fileTasks {
			sz := task.File.FileSizeBytes()
			atomic.AddInt64(&s.bytesRead, sz)
			atomic.AddInt64(&s.bytesPlanned, sz)
		}
	} else {
		logging.Debugf("Iceberg CreateReader: failed to plan files for stats: %v", ferr)
	}

	reader, err := NewReader(ctx, scan)
	if err != nil {
		return nil, err
	}

	if s.decimalToDouble {
		reader.SetDecimalToDouble(true)
	}
	if s.temporalToString {
		reader.SetTemporalToString(true)
	}

	// Set column filter if selectedFields is specified
	if len(s.selectedFields) > 0 {
		// Extract top-level parent columns from projection paths
		parents := extractTopLevelParents(s.selectedFields)

		if len(parents) > 0 {
			// Build a field set for fast lookup
			fieldSet := make(map[string]bool, len(parents))
			for _, parent := range parents {
				fieldSet[parent] = true
			}

			reader.SetColumnFilter(func(fieldName string) bool {
				return fieldSet[fieldName]
			})

			logging.Debugf("Iceberg CreateReader: set column filter for %d parent columns from %d projection fields: parents=%v, projections=%v",
				len(parents), len(s.selectedFields), parents, s.selectedFields)
		} else {
			logging.Warnf("Iceberg CreateReader: selectedFields specified but no parent columns extracted, reading all columns")
		}
	}

	return reader, nil
}

// schemaStripVisitor rewrites a filter expression by replacing each leaf predicate
// that references a column absent from the Iceberg schema with AlwaysTrue.
// Valid predicates are kept unchanged; AND/OR/NOT structure is preserved.
type schemaStripVisitor struct {
	schema        *iceberg.Schema
	caseSensitive bool
}

func (v *schemaStripVisitor) VisitTrue() iceberg.BooleanExpression  { return iceberg.AlwaysTrue{} }
func (v *schemaStripVisitor) VisitFalse() iceberg.BooleanExpression { return iceberg.AlwaysFalse{} }
func (v *schemaStripVisitor) VisitNot(child iceberg.BooleanExpression) iceberg.BooleanExpression {
	// AlwaysTrue means the child predicate was stripped (unknown column).
	// NOT(AlwaysTrue) via iceberg.NewNot would return AlwaysFalse, which would
	// incorrectly eliminate every row. Return AlwaysTrue so no pruning occurs.
	if _, ok := child.(iceberg.AlwaysTrue); ok {
		return iceberg.AlwaysTrue{}
	}
	return iceberg.NewNot(child)
}
func (v *schemaStripVisitor) VisitAnd(left, right iceberg.BooleanExpression) iceberg.BooleanExpression {
	return iceberg.NewAnd(left, right)
}
func (v *schemaStripVisitor) VisitOr(left, right iceberg.BooleanExpression) iceberg.BooleanExpression {
	return iceberg.NewOr(left, right)
}
func (v *schemaStripVisitor) VisitUnbound(pred iceberg.UnboundPredicate) iceberg.BooleanExpression {
	if _, err := iceberg.BindExpr(v.schema, pred, v.caseSensitive); err != nil {
		logging.Warnf("Iceberg scan: dropping filter %v — column not in schema: %v", pred, err)
		return iceberg.AlwaysTrue{}
	}
	return pred
}
func (v *schemaStripVisitor) VisitBound(pred iceberg.BoundPredicate) iceberg.BooleanExpression {
	return pred
}

// stripInvalidPredicates returns a copy of expr with any leaf predicates that
// reference schema-unknown columns replaced by AlwaysTrue.
func stripInvalidPredicates(schema *iceberg.Schema, expr iceberg.BooleanExpression, caseSensitive bool) iceberg.BooleanExpression {
	result, err := iceberg.VisitExpr(expr, &schemaStripVisitor{schema: schema, caseSensitive: caseSensitive})
	if err != nil {
		logging.Warnf("Iceberg scan: error stripping invalid predicates: %v, skipping pushdown", err)
		return iceberg.AlwaysTrue{}
	}
	return result
}

// ensureRowMatcher builds the per-row filter evaluator used by the parallel-files
// scan path. The parallel-files path reads raw data files directly and bypasses
// iceberg-go's ToArrowRecords() filtering, so without this evaluator pushed-down
// filters only prune files/row-groups — a row group that survives that pruning
// would otherwise emit every row unfiltered, even ones that don't match. Combines
// the existing Iceberg-schema-bound matcher (from s.filterExpr, when it binds) with
// a VARIANT sub-path matcher (from s.variantPredicates, which never binds there --
// see buildVariantRowMatcher) into a single s.rowMatcher that requires both.
// Idempotent; safe to call after the table is loaded.
func (s *Scanner) ensureRowMatcher() {
	if s.rowMatcher != nil {
		return
	}
	if s.filterExpr == nil && len(s.variantPredicates) == 0 {
		return
	}

	var schemaMatcher rowMatcher
	if s.filterExpr != nil && s.table != nil {
		safe := stripInvalidPredicates(s.table.Schema(), s.filterExpr, true)
		m, err := buildRowMatcher(s.table.Schema(), safe)
		if err != nil {
			logging.Warnf("Iceberg scan: could not build row matcher, parallel-files path will skip row filtering: %v", err)
		} else {
			schemaMatcher = m
		}
	}
	variantMatcher := buildVariantRowMatcher(s.variantPredicates)

	switch {
	case schemaMatcher == nil && variantMatcher == nil:
		return
	case schemaMatcher == nil:
		s.rowMatcher = variantMatcher
	case variantMatcher == nil:
		s.rowMatcher = schemaMatcher
	default:
		s.rowMatcher = func(row map[string]any) bool {
			return schemaMatcher(row) && variantMatcher(row)
		}
	}
}

// emitRow applies the per-row filter (if any) and sends the row to resultChan.
// Returns false if the context was cancelled. The parallel-files stream functions
// use this to enforce filter pushdown that iceberg-go would apply via ToArrowRecords.
func (s *Scanner) emitRow(ctx go_context.Context, resultChan chan<- map[string]any, row map[string]any) bool {
	if s.rowMatcher != nil && !s.rowMatcher(row) {
		return true
	}
	select {
	case resultChan <- row:
		return true
	case <-ctx.Done():
		return false
	}
}

// recoverScanPanic must be deferred in every scan goroutine: a recover in a
// parent goroutine does not catch a panic in a child, so a decoder panic on a
// malformed data file would otherwise crash cbq-engine instead of failing the query.
func recoverScanPanic(where string, errorChan chan<- error) {
	if r := recover(); r != nil {
		logging.Stackf(logging.SEVERE, "%s: panic: %v", where, r)
		sendScanError(errorChan, fmt.Errorf("iceberg scan panic: %v", r))
	}
}

// sendScanError does not block: errorChan has room for one error, and the
// consumer stops the scan on the first one it reads.
func sendScanError(errorChan chan<- error, err error) {
	select {
	case errorChan <- err:
	default:
	}
}

// planFilesWithRecovery calls scan.PlanFiles catching any panic from iceberg-go (e.g. when a
// filter references a column that is not in the partition spec).
func planFilesWithRecovery(scan *table.Scan, ctx go_context.Context) (fileTasks []table.FileScanTask, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("iceberg PlanFiles panic: %v", r)
		}
	}()
	fileTasks, err = scan.PlanFiles(ctx)
	return
}

// CountRows answers COUNT(*) from manifest metadata alone: PlanFiles reads only the
// manifest list/manifests for the snapshot, not any Parquet/Avro/ORC data, and each
// planned file's record count comes straight from its manifest entry.
//
// This is summed unconditionally, including files with associated delete entries,
// which matches the current row-streaming scan path: neither applies
// position/equality deletes today (see FileScanTask.DeleteFiles), so this stays
// consistent with what SELECT * currently returns. If delete-file support is added
// to the streaming path, this must be updated in tandem or it will overcount.
func (s *Scanner) CountRows(ctx go_context.Context) (int64, error) {
	scan, err := s.Scan(ctx)
	if err != nil {
		return 0, err
	}
	tasks, err := planFilesWithRecovery(scan, ctx)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, task := range tasks {
		total += task.File.Count()
	}
	return total, nil
}

// ScanAndConvertWithPlanFiles plans the scan's data files once and reads them through
// iceberg-go's ReadTasks. ScanAndConvertStream uses it for multi-file NESSIE, REST,
// NESSIE_REST and UNITY_CATALOG scans without a storage collection credential.
func (s *Scanner) ScanAndConvertWithPlanFiles(ctx go_context.Context) (<-chan map[string]any, <-chan error) {
	logging.Debugf("Iceberg ScanAndConvertWithPlanFiles: starting NESSIE multi-file scan for %s.%s", s.databaseName, s.tableName)

	scan, err := s.Scan(ctx)
	if err != nil {
		logging.Errorf("Iceberg ScanAndConvertWithPlanFiles: failed to create scan: %v", err)
		resultChan := make(chan map[string]any)
		errorChan := make(chan error, 1)
		errorChan <- err
		close(resultChan)
		close(errorChan)
		return resultChan, errorChan
	}

	// Get all data files for this table
	fileTasks, err := planFilesWithRecovery(scan, ctx)
	if err != nil {
		logging.Errorf("Iceberg ScanAndConvertWithPlanFiles: failed to plan files: %v", err)
		resultChan := make(chan map[string]any)
		errorChan := make(chan error, 1)
		errorChan <- err
		close(resultChan)
		close(errorChan)
		return resultChan, errorChan
	}

	logging.Debugf("Iceberg ScanAndConvertWithPlanFiles: NESSIE catalog planned %d data files", len(fileTasks))

	// This path reads each planned file in full via ReadTasks (no range-read
	// pruning), so the planned file sizes are the actual bytes read.
	atomic.AddInt64(&s.filesScanned, int64(len(fileTasks)))
	for _, task := range fileTasks {
		sz := task.File.FileSizeBytes()
		atomic.AddInt64(&s.bytesRead, sz)
		atomic.AddInt64(&s.bytesPlanned, sz)
	}

	resultChan := make(chan map[string]any, 100)
	errorChan := make(chan error, 1)

	go func() {
		defer close(errorChan)
		defer close(resultChan)
		defer recoverScanPanic("Iceberg ScanAndConvertWithPlanFiles", errorChan)

		totalRowsSent := 0
		totalExpectedRows := int64(0)
		for _, task := range fileTasks {
			totalExpectedRows += task.File.Count()
		}

		logging.Debugf("Iceberg ScanAndConvertWithPlanFiles: NESSIE catalog expecting %d total rows from %d files",
			totalExpectedRows, len(fileTasks))

		// Read the tasks planned above. ToArrowRecords would call PlanFiles again
		// and read every manifest a second time.
		schema, recordIter, err := scan.ReadTasks(ctx, fileTasks)
		if err != nil {
			logging.Errorf("Iceberg ScanAndConvertWithPlanFiles: failed to create arrow records iterator: %v", err)
			errorChan <- err
			return
		}

		logging.Debugf("Iceberg ScanAndConvertWithPlanFiles: created arrow records iterator, schema has %d fields", len(schema.Fields()))

		recordBatchCount := 0
		for recordBatch, err := range recordIter {
			if err != nil {
				// Decide on our own context, not on the error text. If it has ended
				// (LIMIT reached, client stopped, scan deadline passed), stop quietly:
				// the consumer reports the timeout or stop itself. Otherwise the
				// iterator failed (iceberg-go returns the worker's error as the cause)
				// and the query must fail.
				if ctx.Err() != nil {
					logging.Debugf("Iceberg ScanAndConvertWithPlanFiles: scan stopped after %d/%d rows: %v",
						totalRowsSent, totalExpectedRows, err)
					return
				}
				logging.Errorf("Iceberg ScanAndConvertWithPlanFiles: error reading record batch: %v", err)
				errorChan <- err
				return
			}

			recordBatchCount++

			// Convert each row in this batch
			for rowIdx := 0; rowIdx < int(recordBatch.NumRows()); rowIdx++ {
				// Extract row data
				rowData := make(map[string]any)
				for colIdx, field := range schema.Fields() {
					column := recordBatch.Column(colIdx)
					if rowIdx < int(column.Len()) {
						if !column.IsNull(rowIdx) {
							// Convert Arrow value to Go interface{}
							val, convErr := s.convertArrowValue(column, rowIdx, field.Type)
							if convErr != nil {
								// Fail the query rather than return the row without this field.
								logging.Errorf("Iceberg ScanAndConvertWithPlanFiles: failed to convert field %s: %v",
									field.Name, convErr)
								recordBatch.Release()
								errorChan <- fmt.Errorf("failed to convert field %s: %w", field.Name, convErr)
								return
							}
							rowData[field.Name] = val
						}
					}
				}

				totalRowsSent++
				select {
				case resultChan <- rowData:
					// Row sent successfully
				case <-ctx.Done():
					logging.Debugf("Iceberg ScanAndConvertWithPlanFiles: context canceled by caller after %d rows", totalRowsSent)
					recordBatch.Release()
					return
				}
			}

			recordBatch.Release()
		}

		logging.Debugf("Iceberg ScanAndConvertWithPlanFiles: NESSIE completed, sent %d rows from %d record batches", totalRowsSent, recordBatchCount)
	}()

	return resultChan, errorChan
}

// convertArrowValue converts an Arrow array value at index to Go interface{} (used by NESSIE multi-file workaround)
func (s *Scanner) convertArrowValue(column arrow.Array, rowIdx int, fieldType arrow.DataType) (any, error) {
	switch arr := column.(type) {
	case *array.String:
		return arr.Value(rowIdx), nil
	case *array.Int64:
		return arr.Value(rowIdx), nil
	case *array.Int32:
		return arr.Value(rowIdx), nil
	case *array.Float64:
		return arr.Value(rowIdx), nil
	case *array.Float32:
		return arr.Value(rowIdx), nil
	case *array.Boolean:
		return arr.Value(rowIdx), nil
	case *array.Timestamp:
		if !s.temporalToString {
			// Preserve the pre-existing raw-int behavior exactly: the value in
			// whatever unit the column's own Arrow type uses, unscaled.
			return int64(arr.Value(rowIdx)), nil
		}
		dt, ok := fieldType.(*arrow.TimestampType)
		if !ok {
			return int64(arr.Value(rowIdx)), nil
		}
		hasTZ := isIcebergUTCAlias(dt.TimeZone)
		if dt.Unit == arrow.Nanosecond {
			return formatIcebergTimestampNano(int64(arr.Value(rowIdx)), hasTZ), nil
		}
		return formatIcebergTimestamp(scaleToMicros(int64(arr.Value(rowIdx)), dt.Unit), hasTZ), nil
	case *array.Date32:
		if !s.temporalToString {
			return int32(arr.Value(rowIdx)), nil
		}
		return formatIcebergDate(int32(arr.Value(rowIdx))), nil
	case *array.Date64:
		if !s.temporalToString {
			return int64(arr.Value(rowIdx)), nil
		}
		// Arrow Date64 stores milliseconds since epoch (at midnight).
		return formatIcebergDate(int32(int64(arr.Value(rowIdx)) / 86400000)), nil
	case *array.Time32:
		if !s.temporalToString {
			return int32(arr.Value(rowIdx)), nil
		}
		dt, ok := fieldType.(*arrow.Time32Type)
		if !ok {
			return arr.Value(rowIdx), nil
		}
		return formatIcebergTime(scaleToMicros(int64(arr.Value(rowIdx)), dt.Unit)), nil
	case *array.Time64:
		if !s.temporalToString {
			return int64(arr.Value(rowIdx)), nil
		}
		dt, ok := fieldType.(*arrow.Time64Type)
		if !ok {
			return arr.Value(rowIdx), nil
		}
		return formatIcebergTime(scaleToMicros(int64(arr.Value(rowIdx)), dt.Unit)), nil
	case *extensions.VariantArray:
		return getVariantValue(arr, rowIdx, s.decimalToDouble), nil
	default:
		// For complex types, try to get string representation
		return fmt.Sprintf("%v", column.GetOneForMarshal(rowIdx)), nil
	}
}

// ScanAndConvertStream reads data and converts to JSON format with streaming
func (s *Scanner) ScanAndConvertStream(ctx go_context.Context) (<-chan map[string]any, <-chan error) {
	logging.Debugf("Iceberg ScanAndConvertStream: starting scan for %s.%s", s.databaseName, s.tableName)

	// If collection credential is set (AWS or GCP), use direct parallel file reading path.
	// Catalog credential is used for PlanFiles; collection credential reads the actual data files.
	// AWS_GLUE_REST is also routed here when awsConfig is available: the same AWS credential that
	// authenticates the REST catalog can read the S3 data files, and buildFileDownloader already
	// handles the no-collectionCred S3 case via awsConfig. This avoids scan.ToArrowRecords() which
	// fails for nested array<struct<...>> columns because the Glue REST schema omits field IDs for
	// struct fields nested inside list types.
	if (s.collectionCred != nil && isStorageCredential(s.collectionCred)) ||
		(s.sourceType == "AWS_GLUE_REST" && s.awsConfig != nil) {
		credType := "awsConfig"
		if s.collectionCred != nil {
			credType = string(s.collectionCred.Type)
		}
		logging.Debugf("Iceberg ScanAndConvertStream: using parallel file read path (type=%s, parallelScans=%d)",
			credType, s.parallelScans)
		return s.ScanAndConvertParallelFiles(ctx)
	}

	// Use individual file scan approach for REST-protocol catalogs (which have multi-file context cancellation issues)
	if s.sourceType == "NESSIE" || s.sourceType == "REST" || s.sourceType == "NESSIE_REST" || s.sourceType == "UNITY_CATALOG" {
		logging.Debugf("Iceberg ScanAndConvertStream: using individual file scan approach for %s catalog", s.sourceType)

		// Check if this is a multi-file table
		scan, err := s.Scan(ctx)
		if err != nil {
			logging.Errorf("Iceberg ScanAndConvertStream: failed to create scan: %v", err)
			resultChan := make(chan map[string]any)
			errorChan := make(chan error, 1)
			errorChan <- err
			close(resultChan)
			close(errorChan)
			return resultChan, errorChan
		}

		fileTasks, err := planFilesWithRecovery(scan, ctx)
		if err != nil {
			logging.Warnf("Iceberg ScanAndConvertStream: failed to plan files for %s, falling back to standard approach: %v",
				s.sourceType, err)
			return s.scanAndConvertStreamFallback(ctx)
		}

		if len(fileTasks) > 1 {
			logging.Debugf("Iceberg ScanAndConvertStream: detected multi-file table (%d files) for %s, using PlanFiles approach",
				len(fileTasks), s.sourceType)
			return s.ScanAndConvertWithPlanFiles(ctx)
		} else {
			logging.Debugf("Iceberg ScanAndConvertStream: single file table for %s, using standard approach", s.sourceType)
		}
	}

	// Use standard approach for all other catalog types and single-file NESSIE tables
	logging.Debugf("Iceberg ScanAndConvertStream: using standard streaming approach for %s catalog", s.sourceType)
	return s.scanAndConvertStreamFallback(ctx)
}

// scanAndConvertStreamFallback is the original streaming approach
func (s *Scanner) scanAndConvertStreamFallback(ctx go_context.Context) (<-chan map[string]any, <-chan error) {

	reader, err := s.CreateReader(ctx)
	if err != nil {
		logging.Errorf("Iceberg ScanAndConvertStream: failed to create reader: %v", err)
		resultChan := make(chan map[string]any)
		errorChan := make(chan error, 1)
		errorChan <- err
		close(resultChan)
		close(errorChan)
		return resultChan, errorChan
	}

	logging.Debugf("Iceberg ScanAndConvertStream: reader created successfully, starting iteration")
	iterator := NewIterator(reader)

	resultChan := make(chan map[string]any, s.parallelScans*_ICEBERG_RESULT_CHAN_PER_WORKER)
	errorChan := make(chan error, 1)

	go func() {
		defer close(errorChan)
		defer close(resultChan)
		defer iterator.Close()
		defer recoverScanPanic("Iceberg ScanAndConvertStream", errorChan)

		rowsSent := 0

		logging.Debugf("Iceberg ScanAndConvertStream: beginning row iteration")
		for iterator.Next() {
			if ctx.Err() != nil {
				return
			}

			row, err := iterator.Row()
			if err != nil {
				logging.Errorf("Iceberg ScanAndConvertStream: error getting row %d: %v", rowsSent+1, err)
				errorChan <- err
				return
			}

			select {
			case resultChan <- row:
			case <-ctx.Done():
				return
			}
			rowsSent++

			if rowsSent%100 == 0 {
				logging.Debugf("Iceberg scan progress: %d rows sent", rowsSent)
			}
		}

		logging.Debugf("Iceberg scan completed: %d total rows sent", rowsSent)

		if err := iterator.Err(); err != nil {
			logging.Errorf("Iceberg ScanAndConvertStream: iterator error after completion: %v", err)
			errorChan <- err
		}
	}()

	return resultChan, errorChan
}

// isStorageCredential returns true for credential types that can access cloud object storage.
func isStorageCredential(cred *cbauth.Credential) bool {
	if cred == nil {
		return false
	}
	switch cred.Type {
	case "aws":
		return cred.AWS != nil
	case "gcp":
		return cred.GCP != nil
	case "azureShared":
		return cred.AzureShared != nil
	case "azureSas":
		return cred.AzureSAS != nil
	case "azureAd":
		return cred.AzureAD != nil
	case "azureManaged":
		return cred.AzureManaged != nil
	}
	return false
}

// fileDownloader abstracts cloud object storage file access across providers.
type fileDownloader interface {
	download(ctx go_context.Context, uri string) ([]byte, error)
}

// rangeReaderDownloader is implemented by downloaders that can serve random-access,
// ranged reads. Parquet's footer-first layout means a parquet.ReaderAtSeeker backed
// by ranged GETs lets pqfile.NewParquetReader fetch only the footer plus the column
// chunks resolveColumnIndices selects, instead of downloading and buffering the
// entire (often GB-sized) object. The returned io.Closer must be closed by the
// caller once the parquet reader built on top of it is done.
type rangeReaderDownloader interface {
	openRangeReader(ctx go_context.Context, uri string) (parquet.ReaderAtSeeker, io.Closer, error)
}

// countingReaderAt wraps a parquet.ReaderAtSeeker and accumulates the bytes actually
// fetched via ReadAt into counter, so a range-read scan (footer + pruned column chunks
// only) reports real bytes transferred rather than the full file size.
type countingReaderAt struct {
	parquet.ReaderAtSeeker
	counter *int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.ReaderAtSeeker.ReadAt(p, off)
	if n > 0 {
		atomic.AddInt64(c.counter, int64(n))
	}
	return n, err
}

// s3Downloader downloads files from AWS S3 (or S3-compatible, e.g. s3a://).
type s3Downloader struct{ client *s3.Client }

func (d *s3Downloader) download(ctx go_context.Context, uri string) ([]byte, error) {
	// Normalise s3a:// → s3://
	uri = strings.Replace(uri, "s3a://", "s3://", 1)
	bucket, key, err := ParseS3URI(uri)
	if err != nil {
		return nil, fmt.Errorf("invalid S3 URI %s: %w", uri, err)
	}
	result, err := d.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, fmt.Errorf("S3 GetObject s3://%s/%s: %w", bucket, key, err)
	}
	defer result.Body.Close()
	return io.ReadAll(result.Body)
}

func (d *s3Downloader) openRangeReader(ctx go_context.Context, uri string) (parquet.ReaderAtSeeker, io.Closer, error) {
	uri = strings.Replace(uri, "s3a://", "s3://", 1)
	bucket, key, err := ParseS3URI(uri)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid S3 URI %s: %w", uri, err)
	}
	head, err := d.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		return nil, nil, fmt.Errorf("S3 HeadObject s3://%s/%s: %w", bucket, key, err)
	}
	var size int64
	if head.ContentLength != nil {
		size = *head.ContentLength
	}
	r := &s3RangeReaderAt{ctx: ctx, client: d.client, bucket: bucket, key: key, size: size}
	return r, r, nil
}

// s3RangeReaderAt implements parquet.ReaderAtSeeker via ranged S3 GetObject calls
// (bytes=start-end). Seek only needs to support io.SeekEnd correctly: parquet's
// file reader calls it once at open time to learn the file size; all later reads
// go through ReadAt, which is stateless.
type s3RangeReaderAt struct {
	ctx    go_context.Context
	client *s3.Client
	bucket string
	key    string
	size   int64
}

func (r *s3RangeReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	end := off + int64(len(p)) - 1
	if end >= r.size {
		end = r.size - 1
	}
	if off > end {
		return 0, io.EOF
	}
	rng := fmt.Sprintf("bytes=%d-%d", off, end)
	result, err := r.client.GetObject(r.ctx, &s3.GetObjectInput{
		Bucket: aws.String(r.bucket),
		Key:    aws.String(r.key),
		Range:  aws.String(rng),
	})
	if err != nil {
		return 0, fmt.Errorf("S3 ranged GetObject s3://%s/%s [%s]: %w", r.bucket, r.key, rng, err)
	}
	defer result.Body.Close()
	return io.ReadFull(result.Body, p[:end-off+1])
}

func (r *s3RangeReaderAt) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		return offset, nil
	case io.SeekEnd:
		return r.size + offset, nil
	default:
		return 0, fmt.Errorf("s3RangeReaderAt: unsupported whence %d", whence)
	}
}

func (r *s3RangeReaderAt) Close() error { return nil }

// gcsDownloader downloads files from Google Cloud Storage (gs://).
type gcsDownloader struct{ client *storage.Client }

func (d *gcsDownloader) download(ctx go_context.Context, uri string) ([]byte, error) {
	bucket, object, err := ParseGCSURI(uri)
	if err != nil {
		return nil, fmt.Errorf("invalid GCS URI %s: %w", uri, err)
	}
	rc, err := d.client.Bucket(bucket).Object(object).NewReader(ctx)
	if err != nil {
		return nil, fmt.Errorf("GCS open gs://%s/%s: %w", bucket, object, err)
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func (d *gcsDownloader) openRangeReader(ctx go_context.Context, uri string) (parquet.ReaderAtSeeker, io.Closer, error) {
	bucket, object, err := ParseGCSURI(uri)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid GCS URI %s: %w", uri, err)
	}
	obj := d.client.Bucket(bucket).Object(object)
	attrs, err := obj.Attrs(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("GCS Attrs gs://%s/%s: %w", bucket, object, err)
	}
	r := &gcsRangeReaderAt{ctx: ctx, obj: obj, size: attrs.Size}
	return r, r, nil
}

// gcsRangeReaderAt implements parquet.ReaderAtSeeker via GCS ranged reads
// (Object.NewRangeReader). See s3RangeReaderAt for the Seek/ReadAt contract.
type gcsRangeReaderAt struct {
	ctx  go_context.Context
	obj  *storage.ObjectHandle
	size int64
}

func (r *gcsRangeReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	length := int64(len(p))
	if off+length > r.size {
		length = r.size - off
	}
	if length <= 0 {
		return 0, io.EOF
	}
	rc, err := r.obj.NewRangeReader(r.ctx, off, length)
	if err != nil {
		return 0, fmt.Errorf("GCS NewRangeReader offset=%d length=%d: %w", off, length, err)
	}
	defer rc.Close()
	return io.ReadFull(rc, p[:length])
}

func (r *gcsRangeReaderAt) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		return offset, nil
	case io.SeekEnd:
		return r.size + offset, nil
	default:
		return 0, fmt.Errorf("gcsRangeReaderAt: unsupported whence %d", whence)
	}
}

func (r *gcsRangeReaderAt) Close() error { return nil }

// adlsDownloader downloads files from Azure Data Lake Storage / Blob Storage
// (abfs://, abfss://, wasb://, wasbs://) using iceberg-go's FileIO. The props
// map carries the same ADLS auth keys that the REST catalog passes to LoadFSFunc,
// so the same credential plumbing works for both metadata and data file access.
type adlsDownloader struct {
	props iceberg.Properties
}

func (d *adlsDownloader) download(ctx go_context.Context, uri string) ([]byte, error) {
	fs, err := iceio.LoadFS(ctx, d.props, uri)
	if err != nil {
		return nil, fmt.Errorf("ADLS LoadFS for %s: %w", uri, err)
	}
	if rf, ok := fs.(iceio.ReadFileIO); ok {
		return rf.ReadFile(uri)
	}
	f, err := fs.Open(uri)
	if err != nil {
		return nil, fmt.Errorf("ADLS open %s: %w", uri, err)
	}
	defer f.Close()
	return io.ReadAll(f)
}

// openRangeReader returns the iceio.File directly: it already implements
// io.ReaderAt and io.Seeker (see iceberg-go's io.File interface), so no
// separate range-reader wrapper is needed the way S3/GCS require one.
func (d *adlsDownloader) openRangeReader(ctx go_context.Context, uri string) (parquet.ReaderAtSeeker, io.Closer, error) {
	fs, err := iceio.LoadFS(ctx, d.props, uri)
	if err != nil {
		return nil, nil, fmt.Errorf("ADLS LoadFS for %s: %w", uri, err)
	}
	f, err := fs.Open(uri)
	if err != nil {
		return nil, nil, fmt.Errorf("ADLS open %s: %w", uri, err)
	}
	return f, f, nil
}

// ParseGCSURI splits a gs://bucket/object URI into its parts.
func ParseGCSURI(uri string) (bucket, object string, err error) {
	const prefix = "gs://"
	if !strings.HasPrefix(uri, prefix) {
		return "", "", fmt.Errorf("not a GCS URI: %s", uri)
	}
	trimmed := strings.TrimPrefix(uri, prefix)
	parts := strings.SplitN(trimmed, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("invalid GCS URI (bucket or object empty): %s", uri)
	}
	return parts[0], parts[1], nil
}

// buildFileDownloader constructs the appropriate downloader for the given collection/catalog credential.
// It also takes a sample file URI so it can do URI-scheme detection when the credential type
// does not unambiguously determine the provider (e.g. Nessie with no collection cred).
func (s *Scanner) buildFileDownloader(ctx go_context.Context, sampleURI string) (fileDownloader, error) {
	// Prefer collection credential when available.
	if s.collectionCred != nil {
		switch s.collectionCred.Type {
		case "aws":
			if s.collectionCred.AWS == nil {
				return nil, fmt.Errorf("aws collection credential has no AWS payload")
			}
			c := s.collectionCred.AWS
			region := c.Region
			if region == "" && s.awsConfig != nil {
				region = s.awsConfig.Region
			}
			cfg, err := NewAWSConfig(c.AccessKeyID, c.SecretAccessKey, c.SessionToken, region)
			if err != nil {
				return nil, fmt.Errorf("failed to build AWS config from collection credential: %w", err)
			}
			return &s3Downloader{client: s3.NewFromConfig(*cfg)}, nil

		case "gcp":
			if s.collectionCred.GCP == nil {
				return nil, fmt.Errorf("gcp collection credential has no GCP payload")
			}
			gcsClient, err := buildGCSClient(ctx, s.collectionCred)
			if err != nil {
				return nil, fmt.Errorf("failed to build GCS client from collection credential: %w", err)
			}
			return &gcsDownloader{client: gcsClient}, nil

		case "azureShared", "azureSas", "azureAd", "azureManaged":
			props, err := buildRESTStorageProps(s.collectionCred)
			if err != nil {
				return nil, fmt.Errorf("failed to build ADLS props from collection credential: %w", err)
			}
			return &adlsDownloader{props: props}, nil
		}
	}

	// No collection cred (e.g. Nessie): detect from the file URI scheme.
	lower := strings.ToLower(sampleURI)
	switch {
	case strings.HasPrefix(lower, "s3://") || strings.HasPrefix(lower, "s3a://"):
		if s.awsConfig == nil {
			return nil, fmt.Errorf("S3 URI detected but no AWS credential available")
		}
		return &s3Downloader{client: s3.NewFromConfig(*s.awsConfig)}, nil

	case strings.HasPrefix(lower, "gs://"):
		return nil, fmt.Errorf("GCS URI detected but no GCP collection credential provided")

	case strings.HasPrefix(lower, "abfs://"),
		strings.HasPrefix(lower, "abfss://"),
		strings.HasPrefix(lower, "wasb://"),
		strings.HasPrefix(lower, "wasbs://"):
		// No explicit Azure credential — let iceberg-go fall back to azidentity.NewDefaultAzureCredential.
		return &adlsDownloader{props: nil}, nil
	}

	return nil, fmt.Errorf("cannot determine storage provider for URI: %s", sampleURI)
}

// buildGCSClient creates a GCS storage.Client from a GCP credential.
// Supports service-account JSON (JSONCredentials) and HMAC (AccessKeyID/SecretAccessKey).
func buildGCSClient(ctx go_context.Context, cred *cbauth.Credential) (*storage.Client, error) {
	gcp := cred.GCP
	if gcp.JSONCredentials != "" {
		creds, err := google.CredentialsFromJSON(ctx, []byte(gcp.JSONCredentials),
			"https://www.googleapis.com/auth/cloud-platform")
		if err != nil {
			return nil, fmt.Errorf("invalid GCP service-account JSON: %w", err)
		}
		// Explicitly chain oauth2.Transport → shared transport so the service-account
		// bearer token is injected while connections are reused via icebergTransport.
		return storage.NewClient(ctx, gOption.WithHTTPClient(&http.Client{
			Transport: &oauth2.Transport{
				Source: creds.TokenSource,
				Base:   icebergTransport(),
			},
		}))
	}
	if gcp.AccessKeyID != "" && gcp.SecretAccessKey != "" {
		// HMAC key – use OAuth2 HMAC signing (GCS S3-compatible is separate;
		// for the native JSON API we need a token source that signs requests).
		// With only HMAC keys the native GCS client cannot be used directly.
		// Fall back to Application Default Credentials and warn.
		logging.Warnf("buildGCSClient: HMAC-mode GCP credential provided; " +
			"GCS native API requires service-account JSON. Attempting Application Default Credentials.")
	}
	// Fallback: Application Default Credentials manage their own transport chain.
	return storage.NewClient(ctx)
}

// ScanAndConvertParallelFiles uses PlanFiles to obtain the data file list from the catalog,
// then reads each file independently and in parallel using the collection credential.
// Supported: parquet, arrow IPC, avro (OCF). ORC is skipped with a warning.
func (s *Scanner) ScanAndConvertParallelFiles(ctx go_context.Context) (<-chan map[string]any, <-chan error) {
	resultChan := make(chan map[string]any, s.parallelScans*_ICEBERG_RESULT_CHAN_PER_WORKER)
	errorChan := make(chan error, 1)

	go func() {
		defer close(errorChan)
		defer close(resultChan)
		defer recoverScanPanic("Iceberg ScanAndConvertParallelFiles", errorChan)

		scan, err := s.Scan(ctx)
		if err != nil {
			errorChan <- fmt.Errorf("failed to create scan: %w", err)
			return
		}

		// Build the per-row matcher up front so all workers share one evaluator.
		// Required: WithRowFilter applies only file/row-group pruning here; row-level
		// filtering would normally happen inside iceberg-go's ToArrowRecords, which
		// this path bypasses by reading raw data files directly.
		s.ensureRowMatcher()

		fileTasks, err := planFilesWithRecovery(scan, ctx)
		if err != nil {
			errorChan <- fmt.Errorf("failed to plan files: %w", err)
			return
		}

		logging.Debugf("ScanAndConvertParallelFiles: planned %d data files, parallelism=%d",
			len(fileTasks), s.parallelScans)

		if len(fileTasks) == 0 {
			return
		}

		// Build the storage downloader using the first file's URI for scheme detection.
		downloader, err := s.buildFileDownloader(ctx, fileTasks[0].File.FilePath())
		if err != nil {
			errorChan <- fmt.Errorf("failed to build file downloader: %w", err)
			return
		}

		s.readFileTasks(ctx, downloader, fileTasks, resultChan, errorChan)
	}()

	return resultChan, errorChan
}

// readFileTasks streams fileTasks to resultChan on s.parallelScans workers and
// returns when all workers are done. The first read error or panic is sent to
// errorChan.
func (s *Scanner) readFileTasks(ctx go_context.Context, downloader fileDownloader,
	fileTasks []table.FileScanTask, resultChan chan<- map[string]any, errorChan chan<- error) {

	parallelism := s.parallelScans
	if parallelism <= 0 {
		parallelism = 1
	}

	taskChan := make(chan table.FileScanTask, len(fileTasks))
	for _, task := range fileTasks {
		taskChan <- task
	}
	close(taskChan)

	var wg sync.WaitGroup
	for i := 0; i < parallelism; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer recoverScanPanic("Iceberg ScanAndConvertParallelFiles worker", errorChan)
			for task := range taskChan {
				if ctx.Err() != nil {
					return
				}
				readErr := s.streamFileTask(ctx, downloader, task, resultChan)
				if readErr == nil {
					continue
				}
				// A done context means the caller stopped the scan (LIMIT reached,
				// or the scan timed out), not that this file is bad. The consumer
				// reports the timeout itself. Storage clients do not always wrap
				// the context error, so check ctx and not readErr.
				if ctx.Err() != nil {
					logging.Debugf("ScanAndConvertParallelFiles: read of %s stopped: %v",
						task.File.FilePath(), readErr)
					return
				}
				logging.Errorf("ScanAndConvertParallelFiles: error reading %s: %v",
					task.File.FilePath(), readErr)
				// Fail the query: skipping the file would return partial results.
				sendScanError(errorChan, fmt.Errorf("error reading %s: %w",
					task.File.FilePath(), readErr))
				return
			}
		}()
	}

	wg.Wait()
}

// streamFileTask downloads a single data file and streams its rows to resultChan.
func (s *Scanner) streamFileTask(ctx go_context.Context, dl fileDownloader, task table.FileScanTask,
	resultChan chan<- map[string]any) error {

	filePath := task.File.FilePath()
	format := task.File.FileFormat()

	logging.Debugf("ScanAndConvertParallelFiles: reading file %s (format=%s, records=%d)",
		filePath, format, task.File.Count())

	// Only worth the extra round trips when there's a column projection
	// (resolveColumnIndices can skip column chunks) or a filter (selectRowGroups
	// can skip row groups) to exploit; for a full unfiltered scan a single bulk
	// download is simpler and has fewer requests.
	if format == iceberg.ParquetFile && (s.projectionFieldSet() != nil || s.filterExpr != nil) {
		if rrd, ok := dl.(rangeReaderDownloader); ok {
			r, closer, err := rrd.openRangeReader(ctx, filePath)
			if err == nil {
				defer closer.Close()
				atomic.AddInt64(&s.filesScanned, 1)
				atomic.AddInt64(&s.bytesPlanned, task.File.FileSizeBytes())
				cr := &countingReaderAt{ReaderAtSeeker: r, counter: &s.bytesRead}
				return s.streamParquetFile(ctx, cr, resultChan)
			}
			logging.Warnf("ScanAndConvertParallelFiles: range-read open failed for %s, falling back to whole-file download: %v",
				filePath, err)
		}
	}

	fileData, err := dl.download(ctx, filePath)
	if err != nil {
		return fmt.Errorf("download failed: %w", err)
	}
	atomic.AddInt64(&s.filesScanned, 1)
	atomic.AddInt64(&s.bytesRead, int64(len(fileData)))
	atomic.AddInt64(&s.bytesPlanned, task.File.FileSizeBytes())

	switch format {
	case iceberg.ParquetFile:
		return s.streamParquetFile(ctx, bytes.NewReader(fileData), resultChan)
	case iceberg.AvroFile:
		return s.streamAvroFile(ctx, fileData, resultChan)
	case iceberg.OrcFile:
		return s.streamOrcFile(ctx, fileData, resultChan)
	default:
		// Format unknown from Iceberg metadata; detect from extension.
		return s.streamFileByExtension(ctx, fileData, filePath, resultChan)
	}
}

// streamParquetFile reads a parquet file and sends rows to resultChan. r may be a
// bytes.NewReader over a fully-downloaded file, or a ranged reader (see
// rangeReaderDownloader) that fetches only the footer and the column chunks
// resolveColumnIndices selects.
func (s *Scanner) streamParquetFile(ctx go_context.Context, r parquet.ReaderAtSeeker,
	resultChan chan<- map[string]any) error {
	pqReader, err := pqfile.NewParquetReader(r)
	if err != nil {
		return fmt.Errorf("failed to open parquet reader: %w", err)
	}
	defer pqReader.Close()

	arrowReader, err := pqarrow.NewFileReader(pqReader, pqarrow.ArrowReadProperties{BatchSize: 4096}, memory.DefaultAllocator)
	if err != nil {
		return fmt.Errorf("failed to create arrow/parquet reader: %w", err)
	}

	fieldSet := s.projectionFieldSet()
	colIndices := resolveColumnIndices(arrowReader.Manifest, fieldSet, s.fieldSubNames())
	rowGroups := s.selectRowGroups(pqReader, arrowReader.Manifest)

	totalRowGroups := pqReader.NumRowGroups()
	keptRowGroups := totalRowGroups
	if rowGroups != nil {
		keptRowGroups = len(rowGroups)
	}
	atomic.AddInt64(&s.totalRowGroups, int64(totalRowGroups))
	atomic.AddInt64(&s.keptRowGroups, int64(keptRowGroups))

	totalCols := countLeafColumns(arrowReader.Manifest)
	selectedCols := totalCols
	if colIndices != nil {
		selectedCols = len(colIndices)
	}
	// Same for every file in a scan (schema/projection don't vary per file); plain
	// store rather than accumulate.
	atomic.StoreInt64(&s.totalCols, int64(totalCols))
	atomic.StoreInt64(&s.selectedCols, int64(selectedCols))

	rr, err := arrowReader.GetRecordReader(ctx, colIndices, rowGroups)
	if err != nil {
		return fmt.Errorf("failed to get parquet record reader: %w", err)
	}
	defer rr.Release()

	helper := &Reader{decimalToDouble: s.decimalToDouble, temporalToString: s.temporalToString}

	for rr.Next() {
		rec := rr.Record()
		schema := rec.Schema()
		for rowIdx := 0; rowIdx < int(rec.NumRows()); rowIdx++ {
			row := make(map[string]any, schema.NumFields())
			for colIdx, field := range schema.Fields() {
				col := rec.Column(colIdx)
				if col.IsNull(rowIdx) {
					row[field.Name] = nil
				} else {
					row[field.Name] = helper.getColumnValue(col, rowIdx)
				}
			}
			if !s.emitRow(ctx, resultChan, row) {
				rec.Release()
				return ctx.Err()
			}
		}
		rec.Release()
	}
	return rr.Err()
}

// streamArrowIPCFile reads an Arrow IPC file and sends rows to resultChan.
func (s *Scanner) streamArrowIPCFile(ctx go_context.Context, data []byte, resultChan chan<- map[string]any) error {
	ipcReader, err := ipc.NewReader(bytes.NewReader(data), ipc.WithAllocator(memory.DefaultAllocator))
	if err != nil {
		return fmt.Errorf("failed to create Arrow IPC reader: %w", err)
	}
	defer ipcReader.Release()

	helper := &Reader{decimalToDouble: s.decimalToDouble, temporalToString: s.temporalToString}
	fieldSet := s.projectionFieldSet()

	for ipcReader.Next() {
		rec := ipcReader.Record()
		schema := rec.Schema()
		for rowIdx := 0; rowIdx < int(rec.NumRows()); rowIdx++ {
			row := make(map[string]any, schema.NumFields())
			for colIdx, field := range schema.Fields() {
				if fieldSet != nil && !fieldSet[field.Name] {
					continue
				}
				col := rec.Column(colIdx)
				if col.IsNull(rowIdx) {
					row[field.Name] = nil
				} else {
					row[field.Name] = helper.getColumnValue(col, rowIdx)
				}
			}
			if !s.emitRow(ctx, resultChan, row) {
				return ctx.Err()
			}
		}
	}
	return ipcReader.Err()
}

// streamAvroFile reads an Avro OCF file and sends rows to resultChan.
// Row values are decoded into map[string]interface{} via iskorotkov/avro.
func (s *Scanner) streamAvroFile(ctx go_context.Context, data []byte, resultChan chan<- map[string]any) error {
	dec, err := ocf.NewDecoder(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("failed to create Avro OCF decoder: %w", err)
	}
	defer dec.Close()

	fieldSet := s.projectionFieldSet()

	for dec.HasNext() {
		var raw any
		if err := dec.Decode(&raw); err != nil {
			return fmt.Errorf("avro decode error: %w", err)
		}

		var row map[string]any
		switch v := raw.(type) {
		case map[string]any:
			row = v
		default:
			// Wrap non-record types under a synthetic key.
			row = map[string]any{"value": raw}
		}

		if fieldSet != nil {
			filtered := make(map[string]any, len(fieldSet))
			for k, v := range row {
				if fieldSet[k] {
					filtered[k] = v
				}
			}
			row = filtered
		}

		if !s.emitRow(ctx, resultChan, row) {
			return ctx.Err()
		}
	}
	return dec.Error()
}

// streamFileByExtension detects the file format from the extension and streams rows.
func (s *Scanner) streamFileByExtension(ctx go_context.Context, data []byte, filePath string,
	resultChan chan<- map[string]any) error {

	lower := strings.ToLower(filePath)
	switch {
	case strings.HasSuffix(lower, ".parquet"):
		return s.streamParquetFile(ctx, bytes.NewReader(data), resultChan)
	case strings.HasSuffix(lower, ".arrow") || strings.HasSuffix(lower, ".arrows"):
		return s.streamArrowIPCFile(ctx, data, resultChan)
	case strings.HasSuffix(lower, ".avro"):
		return s.streamAvroFile(ctx, data, resultChan)
	case strings.HasSuffix(lower, ".orc"):
		return s.streamOrcFile(ctx, data, resultChan)
	default:
		// Default assumption for Iceberg is parquet.
		logging.Warnf("ScanAndConvertParallelFiles: unknown extension in %s, attempting parquet read", filePath)
		return s.streamParquetFile(ctx, bytes.NewReader(data), resultChan)
	}
}

// sizedBytesReader wraps bytes.Reader to satisfy orc.SizedReaderAt (ReadAt + Size).
// bytes.Reader.Len() returns remaining bytes, not total; we store the total separately.
type sizedBytesReader struct {
	r    *bytes.Reader
	size int64
}

func (s *sizedBytesReader) ReadAt(p []byte, off int64) (int, error) { return s.r.ReadAt(p, off) }
func (s *sizedBytesReader) Size() int64                             { return s.size }

// streamOrcFile reads an ORC file using scritchley/orc and sends rows to resultChan.
func (s *Scanner) streamOrcFile(ctx go_context.Context, data []byte, resultChan chan<- map[string]any) error {
	// bytes.Reader satisfies io.ReaderAt; wrap it to also expose Size().
	sr := &sizedBytesReader{r: bytes.NewReader(data), size: int64(len(data))}

	r, err := orc.NewReader(sr)
	if err != nil {
		return fmt.Errorf("failed to open ORC reader: %w", err)
	}
	defer r.Close()

	schema := r.Schema()
	fields := schema.Columns()
	fieldSet := s.projectionFieldSet()

	// Filter to requested columns; orc.Select streams only those stripes.
	selected := fields
	if fieldSet != nil {
		selected = selected[:0]
		for _, f := range fields {
			if fieldSet[f] {
				selected = append(selected, f)
			}
		}
	}

	cursor := r.Select(selected...)
	for cursor.Next() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		vals := cursor.Row()
		row := make(map[string]any, len(selected))
		for i, f := range selected {
			if i < len(vals) {
				row[f] = vals[i]
			}
		}
		if !s.emitRow(ctx, resultChan, row) {
			return ctx.Err()
		}
	}
	return cursor.Err()
}

// projectionFieldSet returns a set of top-level parent column names from selectedFields.
// Returns nil when no projection is specified (include all columns).
func (s *Scanner) projectionFieldSet() map[string]bool {
	if len(s.selectedFields) == 0 {
		return nil
	}
	parents := extractTopLevelParents(s.selectedFields)
	if len(parents) == 0 {
		return nil
	}
	fieldSet := make(map[string]bool, len(parents))
	for _, p := range parents {
		fieldSet[p] = true
	}
	return fieldSet
}

// pathNode is one node of a tree recording which dotted sub-paths of a
// top-level field a query actually touches, to arbitrary depth (e.g.
// "attrs.geo.lat"). whole=true means "this node's entire physical subtree
// must be read" -- set for a bare reference at this depth, or a
// fully-specified terminal segment; children holds narrower requests one
// level down. A node ends up with exactly one of the two meaningfully set.
//
// This exact shape is duplicated (not shared via import) in
// planner/build_select_from.go, which builds the tree this one is parsed back
// from (via the flattened dotted-path strings in selectedFields) -- the two
// sides only agree on shape and on that flattened string format, never on a
// Go type.
type pathNode struct {
	whole    bool
	children map[string]*pathNode
}

// insertPath records that segments (e.g. ["attrs", "geo", "lat"]) was
// requested, narrowing the tree rooted at roots accordingly. Mirrors
// planner/build_select_from.go's insertPath exactly.
func insertPath(roots map[string]*pathNode, segments []string) {
	top := segments[0]
	node := roots[top]
	if node == nil {
		node = &pathNode{}
		roots[top] = node
	}
	if len(segments) == 1 {
		node.whole = true
		node.children = nil
		return
	}
	if node.whole {
		return
	}
	if node.children == nil {
		node.children = make(map[string]*pathNode)
	}
	insertPath(node.children, segments[1:])
}

// fieldSubNames parses selectedFields' dotted paths into the tree
// resolveColumnIndices/collectSubtree consult to decide, per top-level field
// and to whatever depth was actually narrowed, which physical columns are
// needed. A field with no entry here (or one resolving to `whole` immediately)
// must be read in full -- callers must never treat a missing entry as "read
// nothing". Returns nil when selectedFields is empty.
//
// This is deliberately type-agnostic (it doesn't know or care whether a named
// field is a shredded VARIANT or a plain nested struct) -- collectSubtree
// decides how to apply it per field, via collectVariantLeaves for VARIANT
// columns and collectStructSubLeaves for plain structs.
func (s *Scanner) fieldSubNames() map[string]*pathNode {
	if len(s.selectedFields) == 0 {
		return nil
	}
	roots := make(map[string]*pathNode)
	for _, field := range s.selectedFields {
		segments := parseDottedPathForExtract(field)
		if len(segments) == 0 {
			continue
		}
		insertPath(roots, segments)
	}
	return roots
}

// resolveColumnIndices maps the top-level field names in fieldSet to the parquet
// leaf column indices needed to decode them, for pqarrow.FileReader.GetRecordReader.
// All descendant leaves of a selected nested/struct field are included so the whole
// field decodes intact -- EXCEPT a field named in pathRoots, which is narrowed to
// only the requested sub-paths, to whatever depth was requested, via collectSubtree.
// Returns nil (meaning "read every column") when fieldSet is nil or when none of
// its names match a top-level field in this file's schema.
func resolveColumnIndices(manifest *pqarrow.SchemaManifest, fieldSet map[string]bool,
	pathRoots map[string]*pathNode) []int {

	if fieldSet == nil {
		return nil
	}
	var indices []int
	var collectLeaves func(f *pqarrow.SchemaField)
	collectLeaves = func(f *pqarrow.SchemaField) {
		// SchemaField.IsLeaf() (ColIndex != -1) is unreliable here: group/struct
		// nodes never have ColIndex explicitly set to -1, so it defaults to 0 and
		// collides with a genuine leaf whose ColIndex is 0. Matching pqarrow's own
		// FileReader.getReader, len(Children) == 0 is the correct leaf check.
		if len(f.Children) == 0 {
			indices = append(indices, f.ColIndex)
			return
		}
		for i := range f.Children {
			collectLeaves(&f.Children[i])
		}
	}
	for i := range manifest.Fields {
		field := &manifest.Fields[i]
		if field.Field == nil || !fieldSet[field.Field.Name] {
			continue
		}
		if node := pathRoots[field.Field.Name]; node != nil {
			collectSubtree(field, node, collectLeaves)
			continue
		}
		collectLeaves(field)
	}
	if len(indices) == 0 {
		return nil
	}
	return indices
}

// collectSubtree applies node's narrowing to f, to whatever depth node
// resolves: a "whole" node (or one with no further children -- a leaf of the
// requested-path tree) grabs f's entire physical subtree via collectLeaves;
// otherwise it recurses one physical level via whichever of
// collectVariantLeaves/collectStructSubLeaves matches f's actual shape,
// falling back to the whole subtree when neither does (f is a scalar leaf, or
// a list/map that can't be narrowed by name) -- conservative by construction,
// since collectLeaves is always a safe superset of what's actually needed.
func collectSubtree(f *pqarrow.SchemaField, node *pathNode, collectLeaves func(f *pqarrow.SchemaField)) {
	if node.whole || len(node.children) == 0 {
		collectLeaves(f)
		return
	}
	if collectVariantLeaves(f, node.children, collectLeaves) {
		return
	}
	if collectStructSubLeaves(f, node.children, collectLeaves) {
		return
	}
	collectLeaves(f)
}

// collectVariantLeaves narrows a shredded VARIANT field's column selection to only
// the requested sub-names: it always keeps "metadata" and "value" (the residual --
// needed so any sub-name NOT requested, or a value that wasn't shredded at all,
// still decodes correctly) and recurses into "typed_value" only for children whose
// name is in subNames, via collectSubtree so a further-narrowed child (e.g.
// "attrs.geo.lat") descends one more physical level instead of being pulled in
// whole.
//
// Returns false (nothing collected, caller should fall back to collectLeaves(field))
// when f is not actually a shredded variant field (no "typed_value" child) --
// e.g. a plain nested struct that happens to share a name with a variant column
// requested elsewhere, or a non-shredded (unshredded-only) variant.
func collectVariantLeaves(f *pqarrow.SchemaField, subNames map[string]*pathNode,
	collectLeaves func(f *pqarrow.SchemaField)) bool {

	var typedValue *pqarrow.SchemaField
	for i := range f.Children {
		if f.Children[i].Field != nil && f.Children[i].Field.Name == "typed_value" {
			typedValue = &f.Children[i]
			break
		}
	}
	if typedValue == nil {
		return false
	}
	for i := range f.Children {
		child := &f.Children[i]
		if child == typedValue {
			continue
		}
		collectLeaves(child) // "metadata", "value" (residual) -- always kept
	}
	for i := range typedValue.Children {
		sub := &typedValue.Children[i]
		if sub.Field == nil {
			continue
		}
		if childNode := subNames[sub.Field.Name]; childNode != nil {
			collectSubtree(sub, childNode, collectLeaves)
		}
	}
	return true
}

// collectStructSubLeaves narrows a plain nested struct field's column selection to
// only the requested sub-names, dropping any child whose name isn't in subNames,
// and recursing one more physical level via collectSubtree for any matched child
// that itself has further-narrowed sub-paths requested. Unlike collectVariantLeaves
// there's no residual value to preserve -- an omitted sub-field simply won't appear
// in the decoded row (Reader.getStructValue already builds its result dynamically
// from whatever fields are actually present in the array, per
// structType.Field(i)/arr.NumField()), which is exactly the pruning outcome a
// point-projection query wants.
//
// Returns false (nothing collected, caller should fall back to collectLeaves(field))
// when f isn't a plain struct (a scalar leaf, or a LIST/MAP whose children are
// synthetic wrapper nodes rather than named sub-fields matching subNames) or when
// none of subNames actually matches one of f's children.
func collectStructSubLeaves(f *pqarrow.SchemaField, subNames map[string]*pathNode,
	collectLeaves func(f *pqarrow.SchemaField)) bool {

	if f.Field == nil || f.Field.Type.ID() != arrow.STRUCT || len(f.Children) == 0 {
		return false
	}
	matched := false
	for i := range f.Children {
		child := &f.Children[i]
		if child.Field == nil {
			continue
		}
		if childNode := subNames[child.Field.Name]; childNode != nil {
			collectSubtree(child, childNode, collectLeaves)
			matched = true
		}
	}
	return matched
}

// countLeafColumns returns the total number of leaf (physical) columns in the
// file's schema, for reporting how much resolveColumnIndices' projection narrowed
// the read relative to the file's full column count.
func countLeafColumns(manifest *pqarrow.SchemaManifest) int {
	count := 0
	var walk func(f *pqarrow.SchemaField)
	walk = func(f *pqarrow.SchemaField) {
		if len(f.Children) == 0 {
			count++
			return
		}
		for i := range f.Children {
			walk(&f.Children[i])
		}
	}
	for i := range manifest.Fields {
		walk(&manifest.Fields[i])
	}
	return count
}

// selectRowGroups returns which of this file's row groups could contain rows
// matching s.filterExpr, using only each row group's Parquet column statistics
// (min/max/null-count) -- no row data is read to decide this. Returns nil
// ("read every row group") when there's no filter, or when the matcher can't
// be built (e.g. the filter can't be bound against the table schema).
func (s *Scanner) selectRowGroups(pqReader *pqfile.Reader, manifest *pqarrow.SchemaManifest) []int {
	var matcher rowGroupMatcher
	if s.filterExpr != nil && s.table != nil {
		schema := s.table.Schema()
		safe := stripInvalidPredicates(schema, s.filterExpr, true)
		m, err := buildRowGroupMatcher(schema, safe, buildColumnPathIndex(manifest))
		if err != nil {
			logging.Debugf("Iceberg scan: could not build row-group matcher, reading all row groups: %v", err)
		} else {
			matcher = m
		}
	}
	// variantMatcher covers VARIANT sub-path predicates the Iceberg-schema-bound
	// matcher above can never reach (see extractVariantPredicates/
	// buildVariantRowGroupMatcher) -- purely additive, independent of matcher.
	variantMatcher := buildVariantRowGroupMatcher(manifest, s.variantPredicates)
	if matcher == nil && variantMatcher == nil {
		return nil
	}

	numRowGroups := pqReader.NumRowGroups()
	kept := make([]int, 0, numRowGroups)
	for i := 0; i < numRowGroups; i++ {
		rgMeta := pqReader.MetaData().RowGroup(i)
		if (matcher == nil || matcher(rgMeta)) && (variantMatcher == nil || variantMatcher(rgMeta)) {
			kept = append(kept, i)
		}
	}
	if len(kept) == numRowGroups {
		return nil // nothing pruned
	}
	return kept
}

// GetSchema returns the table schema
func (s *Scanner) GetSchema() any {
	if s.table == nil {
		return nil
	}

	return s.table.Schema()
}

// GetTableLocation returns the table location
func (s *Scanner) GetTableLocation() string {
	if s.table == nil {
		return ""
	}

	return s.table.Location()
}

// GetTable returns the table object
func (s *Scanner) GetTable() *table.Table {
	return s.table
}

func (s *Scanner) Close() error {
	s.table = nil
	return nil
}

// Catalog returns the underlying catalog client so callers can cache and reuse it.
func (s *Scanner) Catalog() catalog.Catalog {
	return s.catalog
}

func ParseS3URI(uri string) (bucket, key string, err error) {
	if !strings.HasPrefix(uri, "s3://") {
		return "", "", fmt.Errorf("invalid S3 URI: %s", uri)
	}

	trimmed := strings.TrimPrefix(uri, "s3://")
	parts := strings.SplitN(trimmed, "/", 2)
	if len(parts) < 1 {
		return "", "", fmt.Errorf("invalid S3 URI: missing bucket")
	}

	bucket = parts[0]
	if len(parts) > 1 {
		key = parts[1]
	} else {
		key = ""
	}

	return bucket, key, nil
}

// CatalogMetadata represents the metadata for an Iceberg catalog
type CatalogMetadata struct {
	Namespaces []NamespaceInfo `json:"namespaces,omitempty"`
	// RowCount sums TableInfo.RowCount across all namespaces; only meaningful
	// (non-zero) when infoFlags requested file info (_CatalogInfoFiles).
	RowCount int64 `json:"row_count,omitempty"`
}

// NamespaceInfo represents information about a namespace (database)
type NamespaceInfo struct {
	Name   string      `json:"name"`
	Tables []TableInfo `json:"tables,omitempty"`
	// RowCount sums TableInfo.RowCount across this namespace's tables; only
	// meaningful (non-zero) when infoFlags requested file info (_CatalogInfoFiles).
	RowCount int64 `json:"row_count,omitempty"`
}

// FileInfo represents a single data file backing a table snapshot, with its
// record count taken directly from manifest metadata (see LoadCatalogMetadata).
type FileInfo struct {
	Path        string `json:"path"`
	RecordCount int64  `json:"record_count"`
}

const _ICEBERG_MAX_SNAPSHOTS = 8

// Mirror of datastore.CatalogInfoXxx — kept local to avoid import cycle with datastore/.
const (
	_CatalogInfoSchema    uint64 = 1 << 0
	_CatalogInfoSnapshots uint64 = 1 << 1
	_CatalogInfoFiles     uint64 = 1 << 2
)

// SnapshotInfo represents a single Iceberg snapshot
type SnapshotInfo struct {
	SnapshotID  int64 `json:"snapshot_id"`
	TimestampMs int64 `json:"timestamp_ms"`
}

// ColumnInfo represents a single column in an Iceberg table schema
type ColumnInfo struct {
	Name          string `json:"name"`
	Type          string `json:"type"`
	Required      bool   `json:"required"`
	AddedInSchema int    `json:"added_in_schema,omitempty"`
}

// TableInfo represents information about an Iceberg table
type TableInfo struct {
	Name          string         `json:"name"`
	Location      string         `json:"location,omitempty"`
	Format        string         `json:"format,omitempty"`
	Files         []FileInfo     `json:"files,omitempty"`
	CurrentSchema int            `json:"current_schema,omitempty"`
	Schema        []ColumnInfo   `json:"schema,omitempty"`
	Snapshots     []SnapshotInfo `json:"snapshots,omitempty"`
	// RowCount sums each file's record count for the current snapshot; only
	// populated when infoFlags requested file info (_CatalogInfoFiles). Summed
	// unconditionally, including files with delete entries, matching the same
	// non-delete-aware behavior as Scanner.CountRows and the current scan path.
	RowCount int64 `json:"row_count,omitempty"`
}

// LoadCatalogMetadata loads metadata (namespaces, tables) from an Iceberg catalog.
// infoFlags selects which detail sections to populate (schema, snapshots, files).
// Pass 0 to list namespaces and table names only.
func LoadCatalogMetadata(ctx go_context.Context, entry *extparams.CatalogEntry, cred *cbauth.Credential, infoFlags uint64) (*CatalogMetadata, error) {
	if entry.URI != "" {
		var allowlist map[string]any
		if cred != nil && cred.Meta.Guardrails.URLWhitelist != nil {
			wl := cred.Meta.Guardrails.URLWhitelist
			allowlist = map[string]any{
				util.AllowlistKeyAllAccess:      wl.AllAccess,
				util.AllowlistKeyAllowedURLs:    wl.AllowedURLs,
				util.AllowlistKeyDisallowedURLs: wl.DisallowedURLs,
			}
		}
		if err := util.ValidateURLInAllowlist(entry.URI, nil, allowlist); err != nil {
			return nil, fmt.Errorf("catalog URI not permitted: %w", err)
		}
	}

	// Get AWS config using common function
	awsCfg, err := GetAWSConfig(entry.Source, cred, entry.SigV4SigningRegion)
	if err != nil {
		return nil, err
	}
	// For non-AWS-native catalog sources (NESSIE, REST, …) GetAWSConfig returns nil
	// because IsAWSSource() is false; fall back to the collection credential so
	// scan.PlanFiles below still has S3/GCS/ADLS props to read manifest files
	// (mirrors ScanIcebergCatalog).
	if awsCfg == nil {
		awsCfg, err = GetStorageAWSConfig(cred, entry.SigV4SigningRegion)
		if err != nil {
			return nil, fmt.Errorf("failed to build AWS config from credential: %w", err)
		}
	}

	// Create catalog options.
	// CollectionCred mirrors CatalogCred so that catalogs like Nessie, which do
	// not vend storage credentials in LoadTableResponse, still get S3/GCS/ADLS
	// props for reading manifest files. buildRESTStorageProps returns nil cleanly
	// for auth-only types (http, couchbase), so this is safe for all credential types.
	opts := ScanOptions{
		SourceType:         entry.Source,
		URI:                entry.URI,
		Warehouse:          entry.Warehouse,
		SigV4SigningRegion: entry.SigV4SigningRegion,
		SigV4SigningName:   entry.SigV4SigningName,
		QuotaProjectID:     entry.QuotaProjectID,
		Branch:             entry.Branch,
		CatalogCred:        cred,
		CollectionCred:     cred,
	}

	// Create the appropriate catalog
	var awsCfgVal aws.Config
	if awsCfg != nil {
		awsCfgVal = *awsCfg
		// scan.PlanFiles (used below for _CatalogInfoFiles) resolves its S3/GCS/ADLS
		// file IO from the context passed at scan time, not from the catalog client's
		// own config, so it must be injected here too (mirrors ScanIcebergCatalog).
		ctx = icebergutils.WithAwsConfig(ctx, awsCfg)
	}
	cat, err := createCatalog(ctx, opts, awsCfgVal)
	if err != nil {
		return nil, fmt.Errorf("failed to create catalog: %w", err)
	}
	defer func() {
		// Catalog doesn't have a Close method, but we can release resources
	}()

	metadata := &CatalogMetadata{
		Namespaces: make([]NamespaceInfo, 0),
	}

	// List namespaces
	namespaces, err := cat.ListNamespaces(ctx, nil)
	if err != nil {
		logging.Warnf("LoadCatalogMetadata: failed to list namespaces for catalog %s: %v", entry.Name, err)
		return metadata, nil // Return empty metadata instead of error
	}

	for _, ns := range namespaces {
		nsName := strings.Join(ns, ".")
		nsInfo := NamespaceInfo{
			Name:   nsName,
			Tables: make([]TableInfo, 0),
		}

		// List tables in this namespace
		for tblIdent, tblErr := range cat.ListTables(ctx, ns) {
			if tblErr != nil {
				logging.Warnf("LoadCatalogMetadata: error listing tables for namespace %s: %v", nsName, tblErr)
				continue
			}
			tblName := catalog.TableNameFromIdent(tblIdent)
			tblInfo := TableInfo{
				Name: tblName,
			}

			if infoFlags != 0 {
				tbl, err := cat.LoadTable(ctx, tblIdent)
				if err == nil && tbl != nil {
					tblInfo.Location = tbl.Location()
					if meta := tbl.Metadata(); meta != nil {
						if infoFlags&_CatalogInfoSchema != 0 {
							fieldAddedIn := make(map[int]int)
							for _, s := range meta.Schemas() {
								for _, f := range s.Fields() {
									if _, seen := fieldAddedIn[f.ID]; !seen {
										fieldAddedIn[f.ID] = s.ID
									}
								}
							}
							if schema := tbl.Schema(); schema != nil {
								tblInfo.CurrentSchema = schema.ID
								for _, field := range schema.Fields() {
									tblInfo.Schema = append(tblInfo.Schema, ColumnInfo{
										Name:          field.Name,
										Type:          field.Type.String(),
										Required:      field.Required,
										AddedInSchema: fieldAddedIn[field.ID],
									})
								}
							}
						}
						if infoFlags&_CatalogInfoSnapshots != 0 {
							all := meta.Snapshots()
							start := len(all) - _ICEBERG_MAX_SNAPSHOTS
							if start < 0 {
								start = 0
							}
							for _, s := range all[start:] {
								tblInfo.Snapshots = append(tblInfo.Snapshots, SnapshotInfo{
									SnapshotID:  s.SnapshotID,
									TimestampMs: s.TimestampMs,
								})
							}
						}
						if infoFlags&_CatalogInfoFiles != 0 {
							if tasks, planErr := planFilesWithRecovery(tbl.Scan(), ctx); planErr == nil {
								tblInfo.Files = make([]FileInfo, 0, len(tasks))
								for _, task := range tasks {
									count := task.File.Count()
									tblInfo.Files = append(tblInfo.Files, FileInfo{
										Path:        task.File.FilePath(),
										RecordCount: count,
									})
									tblInfo.RowCount += count
								}
							} else {
								logging.Warnf("LoadCatalogMetadata: failed to plan files for table %s: %v", tblName, planErr)
							}
						}
					}
				}
			}

			nsInfo.Tables = append(nsInfo.Tables, tblInfo)
			nsInfo.RowCount += tblInfo.RowCount
		}

		metadata.Namespaces = append(metadata.Namespaces, nsInfo)
		metadata.RowCount += nsInfo.RowCount
	}

	return metadata, nil
}
