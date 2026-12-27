package mfa

import "time"

// Recent reports whether verified token claims show that the session passed
// its second sign-in step (or a POST /mfa/reauth) within `within` of now, with
// one of the amr values given ("otp" for an authenticator app, "webauthn" for a
// security key, "recovery" for a recovery code; any when none are given). It is
// what a host checks before a sensitive action (a step-up): when it answers
// false, the person goes through POST /mfa/challenge and POST /mfa/reauth and
// retries with the fresh access token.
func Recent(claims map[string]any, within time.Duration, now time.Time, amr ...string) bool {
	var at int64
	switch v := claims["auth_time"].(type) {
	case float64:
		at = int64(v)
	case int64:
		at = v
	case int:
		at = int64(v)
	default:
		return false
	}
	when := time.Unix(at, 0)
	if when.After(now.Add(time.Minute)) || now.Sub(when) > within {
		return false
	}
	if len(amr) == 0 {
		return true
	}
	var have []string
	switch v := claims["amr"].(type) {
	case []string:
		have = v
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				have = append(have, s)
			}
		}
	}
	for _, h := range have {
		for _, w := range amr {
			if h == w {
				return true
			}
		}
	}
	return false
}
