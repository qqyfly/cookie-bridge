package model

import "testing"

func TestAuthContextHasScope(t *testing.T) {
	ac := &AuthContext{
		Scopes: []string{ScopeCookiesWrite},
	}

	if !ac.HasScope(ScopeCookiesWrite) {
		t.Fatal("expected HasScope(cookies:write) to be true")
	}
	if ac.HasScope(ScopeCookiesRead) {
		t.Fatal("expected HasScope(cookies:read) to be false")
	}
}

func TestAuthContextAllowsSite(t *testing.T) {
	unrestricted := &AuthContext{}
	if !unrestricted.AllowsSite("anything.example.com") {
		t.Fatal("empty AllowedSites should permit any site")
	}

	restricted := &AuthContext{
		AllowedSites: []string{"Example.COM", "  sub.test.org  "},
	}
	if !restricted.AllowsSite("example.com") {
		t.Fatal("expected case-insensitive site match for example.com")
	}
	if !restricted.AllowsSite("api.example.com") {
		t.Fatal("expected subdomain api.example.com to match allowed example.com")
	}
	if !restricted.AllowsSite("SUB.TEST.ORG") {
		t.Fatal("expected trimmed case-insensitive match for sub.test.org")
	}
	if !restricted.AllowsSite("deep.sub.test.org") {
		t.Fatal("expected subdomain deep.sub.test.org to match sub.test.org")
	}
	if restricted.AllowsSite("test.org") {
		t.Fatal("expected parent domain test.org not to match sub.test.org")
	}
	if restricted.AllowsSite("badexample.com") {
		t.Fatal("expected badexample.com to be denied")
	}
	if restricted.AllowsSite("other.com") {
		t.Fatal("expected other.com to be denied")
	}
}
