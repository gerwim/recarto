package secretfilter

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func assertRejected(t *testing.T, err error, wantField, wantRule, wantPrefix, secretToRedact string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected rejection (field=%s rule=%s), got nil", wantField, wantRule)
	}
	var rej *RejectedError
	if !errors.As(err, &rej) {
		t.Fatalf("expected *RejectedError, got %T: %v", err, err)
	}
	if rej.Finding.Field != wantField {
		t.Errorf("Field = %q, want %q (err=%v)", rej.Finding.Field, wantField, err)
	}
	if rej.Finding.Rule != wantRule {
		t.Errorf("Rule = %q, want %q (err=%v)", rej.Finding.Rule, wantRule, err)
	}
	if rej.Finding.Prefix != wantPrefix {
		t.Errorf("Prefix = %q, want %q (err=%v)", rej.Finding.Prefix, wantPrefix, err)
	}
	msg := err.Error()
	if !strings.Contains(msg, wantField) || !strings.Contains(msg, wantRule) {
		t.Errorf("error %q missing field %q or rule %q", msg, wantField, wantRule)
	}
	if wantPrefix == "" && strings.Contains(msg, "prefix:") {
		t.Errorf("error %q unexpectedly includes prefix", msg)
	}
	if secretToRedact != "" && strings.Contains(msg, secretToRedact) {
		t.Errorf("error %q leaked secret %q", msg, secretToRedact)
	}
}

func TestTier1Rules(t *testing.T) {
	cases := []struct {
		name       string
		text       string
		rule       string
		prefix     string
		wantHidden string
	}{
		{
			name:       "pem_private_key",
			text:       "-----BEGIN " + "PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC\n-----END PRIVATE KEY-----",
			rule:       "pem_private_key",
			prefix:     "-----BEGIN ... PRIVATE KEY-----",
			wantHidden: "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC",
		},
		{
			name:       "pem_rsa_private_key",
			text:       "-----BEGIN " + "RSA PRIVATE KEY-----\nABC123\n-----END RSA PRIVATE KEY-----",
			rule:       "pem_private_key",
			prefix:     "-----BEGIN ... PRIVATE KEY-----",
			wantHidden: "ABC123",
		},
		{
			name:   "pem_ec_private_key",
			text:   "-----BEGIN " + "EC PRIVATE KEY-----",
			rule:   "pem_private_key",
			prefix: "-----BEGIN ... PRIVATE KEY-----",
		},
		{
			name:   "pem_openssh_private_key",
			text:   "-----BEGIN " + "OPENSSH PRIVATE KEY-----",
			rule:   "pem_private_key",
			prefix: "-----BEGIN ... PRIVATE KEY-----",
		},
		{
			name:   "pem_encrypted_private_key",
			text:   "-----BEGIN " + "ENCRYPTED PRIVATE KEY-----",
			rule:   "pem_private_key",
			prefix: "-----BEGIN ... PRIVATE KEY-----",
		},
		{
			name:   "pem_pgp_private_key_block",
			text:   "-----BEGIN " + "PGP PRIVATE KEY BLOCK-----",
			rule:   "pem_private_key",
			prefix: "-----BEGIN ... PRIVATE KEY-----",
		},
		{
			name:       "github_ghp",
			text:       "token ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6",
			rule:       "github_token",
			prefix:     "ghp_...",
			wantHidden: "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6",
		},
		{
			name:       "github_gho",
			text:       "gho_" + "A1b2C3d4E5f6G7h8I9j0",
			rule:       "github_token",
			prefix:     "gho_...",
			wantHidden: "gho_" + "A1b2C3d4E5f6G7h8I9j0",
		},
		{
			name:       "github_ghu",
			text:       "ghu_" + "A1b2C3d4E5f6G7h8I9j0",
			rule:       "github_token",
			prefix:     "ghu_...",
			wantHidden: "ghu_" + "A1b2C3d4E5f6G7h8I9j0",
		},
		{
			name:       "github_ghs",
			text:       "ghs_" + "A1b2C3d4E5f6G7h8I9j0",
			rule:       "github_token",
			prefix:     "ghs_...",
			wantHidden: "ghs_" + "A1b2C3d4E5f6G7h8I9j0",
		},
		{
			name:       "github_pat",
			text:       "github_pat_" + "11ABCDEFG0123456789_xyz",
			rule:       "github_token",
			prefix:     "github_pat_...",
			wantHidden: "github_pat_" + "11ABCDEFG0123456789_xyz",
		},
		{
			name:       "aws_akia",
			text:       "AKIA" + "1234567890ABCDEF",
			rule:       "aws_access_key_id",
			prefix:     "AKIA...",
			wantHidden: "AKIA" + "1234567890ABCDEF",
		},
		{
			name:       "aws_asia",
			text:       "ASIA" + "1234567890ABCDEF",
			rule:       "aws_access_key_id",
			prefix:     "ASIA...",
			wantHidden: "ASIA" + "1234567890ABCDEF",
		},
		{
			name:       "stripe_live",
			text:       "sk_live_" + "51AbCdEfGhIjKlMnOpQrStUvWxYz",
			rule:       "stripe_live_key",
			prefix:     "sk_live_...",
			wantHidden: "sk_live_" + "51AbCdEfGhIjKlMnOpQrStUvWxYz",
		},
		{
			name:       "stripe_restricted",
			text:       "rk_live_" + "51AbCdEfGhIjKlMnOpQrStUvWxYz",
			rule:       "stripe_restricted_key",
			prefix:     "rk_live_...",
			wantHidden: "rk_live_" + "51AbCdEfGhIjKlMnOpQrStUvWxYz",
		},
		{
			name:       "stripe_whsec",
			text:       "whsec_" + "1234567890abcdef1234567890abcdef",
			rule:       "stripe_webhook_secret",
			prefix:     "whsec_...",
			wantHidden: "whsec_" + "1234567890abcdef1234567890abcdef",
		},
		{
			name:       "slack_xoxb",
			text:       "xoxb-" + "1234567890-1234567890-abcdef123456",
			rule:       "slack_token",
			prefix:     "xoxb-...",
			wantHidden: "xoxb-" + "1234567890-1234567890-abcdef123456",
		},
		{
			name:       "slack_xoxa_trailing_dash",
			text:       "xoxa-" + "1234567890-abcdef-",
			rule:       "slack_token",
			prefix:     "xoxa-...",
			wantHidden: "xoxa-" + "1234567890-abcdef-",
		},
		{
			name:       "slack_xoxp",
			text:       "xoxp-" + "1234567890-abcdef",
			rule:       "slack_token",
			prefix:     "xoxp-...",
			wantHidden: "xoxp-" + "1234567890-abcdef",
		},
		{
			name:       "slack_xoxr",
			text:       "xoxr-" + "1234567890-abcdef",
			rule:       "slack_token",
			prefix:     "xoxr-...",
			wantHidden: "xoxr-" + "1234567890-abcdef",
		},
		{
			name:       "slack_xoxs",
			text:       "xoxs-" + "1234567890-abcdef",
			rule:       "slack_token",
			prefix:     "xoxs-...",
			wantHidden: "xoxs-" + "1234567890-abcdef",
		},
		{
			name:       "anthropic_key",
			text:       "sk-ant-" + "api03-AbCdEfGhIjKlMnOpQrStUvWxYz",
			rule:       "anthropic_api_key",
			prefix:     "sk-ant-...",
			wantHidden: "sk-ant-" + "api03-AbCdEfGhIjKlMnOpQrStUvWxYz",
		},
		{
			name:       "openai_proj_key",
			text:       "sk-proj-" + "AbCdEfGhIjKlMnOpQrStUvWxYz",
			rule:       "openai_project_key",
			prefix:     "sk-proj-...",
			wantHidden: "sk-proj-" + "AbCdEfGhIjKlMnOpQrStUvWxYz",
		},
		{
			name:       "llm_generic_sk",
			text:       "sk-" + "AbCdEfGhIjKlMnOpQrSt12",
			rule:       "llm_api_key",
			prefix:     "sk-...",
			wantHidden: "sk-" + "AbCdEfGhIjKlMnOpQrSt12",
		},
		{
			name:       "jwt_standard",
			text:       "eyJ" + "hbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9." + "eyJzdWIiOiIxMjM0NTY3ODkwIn0." + "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
			rule:       "jwt",
			prefix:     "eyJ...",
			wantHidden: "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_" + "adQssw5c",
		},
		{
			name:       "jwt_trailing_dash",
			text:       "eyJ" + "hbGciOiJIUzM4NCJ9." + "eyJzdWIiOiJhYmNkZWYifQ." + "AbCdEfGhIjKlMnOpQrStUvWxYz012345-",
			rule:       "jwt",
			prefix:     "eyJ...",
			wantHidden: "AbCdEfGhIjKlMnOpQrSt" + "UvWxYz012345-",
		},
		{
			name:       "jwt_sentence_period",
			text:       "The previous token was eyJ" + "hbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9." + "eyJzdWIiOiIxMjM0NTY3ODkwIn0." + "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c.",
			rule:       "jwt",
			prefix:     "eyJ...",
			wantHidden: "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_" + "adQssw5c",
		},
		{
			name:       "jwt_ellipsis",
			text:       "token eyJ" + "hbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9." + "eyJzdWIiOiIxMjM0NTY3ODkwIn0." + "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c...",
			rule:       "jwt",
			prefix:     "eyJ...",
			wantHidden: "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_" + "adQssw5c",
		},
		{
			name:       "jwt_prose_next_sentence",
			text:       "Token was eyJ" + "hbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9." + "eyJzdWIiOiIxMjM0NTY3ODkwIn0." + "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c. Rotate immediately.",
			rule:       "jwt",
			prefix:     "eyJ...",
			wantHidden: "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_" + "adQssw5c",
		},
		{
			name:       "jwt_trailing_dash_period",
			text:       "Rotated eyJ" + "hbGciOiJIUzM4NCJ9." + "eyJzdWIiOiJhYmNkZWYifQ." + "AbCdEfGhIjKlMnOpQrStUvWxYz012345-.",
			rule:       "jwt",
			prefix:     "eyJ...",
			wantHidden: "AbCdEfGhIjKlMnOpQrSt" + "UvWxYz012345-",
		},
		{
			name:       "basic_auth_https",
			text:       "connect to https://admin:" + "SuperSecretPass99@db.internal.corp/app",
			rule:       "basic_auth_url",
			prefix:     "",
			wantHidden: "SuperSecretPass99",
		},
		{
			name:       "basic_auth_http",
			text:       "http://deploy:" + "MyProdPass123!@10.0.1.5:8080/hook",
			rule:       "basic_auth_url",
			prefix:     "",
			wantHidden: "MyProdPass123!",
		},
		{
			name:       "bearer_plain",
			text:       "Authorization: Bearer " + "AbCdEf1234567890GhIjKlMnOpQr",
			rule:       "bearer_token",
			prefix:     "",
			wantHidden: "AbCdEf1234567890" + "GhIjKlMnOpQr",
		},
		{
			name:       "bearer_json_quoted",
			text:       `"Authorization": "Bearer ` + `AbCdEf1234567890GhIjKlMnOpQr"`,
			rule:       "bearer_token",
			prefix:     "",
			wantHidden: "AbCdEf1234567890" + "GhIjKlMnOpQr",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, field := range []string{"body", "reason"} {
				err := CheckText(field, tc.text)
				assertRejected(t, err, field, tc.rule, tc.prefix, tc.wantHidden)
			}
		})
	}
}

func TestTier1SafeCases(t *testing.T) {
	safe := []string{
		"-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8A\n-----END PUBLIC KEY-----",
		"-----BEGIN CERTIFICATE-----\nMIIDXTCCAkWgAwIBAgIJ\n-----END CERTIFICATE-----",
		"stripe test key sk_test_51AbCdEfGhIjKlMnOpQrStUvWxYz",
		"stripe publishable pk_live_51AbCdEfGhIjKlMnOpQrStUvWxYz",
		"slug my-sk-AbCdEfGhIjKlMnOpQrSt12",
		"Authorization: Bearer short123",
		"xoxb----------",
		"postgres://" + "user:pass@db.internal/app",
	}
	for _, text := range safe {
		if err := CheckText("body", text); err != nil {
			t.Errorf("unexpected rejection for %q: %v", text, err)
		}
	}
}

func TestTier2Rules(t *testing.T) {
	highEnt := "Xy9#kL2$mP7@qR4!vZ8&nW3"
	passphrase := "Correct Horse Battery Staple 29!"

	keys := []string{
		"password", "passwd", "secret", "api_key", "apikey",
		"access_token", "auth_token", "private_key", "client_secret", "connection_string",
		"DB_PASSWORD", "STRIPE_API_KEY", "AppClientSecret", "client-secret",
	}
	for _, k := range keys {
		for _, sep := range []string{" = ", ": ", " := ", "="} {
			text := k + sep + highEnt
			err := CheckText("body", text)
			assertRejected(t, err, "body", "high_entropy_secret", "", highEnt)
		}
		// Space + quoted form.
		err := CheckText("body", k+` "`+passphrase+`"`)
		assertRejected(t, err, "body", "high_entropy_secret", "", passphrase)
	}

	// Slash-containing high-entropy mixed-class value.
	slashVal := "aB3/cD9+" + "eF2/gH8+" + "iJ4/kL7="
	err := CheckText("body", `secret = "`+slashVal+`"`)
	assertRejected(t, err, "body", "high_entropy_secret", "", slashVal)

	// Boundary cases that must be accepted.
	accepted := []string{
		"password = Ab1!Cd2@Ef3#Gh4$Ij5",                   // len 19 (< 20)
		"password = aaaaaaaaaaaaaaaaaaaaaaaa",              // low entropy, single class
		"password = abababababababababababab",              // low entropy (< 3.8)
		"secret = stripe_webhook_signing_secret_key",       // single-case snake_case identifier
		"api_key = MY_PRODUCTION_API_KEY_NAME",             // single-case UPPER_SNAKE identifier
		"password = " + "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4", // low entropy repeated hex
	}
	for _, text := range accepted {
		if err := CheckText("body", text); err != nil {
			t.Errorf("unexpected rejection for %q: %v", text, err)
		}
	}
}

func TestAllowlistAndAntiBypass(t *testing.T) {
	allowed := []string{
		"pm_card_visa",
		"tok_visa_debit",
		"sk_live_REDACTED_0000000000000000",
		"ghp_exampleToken1234567890",
		"AKIAIOSFODNN7EXAMPLE",
		"api_key = <your_api_key_here_12345>",
		"api_key = ${MY_API_KEY_SECRET_VALUE}",
		"password = changeme_please_1234567890",
		"https://" + "user:pass@example.com/path",
		"https://" + "admin:changeme@db.internal/app",
		"Authorization: Bearer <bearer_token_placeholder_value>",
		"commit 4b825dc642cb6eb9a060e54bf8d69288fbee4904",
		"memory id 019ea406-9b42-7678-8de3-74ca8cfda043",
		`connection_string = "postgres://` + `user:pass@db.internal/app"`,
		`connection_string = "redis://` + `user:password@cache.internal:6379/0"`,
		`connection_string = "redis://` + `:password@cache.internal:6379/0"`,
		`connection_string = "postgres://` + `user:${DB_PASS}@db.internal/app"`,
		`connection_string = "postgres://` + `admin:SyntheticDummyVal987!@example.com/app"`,
		"Authorization: Bearer ${MY_API_KEY_SECRET_VALUE}",
		`{"Authorization": "Bearer ${MY_API_KEY_SECRET_VALUE}"}`,
		"https://" + "admin:SyntheticDummyVal987!@api.example.com/path",
		"https://" + "admin:SyntheticDummyVal987!@db.example/path",
		"https://" + "admin:SyntheticDummyVal987!@<host>/path",
		"https://" + "admin:SyntheticDummyVal987!@${DB_HOST}/path",
		"https://" + "admin:SyntheticDummyVal987!@example.com.",
	}
	for _, text := range allowed {
		for _, field := range []string{"body", "reason"} {
			if err := CheckText(field, text); err != nil {
				t.Errorf("expected allowlisted text %q in %s to pass, got: %v", text, field, err)
			}
		}
	}

	synthPass := "SyntheticActual" + "Password987!"

	// Surrounding allowlist words and non-reserved domains containing placeholder
	// substrings must NOT bypass a real secret.
	bypassAttempts := []struct {
		text       string
		rule       string
		prefix     string
		wantHidden string
	}{
		{
			text:       "for example, use sk_live_" + "51AbCdEfGhIjKlMnOpQrStUvWxYz",
			rule:       "stripe_live_key",
			prefix:     "sk_live_...",
			wantHidden: "sk_live_" + "51AbCdEfGhIjKlMnOpQrStUvWxYz",
		},
		{
			text:       "REDACTED note: ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6",
			rule:       "github_token",
			prefix:     "ghp_...",
			wantHidden: "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6",
		},
		{
			text:       `secret = "019ea406-` + `9b42-7678-8de3-74ca8cfda043"`,
			rule:       "high_entropy_secret",
			prefix:     "",
			wantHidden: "019ea406-" + "9b42-7678-8de3-74ca8cfda043",
		},
		{
			text:       "https://admin:" + synthPass + "@api.example-business.com/path",
			rule:       "basic_auth_url",
			prefix:     "",
			wantHidden: synthPass,
		},
		{
			text:       "https://admin:" + synthPass + "@redacted-corp.internal/path",
			rule:       "basic_auth_url",
			prefix:     "",
			wantHidden: synthPass,
		},
		{
			text:       "https://admin:" + synthPass + "@changeme-db.prod.net/path",
			rule:       "basic_auth_url",
			prefix:     "",
			wantHidden: synthPass,
		},
		{
			text:       "https://admin:" + synthPass + "@notexample.com/path",
			rule:       "basic_auth_url",
			prefix:     "",
			wantHidden: synthPass,
		},
		{
			text:       "https://admin:" + synthPass + "@${ENV}.prod.corp.com/path",
			rule:       "basic_auth_url",
			prefix:     "",
			wantHidden: synthPass,
		},
		{
			text:       `connection_string = "postgres://admin:` + synthPass + `@api.example-business.com/app"`,
			rule:       "basic_auth_url",
			prefix:     "",
			wantHidden: synthPass,
		},
		{
			text:       `connection_string = "redis://admin:` + synthPass + `@redacted-corp.internal:6379/0"`,
			rule:       "basic_auth_url",
			prefix:     "",
			wantHidden: synthPass,
		},
		{
			text:       `connection_string = "postgres://admin:` + synthPass + `@db.internal/example_app"`,
			rule:       "basic_auth_url",
			prefix:     "",
			wantHidden: synthPass,
		},
	}
	for _, tc := range bypassAttempts {
		for _, field := range []string{"body", "reason"} {
			err := CheckText(field, tc.text)
			assertRejected(t, err, field, tc.rule, tc.prefix, tc.wantHidden)
		}
	}
}

func TestCheckExtra(t *testing.T) {
	realGH := "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6"
	highEnt := "Xy9#kL2$mP7@qR4!vZ8&nW3"

	// Nested structures & deterministic paths.
	err := CheckExtra(map[string]any{
		"root_cause": "leaked " + realGH,
		"tags":       []string{"safe"},
	})
	assertRejected(t, err, "extra.root_cause", "github_token", "ghp_...", realGH)

	err = CheckExtra(map[string]any{
		"tags": []string{"safe", realGH},
	})
	assertRejected(t, err, "extra.tags", "github_token", "ghp_...", realGH)

	err = CheckExtra(map[string]any{
		"nested": map[string]any{
			"items": []any{
				map[string]string{"token": realGH},
			},
		},
	})
	assertRejected(t, err, "extra.nested.items.token", "github_token", "ghp_...", realGH)

	// Tier-2 credential map key.
	err = CheckExtra(map[string]any{
		"api_key": highEnt,
	})
	assertRejected(t, err, "extra.api_key", "high_entropy_secret", "", highEnt)

	// Secret-bearing map keys must never leak into error message.
	for _, tc := range []struct {
		name  string
		extra map[string]any
		field string
		rule  string
		sec   string
	}{
		{
			name:  "top_level_tier1_key",
			extra: map[string]any{realGH: realGH},
			field: "extra.<key>",
			rule:  "github_token",
			sec:   realGH,
		},
		{
			name:  "top_level_tier1_key_safe_val",
			extra: map[string]any{realGH: "ok"},
			field: "extra.<key>",
			rule:  "github_token",
			sec:   realGH,
		},
		{
			name:  "nested_tier1_key",
			extra: map[string]any{"nested": map[string]any{realGH: "ok"}},
			field: "extra.nested.<key>",
			rule:  "github_token",
			sec:   realGH,
		},
		{
			name:  "non_string_map_key",
			extra: map[string]any{"custom": map[any]any{realGH: "ok"}},
			field: "extra.custom.<key>",
			rule:  "github_token",
			sec:   realGH,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckExtra(tc.extra)
			if err == nil {
				t.Fatal("expected rejection, got nil")
			}
			var rej *RejectedError
			if !errors.As(err, &rej) {
				t.Fatalf("expected *RejectedError, got %T", err)
			}
			if rej.Finding.Field != tc.field {
				t.Errorf("Field = %q, want %q", rej.Finding.Field, tc.field)
			}
			if rej.Finding.Rule != tc.rule {
				t.Errorf("Rule = %q, want %q", rej.Finding.Rule, tc.rule)
			}
			if strings.Contains(err.Error(), tc.sec) {
				t.Errorf("error %q leaked secret key %q", err.Error(), tc.sec)
			}
		})
	}

	// Non-reserved domain connection_string in Extra is rejected without leaking.
	synthPass := "SyntheticActual" + "Password987!"
	err = CheckExtra(map[string]any{
		"connection_string": "postgres://admin:" + synthPass + "@api.example-business.com/app",
	})
	assertRejected(t, err, "extra.connection_string", "basic_auth_url", "", synthPass)

	// Safe extra passes, including placeholder connection strings.
	if err := CheckExtra(map[string]any{
		"error_message":     "database locked",
		"root_cause":        "long-running read transaction",
		"tags":              []string{"sqlite", "concurrency"},
		"nested":            map[string]string{"sha": "4b825dc642cb6eb9a060e54bf8d69288fbee4904"},
		"connection_string": "postgres://" + "user:pass@db.internal/app",
	}); err != nil {
		t.Errorf("unexpected rejection for safe extra: %v", err)
	}
}

func TestCheckTextTrailingTier2KeySegments(t *testing.T) {
	highEnt := "Xy9#kL2$mP7@qR4!vZ8&nW3"
	for _, key := range []string{"AWS_SECRET_ACCESS_KEY", "SECRET_KEY_BASE", "api_key_prod"} {
		err := CheckText("body", key+"="+highEnt)
		assertRejected(t, err, "body", "high_entropy_secret", "", highEnt)

		err = CheckExtra(map[string]any{key: highEnt})
		assertRejected(t, err, "extra."+key, "high_entropy_secret", "", highEnt)
	}

	// Unrelated words like "secretary" must not trigger Tier-2.
	if err := CheckText("body", "secretary="+highEnt); err != nil {
		t.Errorf("unexpected rejection for secretary=: %v", err)
	}
	if err := CheckExtra(map[string]any{"secretary": highEnt}); err != nil {
		t.Errorf("unexpected rejection for extra.secretary: %v", err)
	}
}

func TestCheckTextNonHTTPCredentialURLs(t *testing.T) {
	synthPass := "SyntheticActual" + "Password987!"
	for _, u := range []string{
		"postgres://admin:" + synthPass + "@db.internal:5432/app",
		"mysql://admin:" + synthPass + "@db.internal:3306/app",
		"mongodb+srv://admin:" + synthPass + "@cluster0.internal/app",
		"redis://:" + synthPass + "@cache.internal:6379/0",
		"amqp://admin:" + synthPass + "@mq.internal:5672/",
	} {
		err := CheckText("body", u)
		assertRejected(t, err, "body", "basic_auth_url", "", synthPass)
	}

	// Placeholder hosts and passwords remain allowed.
	for _, u := range []string{
		"postgres://admin:" + synthPass + "@example.com/app",
		"mysql://admin:changeme@db.internal:3306/app",
		"redis://:<password>@cache.internal:6379/0",
		"amqp://user:pass@mq.internal:5672/",
	} {
		if err := CheckText("body", u); err != nil {
			t.Errorf("unexpected rejection for placeholder URL %q: %v", u, err)
		}
	}
}

func TestCheckTextNewTier1RulesAndBasicAuthHeader(t *testing.T) {
	basicReal := base64.StdEncoding.EncodeToString([]byte("svcuser:SyntheticActual" + "Pass987!"))
	basicKeyOnly := base64.StdEncoding.EncodeToString([]byte("apiKeyTokenValue987654:"))
	basicPlaceholder := base64.StdEncoding.EncodeToString([]byte("user:pass"))

	cases := []struct {
		name       string
		text       string
		rule       string
		prefix     string
		wantHidden string
	}{
		{
			name:       "openai_svcacct",
			text:       "sk-svcacct-" + "A1b2C3d4E5f6G7h8I9j0",
			rule:       "openai_service_account_key",
			prefix:     "sk-svcacct-...",
			wantHidden: "A1b2C3d4E5f6G7h8I9j0",
		},
		{
			name:       "openai_admin",
			text:       "sk-admin-" + "A1b2C3d4E5f6G7h8I9j0",
			rule:       "openai_admin_key",
			prefix:     "sk-admin-...",
			wantHidden: "A1b2C3d4E5f6G7h8I9j0",
		},
		{
			name:       "google_api_key",
			text:       "AIza" + "SyA1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q",
			rule:       "google_api_key",
			prefix:     "AIza...",
			wantHidden: "SyA1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q",
		},
		{
			name:       "gitlab_token",
			text:       "glpat-" + "A1b2C3d4E5f6G7h8I9j0",
			rule:       "gitlab_token",
			prefix:     "glpat-...",
			wantHidden: "A1b2C3d4E5f6G7h8I9j0",
		},
		{
			name:       "npm_token",
			text:       "npm_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8",
			rule:       "npm_token",
			prefix:     "npm_...",
			wantHidden: "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8",
		},
		{
			name:       "basic_auth_header_plain",
			text:       "Authorization: Basic " + basicReal,
			rule:       "basic_auth_header",
			prefix:     "",
			wantHidden: basicReal,
		},
		{
			name:       "basic_auth_header_json",
			text:       `"Authorization": "Basic ` + basicKeyOnly + `"`,
			rule:       "basic_auth_header",
			prefix:     "",
			wantHidden: basicKeyOnly,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckText("body", tc.text)
			assertRejected(t, err, "body", tc.rule, tc.prefix, tc.wantHidden)
		})
	}

	for _, safe := range []string{
		"Authorization: Basic " + basicPlaceholder,
		"Authorization: Basic <base64>",
		"Authorization: Basic ${BASIC_AUTH}",
		"Authorization: Basic credentials",
		"AIza" + "SyExample12345678901234567890123456",
		"glpat-" + "example1234567890123",
		"npm_" + "example12345678901234567890123456789",
	} {
		if err := CheckText("body", safe); err != nil {
			t.Errorf("unexpected rejection for %q: %v", safe, err)
		}
	}
}

func TestCheckTextUnquotedCodeExpressions(t *testing.T) {
	for _, safe := range []string{
		"apiKey: process.env.OPENAI_API_KEY",
		"api_key: cfg.Auth.ApiKey",
		"password: hashPasswordWithArgon2id(input)",
		"password: crypto.hashPasswordWithArgon2id(req.Body.Password, salt)",
		`password: os.Getenv("DB_PASSWORD")`,
		`password: config.GetSecretFromEnvironment("DB_PASSWORD")`,
		"password: hashPasswordWithArgon2id(getInput(ctx))",
		"password: hashPasswordWithArgon2id(input).Hex()",
		"{password: hashPasswordWithArgon2id(input)}",
	} {
		if err := CheckText("body", safe); err != nil {
			t.Errorf("unexpected rejection for unquoted code expr %q: %v", safe, err)
		}
	}

	// Non-code unquoted values containing '(' or malformed calls must still be rejected.
	for _, tc := range []struct {
		input      string
		wantHidden string
	}{
		{"password=Xy9(kL2$mP7@qR4!vZ8&nW3", "Xy9(kL2$mP7@qR4!vZ8&nW3"},
		{"password=Xy9(kL2$mP7@qR4!vZ8&nW3)", "Xy9(kL2$mP7@qR4!vZ8&nW3"},
		{"password=kL2$mP7@qR4(vZ8&nW3!xY5)", "kL2$mP7@qR4(vZ8&nW3!xY5"},
		{"password=9Ab3Cd5Ef7Gh(input_val)", "9Ab3Cd5Ef7Gh(input_val"},
		{"password=(Xy9kL2$mP7@qR4!vZ8&nW3)", "Xy9kL2$mP7@qR4!vZ8&nW3"},
		{"password=hashPasswordWithArgon2id(input", "hashPasswordWithArgon2id(input"},
		{"password=hashPasswordWithArgon2id(input)Xy9kL2$mP7", "Xy9kL2$mP7"},
		{`password=hash("Ab3Cd5Ef7Gh9Jk2Lm4Np6Qr8St0Uv1Wx")`, "Ab3Cd5Ef7Gh9Jk2Lm4Np6Qr8St0Uv1Wx"},
		{`password=config.GetSecretFromEnvironment("Ab3Cd5Ef7Gh9Jk2Lm4Np6Qr8St0Uv1Wx")`, "Ab3Cd5Ef7Gh9Jk2Lm4Np6Qr8St0Uv1Wx"},
		{`password = "hashPasswordWithArgon2id(input)"`, "hashPasswordWithArgon2id(input)"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			assertRejected(t, CheckText("body", tc.input), "body", "high_entropy_secret", "", tc.wantHidden)
		})
	}

	// Quoted values with '(' or '.' and high entropy must still be rejected.
	qParen := "Xy9(kL2$mP7@qR4!vZ8&nW3"
	assertRejected(t, CheckText("body", `password = "`+qParen+`"`), "body", "high_entropy_secret", "", qParen)

	qDot := "aB3.cD9.eF2.gH8.iJ4.kL7"
	assertRejected(t, CheckText("body", `secret = "`+qDot+`"`), "body", "high_entropy_secret", "", qDot)

	// Unquoted Tier-1 secret must still be rejected.
	tier1 := "sk-proj-" + "A1b2C3d4E5f6G7h8I9j0"
	assertRejected(t, CheckText("body", "apiKey: "+tier1), "body", "openai_project_key", "sk-proj-...", "A1b2C3d4E5f6G7h8I9j0")
}

func TestCheckTextLongQuotedCredentialsBeyondWindow(t *testing.T) {
	longOpaque := strings.Repeat("Ab3Cd5Ef7Gh9Jk2Lm4Np6Qr8St0Uv1Wx", 20) // 640 chars > 512-byte window

	for _, input := range []string{
		`api_key = "` + longOpaque + `"`,
		`api_key = '` + longOpaque + `'`,
		"api_key = `" + longOpaque + "`",
		`api_key "` + longOpaque + `"`,
		`{"api_key": "` + longOpaque + `"}`,
		`api_key = "` + longOpaque + "\"\nnext = ok",
	} {
		assertRejected(t, CheckText("body", input), "body", "high_entropy_secret", "", longOpaque[:32])
	}

	for _, safe := range []string{
		`api_key = "` + strings.Repeat("a", 640) + `"`,
		`api_key = "" ` + longOpaque,
		`api_key = "short" ` + longOpaque,
		"api_key = \"unclosed\n" + longOpaque,
	} {
		if err := CheckText("body", safe); err != nil {
			t.Errorf("unexpected rejection for safe long input: %v", err)
		}
	}
}

func TestCheckTextRepeatedTier2KeysLinear(t *testing.T) {
	payload := strings.Repeat("password=", 9000) // ~81 KB
	if err := CheckText("body", payload); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func BenchmarkCheckTextRepeatedTier2Keys80KB(b *testing.B) {
	payload := strings.Repeat("password=", 9000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := CheckText("body", payload); err != nil {
			b.Fatal(err)
		}
	}
}
