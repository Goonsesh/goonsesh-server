package api

import (
	"net/http/httptest"
	"testing"
)

func TestStashGuardLetsOnlyThisComputerIn(t *testing.T) {
	before := goonseshStashHasPassword
	goonseshStashHasPassword = func() bool { return false }
	defer func() { goonseshStashHasPassword = before }()
	cases := []struct {
		name   string
		remote string
		host   string
		origin string
		site   string
		want   bool
	}{
		{"this computer, localhost", "127.0.0.1:50000", "localhost:9977", "", "", true},
		{"this computer, 127.0.0.1", "127.0.0.1:50000", "127.0.0.1:9977", "", "", true},
		{"this computer, IPv6", "[::1]:50000", "[::1]:9977", "", "", true},
		{"Stash's own UI calling its API", "127.0.0.1:50000", "localhost:9977", "http://localhost:9977", "same-origin", true},
		{"goonsesh as this computer serves it", "127.0.0.1:50000", "localhost:9977", "http://localhost:9978", "same-site", true},
		{"another device of the network", "192.168.0.23:50000", "192.168.0.109:9977", "", "", false},
		{"another device naming localhost", "192.168.0.23:50000", "localhost:9977", "", "", false},
		{"a site rebinding its name to 127.0.0.1", "127.0.0.1:50000", "attacker.example:9977", "", "", false},
		{"another site's page (CORS / CSRF)", "127.0.0.1:50000", "localhost:9977", "https://attacker.example", "cross-site", false},
		{"another site's page without Origin", "127.0.0.1:50000", "localhost:9977", "", "cross-site", false},
		{"a sandboxed page (Origin null)", "127.0.0.1:50000", "localhost:9977", "null", "", false},
		{"a forged forwarded-for header", "192.168.0.23:50000", "localhost:9977", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/graphql", nil)
			r.RemoteAddr = c.remote
			r.Host = c.host
			r.Header.Set("X-Forwarded-For", "127.0.0.1")
			if c.origin != "" {
				r.Header.Set("Origin", c.origin)
			}
			if c.site != "" {
				r.Header.Set("Sec-Fetch-Site", c.site)
			}
			if got := goonseshStashAllowed(r); got != c.want {
				t.Fatalf("allowed = %v, want %v", got, c.want)
			}
		})
	}
}

func TestStashGuardWithAPasswordStillRefusesOtherSites(t *testing.T) {
	before := goonseshStashHasPassword
	goonseshStashHasPassword = func() bool { return true }
	defer func() { goonseshStashHasPassword = before }()

	r := httptest.NewRequest("GET", "/graphql", nil)
	r.RemoteAddr = "192.168.0.23:50000"
	r.Host = "192.168.0.109:9977"
	if !goonseshStashAllowed(r) {
		t.Fatal("with a password, another device of the network goes to Stash's sign-in")
	}
	r.Header.Set("Origin", "https://attacker.example")
	if goonseshStashAllowed(r) {
		t.Fatal("another site's page got through because Stash has a password")
	}
}
