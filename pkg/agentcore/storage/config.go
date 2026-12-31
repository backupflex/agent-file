package storage

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
)

// Config is the consumer-owned storage configuration: one public URL
// string (owner directive 4, C-config-storage, D-OD4 A-hybrid
// semantics frozen; only the owning package changed). The general
// app config maps the raw URL into this struct as a pure pass-as-is
// mapping; this package owns URL grammar parsing, credential
// resolution, and checking at consumption time (Validate, called by
// the S3 constructors before any client is built). storage never
// imports the app config package.
type Config struct {
	// URL is the raw object-storage URL:
	// s3://<bucket>?endpoint=<url-escaped endpoint>&region=<region>&
	// force_path_style=<bool>&tls=<bool>&access_key_id=<id>&
	// secret_access_key=<secret>&session_token=<token>. Credential
	// query values are never logged (see String).
	URL string

	// resolved holds the parsed, credential-resolved state the S3
	// constructors store on their copy. It is nil on a caller-built
	// Config until a constructor runs.
	resolved *resolvedConfig
}

// resolvedConfig is the parsed and credential-resolved shape of a
// Config URL. Credentials are resolved static values; they are
// never logged.
type resolvedConfig struct {
	endpoint        string
	keyPrefix       string
	region          string
	bucket          string
	accessKeyID     string
	secretAccessKey string
	sessionToken    string
	forcePathStyle  bool
	tls             bool
}

// Validate parses the Config URL and resolves credentials eagerly.
// It re-parses on every call, so repeated calls stay idempotent and
// always reflect the current credential environment. The S3
// constructors run the same resolution internally and keep the
// parsed state on their own copy. Grammar: bucket is the URL host
// (required); endpoint is required and URL-escaped http(s); region,
// force_path_style, tls, and the credential keys are optional
// individually; unknown and duplicate query keys, path/userinfo/
// fragment, a present-but-empty endpoint or region, and invalid
// booleans are rejected. force_path_style defaults to true when the
// key is absent. tls defaults to the endpoint scheme (https=true)
// when the key is absent; an explicit tls contradicting the scheme
// is rejected, and plain http to a non-loopback endpoint is rejected
// (loopback http stays valid for local MinIO). A non-root endpoint
// path becomes the object key prefix, never silently dropped. Errors
// wrap ErrInvalidConfig and never echo credential values or the raw
// query string.
func (c Config) Validate() error {
	_, err := c.resolve()

	return err
}

// String returns a redacted representation safe for logs: credential
// query values are replaced, and a malformed URL never echoes its raw
// query string.
func (c Config) String() string {
	parsed, err := parseStorageURL(c.URL)
	if err != nil {
		return "storage{invalid}"
	}

	return "storage{" + parsed.redacted() + "}"
}

// resolve parses the Config URL and resolves credentials eagerly: a
// complete AWS_* env pair (AWS_ACCESS_KEY_ID|AWS_ACCESS_KEY +
// AWS_SECRET_ACCESS_KEY|AWS_SECRET_KEY, token AWS_SESSION_TOKEN)
// wins over a complete URL pair; partial sources (key xor secret, or
// a token without its pair) are errors and are never mixed across
// sources; neither source is an error (never anonymous). The session
// token is source-locked. Region comes from the URL query only: key
// absent resolves empty (minio-go auto-locates downstream); key
// present but empty/blank is an error.
func (c Config) resolve() (*resolvedConfig, error) {
	parsed, err := parseStorageURL(c.URL)
	if err != nil {
		return nil, err
	}

	creds, err := resolveCredentials(parsed)
	if err != nil {
		return nil, err
	}

	return &resolvedConfig{
		endpoint:        parsed.endpoint,
		keyPrefix:       parsed.keyPrefix,
		region:          parsed.region,
		bucket:          parsed.bucket,
		accessKeyID:     creds.accessKeyID,
		secretAccessKey: creds.secretAccessKey,
		sessionToken:    creds.sessionToken,
		forcePathStyle:  parsed.forcePathStyle,
		tls:             parsed.tls,
	}, nil
}

// resolvedCredentials is the source-locked credential triple.
type resolvedCredentials struct {
	accessKeyID     string
	secretAccessKey string
	sessionToken    string
}

// parsedStorageURL is the checked shape of a Config URL.
type parsedStorageURL struct {
	bucket          string
	endpoint        string
	keyPrefix       string
	region          string
	forcePathStyle  bool
	tls             bool
	accessKeyID     string
	secretAccessKey string
	sessionToken    string
	hasAccessKeyID  bool
	hasSecretKey    bool
	hasToken        bool
}

// Known Config URL query keys.
const (
	queryEndpoint        = "endpoint"
	queryRegion          = "region"
	queryForcePathStyle  = "force_path_style"
	queryTLS             = "tls"
	queryAccessKeyID     = "access_key_id"
	querySecretAccessKey = "secret_access_key"
	querySessionToken    = "session_token"
)

func parseStorageURL(raw string) (parsedStorageURL, error) {
	if strings.TrimSpace(raw) == "" {
		return parsedStorageURL{}, fmt.Errorf("%w: url is empty", ErrInvalidConfig)
	}

	u, parseErr := url.Parse(raw)
	if parseErr != nil {
		return parsedStorageURL{}, fmt.Errorf("%w: url is malformed", ErrInvalidConfig)
	}
	if shapeErr := validateStorageURLShape(u); shapeErr != nil {
		return parsedStorageURL{}, shapeErr
	}

	query, queryErr := url.ParseQuery(u.RawQuery)
	if queryErr != nil {
		return parsedStorageURL{}, fmt.Errorf("%w: query is malformed", ErrInvalidConfig)
	}
	if keysErr := validateStorageQueryKeys(query); keysErr != nil {
		return parsedStorageURL{}, keysErr
	}

	parsed := parsedStorageURL{
		bucket:          u.Host,
		endpoint:        "",
		keyPrefix:       "",
		region:          "",
		forcePathStyle:  false,
		tls:             false,
		accessKeyID:     "",
		secretAccessKey: "",
		sessionToken:    "",
		hasAccessKeyID:  false,
		hasSecretKey:    false,
		hasToken:        false,
	}
	if fillErr := parsed.fillFromQuery(query); fillErr != nil {
		return parsedStorageURL{}, fillErr
	}

	return parsed, nil
}

func validateStorageURLShape(u *url.URL) error {
	if u.Scheme != "s3" {
		return fmt.Errorf("%w: scheme must be s3", ErrInvalidConfig)
	}
	if u.User != nil {
		return fmt.Errorf("%w: userinfo not allowed", ErrInvalidConfig)
	}
	if strings.TrimSpace(u.Host) == "" {
		return fmt.Errorf("%w: bucket is empty", ErrInvalidConfig)
	}
	if u.Path != "" {
		return fmt.Errorf("%w: path not allowed", ErrInvalidConfig)
	}
	if u.Fragment != "" {
		return fmt.Errorf("%w: fragment not allowed", ErrInvalidConfig)
	}

	return nil
}

func validateStorageQueryKeys(query url.Values) error {
	known := map[string]bool{
		queryEndpoint: true, queryRegion: true, queryForcePathStyle: true, queryTLS: true,
		queryAccessKeyID: true, querySecretAccessKey: true, querySessionToken: true,
	}
	keys := make([]string, 0, len(query))
	for key := range query {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !known[key] {
			// Fixed message: an unknown key can itself be a bare
			// token (secret pasted without a name), so never echo it.
			return fmt.Errorf("%w: unknown query key", ErrInvalidConfig)
		}
		if len(query[key]) != 1 {
			return fmt.Errorf("%w: query key must appear once", ErrInvalidConfig)
		}
	}

	return nil
}

func querySingle(query url.Values, key string) (string, bool) {
	vals, ok := query[key]
	if !ok {
		return "", false
	}

	return vals[0], true
}

func (p *parsedStorageURL) fillFromQuery(query url.Values) error {
	endpoint, hasEndpoint := querySingle(query, queryEndpoint)
	if !hasEndpoint || strings.TrimSpace(endpoint) == "" {
		return fmt.Errorf("%w: endpoint is required", ErrInvalidConfig)
	}
	endpointURL, err := url.Parse(endpoint)
	if err != nil || endpointURL.Host == "" ||
		(endpointURL.Scheme != "http" && endpointURL.Scheme != "https") {
		return fmt.Errorf("%w: endpoint is malformed", ErrInvalidConfig)
	}
	if endpointURL.User != nil || endpointURL.RawQuery != "" || endpointURL.Fragment != "" {
		return fmt.Errorf("%w: endpoint is malformed", ErrInvalidConfig)
	}
	p.endpoint = endpoint
	p.keyPrefix, err = endpointKeyPrefix(endpointURL)
	if err != nil {
		return err
	}

	region, err := parseStorageRegion(query)
	if err != nil {
		return err
	}
	p.region = region

	forcePathStyle, err := parseStorageBool(
		query, queryForcePathStyle, true, "force_path_style is not a boolean")
	if err != nil {
		return err
	}
	p.forcePathStyle = forcePathStyle

	tls, terr := parseStorageTLS(query, endpointURL)
	if terr != nil {
		return terr
	}
	p.tls = tls

	p.accessKeyID, p.hasAccessKeyID = querySingle(query, queryAccessKeyID)
	p.secretAccessKey, p.hasSecretKey = querySingle(query, querySecretAccessKey)
	p.sessionToken, p.hasToken = querySingle(query, querySessionToken)
	p.hasAccessKeyID = p.hasAccessKeyID && p.accessKeyID != ""
	p.hasSecretKey = p.hasSecretKey && p.secretAccessKey != ""
	p.hasToken = p.hasToken && p.sessionToken != ""

	return nil
}

// parseStorageRegion: key absent = empty (downstream auto-locate);
// key present but empty/blank = error.
func parseStorageRegion(query url.Values) (string, error) {
	val, present := querySingle(query, queryRegion)
	if !present {
		return "", nil
	}
	if strings.TrimSpace(val) == "" {
		return "", fmt.Errorf("%w: region is present but empty", ErrInvalidConfig)
	}

	return val, nil
}

func parseStorageBool(
	query url.Values, key string, fallback bool, detail string,
) (bool, error) {
	val, present := querySingle(query, key)
	if !present {
		return fallback, nil
	}
	parsedBool, err := strconv.ParseBool(val)
	if err != nil {
		return false, fmt.Errorf("%w: %s", ErrInvalidConfig, detail)
	}

	return parsedBool, nil
}

// parseStorageTLS resolves the effective TLS flag: omitted follows
// the endpoint scheme (https=true); an explicit value must agree
// with the scheme, and plain http is rejected for non-loopback
// endpoints (loopback http stays valid for local MinIO).
func parseStorageTLS(query url.Values, endpointURL *url.URL) (bool, error) {
	schemeTLS := endpointURL.Scheme == "https"
	tlsVal, hasTLS := querySingle(query, queryTLS)
	if !hasTLS {
		if !schemeTLS && !isLoopbackHost(endpointURL.Hostname()) {
			return false, fmt.Errorf(
				"%w: endpoint must use https for non-loopback hosts",
				ErrInvalidConfig)
		}

		return schemeTLS, nil
	}
	tls, err := strconv.ParseBool(tlsVal)
	if err != nil {
		return false, fmt.Errorf("%w: tls is not a boolean", ErrInvalidConfig)
	}
	if tls != schemeTLS {
		return false, fmt.Errorf(
			"%w: tls contradicts endpoint scheme", ErrInvalidConfig)
	}
	if !tls && !isLoopbackHost(endpointURL.Hostname()) {
		return false, fmt.Errorf(
			"%w: endpoint must use https for non-loopback hosts",
			ErrInvalidConfig)
	}

	return tls, nil
}

// endpointKeyPrefix derives the object key prefix from an endpoint
// path: "" and "/" mean no prefix; any other path is trimmed of
// leading/trailing slashes and must be a clean multi-segment prefix
// (no empty, "." or ".." segments). The prefix is prepended to every
// object key by the store, never sent as part of the HTTP endpoint.
func endpointKeyPrefix(u *url.URL) (string, error) {
	p := strings.Trim(u.Path, "/")
	if p == "" {
		return "", nil
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: endpoint path is malformed", ErrInvalidConfig)
		}
	}

	return p, nil
}

// isLoopbackHost reports whether host is a loopback hostname or IP.
// Empty and unparseable hosts are not loopback.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}

	return ip.IsLoopback()
}

// redacted renders the parsed URL with credential values replaced.
func (p *parsedStorageURL) redacted() string {
	q := url.Values{}
	q.Set(queryEndpoint, p.endpoint)
	if p.region != "" {
		q.Set(queryRegion, p.region)
	}
	q.Set(queryForcePathStyle, strconv.FormatBool(p.forcePathStyle))
	q.Set(queryTLS, strconv.FormatBool(p.tls))
	if p.hasAccessKeyID {
		q.Set(queryAccessKeyID, "REDACTED")
	}
	if p.hasSecretKey {
		q.Set(querySecretAccessKey, "REDACTED")
	}
	if p.hasToken {
		q.Set(querySessionToken, "REDACTED")
	}

	return "s3://" + p.bucket + "?" + q.Encode()
}

// envSource reads the AWS_* credential environment (minio-go EnvAWS
// names). This storage resolve path is the only place in pkg that
// reads the credential environment.
type envSource struct {
	accessKeyID     string
	secretAccessKey string
	sessionToken    string
	hasAccessKeyID  bool
	hasSecretKey    bool
	hasToken        bool
}

func readEnvSource() envSource {
	id := os.Getenv("AWS_ACCESS_KEY_ID")
	if id == "" {
		id = os.Getenv("AWS_ACCESS_KEY")
	}
	secret := os.Getenv("AWS_SECRET_ACCESS_KEY")
	if secret == "" {
		secret = os.Getenv("AWS_SECRET_KEY")
	}
	token := os.Getenv("AWS_SESSION_TOKEN")

	return envSource{
		accessKeyID: id, secretAccessKey: secret, sessionToken: token,
		hasAccessKeyID: id != "", hasSecretKey: secret != "", hasToken: token != "",
	}
}

func resolveCredentials(parsed parsedStorageURL) (resolvedCredentials, error) {
	env := readEnvSource()

	envComplete := env.hasAccessKeyID && env.hasSecretKey
	if envComplete {
		return resolvedCredentials{
			accessKeyID: env.accessKeyID, secretAccessKey: env.secretAccessKey,
			sessionToken: env.sessionToken,
		}, nil
	}
	if env.hasAccessKeyID || env.hasSecretKey || env.hasToken {
		return resolvedCredentials{}, fmt.Errorf(
			"%w: incomplete env credentials (pair required; token requires pair)",
			ErrInvalidConfig)
	}

	urlComplete := parsed.hasAccessKeyID && parsed.hasSecretKey
	if urlComplete {
		return resolvedCredentials{
			accessKeyID: parsed.accessKeyID, secretAccessKey: parsed.secretAccessKey,
			sessionToken: parsed.sessionToken,
		}, nil
	}
	if parsed.hasAccessKeyID || parsed.hasSecretKey || parsed.hasToken {
		return resolvedCredentials{}, fmt.Errorf(
			"%w: incomplete URL credentials (pair required; token requires pair)",
			ErrInvalidConfig)
	}

	return resolvedCredentials{}, fmt.Errorf(
		"%w: no credentials (complete env pair or URL pair required)",
		ErrInvalidConfig)
}
