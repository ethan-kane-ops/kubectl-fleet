// Package redact removes credentials from free text, such as container
// logs, before it leaves the process. It errs towards removing too much:
// a log line that loses a harmless value is cheap, a leaked key is not.
//
// It matches known shapes (AWS and GitHub tokens, JWTs, PEM blocks,
// credentials in URLs and DSNs, Authorization headers) and key-value pairs
// whose key names a secret (password=, "token":, client_secret: ...). It
// does not guess from entropy, so UUIDs, image digests and commit hashes
// pass through.
package redact

import (
	"regexp"
	"sort"
	"strings"
)

// Mask replaces every redacted value.
const Mask = "[REDACTED]"

// rule masks the matches of re.
type rule struct {
	kind string
	re   *regexp.Regexp
	// repl builds the replacement from the match's submatches; nil masks
	// the whole match.
	repl func(m []string) string
}

// secretKey is a key that names a secret, with any prefix or suffix
// (DB_PASSWORD, client_secret, x-api-key, aws_secret_access_key).
const secretKey = `[A-Za-z0-9_.-]*(?:passw(?:or)?d|passwd|pwd|secret|token|api[_-]?key|apikey|access[_-]?key|private[_-]?key|credentials?)[A-Za-z0-9_.-]*`

// rules run in order: whole blocks first, then shapes that carry their own
// key (URLs, headers), then bare tokens, then generic key-value pairs.
var rules = []rule{
	// A PEM block, or what a log tail leaves of one: a BEGIN with no END
	// masks to the end of the text, and an END with no BEGIN masks the
	// base64 lines before it.
	{kind: "pem", re: regexp.MustCompile(`-----BEGIN [A-Z0-9 ]{1,64}-----(?s:.*?)(?:-----END [A-Z0-9 ]{1,64}-----|\z)`)},
	{kind: "pem", re: regexp.MustCompile(`(?m)(?:^[A-Za-z0-9+/=]{16,}\r?\n)+-----END [A-Z0-9 ]{1,64}-----`)},

	// user:password@ in any URL: postgres://, mysql://, redis://, amqp://,
	// https://. An empty user (redis://:pw@host) counts.
	{kind: "url-credentials", re: regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]{1,20}://)([^\s:/@?#]*):([^\s@/?#]+)@`),
		repl: func(m []string) string { return m[1] + m[2] + ":" + Mask + "@" }},
	// Go MySQL DSN: user:password@tcp(host:3306)/db.
	{kind: "dsn-credentials", re: regexp.MustCompile(`\b([A-Za-z0-9_.-]+):([^\s@:/]+)@(tcp|unix)\(`),
		repl: func(m []string) string { return m[1] + ":" + Mask + "@" + m[3] + "(" }},

	// Authorization: Bearer x, Proxy-Authorization: Basic x, and the same
	// as a JSON or query key.
	{kind: "authorization", re: regexp.MustCompile(`(?i)\b((?:proxy-)?authorization["']?\s*[:=]\s*["']?)((?:bearer|basic|token|digest|negotiate)\s+)?[^\s"',;]+`),
		repl: func(m []string) string { return m[1] + m[2] + Mask }},
	{kind: "bearer", re: regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`),
		repl: func(m []string) string { return m[1] + Mask }},

	{kind: "jwt", re: regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*`)},
	{kind: "github-token", re: regexp.MustCompile(`(?:gh[pousr]_[A-Za-z0-9]{36,255}|github_pat_[A-Za-z0-9_]{22,255})`)},
	{kind: "aws-access-key", re: regexp.MustCompile(`(?:AKIA|ASIA|ABIA|ACCA)[A-Z0-9]{16}`)},
	{kind: "slack-token", re: regexp.MustCompile(`xox[abposr]-[A-Za-z0-9-]{10,}`)},
	{kind: "google-api-key", re: regexp.MustCompile(`AIza[0-9A-Za-z_-]{35}`)},
	{kind: "stripe-key", re: regexp.MustCompile(`(?:sk|rk)_(?:live|test)_[0-9A-Za-z]{16,}`)},

	// password=x, "client_secret": "x", token: x, --api-key x is not
	// covered (no separator). A quoted value is masked whole.
	{kind: "secret-value", re: regexp.MustCompile(`(?i)(["']?` + secretKey + `["']?\s*[:=]\s*)(\[REDACTED\]|"[^"\n]*"|'[^'\n]*'|[^\s"',;&}\]]+)`),
		repl: func(m []string) string {
			v := m[2]
			if strings.Trim(v, `"'`) == Mask || v == "" {
				return m[0]
			}
			if q := v[0]; q == '"' || q == '\'' {
				return m[1] + string(q) + Mask + string(q)
			}
			return m[1] + Mask
		}},
}

// Result is redacted text and what was removed from it.
type Result struct {
	Text string
	// Counts is how many values of each kind were masked.
	Counts map[string]int
}

// Kinds lists the kinds masked, sorted.
func (r Result) Kinds() []string {
	out := make([]string, 0, len(r.Counts))
	for k := range r.Counts {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// String masks every credential the rules find in s.
func String(s string) Result {
	res := Result{Text: s}
	for _, r := range rules {
		var n int
		res.Text, n = r.apply(res.Text)
		if n > 0 {
			if res.Counts == nil {
				res.Counts = map[string]int{}
			}
			res.Counts[r.kind] += n
		}
	}
	return res
}

// apply masks every match of r in s and counts the values it changed.
func (r rule) apply(s string) (string, int) {
	idx := r.re.FindAllStringSubmatchIndex(s, -1)
	if idx == nil {
		return s, 0
	}
	var b strings.Builder
	b.Grow(len(s))
	last, n := 0, 0
	for _, loc := range idx {
		match := s[loc[0]:loc[1]]
		out := Mask
		if r.repl != nil {
			m := make([]string, len(loc)/2)
			for i := range m {
				if loc[2*i] >= 0 {
					m[i] = s[loc[2*i]:loc[2*i+1]]
				}
			}
			out = r.repl(m)
		}
		if out != match {
			n++
		}
		b.WriteString(s[last:loc[0]])
		b.WriteString(out)
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String(), n
}
