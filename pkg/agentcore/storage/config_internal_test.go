package storage

import (
	"net/url"
	"testing"
)

const (
	internalFakeURLID     = "FAKEACCESSKEYID"
	internalFakeURLSecret = "FAKESECRETVALUE"
	internalFakeURLToken  = "FAKETOKENVALUE"
	internalFakeEnvID     = "ENVFAKEACCESSKEY"
	internalFakeEnvSecret = "ENVFAKESECRET"
	internalFakeEnvToken  = "ENVFAKETOKEN"
	internalFakeEndpoint  = "http://127.0.0.1:9000"
)

func internalClearAWSEnv(t *testing.T) {
	t.Helper()

	for _, key := range []string{
		"AWS_ACCESS_KEY_ID", "AWS_ACCESS_KEY",
		"AWS_SECRET_ACCESS_KEY", "AWS_SECRET_KEY",
		"AWS_SESSION_TOKEN", "AWS_REGION", "AWS_DEFAULT_REGION",
	} {
		t.Setenv(key, "")
	}
}

func internalStorageURL(query url.Values) string {
	u := url.URL{Scheme: "s3", Host: "backups", RawQuery: query.Encode()}

	return u.String()
}

func internalWithURLCreds(q url.Values) url.Values {
	q.Set("access_key_id", internalFakeURLID)
	q.Set("secret_access_key", internalFakeURLSecret)

	return q
}

// Internal assertions on the resolved state Validate stores. The
// external consumer tests (config_test.go) cover the same precedence
// cases through ClientOptions; credential identity itself is only
// observable here, inside the package.
func TestValidateResolvesCredentialsInternally(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		env  map[string]string
		want resolvedConfig
	}{
		{
			name: "url pair",
			raw: internalStorageURL(
				internalWithURLCreds(url.Values{"endpoint": {internalFakeEndpoint}}),
			),
			want: resolvedConfig{
				endpoint: internalFakeEndpoint, region: "", bucket: "backups",
				accessKeyID: internalFakeURLID, secretAccessKey: internalFakeURLSecret, sessionToken: "",
				forcePathStyle: true, tls: false,
			},
		},
		{
			name: "env wins token source locked",
			raw: internalStorageURL(internalWithURLCreds(url.Values{
				"endpoint": {internalFakeEndpoint}, "session_token": {internalFakeURLToken},
			})),
			env: map[string]string{
				"AWS_ACCESS_KEY_ID": internalFakeEnvID, "AWS_SECRET_ACCESS_KEY": internalFakeEnvSecret,
				"AWS_SESSION_TOKEN": internalFakeEnvToken,
			},
			want: resolvedConfig{
				endpoint: internalFakeEndpoint, region: "", bucket: "backups",
				accessKeyID: internalFakeEnvID, secretAccessKey: internalFakeEnvSecret,
				sessionToken:   internalFakeEnvToken,
				forcePathStyle: true, tls: false,
			},
		},
		{
			name: "env aliases empty token",
			raw:  internalStorageURL(url.Values{"endpoint": {internalFakeEndpoint}}),
			env: map[string]string{
				"AWS_ACCESS_KEY": internalFakeEnvID, "AWS_SECRET_KEY": internalFakeEnvSecret,
			},
			want: resolvedConfig{
				endpoint: internalFakeEndpoint, region: "", bucket: "backups",
				accessKeyID: internalFakeEnvID, secretAccessKey: internalFakeEnvSecret, sessionToken: "",
				forcePathStyle: true, tls: false,
			},
		},
		{
			name: "primary env names win",
			raw:  internalStorageURL(url.Values{"endpoint": {internalFakeEndpoint}}),
			env: map[string]string{
				"AWS_ACCESS_KEY_ID": internalFakeEnvID, "AWS_ACCESS_KEY": "ALIASIDSHOULDLOSE",
				"AWS_SECRET_ACCESS_KEY": internalFakeEnvSecret, "AWS_SECRET_KEY": "ALIASSECRETWINLOSS",
			},
			want: resolvedConfig{
				endpoint: internalFakeEndpoint, region: "", bucket: "backups",
				accessKeyID: internalFakeEnvID, secretAccessKey: internalFakeEnvSecret, sessionToken: "",
				forcePathStyle: true, tls: false,
			},
		},
		{
			name: "url token with url pair",
			raw: internalStorageURL(internalWithURLCreds(url.Values{
				"endpoint": {"https://example.com:8443"}, "region": {"eu-west-1"},
				"force_path_style": {"false"}, "tls": {"true"}, "session_token": {internalFakeURLToken},
			})),
			want: resolvedConfig{
				endpoint: "https://example.com:8443", region: "eu-west-1", bucket: "backups",
				accessKeyID: internalFakeURLID, secretAccessKey: internalFakeURLSecret,
				sessionToken:   internalFakeURLToken,
				forcePathStyle: false, tls: true,
			},
		},
		{
			name: "endpoint path becomes key prefix and https derives tls",
			raw: internalStorageURL(internalWithURLCreds(url.Values{
				"endpoint": {"https://example.com:8443/base"},
			})),
			want: resolvedConfig{
				endpoint: "https://example.com:8443/base", keyPrefix: "base", region: "", bucket: "backups",
				accessKeyID: internalFakeURLID, secretAccessKey: internalFakeURLSecret, sessionToken: "",
				forcePathStyle: true, tls: true,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			internalClearAWSEnv(t)
			for key, val := range tc.env {
				t.Setenv(key, val)
			}
			cfg := Config{URL: tc.raw}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			resolved, err := cfg.resolve()
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if resolved == nil {
				t.Fatal("resolved is nil")
			}
			if *resolved != tc.want {
				t.Fatalf("resolved = %+v, want %+v", *resolved, tc.want)
			}
			store, err := NewS3Store(Config{URL: tc.raw})
			if err != nil {
				t.Fatalf("NewS3Store: %v", err)
			}
			if *store.cfg.resolved != tc.want {
				t.Fatalf("store resolved = %+v, want %+v", *store.cfg.resolved, tc.want)
			}
		})
	}
}
