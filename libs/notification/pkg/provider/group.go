package provider

import (
	"os"
	"strings"
)

// GroupName is the template group this app's notifications are looked up
// under: GROUP_NAME, else APP_NAME, else empty. Send falls back to the empty
// group when a key has no template under the named one, so templates stored
// while GROUP_NAME was unset still send.
func GroupName() string {
	for _, k := range []string{"GROUP_NAME", "APP_NAME"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}
