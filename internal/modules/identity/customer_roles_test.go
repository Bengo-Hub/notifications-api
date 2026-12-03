package identity

import "testing"

// A person whose auth roles are all customer-facing gets no local role, so they cannot read the
// tenant's notifications, templates, billing or inbox; staff keep the viewer default.
func TestCustomerOnly(t *testing.T) {
	cases := []struct {
		roles []string
		want  bool
	}{
		{[]string{"customer"}, true},
		{[]string{"parent", "student"}, true},
		{[]string{"customer", "cashier"}, false},
		{[]string{"manager"}, false},
		{nil, false}, // no roles: keep the staff default
	}
	for _, c := range cases {
		if got := customerOnly(c.roles); got != c.want {
			t.Errorf("customerOnly(%v) = %v, want %v", c.roles, got, c.want)
		}
	}
}

func TestCustomerRoleIsNotViewer(t *testing.T) {
	got := extractRolesFromAuthServiceUser(map[string]interface{}{"roles": []string{"customer"}}, "c@x.test")
	if len(got) != 0 {
		t.Fatalf("an auth customer must map to no local role, got %v", got)
	}
	got = extractRolesFromAuthServiceUser(map[string]interface{}{"roles": []interface{}{"viewer"}}, "v@x.test")
	if len(got) != 1 || got[0] != RoleViewer {
		t.Fatalf("an auth viewer keeps the viewer role, got %v", got)
	}
}
