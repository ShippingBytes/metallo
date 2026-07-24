package auth

import "testing"

func TestRoleMapperResolve(t *testing.T) {
	m := RoleMapper{
		AdminGroup:   "metallo-admins",
		ViewerGroup:  "metallo-viewers",
		AdminEmails:  []string{"root@metallo.lab"},
		ViewerEmails: []string{"ro@metallo.lab"},
	}

	cases := []struct {
		name   string
		email  string
		groups []string
		want   Role
	}{
		{"admin by group", "a@x", []string{"metallo-admins"}, RoleAdmin},
		{"viewer by group", "v@x", []string{"metallo-viewers"}, RoleViewer},
		{"admin by email", "root@metallo.lab", nil, RoleAdmin},
		{"viewer by email", "ro@metallo.lab", nil, RoleViewer},
		{"admin email case-insensitive", "ROOT@Metallo.Lab", nil, RoleAdmin},
		{"admin wins over viewer (both groups)", "x@x", []string{"metallo-viewers", "metallo-admins"}, RoleAdmin},
		{"admin email beats viewer group", "root@metallo.lab", []string{"metallo-viewers"}, RoleAdmin},
		{"no match", "nobody@x", []string{"other"}, RoleNone},
		{"empty everything", "", nil, RoleNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := m.Resolve(tc.email, tc.groups); got != tc.want {
				t.Fatalf("Resolve(%q, %v) = %q, want %q", tc.email, tc.groups, got, tc.want)
			}
		})
	}
}

func TestRoleMapperEmptyMappingsNeverMatch(t *testing.T) {
	// A zero-value mapper (no groups, no emails configured) maps nothing.
	var m RoleMapper
	if got := m.Resolve("someone@x", []string{"", "any"}); got != RoleNone {
		t.Fatalf("zero mapper resolved %q, want RoleNone", got)
	}
}
