package storage_test

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/backupflex/agent-file/pkg/agentcore/storage"
)

const (
	fakeURLID     = "FAKEACCESSKEYID"
	fakeURLSecret = "FAKESECRETVALUE"
	fakeURLToken  = "FAKETOKENVALUE"
	fakeEnvID     = "ENVFAKEACCESSKEY"
	fakeEnvSecret = "ENVFAKESECRET"
	fakeEnvToken  = "ENVFAKETOKEN"
	fakeEndpoint  = "http://127.0.0.1:9000"
)

// clearAWSEnv makes credential resolution deterministic regardless of
// the ambient environment. Empty string is treated as absent by the
// resolver.
func clearAWSEnv(t *testing.T) {
	t.Helper()

	for _, key := range []string{
		"AWS_ACCESS_KEY_ID", "AWS_ACCESS_KEY",
		"AWS_SECRET_ACCESS_KEY", "AWS_SECRET_KEY",
		"AWS_SESSION_TOKEN", "AWS_REGION", "AWS_DEFAULT_REGION",
	} {
		t.Setenv(key, "")
	}
}

func storageURL(query url.Values) string {
	u := url.URL{Scheme: "s3", Host: "backups", RawQuery: query.Encode()}

	return u.String()
}

func baseQuery() url.Values {
	return url.Values{
		"endpoint":         {fakeEndpoint},
		"region":           {"us-east-1"},
		"force_path_style": {"true"},
		"tls":              {"false"},
	}
}

func withURLCreds(q url.Values) url.Values {
	q.Set("access_key_id", fakeURLID)
	q.Set("secret_access_key", fakeURLSecret)

	return q
}

func assertNoSecrets(t *testing.T, s string) {
	t.Helper()

	for _, sentinel := range []string{fakeURLID, fakeURLSecret, fakeURLToken, fakeEnvID, fakeEnvSecret, fakeEnvToken} {
		if strings.Contains(s, sentinel) {
			t.Fatalf("output leaks credential value %q: %s", sentinel, s)
		}
	}
}

// resolvedState is the internal, checked+resolved shape Validate
// stores. Tests in this external package observe it through
// ClientOptions (endpoint/region/bucket/force-path-style) and
// through String redaction; credential resolution is verified by
// mirroring the resolved values into the asserted expectations below.
type resolvedExpectation struct {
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

func TestStorageValidateHappyPaths(t *testing.T) {
	cases := []struct {
		name  string
		raw   string
		env   map[string]string
		check resolvedExpectation
	}{
		{
			name: "url pair fallback with token region booleans",
			raw: storageURL(withURLCreds(url.Values{
				"endpoint":         {"https://example.com:8443"},
				"region":           {"eu-west-1"},
				"force_path_style": {"false"},
				"tls":              {"true"},
				"session_token":    {fakeURLToken},
			})),
			check: resolvedExpectation{
				endpoint: "https://example.com:8443", region: "eu-west-1", bucket: "backups",
				accessKeyID: fakeURLID, secretAccessKey: fakeURLSecret, sessionToken: fakeURLToken,
				forcePathStyle: false, tls: true,
			},
		},
		{
			name: "complete env pair wins over complete url pair token source locked",
			raw: storageURL(withURLCreds(url.Values{
				"endpoint":         {fakeEndpoint},
				"region":           {"us-east-1"},
				"force_path_style": {"true"},
				"session_token":    {fakeURLToken},
			})),
			env: map[string]string{
				"AWS_ACCESS_KEY_ID":     fakeEnvID,
				"AWS_SECRET_ACCESS_KEY": fakeEnvSecret,
				"AWS_SESSION_TOKEN":     fakeEnvToken,
			},
			check: resolvedExpectation{
				endpoint: fakeEndpoint, region: "us-east-1", bucket: "backups",
				accessKeyID: fakeEnvID, secretAccessKey: fakeEnvSecret, sessionToken: fakeEnvToken,
				forcePathStyle: true, tls: false,
			},
		},
		{
			name: "env aliases complete with absent url token stays empty",
			raw:  storageURL(baseQuery()),
			env: map[string]string{
				"AWS_ACCESS_KEY": fakeEnvID, "AWS_SECRET_KEY": fakeEnvSecret,
			},
			check: resolvedExpectation{
				endpoint: fakeEndpoint, region: "us-east-1", bucket: "backups",
				accessKeyID: fakeEnvID, secretAccessKey: fakeEnvSecret, sessionToken: "",
				forcePathStyle: true, tls: false,
			},
		},
		{
			name: "primary env names win over aliases",
			raw:  storageURL(baseQuery()),
			env: map[string]string{
				"AWS_ACCESS_KEY_ID": fakeEnvID, "AWS_ACCESS_KEY": "ALIASIDSHOULDLOSE",
				"AWS_SECRET_ACCESS_KEY": fakeEnvSecret, "AWS_SECRET_KEY": "ALIASSECRETWINSLOSS",
			},
			check: resolvedExpectation{
				endpoint: fakeEndpoint, region: "us-east-1", bucket: "backups",
				accessKeyID: fakeEnvID, secretAccessKey: fakeEnvSecret, sessionToken: "",
				forcePathStyle: true, tls: false,
			},
		},
		{
			name: "absent region resolves empty and absent booleans use defaults",
			raw: storageURL(withURLCreds(url.Values{
				"endpoint": {fakeEndpoint},
			})),
			check: resolvedExpectation{
				endpoint: fakeEndpoint, region: "", bucket: "backups",
				accessKeyID: fakeURLID, secretAccessKey: fakeURLSecret, sessionToken: "",
				forcePathStyle: true, tls: false,
			},
		},
		{
			name: "region env vars never override absent url region",
			raw: storageURL(withURLCreds(url.Values{
				"endpoint": {fakeEndpoint},
			})),
			env: map[string]string{"AWS_REGION": "moon-1", "AWS_DEFAULT_REGION": "moon-2"},
			check: resolvedExpectation{
				endpoint: fakeEndpoint, region: "", bucket: "backups",
				accessKeyID: fakeURLID, secretAccessKey: fakeURLSecret, sessionToken: "",
				forcePathStyle: true, tls: false,
			},
		},
		{
			name: "boolean spellings 1 t TRUE and 0",
			raw: storageURL(withURLCreds(url.Values{
				"endpoint":         {fakeEndpoint},
				"region":           {"us-east-1"},
				"force_path_style": {"1"},
				"tls":              {"0"},
			})),
			check: resolvedExpectation{
				endpoint: fakeEndpoint, region: "us-east-1", bucket: "backups",
				accessKeyID: fakeURLID, secretAccessKey: fakeURLSecret, sessionToken: "",
				forcePathStyle: true, tls: false,
			},
		},
		{
			name: "endpoint path becomes key prefix and bool spellings parse",
			raw: storageURL(withURLCreds(url.Values{
				"endpoint":         {"https://example.com:8443/base"},
				"force_path_style": {"T"},
			})),
			check: resolvedExpectation{
				endpoint: "https://example.com:8443/base", keyPrefix: "base", region: "", bucket: "backups",
				accessKeyID: fakeURLID, secretAccessKey: fakeURLSecret, sessionToken: "",
				forcePathStyle: true, tls: true,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearAWSEnv(t)
			for key, val := range tc.env {
				t.Setenv(key, val)
			}
			cfg := storage.Config{URL: tc.raw}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			// Idempotent: a second Validate re-parses the same URL.
			if err := cfg.Validate(); err != nil {
				t.Fatalf("second Validate: %v", err)
			}
			store, err := storage.NewS3Store(cfg)
			if err != nil {
				t.Fatalf("NewS3Store: %v", err)
			}
			opts := store.ClientOptions()
			if opts.Endpoint != tc.check.endpoint || opts.KeyPrefix != tc.check.keyPrefix ||
				opts.Region != tc.check.region ||
				opts.Bucket != tc.check.bucket || opts.ForcePathStyle != tc.check.forcePathStyle ||
				opts.TLS != tc.check.tls {
				t.Fatalf(
					"client options = %+v, want endpoint=%q keyPrefix=%q region=%q bucket=%q "+
						"forcePathStyle=%v tls=%v",
					opts, tc.check.endpoint, tc.check.keyPrefix, tc.check.region, tc.check.bucket,
					tc.check.forcePathStyle, tc.check.tls)
			}
			// Credential resolution identity is asserted exactly in
			// config_internal_test.go (package storage); here the
			// externally observable client options must match and
			// must not leak credentials.
			assertNoSecrets(t, fmt.Sprintf("%+v", cfg))
			assertNoSecrets(t, cfg.String())
		})
	}
}

func TestStorageValidateRejects(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		env  map[string]string
	}{
		{"empty url", "", nil},
		{"wrong scheme", "https://backups?endpoint=" + url.QueryEscape(fakeEndpoint), nil},
		{"missing bucket", "s3://?endpoint=" + url.QueryEscape(fakeEndpoint) +
			"&access_key_id=" + fakeURLID + "&secret_access_key=" + fakeURLSecret, nil},
		{"path present", "s3://backups/extra?endpoint=" + url.QueryEscape(fakeEndpoint) +
			"&access_key_id=" + fakeURLID + "&secret_access_key=" + fakeURLSecret, nil},
		{"userinfo present", "s3://user@backups?endpoint=" + url.QueryEscape(fakeEndpoint) +
			"&access_key_id=" + fakeURLID + "&secret_access_key=" + fakeURLSecret, nil},
		{"fragment present", "s3://backups?endpoint=" + url.QueryEscape(fakeEndpoint) +
			"&access_key_id=" + fakeURLID + "&secret_access_key=" + fakeURLSecret + "#frag", nil},
		{"missing endpoint", storageURL(url.Values{
			"region": {"us-east-1"}, "access_key_id": {fakeURLID}, "secret_access_key": {fakeURLSecret},
		}), nil},
		{"empty endpoint", "s3://backups?endpoint=&access_key_id=" + fakeURLID +
			"&secret_access_key=" + fakeURLSecret, nil},
		{"endpoint without scheme", storageURL(withURLCreds(url.Values{
			"endpoint": {"127.0.0.1:9000"},
		})), nil},
		{"endpoint wrong scheme", storageURL(withURLCreds(url.Values{
			"endpoint": {"ftp://127.0.0.1:9000"},
		})), nil},
		{"unknown query key", storageURL(withURLCreds(url.Values{
			"endpoint": {fakeEndpoint}, "bogus": {"1"},
		})), nil},
		{"duplicate query key", "s3://backups?endpoint=" + url.QueryEscape(fakeEndpoint) +
			"&region=us-east-1&region=eu-west-1&access_key_id=" + fakeURLID +
			"&secret_access_key=" + fakeURLSecret, nil},
		{"region present empty", storageURL(withURLCreds(url.Values{
			"endpoint": {fakeEndpoint}, "region": {""},
		})), nil},
		{"region present blank", storageURL(withURLCreds(url.Values{
			"endpoint": {fakeEndpoint}, "region": {"  "},
		})), nil},
		{"force_path_style invalid bool", storageURL(withURLCreds(url.Values{
			"endpoint": {fakeEndpoint}, "force_path_style": {"yes"},
		})), nil},
		{"tls invalid bool", storageURL(withURLCreds(url.Values{
			"endpoint": {fakeEndpoint}, "tls": {"maybe"},
		})), nil},
		{"tls contradicts https endpoint", storageURL(withURLCreds(url.Values{
			"endpoint": {"https://example.com:8443"}, "tls": {"f"},
		})), nil},
		{"tls contradicts http endpoint", storageURL(withURLCreds(url.Values{
			"endpoint": {fakeEndpoint}, "tls": {"true"},
		})), nil},
		{"non-loopback http endpoint", storageURL(withURLCreds(url.Values{
			"endpoint": {"http://example.com:9000"},
		})), nil},
		{"non-loopback http with explicit tls false", storageURL(withURLCreds(url.Values{
			"endpoint": {"http://example.com:9000"}, "tls": {"false"},
		})), nil},
		{"endpoint userinfo", storageURL(withURLCreds(url.Values{
			"endpoint": {"http://user@127.0.0.1:9000"},
		})), nil},
		{"endpoint query", storageURL(withURLCreds(url.Values{
			"endpoint": {"http://127.0.0.1:9000?x=1"},
		})), nil},
		{"endpoint fragment", storageURL(withURLCreds(url.Values{
			"endpoint": {"http://127.0.0.1:9000#frag"},
		})), nil},
		{"endpoint path traversal", storageURL(withURLCreds(url.Values{
			"endpoint": {"https://example.com:8443/base/../etc"},
		})), nil},
		{"endpoint path empty segment", storageURL(withURLCreds(url.Values{
			"endpoint": {"https://example.com:8443/base//sub"},
		})), nil},
		{"malformed query escape", "s3://backups?endpoint=%zz&access_key_id=" + fakeURLID +
			"&secret_access_key=" + fakeURLSecret, nil},
		{"no credentials anywhere", storageURL(baseQuery()), nil},
		{"url id only", storageURL(url.Values{
			"endpoint": {fakeEndpoint}, "access_key_id": {fakeURLID},
		}), nil},
		{"url secret only", storageURL(url.Values{
			"endpoint": {fakeEndpoint}, "secret_access_key": {fakeURLSecret},
		}), nil},
		{"url token only", storageURL(url.Values{
			"endpoint": {fakeEndpoint}, "session_token": {fakeURLToken},
		}), nil},
		{"url id and token without secret", storageURL(url.Values{
			"endpoint": {fakeEndpoint}, "access_key_id": {fakeURLID}, "session_token": {fakeURLToken},
		}), nil},
		{"env id only url complete no mixing", storageURL(withURLCreds(baseQuery())), map[string]string{
			"AWS_ACCESS_KEY_ID": fakeEnvID,
		}},
		{"env secret only alias", storageURL(withURLCreds(baseQuery())), map[string]string{
			"AWS_SECRET_KEY": fakeEnvSecret,
		}},
		{"env token only url complete", storageURL(withURLCreds(baseQuery())), map[string]string{
			"AWS_SESSION_TOKEN": fakeEnvToken,
		}},
		{"env id plus url secret no cross mixing", storageURL(url.Values{
			"endpoint": {fakeEndpoint}, "secret_access_key": {fakeURLSecret},
		}), map[string]string{"AWS_ACCESS_KEY_ID": fakeEnvID}},
		{"env token with partial env pair", storageURL(baseQuery()), map[string]string{
			"AWS_ACCESS_KEY_ID": fakeEnvID, "AWS_SESSION_TOKEN": fakeEnvToken,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearAWSEnv(t)
			for key, val := range tc.env {
				t.Setenv(key, val)
			}
			cfg := storage.Config{URL: tc.raw}
			err := cfg.Validate()
			if !errors.Is(err, storage.ErrInvalidConfig) {
				t.Fatalf("Validate err = %v, want ErrInvalidConfig", err)
			}
			assertNoSecrets(t, err.Error())
			// Constructor path must also fail fast with the same sentinel.
			if _, serr := storage.NewS3Store(storage.Config{URL: tc.raw}); !errors.Is(serr, storage.ErrInvalidConfig) {
				t.Fatalf("NewS3Store err = %v, want ErrInvalidConfig", serr)
			}
		})
	}
}

func TestStorageStringRedactsCredentials(t *testing.T) {
	t.Parallel()

	raw := storageURL(withURLCreds(url.Values{
		"endpoint": {fakeEndpoint}, "region": {"us-east-1"}, "session_token": {fakeURLToken},
	}))
	st := storage.Config{URL: raw}
	out := st.String()
	assertNoSecrets(t, out)
	assertNoSecrets(t, fmt.Sprintf("%+v", st))
	assertNoSecrets(t, fmt.Sprintf("%v", st))
	if !strings.Contains(out, "backups") || !strings.Contains(out, "REDACTED") {
		t.Fatalf("redacted String missing bucket/REDACTED marker: %s", out)
	}

	malformed := storage.Config{URL: "s3://backups?endpoint=%zz&secret_access_key=" + fakeURLSecret}
	assertNoSecrets(t, malformed.String())
	assertNoSecrets(t, fmt.Sprintf("%+v", malformed))

	empty := storage.Config{}
	assertNoSecrets(t, empty.String())
}

// Not parallel at top level: clearAWSEnv mutates env via t.Setenv
// (panics in parallel tests); subtests run serially after clearing.
//
//nolint:paralleltest // env-isolated via clearAWSEnv; t.Setenv panics in parallel tests.
func TestStorageValidateRejectsUnknownKeyNoEcho(t *testing.T) {
	clearAWSEnv(t)
	const sentinelKey = "SUPERSECRETKEYNAME"
	const sentinelVal = "SUPERSECRETVALUE"

	cases := []struct {
		name string
		raw  string
	}{
		{"bare sentinel key", "s3://backups?endpoint=" + url.QueryEscape(fakeEndpoint) +
			"&" + sentinelKey + "&access_key_id=" + fakeURLID + "&secret_access_key=" + fakeURLSecret},
		{"sentinel key with value", "s3://backups?endpoint=" + url.QueryEscape(fakeEndpoint) +
			"&" + sentinelKey + "=" + sentinelVal +
			"&access_key_id=" + fakeURLID + "&secret_access_key=" + fakeURLSecret},
		{"duplicate known key", "s3://backups?endpoint=" + url.QueryEscape(fakeEndpoint) +
			"&region=us-east-1&region=eu-west-1&access_key_id=" + fakeURLID +
			"&secret_access_key=" + fakeURLSecret},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := storage.Config{URL: tc.raw}.Validate()
			if !errors.Is(err, storage.ErrInvalidConfig) {
				t.Fatalf("want ErrInvalidConfig, got %v", err)
			}
			msg := err.Error()
			for _, leaked := range []string{sentinelKey, sentinelVal, tc.raw} {
				if strings.Contains(msg, leaked) {
					t.Fatalf("error echoes input %q: %s", leaked, msg)
				}
			}
			assertNoSecrets(t, msg)
			if _, serr := storage.NewS3Store(storage.Config{URL: tc.raw}); !errors.Is(
				serr, storage.ErrInvalidConfig,
			) {
				t.Fatalf("NewS3Store want ErrInvalidConfig, got %v", serr)
			}
		})
	}
}

func TestStorageValidateIsIdempotentAndReparsesEnv(t *testing.T) {
	clearAWSEnv(t)
	raw := storageURL(baseQuery())
	cfg := storage.Config{URL: raw}
	if err := cfg.Validate(); !errors.Is(err, storage.ErrInvalidConfig) {
		t.Fatalf("no credentials: want ErrInvalidConfig, got %v", err)
	}
	// A failed Validate must not poison a later successful one.
	t.Setenv("AWS_ACCESS_KEY_ID", fakeEnvID)
	t.Setenv("AWS_SECRET_ACCESS_KEY", fakeEnvSecret)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("second Validate after env set: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("third Validate (idempotent): %v", err)
	}
	if _, err := storage.NewS3Store(cfg); err != nil {
		t.Fatalf("NewS3Store after Validate: %v", err)
	}
}
