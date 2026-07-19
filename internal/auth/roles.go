package auth

import "strings"

// RoleMapper resolves an authenticated identity to a Prospect Role. Group
// membership is the primary mechanism (docs/02-architecture.md §6: RBAC over
// OIDC groups); email mappings are a convenience for lab IdPs whose local
// connector emits no groups claim (dex static passwords), so the same code
// path serves both without a contrived group source.
//
// Admin always wins over viewer: an identity that matches both an admin and a
// viewer rule is an admin (privileges are the union, and the higher one is the
// safe interpretation of "this person is an admin").
type RoleMapper struct {
	AdminGroup  string
	ViewerGroup string

	// AdminEmails/ViewerEmails are matched case-insensitively against the
	// token's email claim. Empty slices disable email mapping.
	AdminEmails  []string
	ViewerEmails []string
}

// Resolve returns the role for an identity with the given email and groups.
// Returns RoleNone when nothing matches (authenticated but unauthorized).
func (m RoleMapper) Resolve(email string, groups []string) Role {
	if m.matchesGroup(m.AdminGroup, groups) || m.matchesEmail(m.AdminEmails, email) {
		return RoleAdmin
	}
	if m.matchesGroup(m.ViewerGroup, groups) || m.matchesEmail(m.ViewerEmails, email) {
		return RoleViewer
	}
	return RoleNone
}

func (m RoleMapper) matchesGroup(want string, groups []string) bool {
	if want == "" {
		return false
	}
	for _, g := range groups {
		if g == want {
			return true
		}
	}
	return false
}

func (m RoleMapper) matchesEmail(want []string, email string) bool {
	if email == "" {
		return false
	}
	for _, e := range want {
		if strings.EqualFold(strings.TrimSpace(e), email) {
			return true
		}
	}
	return false
}
