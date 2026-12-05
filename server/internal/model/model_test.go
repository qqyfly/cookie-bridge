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
	if !restricted.AllowsSite("SUB.TEST.ORG") {
		t.Fatal("expected trimmed case-insensitive match for sub.test.org")
	}
	if restricted.AllowsSite("other.com") {
		t.Fatal("expected other.com to be denied")
	}
}
