// Package secrets keeps one-time codes, tokens and the links that carry them
// out of what notification stores (D-130).
//
// A message's data is redacted before it is written: a field is secret when
// the caller marks it (the payload's "secret" list) or when its name says so
// (code, otp, token, password, hashed, resetToken, magicLink, ...), and a
// URL anywhere in the data loses its token-like path segments and secret
// query values. What support needs stays: the template, the recipient
// ("owner"), the status, the provider, the error and the times.
//
// The values the provider still has to send are sealed (AES-256-GCM) beside
// the redacted data until the message is delivered; see Seal and Open.
package secrets

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// Redacted replaces a secret value.
const Redacted = "[redacted]"

var (
	exactNames = set("code", "otp", "passcode", "pin", "password", "passwd", "pwd", "secret", "token",
		"hashed", "signature", "sig", "apikey", "privatekey", "credential", "credentials", "magiclink")
	secretSuffixes = []string{"token", "secret", "password", "passwd", "passcode", "otp", "apikey", "privatekey"}
	// a name ending in "code" is secret with one of these before it (resetCode, otp_code), not
	// otherwise (countryCode, errorCode, postalCode)
	codePrefixes = set("verification", "verify", "otp", "auth", "authorization", "login", "signin", "reset",
		"security", "confirm", "confirmation", "access", "magic", "onetime", "mfa", "twofactor", "2fa",
		"recovery", "backup", "invite", "invitation", "pairing", "device", "activation")
	// a name ending in "link" or "url" with one of these before it is a link that signs someone
	// in or acts for them (resetLink, ackUrl, magic_link): the whole value goes
	linkPrefixes = set("magic", "login", "signin", "reset", "verify", "verification", "confirm",
		"confirmation", "ack", "acknowledge", "invite", "invitation", "accept", "activation", "activate",
		"unsubscribe", "recovery", "token", "auth")
	// query parameters that carry a credential besides those IsSecretName knows
	secretParams = set("key", "hash", "auth", "jwt", "session", "sid", "k", "t")
	uuidRe       = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	tokenChars   = regexp.MustCompile(`^[A-Za-z0-9_\-.~+/=]+$`)
)

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

func norm(name string) string {
	return strings.NewReplacer("_", "", "-", "", " ", "", ".", "").Replace(strings.ToLower(name))
}

// IsSecretName says whether a data field of this name holds a secret by
// default: a code, a token, a password, or a link that signs someone in.
func IsSecretName(name string) bool {
	n := norm(name)
	if n == "" {
		return false
	}
	if exactNames[n] {
		return true
	}
	for _, s := range secretSuffixes {
		if strings.HasSuffix(n, s) {
			return true
		}
	}
	if p, ok := strings.CutSuffix(n, "code"); ok && codePrefixes[p] {
		return true
	}
	for _, s := range []string{"link", "url", "uri"} {
		if p, ok := strings.CutSuffix(n, s); ok && linkPrefixes[p] {
			return true
		}
	}
	return false
}

// tokenLike says whether a URL path segment or query value looks like a
// credential: 20 or more characters of a token alphabet with a digit or mixed
// case, and not a UUID (an id, which support needs).
func tokenLike(s string) bool {
	if u, err := url.PathUnescape(s); err == nil {
		s = u
	}
	if len(s) < 20 || uuidRe.MatchString(s) || !tokenChars.MatchString(s) {
		return false
	}
	var digit, upper, lower bool
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= 'a' && r <= 'z':
			lower = true
		}
	}
	return digit || (upper && lower)
}

// RedactURL removes the credentials a link may carry: token-like path
// segments, secret or token-like query values, and a token-like fragment. A
// string that is not an http(s) URL or an absolute path comes back unchanged.
func RedactURL(s string) string {
	isURL := strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")
	if !isURL && !(strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") && !strings.ContainsAny(s, " \n\t")) {
		return s
	}
	rest, frag, hasFrag := strings.Cut(s, "#")
	path, query, hasQuery := strings.Cut(rest, "?")
	prefix := ""
	if isURL {
		// keep the scheme and host as they are
		i := strings.Index(path, "://") + 3
		if j := strings.Index(path[i:], "/"); j >= 0 {
			prefix, path = path[:i+j], path[i+j:]
		} else {
			prefix, path = path, ""
		}
	}
	segs := strings.Split(path, "/")
	for i, seg := range segs {
		if tokenLike(seg) {
			segs[i] = Redacted
		}
	}
	out := prefix + strings.Join(segs, "/")
	if hasQuery {
		pairs := strings.Split(query, "&")
		for i, p := range pairs {
			k, v, hasV := strings.Cut(p, "=")
			key, _ := url.QueryUnescape(k)
			if hasV && v != "" && (IsSecretName(key) || secretParams[norm(key)] || tokenLike(v)) {
				pairs[i] = k + "=" + Redacted
			}
		}
		out += "?" + strings.Join(pairs, "&")
	}
	if hasFrag {
		if fk, fv, ok := strings.Cut(frag, "="); ok && (IsSecretName(fk) || tokenLike(fv)) || tokenLike(frag) {
			frag = Redacted
		}
		out += "#" + frag
	}
	return out
}

// marked says whether path (data keys from the root) is one the caller marked
// secret: a marking with dots is a full path ("account.resetCode"), one
// without names a key at any depth.
func marked(path []string, explicit []string) bool {
	if len(explicit) == 0 || len(path) == 0 {
		return false
	}
	full := strings.Join(path, ".")
	last := path[len(path)-1]
	for _, e := range explicit {
		if e == full || (!strings.Contains(e, ".") && e == last) {
			return true
		}
	}
	return false
}

// RedactValue returns v (decoded JSON) with its secrets replaced, and whether
// anything changed. v itself is not modified.
func RedactValue(v any, explicit []string) (any, bool) {
	return redact(v, nil, explicit)
}

func redact(v any, path []string, explicit []string) (any, bool) {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		changed := false
		for k, val := range t {
			p := append(append([]string(nil), path...), k)
			if val != nil && (IsSecretName(k) || marked(p, explicit)) {
				out[k] = Redacted
				if s, ok := val.(string); !ok || s != Redacted {
					changed = true
				}
				continue
			}
			nv, c := redact(val, p, explicit)
			out[k], changed = nv, changed || c
		}
		return out, changed
	case []any:
		out := make([]any, len(t))
		changed := false
		for i, val := range t {
			nv, c := redact(val, path, explicit)
			out[i], changed = nv, changed || c
		}
		return out, changed
	case string:
		r := RedactText(t)
		return r, r != t
	}
	return v, false
}

var embeddedURL = regexp.MustCompile(`https?://[^\s"'<>]+`)

// RedactText is RedactURL for a string that is a link, and for the links
// inside a string that is not (a message's text).
func RedactText(s string) string {
	if r := RedactURL(s); r != s {
		return r
	}
	return embeddedURL.ReplaceAllStringFunc(s, RedactURL)
}

// Redact returns JSON data with its secrets replaced, and whether anything
// changed. Data that is not JSON comes back as it was.
func Redact(data json.RawMessage, explicit []string) (json.RawMessage, bool) {
	if len(data) == 0 {
		return data, false
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return data, false
	}
	nv, changed := RedactValue(v, explicit)
	if !changed {
		return data, false
	}
	b, err := json.Marshal(nv)
	if err != nil {
		return data, false
	}
	return b, true
}

// Values lists the secret strings in JSON data (the codes, tokens and
// credential-bearing links Redact would take out), so text rendered from that
// data can be scrubbed of them too. Strings shorter than 4 characters are left
// out: they would match too much.
func Values(data json.RawMessage, explicit []string) []string {
	var v any
	if len(data) == 0 || json.Unmarshal(data, &v) != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	addStr := func(s string) {
		if len(s) >= 4 && s != Redacted && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	var walk func(v any, path []string, secret bool)
	walk = func(v any, path []string, secret bool) {
		switch t := v.(type) {
		case map[string]any:
			for k, val := range t {
				p := append(append([]string(nil), path...), k)
				walk(val, p, secret || IsSecretName(k) || marked(p, explicit))
			}
		case []any:
			for _, val := range t {
				walk(val, path, secret)
			}
		case string:
			if secret {
				addStr(t)
				if u, err := url.QueryUnescape(t); err == nil && u != t {
					addStr(u)
				}
				return
			}
			if r := RedactText(t); r != t {
				for _, u := range append([]string{t}, embeddedURL.FindAllString(t, -1)...) {
					if RedactURL(u) != u && strings.Contains(u, "/") {
						addStr(u)
					}
				}
				// and the pieces RedactURL took out, wherever else they appear
				for _, piece := range strings.FieldsFunc(t, func(r rune) bool { return strings.ContainsRune("/?&=#", r) }) {
					if tokenLike(piece) {
						addStr(piece)
					}
				}
			}
		case float64:
			if secret {
				addStr(jsonNumber(t))
			}
		}
	}
	walk(v, nil, false)
	return out
}

func jsonNumber(f float64) string {
	b, _ := json.Marshal(f)
	return string(b)
}

// Scrub replaces every secret value in text.
func Scrub(text string, values []string) string {
	for _, v := range values {
		text = strings.ReplaceAll(text, v, Redacted)
	}
	return text
}
