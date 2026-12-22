package app

import "net/http"

// OpenRoute is a route of notification's that needs no session, for a host
// whose gateway refuses unauthenticated requests by default: a request whose
// path starts with Prefix (and whose method is one of Methods, or any when none
// are named) may pass without a token. Reason says why it must be open.
type OpenRoute struct {
	Prefix  string
	Methods []string
	Reason  string
}

// OpenRoutes are notification's open routes as mounted under /apps/notification.
var OpenRoutes = []OpenRoute{
	{Prefix: "/apps/notification/capture", Methods: []string{http.MethodGet}, Reason: "the test provider's captured messages: NOTIFICATION_CAPTURE_TOKEN is the credential, and it answers 404 unless capture is on"},
}
