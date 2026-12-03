package model

import (
	"strings"
	"time"
)

const (
	ScopeCookiesWrite = "cookies:write"
	ScopeCookiesRead  = "cookies:read"
)

// TokenRecord represents a row in api_tokens.
type TokenRecord struct {
	ID           string
	UserID       string
	Name         string
	TokenPrefix  string
	TokenHash    string
	Scopes       []string
	AllowedSites []string
	ExpiresAt    *time.Time
	RevokedAt    *time.Time
	LastUsedAt   *time.Time
	CreatedAt    time.Time
}

// AuthContext is attached to authenticated HTTP request contexts.
type AuthContext struct {
	TokenID      string
	UserID       string
	TokenName    string
	Scopes       []string
	AllowedSites []string
}

// HasScope reports whether the token holds the given scope.
func (a *AuthContext) HasScope(target string) bool {
	for _, s := range a.Scopes {
		if s == target {
			return true
		}
	}
	return false
}

// AllowsSite reports whether the token is authorized for siteDomain.
// An empty AllowedSites slice allows all sites.
func (a *AuthContext) AllowsSite(siteDomain string) bool {
	if len(a.AllowedSites) == 0 {
		return true
	}
	target := strings.ToLower(strings.TrimSpace(siteDomain))
	for _, allowed := range a.AllowedSites {
		if strings.ToLower(strings.TrimSpace(allowed)) == target {
			return true
		}
	}
	return false
}

// CookieInput mirrors Chrome's chrome.cookies.Cookie fields.
type CookieInput struct {
	Name           string   `json:"name"`
	Value          string   `json:"value"`
	Domain         string   `json:"domain"`
	Path           string   `json:"path"`
	ExpirationDate *float64 `json:"expiration_date,omitempty"`
	HTTPOnly       bool     `json:"http_only"`
	Secure         bool     `json:"secure"`
	SameSite       string   `json:"same_site"`
	HostOnly       bool     `json:"host_only"`
	Session        bool     `json:"session"`
}

// NormalizedCookie is the validated and canonicalized representation persisted to PostgreSQL.
type NormalizedCookie struct {
	Name      string
	Value     string
	Domain    string
	Path      string
	ExpiresAt *time.Time
	HTTPOnly  bool
	Secure    bool
	SameSite  string
	HostOnly  bool
	IsSession bool
}

// SyncCookiesRequest is the payload sent by the Chrome extension to sync a site's cookies.
type SyncCookiesRequest struct {
	ClientID   string        `json:"client_id"`
	ClientName string        `json:"client_name"`
	SiteDomain string        `json:"site_domain"`
	SyncedAt   *time.Time    `json:"synced_at,omitempty"`
	Cookies    []CookieInput `json:"cookies"`
}

// SyncSnapshot is the normalized payload passed to the repository layer.
type SyncSnapshot struct {
	UserID         string
	ClientID       string
	ClientName     string
	UserAgent      string
	SiteDomain     string
	ClientSyncedAt *time.Time
	ContentHash    string
	Cookies        []NormalizedCookie
}

// SyncCookiesResponse is returned after processing a cookie snapshot sync.
type SyncCookiesResponse struct {
	Status         string    `json:"status"` // "synced" or "unchanged"
	SiteDomain     string    `json:"site_domain"`
	ClientID       string    `json:"client_id"`
	CookieCount    int       `json:"cookie_count"`
	ContentHash    string    `json:"content_hash"`
	ServerSyncedAt time.Time `json:"server_synced_at"`
}

// VerifyAuthResponse is returned by GET /api/v1/auth/verify.
type VerifyAuthResponse struct {
	Authenticated bool     `json:"authenticated"`
	UserID        string   `json:"user_id"`
	TokenID       string   `json:"token_id"`
	TokenName     string   `json:"token_name"`
	Scopes        []string `json:"scopes"`
	AllowedSites  []string `json:"allowed_sites,omitempty"`
}
