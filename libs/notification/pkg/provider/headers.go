package provider

import (
	"errors"
	"sort"
	"strings"
)

// ErrUnknownProvider is returned for a channel provider name that is neither
// built in nor registered.
var ErrUnknownProvider = errors.New("notification: no such provider")

// reservedHeaders are written by the sender itself; an extra header may not
// replace them or add recipients.
var reservedHeaders = map[string]bool{
	"from": true, "to": true, "cc": true, "bcc": true, "subject": true, "date": true,
	"message-id": true, "mime-version": true, "sender": true, "return-path": true,
	"content-type": true, "content-transfer-encoding": true, "received": true,
}

// SafeHeaders returns msg's extra headers that may be written, as name and
// value pairs sorted by name. It drops a name that is not a valid header name
// or is one the sender writes itself (From, To, Subject, Content-Type, ...),
// and line breaks in a value, so no header can inject another.
func SafeHeaders(h map[string]string) [][2]string {
	var out [][2]string
	for k, v := range h {
		k = strings.TrimSpace(k)
		if !validHeaderName(k) || reservedHeaders[strings.ToLower(k)] {
			continue
		}
		v = strings.TrimSpace(headerSafe(v))
		if v == "" {
			continue
		}
		out = append(out, [2]string{k, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

// validHeaderName is RFC 5322 field-name: printable ASCII but colon.
func validHeaderName(k string) bool {
	if k == "" || len(k) > 76 {
		return false
	}
	for i := 0; i < len(k); i++ {
		if c := k[i]; c < 33 || c > 126 || c == ':' {
			return false
		}
	}
	return true
}

// headersFrom reads the "emailHeaders" object of a notification's data, the
// way a sender asks for extra headers (List-Unsubscribe, a tag).
func headersFrom(data map[string]any) map[string]string {
	raw, ok := data["emailHeaders"].(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := map[string]string{}
	for k, v := range raw {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}
