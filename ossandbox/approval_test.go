package ossandbox

import "testing"

func TestPolicyAllowsApproval(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method Method
		policy Policy
		want   bool
	}{
		{"seatbelt", MethodSeatbelt, Policy{}, true},
		{"bubblewrap", MethodBwrap, Policy{}, false},
		{"landlock", MethodLandlock, Policy{}, false},
		{"seccomp", MethodSeccomp, Policy{}, false},
		{"unknown backend", Method("unrecognized"), Policy{}, false},
		{"open network", MethodSeatbelt, Policy{Network: true}, false},
		{"host loopback", MethodSeatbelt, Policy{Localhost: true}, false},
		{"socket grant", MethodSeatbelt, Policy{Sockets: []string{"/test.sock"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.policy.AllowsApproval(tc.method); got != tc.want {
				t.Errorf("AllowsApproval(%q) = %t, want %t", tc.method, got, tc.want)
			}
		})
	}
}
