package sso

import "context"

var store *Store

// SetStore registers the connection store used by Enforced. Identity's auth
// controller calls it at boot.
func SetStore(s *Store) { store = s }

// Enforced reports whether the email's company requires single sign-on. It is
// false when SSO is not configured at all, so callers can check it
// unconditionally.
func Enforced(ctx context.Context, email string) bool {
	if store == nil || email == "" {
		return false
	}
	return store.Enforced(ctx, email)
}

// EnforcedIn reports whether the workspace requires single sign-on of the
// email's holder (pkg/entry's rules, where a workspace decides for itself
// rather than for the address everywhere). A domain the workspace no longer
// owns is not enforced: nobody could sign in with it.
func EnforcedIn(ctx context.Context, workspaceID, email string) (bool, error) {
	if store == nil || email == "" {
		return false, nil
	}
	return store.EnforcedIn(ctx, workspaceID, email)
}
