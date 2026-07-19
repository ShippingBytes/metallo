package auth

import "testing"

func TestRoleMapperResolve(t *testing.T) {
	m := RoleMapper{
		AdminGroup:   "prospect-admins",
		ViewerGroup:  "prospect-viewers",
		AdminEmails:  []string{"root@prospect.lab"},
		ViewerEmails: []string{"ro@prospect.lab"},
	}

	cases := []struct {
		name   string
		email  string
		groups []string
		want   Role
	}{
		{"admin by group", "a@x", []string{"prospect-admins"}, RoleAdmin},
		{"viewer by group", "v@x", []string{"prospect-viewers"}, RoleViewer},
		{"admin by email", "root@prospect.lab", nil, RoleAdmin},
		{"viewer by email", "ro@prospect.lab", nil, RoleViewer},
		{"admin email case-insensitive", "ROOT@Prospect.Lab", nil, RoleAdmin},
		{"admin wins over viewer (both groups)", "x@x", []string{"prospect-viewers", "prospect-admins"}, RoleAdmin},
		{"admin email beats viewer group", "root@prospect.lab", []string{"prospect-viewers"}, RoleAdmin},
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
