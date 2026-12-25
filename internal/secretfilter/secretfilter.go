// Package secretfilter provides zero-LLM, stdlib-only write-time secret detection
// for Recarto memory and feedback writes.
package secretfilter

import (
	"encoding/base64"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Finding describes a detected secret without retaining the matched value.
type Finding struct {
	Field  string // "title", "body", "tags", "reason", or sanitized "extra.<path>"
	Rule   string // stable rule identifier, e.g. "stripe_live_key", "high_entropy_secret"
	Prefix string // safe static non-secret prefix (e.g. "sk_live_..."), or "" when omitted
}

// RejectedError is returned when a write contains a detected secret.
// It never stores or formats the matched secret value.
type RejectedError struct {
	Finding Finding
}

func (e *RejectedError) Error() string {
	if e.Finding.Prefix != "" {
		return fmt.Sprintf(
			"rejected: possible secret detected in %s (rule: %s, prefix: %q). Strip the credential or replace it with a placeholder and retry.",
			e.Finding.Field, e.Finding.Rule, e.Finding.Prefix,
		)
	}
	return fmt.Sprintf(
		"rejected: possible secret detected in %s (rule: %s). Strip the credential or replace it with a placeholder and retry.",
		e.Finding.Field, e.Finding.Rule,
	)
}

type tier1Rule struct {
	name            string
	re              *regexp.Regexp
	staticPrefix    func(submatch []string) string
	skipAllowlisted bool
	boundary        func(text string, start, end int) bool
	extraCheck      func(text string, loc []int) bool
}

// Match complete ${...} placeholders as a single atom so closing '}' delimiters
// outside placeholders still terminate extraction without truncating templates.
const (
	unquotedTokenPattern = `(?:\$\{[A-Za-z0-9_.:-]+\}|[^\s"'\x60,;)}\]])+`

	codeIdentPattern = `[A-Za-z_][A-Za-z0-9_]*(?:(?:\.|::)[A-Za-z_][A-Za-z0-9_]*)*`
	codeAtomArg      = `(?:[&*]?` + codeIdentPattern + `|-?[0-9]+(?:\.[0-9]+)?|"(?:[^"\\\r\n]|\\.)*"|'(?:[^'\\\r\n]|\\.)*')`
	codeArgList      = `[ \t]*(?:` + codeAtomArg + `(?:[ \t]*,[ \t]*` + codeAtomArg + `)*)?[ \t]*`
	codeCallArg      = `(?:` + codeIdentPattern + `\(` + codeArgList + `\)|` + codeAtomArg + `)`
)

var (
	rePEM              = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)
	reGitHub           = regexp.MustCompile(`\b(ghp_|gho_|ghu_|ghs_)[A-Za-z0-9]{16,}\b`)
	reGitHubPAT        = regexp.MustCompile(`\b(github_pat_)[A-Za-z0-9_]{16,}\b`)
	reAWS              = regexp.MustCompile(`\b(AKIA|ASIA)[A-Z0-9]{16}\b`)
	reStripeLive       = regexp.MustCompile(`\b(sk_live_)[A-Za-z0-9]{16,}\b`)
	reStripeRestr      = regexp.MustCompile(`\b(rk_live_)[A-Za-z0-9]{16,}\b`)
	reStripeWhsec      = regexp.MustCompile(`\b(whsec_)[A-Za-z0-9]{16,}\b`)
	reSlack            = regexp.MustCompile(`(xox[baprs]-)[A-Za-z0-9-]{10,}`)
	reAnthropic        = regexp.MustCompile(`(sk-ant-)[A-Za-z0-9_-]{16,}`)
	reOpenAIProj       = regexp.MustCompile(`(sk-proj-)[A-Za-z0-9_-]{16,}`)
	reOpenAISvcAcct    = regexp.MustCompile(`(sk-svcacct-)[A-Za-z0-9_-]{16,}`)
	reOpenAIAdmin      = regexp.MustCompile(`(sk-admin-)[A-Za-z0-9_-]{16,}`)
	reLLMKey           = regexp.MustCompile(`(sk-)[A-Za-z0-9]{20,}`)
	reGoogleAPIKey     = regexp.MustCompile(`(AIza)[0-9A-Za-z_-]{35}`)
	reGitLabPAT        = regexp.MustCompile(`(glpat-)[A-Za-z0-9_-]{20,}`)
	reNpmToken         = regexp.MustCompile(`(npm_)[A-Za-z0-9]{36}`)
	reJWT              = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{8,}`)
	reAnySchemeAuthURL = regexp.MustCompile(`(?i)\b[A-Za-z][A-Za-z0-9+.-]*(?::[A-Za-z][A-Za-z0-9+.-]*)?://([^\s/@:"'\x60]*):([^\s/@"'\x60]+)@([^\s/?#:"'\x60]+)`)
	reFullAuthURL      = regexp.MustCompile(`^(?i)[A-Za-z][A-Za-z0-9+.-]*(?::[A-Za-z][A-Za-z0-9+.-]*)?://([^\s/@:"'\x60]*):([^\s/@"'\x60]+)@([^\s/?#:"'\x60]+)(?:[:/?#][^\s"'\x60]*)?$`)
	reBearer           = regexp.MustCompile(`(?i)\bAuthorization["']?\s*:\s*["']?Bearer\s+(` + unquotedTokenPattern + `)`)
	reBasicHeader      = regexp.MustCompile(`(?i)\bAuthorization["']?\s*:\s*["']?Basic\s+(` + unquotedTokenPattern + `)`)
	reBase64Token      = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,2}$`)
	reDottedIdent      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)+$`)
	reFuncCall         = regexp.MustCompile(`^` + codeIdentPattern + `\([ \t]*(?:` + codeCallArg + `(?:[ \t]*,[ \t]*` + codeCallArg + `)*)?[ \t]*\)(?:\.[A-Za-z_][A-Za-z0-9_]*(?:\(\))?)*(?:$|[ \t,;)}\]])`)
	reQuotedStringArg  = regexp.MustCompile(`"((?:[^"\\\r\n]|\\.)*)"|'((?:[^'\\\r\n]|\\.)*)'`)

	reTier2Key           = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])[A-Za-z0-9_-]*(?:password|passwd|secret|api[_-]?key|access[_-]?token|auth[_-]?token|private[_-]?key|client[_-]?secret|connection[_-]?string)(?:[_-][A-Za-z0-9_-]*)?["'\x60]?`)
	reTier2FullKey       = regexp.MustCompile(`(?i)^[A-Za-z0-9_-]*(?:password|passwd|secret|api[_-]?key|access[_-]?token|auth[_-]?token|private[_-]?key|client[_-]?secret|connection[_-]?string)(?:[_-][A-Za-z0-9_-]*)?$`)
	reTier2Assigned      = regexp.MustCompile(`^[ \t]*(?::=|=|:)[ \t]*(?:"([^"\r\n]+)"|'([^'\r\n]+)'|\x60([^\x60\r\n]+)\x60|(` + unquotedTokenPattern + `))`)
	reTier2Quoted        = regexp.MustCompile(`^[ \t]+(?:"([^"\r\n]+)"|'([^'\r\n]+)'|\x60([^\x60\r\n]+)\x60)`)
	reTier2AssignedTrunc = regexp.MustCompile(`^[ \t]*(?::=|=|:)[ \t]*(?:"([^"\r\n]+)|'([^'\r\n]+)|\x60([^\x60\r\n]+))$`)
	reTier2QuotedTrunc   = regexp.MustCompile(`^[ \t]+(?:"([^"\r\n]+)|'([^'\r\n]+)|\x60([^\x60\r\n]+))$`)

	reAnglePlaceholder      = regexp.MustCompile(`<[A-Za-z0-9_.-]{2,}>`)
	reTmplPlaceholder       = regexp.MustCompile(`\$\{[A-Za-z0-9_.:-]+\}`)
	reExactAnglePlaceholder = regexp.MustCompile(`^<[A-Za-z0-9_.-]{2,}>$`)
	reExactTmplPlaceholder  = regexp.MustCompile(`^\$\{[A-Za-z0-9_.:-]+\}$`)
)

func isTokenCharDash(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func isTokenCharAlnum(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func dashTokenBoundary(text string, start, end int) bool {
	if start > 0 && isTokenCharDash(text[start-1]) {
		return false
	}
	if end < len(text) && isTokenCharDash(text[end]) {
		return false
	}
	return true
}

func llmKeyBoundary(text string, start, end int) bool {
	if start > 0 && isTokenCharDash(text[start-1]) {
		return false
	}
	if end < len(text) && isTokenCharAlnum(text[end]) {
		return false
	}
	return true
}

var tier1Rules = []tier1Rule{
	{
		name:            "pem_private_key",
		re:              rePEM,
		staticPrefix:    func([]string) string { return "-----BEGIN ... PRIVATE KEY-----" },
		skipAllowlisted: false,
	},
	{
		name:            "github_token",
		re:              reGitHub,
		staticPrefix:    func(m []string) string { return m[1] + "..." },
		skipAllowlisted: true,
	},
	{
		name:            "github_token",
		re:              reGitHubPAT,
		staticPrefix:    func(m []string) string { return m[1] + "..." },
		skipAllowlisted: true,
	},
	{
		name:            "aws_access_key_id",
		re:              reAWS,
		staticPrefix:    func(m []string) string { return m[1] + "..." },
		skipAllowlisted: true,
	},
	{
		name:            "stripe_live_key",
		re:              reStripeLive,
		staticPrefix:    func([]string) string { return "sk_live_..." },
		skipAllowlisted: true,
	},
	{
		name:            "stripe_restricted_key",
		re:              reStripeRestr,
		staticPrefix:    func([]string) string { return "rk_live_..." },
		skipAllowlisted: true,
	},
	{
		name:            "stripe_webhook_secret",
		re:              reStripeWhsec,
		staticPrefix:    func([]string) string { return "whsec_..." },
		skipAllowlisted: true,
	},
	{
		name:            "slack_token",
		re:              reSlack,
		staticPrefix:    func(m []string) string { return m[1] + "..." },
		skipAllowlisted: true,
		boundary:        dashTokenBoundary,
		extraCheck: func(text string, loc []int) bool {
			payload := text[loc[3]:loc[1]]
			for i := 0; i < len(payload); i++ {
				if isTokenCharAlnum(payload[i]) {
					return true
				}
			}
			return false
		},
	},
	{
		name:            "anthropic_api_key",
		re:              reAnthropic,
		staticPrefix:    func([]string) string { return "sk-ant-..." },
		skipAllowlisted: true,
		boundary:        dashTokenBoundary,
	},
	{
		name:            "openai_project_key",
		re:              reOpenAIProj,
		staticPrefix:    func([]string) string { return "sk-proj-..." },
		skipAllowlisted: true,
		boundary:        dashTokenBoundary,
	},
	{
		name:            "openai_service_account_key",
		re:              reOpenAISvcAcct,
		staticPrefix:    func([]string) string { return "sk-svcacct-..." },
		skipAllowlisted: true,
		boundary:        dashTokenBoundary,
	},
	{
		name:            "openai_admin_key",
		re:              reOpenAIAdmin,
		staticPrefix:    func([]string) string { return "sk-admin-..." },
		skipAllowlisted: true,
		boundary:        dashTokenBoundary,
	},
	{
		name:            "llm_api_key",
		re:              reLLMKey,
		staticPrefix:    func([]string) string { return "sk-..." },
		skipAllowlisted: true,
		boundary:        llmKeyBoundary,
	},
	{
		name:            "google_api_key",
		re:              reGoogleAPIKey,
		staticPrefix:    func([]string) string { return "AIza..." },
		skipAllowlisted: true,
		boundary:        dashTokenBoundary,
	},
	{
		name:            "gitlab_token",
		re:              reGitLabPAT,
		staticPrefix:    func([]string) string { return "glpat-..." },
		skipAllowlisted: true,
		boundary:        dashTokenBoundary,
	},
	{
		name:            "npm_token",
		re:              reNpmToken,
		staticPrefix:    func([]string) string { return "npm_..." },
		skipAllowlisted: true,
		boundary:        dashTokenBoundary,
	},
	{
		name:            "jwt",
		re:              reJWT,
		staticPrefix:    func([]string) string { return "eyJ..." },
		skipAllowlisted: true,
		boundary:        dashTokenBoundary,
	},
}

// CheckText scans text for Tier-1 and Tier-2 secrets and returns *RejectedError
// on the first non-allowlisted finding attributed to field.
func CheckText(field, text string) error {
	if text == "" {
		return nil
	}

	return scanText(field, text, foldASCII(text))
}

func scanText(field, text string, folded foldedText) error {
	for _, rule := range tier1Rules {
		if !folded.possible(rule.re) {
			continue
		}
		locs := rule.re.FindAllStringSubmatchIndex(text, -1)
		for _, loc := range locs {
			start, end := loc[0], loc[1]
			if rule.boundary != nil && !rule.boundary(text, start, end) {
				continue
			}
			if rule.extraCheck != nil && !rule.extraCheck(text, loc) {
				continue
			}
			fullMatch := text[start:end]
			if rule.skipAllowlisted && isAllowlistedCandidate(fullMatch) {
				continue
			}
			sub := make([]string, len(loc)/2)
			for i := 0; i < len(loc); i += 2 {
				if loc[i] >= 0 && loc[i+1] >= loc[i] {
					sub[i/2] = text[loc[i]:loc[i+1]]
				}
			}
			return &RejectedError{
				Finding: Finding{
					Field:  field,
					Rule:   rule.name,
					Prefix: rule.staticPrefix(sub),
				},
			}
		}
	}

	// Basic-auth URLs (rule 12).
	for _, m := range folded.matches(reAnySchemeAuthURL, text) {
		pass, host := m[2], m[3]
		if isPlaceholderHost(host) || isPlaceholderPassword(pass) {
			continue
		}
		return &RejectedError{
			Finding: Finding{
				Field: field,
				Rule:  "basic_auth_url",
			},
		}
	}

	// Authorization: Bearer <token len>=20> (rule 13).
	for _, m := range folded.matches(reBearer, text) {
		token := m[1]
		if len(token) < 20 || isAllowlistedCandidate(token) {
			continue
		}
		return &RejectedError{
			Finding: Finding{
				Field: field,
				Rule:  "bearer_token",
			},
		}
	}

	// Authorization: Basic <base64>.
	for _, m := range folded.matches(reBasicHeader, text) {
		if isBasicAuthHeaderSecret(m[1]) {
			return &RejectedError{
				Finding: Finding{
					Field: field,
					Rule:  "basic_auth_header",
				},
			}
		}
	}

	if !folded.possible(reTier2Key) {
		return nil
	}
	return checkTier2(field, text)
}

func checkTier2(field, text string) error {
	const tier2ValueWindow = 512
	for _, keyLoc := range reTier2Key.FindAllStringIndex(text, -1) {
		rest := text[keyLoc[1]:]
		truncated := false
		if len(rest) > tier2ValueWindow {
			rest = rest[:tier2ValueWindow]
			truncated = true
		}
		if nl := strings.IndexAny(rest, "\r\n"); nl >= 0 {
			rest = rest[:nl]
			truncated = false
		}
		rawVal, quoted, unquotedTail := extractTier2Value(rest, truncated)
		val := strings.TrimSpace(rawVal)
		if val == "" {
			continue
		}
		if !quoted {
			if reDottedIdent.MatchString(val) {
				continue
			}
			switch classifyUnquotedFuncCall(val, unquotedTail) {
			case unquotedCallSafe:
				continue
			case unquotedCallSecret:
				return &RejectedError{
					Finding: Finding{
						Field: field,
						Rule:  "high_entropy_secret",
					},
				}
			}
		}
		if isHighEntropySecret(val) {
			return &RejectedError{
				Finding: Finding{
					Field: field,
					Rule:  "high_entropy_secret",
				},
			}
		}
	}

	return nil
}

func isBasicAuthHeaderSecret(token string) bool {
	if isAllowlistedCandidate(token) || len(token) < 8 || !reBase64Token.MatchString(token) {
		return false
	}
	var decoded []byte
	var err error
	if strings.Contains(token, "=") || len(token)%4 == 0 {
		decoded, err = base64.StdEncoding.DecodeString(token)
	} else {
		decoded, err = base64.RawStdEncoding.DecodeString(token)
	}
	if err != nil {
		return false
	}
	if user, pass, ok := strings.Cut(string(decoded), ":"); ok {
		if pass != "" {
			return !isPlaceholderPassword(pass)
		}
		return len(user) >= 16 && !isPlaceholderPassword(user)
	}
	return len(token) >= 20 && hasMixedClasses(token)
}

type unquotedCallClass int

const (
	unquotedCallNone unquotedCallClass = iota
	unquotedCallSafe
	unquotedCallSecret
)

func classifyUnquotedFuncCall(val, unquotedTail string) unquotedCallClass {
	if strings.IndexByte(val, '(') < 0 {
		return unquotedCallNone
	}
	loc := reFuncCall.FindStringIndex(unquotedTail)
	if loc == nil {
		return unquotedCallNone
	}
	callExpr := unquotedTail[:loc[1]]
	if strings.ContainsAny(callExpr, "\"'") {
		for _, m := range reQuotedStringArg.FindAllStringSubmatch(callExpr, -1) {
			q := m[1]
			if q == "" {
				q = m[2]
			}
			if isHighEntropySecret(strings.TrimSpace(q)) {
				return unquotedCallSecret
			}
		}
	}
	return unquotedCallSafe
}

func extractTier2Value(rest string, truncated bool) (val string, quoted bool, unquotedTail string) {
	if m := reTier2Assigned.FindStringSubmatchIndex(rest); m != nil {
		for i := 1; i <= 3; i++ {
			if m[2*i] >= 0 && m[2*i+1] > m[2*i] {
				return rest[m[2*i]:m[2*i+1]], true, ""
			}
		}
		if m[8] >= 0 && m[9] > m[8] {
			return rest[m[8]:m[9]], false, rest[m[8]:]
		}
	}
	if m := reTier2Quoted.FindStringSubmatch(rest); m != nil {
		for _, g := range m[1:] {
			if g != "" {
				return g, true, ""
			}
		}
	}
	if truncated {
		for _, re := range []*regexp.Regexp{reTier2AssignedTrunc, reTier2QuotedTrunc} {
			if m := re.FindStringSubmatch(rest); m != nil {
				for _, g := range m[1:] {
					if g != "" {
						return g, true, ""
					}
				}
			}
		}
	}
	return "", false, ""
}

// CheckExtra recursively walks extra (with sorted map keys for determinism),
// scans map keys and string values (including nested maps and slices), and
// sanitizes dynamic map keys in reported field paths so a credential in a map
// key can never be echoed in RejectedError.
func CheckExtra(extra map[string]any) error {
	if len(extra) == 0 {
		return nil
	}
	return checkMapStringAny("extra", extra)
}

func checkMapStringAny(prefix string, m map[string]any) error {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		field := prefix + "." + safeExtraKey(k)
		if err := CheckText(field, k); err != nil {
			return err
		}
		if err := checkAny(field, k, m[k]); err != nil {
			return err
		}
	}
	return nil
}

func checkAny(field, mapKey string, v any) error {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case string:
		return checkExtraString(field, mapKey, x)
	case []string:
		for _, s := range x {
			if err := checkExtraString(field, mapKey, s); err != nil {
				return err
			}
		}
		return nil
	case []any:
		for _, elem := range x {
			if err := checkAny(field, mapKey, elem); err != nil {
				return err
			}
		}
		return nil
	case map[string]any:
		return checkMapStringAny(field, x)
	case map[string]string:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			subField := field + "." + safeExtraKey(k)
			if err := CheckText(subField, k); err != nil {
				return err
			}
			if err := checkExtraString(subField, k, x[k]); err != nil {
				return err
			}
		}
		return nil
	default:
		return checkReflect(field, mapKey, reflect.ValueOf(v))
	}
}

func checkReflect(field, mapKey string, rv reflect.Value) error {
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.String:
		return checkExtraString(field, mapKey, rv.String())
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return nil
		}
		for i := 0; i < rv.Len(); i++ {
			if err := checkReflect(field, mapKey, rv.Index(i)); err != nil {
				return err
			}
		}
	case reflect.Map:
		if rv.IsNil() {
			return nil
		}
		type entry struct {
			rawKey string
			val    reflect.Value
		}
		entries := make([]entry, 0, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			entries = append(entries, entry{
				rawKey: fmt.Sprint(iter.Key().Interface()),
				val:    iter.Value(),
			})
		}
		slices.SortFunc(entries, func(a, b entry) int {
			return strings.Compare(a.rawKey, b.rawKey)
		})
		for _, e := range entries {
			subField := field + "." + safeExtraKey(e.rawKey)
			if err := CheckText(subField, e.rawKey); err != nil {
				return err
			}
			if err := checkReflect(subField, e.rawKey, e.val); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkExtraString(field, mapKey, s string) error {
	if err := CheckText(field, s); err != nil {
		return err
	}
	if mapKey != "" && isCredentialKey(mapKey) && isHighEntropySecret(strings.TrimSpace(s)) {
		return &RejectedError{
			Finding: Finding{
				Field: field,
				Rule:  "high_entropy_secret",
			},
		}
	}
	return nil
}

func safeExtraKey(k string) string {
	if k == "" || len(k) > 48 {
		return "<key>"
	}
	for i := 0; i < len(k); i++ {
		if !isTokenCharDash(k[i]) {
			return "<key>"
		}
	}
	if CheckText("extra", k) != nil {
		return "<key>"
	}
	if isHighEntropySecret(k) {
		return "<key>"
	}
	return k
}

func isCredentialKey(k string) bool {
	return reTier2FullKey.MatchString(strings.TrimSpace(k))
}

func isHighEntropySecret(val string) bool {
	if len(val) < 20 {
		return false
	}
	if m := reFullAuthURL.FindStringSubmatch(val); m != nil {
		// Judge credential URLs by host and password only so placeholder words
		// in non-reserved domains or paths cannot exempt a real password.
		if isPlaceholderHost(m[3]) || isPlaceholderPassword(m[2]) {
			return false
		}
		return hasMixedClasses(val) && shannonEntropy(val) >= 3.8
	}
	// Do not let substring allowlisting exempt a non-placeholder credential URL
	// embedded inside a larger quoted value.
	hasRealAuthURL := false
	for _, m := range reAnySchemeAuthURL.FindAllStringSubmatch(val, -1) {
		if !isPlaceholderHost(m[3]) && !isPlaceholderPassword(m[2]) {
			hasRealAuthURL = true
			break
		}
	}
	if !hasRealAuthURL && isAllowlistedCandidate(val) {
		return false
	}
	if !hasMixedClasses(val) {
		return false
	}
	return shannonEntropy(val) >= 3.8
}

func hasMixedClasses(val string) bool {
	var hasLower, hasUpper, hasDigit, hasSymbol bool
	for _, r := range val {
		switch {
		case unicode.IsLower(r):
			hasLower = true
		case unicode.IsUpper(r):
			hasUpper = true
		case unicode.IsDigit(r):
			hasDigit = true
		case unicode.IsPrint(r) && !unicode.IsSpace(r) && r != '_' && r != '-':
			hasSymbol = true
		}
	}
	classes := 0
	for _, b := range []bool{hasLower, hasUpper, hasDigit, hasSymbol} {
		if b {
			classes++
		}
	}
	return classes >= 2
}

func shannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	var counts [256]int
	for i := 0; i < len(s); i++ {
		counts[s[i]]++
	}
	n := float64(len(s))
	var entropy float64
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		entropy -= p * math.Log2(p)
	}
	return entropy
}

func isAllowlistedCandidate(candidate string) bool {
	lower := strings.ToLower(candidate)
	if strings.HasPrefix(lower, "pm_card_") || strings.HasPrefix(lower, "tok_visa") {
		return true
	}
	if strings.Contains(lower, "redacted") || strings.Contains(lower, "example") || strings.Contains(lower, "changeme") {
		return true
	}
	if strings.HasPrefix(candidate, "<") && strings.HasSuffix(candidate, ">") {
		return true
	}
	if reAnglePlaceholder.MatchString(candidate) || reTmplPlaceholder.MatchString(candidate) {
		return true
	}
	return false
}

func isPlaceholderHost(host string) bool {
	if reExactAnglePlaceholder.MatchString(host) || reExactTmplPlaceholder.MatchString(host) {
		return true
	}
	// Strip a single trailing dot for DNS FQDNs and sentence-ending periods.
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	switch lower {
	case "example.com", "example.org", "example.net", "example",
		"host", "hostname", "placeholder", "redacted", "changeme":
		return true
	}
	return strings.HasSuffix(lower, ".example.com") ||
		strings.HasSuffix(lower, ".example.org") ||
		strings.HasSuffix(lower, ".example.net") ||
		strings.HasSuffix(lower, ".example")
}

func isPlaceholderPassword(pass string) bool {
	if isAllowlistedCandidate(pass) {
		return true
	}
	lower := strings.ToLower(pass)
	switch lower {
	case "pass", "password", "passwd", "pwd", "secret", "token", "placeholder", "xxx", "xxxx", "...":
		return true
	}
	for i := 0; i < len(pass); i++ {
		if pass[i] != '*' {
			return false
		}
	}
	return len(pass) > 0
}
