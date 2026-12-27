// Package secrets detects credential-looking text so the server can refuse
// to store or forward it. It is a safety net, not a guarantee.
package secrets

import "regexp"

var patterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"private key block", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
	{"AWS access key id", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"GitHub token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{40,})\b`)},
	{"Slack token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`)},
	{"API secret key (sk-...)", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{32,}\b`)},
	{"Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{"JSON web token", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)},
}

// Find returns the kinds of secret-looking text found in s (never the text itself).
func Find(s string) []string {
	var found []string
	for _, p := range patterns {
		if p.re.MatchString(s) {
			found = append(found, p.name)
		}
	}
	return found
}
