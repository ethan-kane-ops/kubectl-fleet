package redact

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Token-shaped fixtures are assembled at run time so that no literal in
// this file looks like a live credential to a secret scanner.
var (
	ghp       = "gh" + "p_" + strings.Repeat("A1b2C3d4E5", 4)[:36]
	ghPAT     = "github" + "_pat_" + strings.Repeat("11ABCDEFG0", 4) + "_" + strings.Repeat("xY9", 20)
	slack     = "xo" + "xb-" + "123456789012-1234567890123-" + strings.Repeat("aB3", 8)
	stripe    = "sk" + "_live_" + strings.Repeat("4eC39HqLyjWDarjtT1zdp7dc", 1)
	googleKey = "AI" + "za" + strings.Repeat("Sy0123456789_-abcDE", 2)[:35]
	awsKeyID  = "AKIA" + "IOSFODNN7EXAMPLE"
	jwt       = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9" + "." +
		"eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkpvaG4gRG9lIiwiaWF0IjoxNTE2MjM5MDIyfQ" + "." +
		"SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	pemKey = "-----BEGIN " + "RSA PRIVATE KEY-----\n" +
		"MIIEowIBAAKCAQEAvsecretsecretsecretsecretsecretsecretsecret\n" +
		"aGVsbG8gd29ybGQgdGhpcyBpcyBub3QgYSByZWFsIGtleSBhdCBhbGwh\n" +
		"-----END RSA PRIVATE KEY-----"
)

// TestCorpus: every secret is masked, and the text around it survives.
func TestCorpus(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		secret   string // must not survive
		keep     string // must survive
		kind     string
	}{
		{"aws access key", "using key " + awsKeyID + " for s3", awsKeyID, "for s3", "aws-access-key"},
		{"aws secret pair", "aws_secret_access_key=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "wJalrXUtnFEMI", "aws_secret_access_key=", "secret-value"},
		{"github classic token", "cloning with " + ghp + " now", ghp, "now", "github-token"},
		{"github token glued to text", "x" + ghp, ghp, "x", "github-token"},
		{"github fine-grained token", "GH=" + ghPAT, ghPAT, "GH=", "github-token"},
		{"jwt", `{"msg":"login","id_token":"` + jwt + `"}`, jwt, `"msg":"login"`, "jwt"},
		{"jwt bare", "session " + jwt + " ok", jwt, "ok", "jwt"},
		{"bearer header", "GET /api Authorization: Bearer abc.def-ghi_jkl123 200", "abc.def-ghi_jkl123", "200", "authorization"},
		{"bearer json", `{"authorization":"Bearer s3cr3tT0kenValue"}`, "s3cr3tT0kenValue", `{"authorization":"Bearer `, "authorization"},
		{"basic header", "Proxy-Authorization: Basic dXNlcjpodW50ZXIy", "dXNlcjpodW50ZXIy", "Basic", "authorization"},
		{"bearer bare", "sending bearer Zm9vYmFyYmF6cXV4 upstream", "Zm9vYmFyYmF6cXV4", "upstream", "bearer"},
		{"basic auth url", "fetch https://admin:hunter2@registry.example.com/v2/", "hunter2", "registry.example.com/v2/", "url-credentials"},
		{"postgres url", "dsn postgres://app:hunter2pg@db.payments:5432/orders?sslmode=require", "hunter2pg", "db.payments:5432/orders", "url-credentials"},
		{"postgresql url", "postgresql://app:p%40ss@db/x", "p%40ss", "postgresql://app:", "url-credentials"},
		{"postgres keywords", "host=db user=app password=hunter2kw dbname=orders", "hunter2kw", "dbname=orders", "secret-value"},
		{"mysql url", "mysql://root:hunter2my@mysql:3306/shop", "hunter2my", "mysql:3306/shop", "url-credentials"},
		{"mysql go dsn", "open root:hunter2dsn@tcp(mysql:3306)/shop", "hunter2dsn", "tcp(mysql:3306)/shop", "dsn-credentials"},
		{"redis url no user", "redis://:hunter2rd@cache:6379/0", "hunter2rd", "cache:6379/0", "url-credentials"},
		{"rediss url", "rediss://default:hunter2tls@cache:6380", "hunter2tls", "cache:6380", "url-credentials"},
		{"pem block", "loaded key\n" + pemKey + "\nlistening on :8443", "secretsecret", "listening on :8443", "pem"},
		{"pem cut at start", "aGVsbG8gd29ybGQgdGhpcyBpcyBub3QgYSByZWFsIGtleSBhdCBhbGwh\n-----END RSA PRIVATE KEY-----\nok", "aGVsbG8gd29y", "ok", "pem"},
		{"pem cut at end", "boot\n-----BEGIN " + "PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC", "MIIEvQIBADAN", "boot", "pem"},
		{"password pair", "DB_PASSWORD=hunter2env next", "hunter2env", "next", "secret-value"},
		{"password json", `{"user":"a","password":"hunter 2 spaces"}`, "hunter 2 spaces", `"user":"a"`, "secret-value"},
		{"secret yaml", "client_secret: hunter2yaml", "hunter2yaml", "client_secret:", "secret-value"},
		{"api key header", "X-Api-Key: hunter2hdr", "hunter2hdr", "X-Api-Key:", "secret-value"},
		{"token query", "GET /cb?code=1&access_token=hunter2q&state=x", "hunter2q", "state=x", "secret-value"},
		{"slack token", "posting with " + slack, slack, "posting with", "slack-token"},
		{"stripe key", "stripe " + stripe, stripe, "stripe", "stripe-key"},
		{"google api key", "maps key=" + googleKey, googleKey, "maps", "google-api-key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := String(tc.in)
			if strings.Contains(got.Text, tc.secret) {
				t.Errorf("secret survived: %q", got.Text)
			}
			if !strings.Contains(got.Text, Mask) {
				t.Errorf("no mask in %q", got.Text)
			}
			if !strings.Contains(got.Text, tc.keep) {
				t.Errorf("lost %q: %q", tc.keep, got.Text)
			}
			if got.Counts[tc.kind] == 0 {
				t.Errorf("kinds %v, want %s", got.Kinds(), tc.kind)
			}
		})
	}
}

// TestNegatives: identifiers that look random but are not secrets pass
// through untouched.
func TestNegatives(t *testing.T) {
	for _, in := range []string{
		"request 123e4567-e89b-12d3-a456-426614174000 done",
		"pulled ghcr.io/acme/api@sha256:3489c7674813ba5d8b1a9977baea8a6e553784dab7b84759d1014dbd78f7ebd5",
		"image digest sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		"commit 473a9cb0d14de34ad11aef0cc45c6f5f1e2d3c4b deployed",
		"uid=1000(app) gid=1000(app)",
		"password reset email sent to user 42",
		"token bucket refilled",
		"secretKeyRef db/password resolved",
		"GET https://api.example.com/v1/items?page=2 200 13ms",
		"connected to postgres://db.payments:5432/orders",
		"level=info msg=\"listening\" addr=:8080",
		"node ip-10-0-1-23.eu-west-1.compute.internal Ready",
		"trace_id=4bf92f3577b34da6a3ce929d0e0e4736 span_id=00f067aa0ba902b7",
		"",
	} {
		got := String(in)
		if got.Text != in || len(got.Counts) != 0 {
			t.Errorf("%q changed to %q (%v)", in, got.Text, got.Kinds())
		}
	}
}

func TestIdempotent(t *testing.T) {
	in := "password=" + "hunter2 " + jwt + " postgres://a:b@c/d " + pemKey
	once := String(in)
	twice := String(once.Text)
	if twice.Text != once.Text || len(twice.Counts) != 0 {
		t.Errorf("second pass changed %q to %q (%v)", once.Text, twice.Text, twice.Kinds())
	}
}

// FuzzString: whatever surrounds a known secret, it does not survive, and
// valid UTF-8 stays valid.
func FuzzString(f *testing.F) {
	secrets := []string{ghp, awsKeyID, jwt, "hunter2fz"}
	wrap := []func(string) string{
		func(s string) string { return s },
		func(s string) string { return "password=" + s },
		func(s string) string { return "Authorization: Bearer " + s },
		func(s string) string { return "postgres://u:" + s + "@db/x" },
		func(s string) string { return `{"token":"` + s + `"}` },
	}
	f.Add(uint8(0), uint8(0), "", "")
	f.Add(uint8(1), uint8(3), "log ", " end")
	f.Add(uint8(2), uint8(2), "-----BEGIN X-----", "\n")
	f.Add(uint8(3), uint8(1), "a:b@tcp(", "eyJ.eyJ.")
	f.Fuzz(func(t *testing.T, si, wi uint8, prefix, suffix string) {
		secret := secrets[int(si)%len(secrets)]
		w := wrap[int(wi)%len(wrap)]
		if secret == "hunter2fz" && wi%uint8(len(wrap)) == 0 {
			return // a bare word is not a credential
		}
		in := prefix + " " + w(secret) + " " + suffix
		got := String(in)
		if strings.Contains(got.Text, secret) && !strings.Contains(prefix+suffix, secret) {
			t.Fatalf("secret survived in %q -> %q", in, got.Text)
		}
		if utf8.ValidString(in) && !utf8.ValidString(got.Text) {
			t.Fatalf("broke UTF-8: %q -> %q", in, got.Text)
		}
	})
}
