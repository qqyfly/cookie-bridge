package model

import (
	"errors"
	"strings"
	"time"
)

const (
	ScopeCookiesWrite = "cookies:write"
	ScopeCookiesRead  = "cookies:read"
)

// ErrSnapshotNotFound indicates no matching cookie snapshot exists in storage.
var ErrSnapshotNotFound = errors.New("cookie snapshot not found")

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

// AllowsSite reports whether the token is authorized for siteDomain
// (either an exact match or a subdomain of an allowed site).
// An empty AllowedSites slice allows all sites.
func (a *AuthContext) AllowsSite(siteDomain string) bool {
	if len(a.AllowedSites) == 0 {
		return true
	}
	target := strings.Trim(strings.ToLower(strings.TrimSpace(siteDomain)), ".")
	if target == "" {
		return false
	}
	for _, allowed := range a.AllowedSites {
		normAllowed := strings.Trim(strings.ToLower(strings.TrimSpace(allowed)), ".")
		if normAllowed == "" {
			continue
		}
		if target == normAllowed || strings.HasSuffix(target, "."+normAllowed) {
			return true
		}
	}
	return false
}

// CookiePartitionKey identifies a Chrome CHIPS partitioned cookie scope.
type CookiePartitionKey struct {
	TopLevelSite         string `json:"top_level_site,omitempty"`
	HasCrossSiteAncestor *bool  `json:"has_cross_site_ancestor,omitempty"`
}

// CookieInput mirrors Chrome's chrome.cookies.Cookie fields.
type CookieInput struct {
	Name           string              `json:"name"`
	Value          string              `json:"value"`
	Domain         string              `json:"domain"`
	Path           string              `json:"path"`
	ExpirationDate *float64            `json:"expiration_date,omitempty"`
	HTTPOnly       bool                `json:"http_only"`
	Secure         bool                `json:"secure"`
	SameSite       string              `json:"same_site"`
	HostOnly       bool                `json:"host_only"`
	Session        bool                `json:"session"`
	PartitionKey   *CookiePartitionKey `json:"partition_key,omitempty"`
}

// NormalizedCookie is the validated and canonicalized representation persisted as JSONB in PostgreSQL.
type NormalizedCookie struct {
	Name         string              `json:"name"`
	Value        string              `json:"value"`
	Domain       string              `json:"domain"`
	Path         string              `json:"path"`
	ExpiresAt    *time.Time          `json:"expires_at,omitempty"`
	HTTPOnly     bool                `json:"http_only"`
	Secure       bool                `json:"secure"`
	SameSite     string              `json:"same_site"`
	HostOnly     bool                `json:"host_only"`
	IsSession    bool                `json:"is_session"`
	PartitionKey *CookiePartitionKey `json:"partition_key,omitempty"`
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

// StoredSiteSnapshot represents a persisted cookie snapshot row joined with client metadata.
type StoredSiteSnapshot struct {
	UserID         string
	SiteDomain     string
	ClientID       string
	ClientName     string
	CookieCount    int
	Cookies        []NormalizedCookie
	ClientSyncedAt *time.Time
	ServerSyncedAt time.Time
}

// SyncedSiteSummary describes a synced site's latest non-empty snapshot metadata.
type SyncedSiteSummary struct {
	SiteDomain     string     `json:"site_domain"`
	ClientID       string     `json:"client_id"`
	ClientName     string     `json:"client_name"`
	CookieCount    int        `json:"cookie_count"`
	ClientSyncedAt *time.Time `json:"client_synced_at,omitempty"`
	ServerSyncedAt time.Time  `json:"server_synced_at"`
}

// GetCookiesRequest captures validated query options for reading a site's cookies.
type GetCookiesRequest struct {
	SiteDomain     string
	ClientID       string
	IncludeExpired bool
}

// GetCookiesResponse is returned by GET /api/v1/cookies for scraper consumers.
type GetCookiesResponse struct {
	UserID         string             `json:"user_id"`
	SiteDomain     string             `json:"site_domain"`
	ClientID       string             `json:"client_id"`
	ClientName     string             `json:"client_name"`
	CookieCount    int                `json:"cookie_count"`
	CookieHeader   string             `json:"cookie_header"`
	Cookies        []NormalizedCookie `json:"cookies"`
	ClientSyncedAt *time.Time         `json:"client_synced_at,omitempty"`
	ServerSyncedAt time.Time          `json:"server_synced_at"`
}

// ListSyncedSitesResponse is returned by GET /api/v1/cookies/sites.
type ListSyncedSitesResponse struct {
	UserID string              `json:"user_id"`
	Sites  []SyncedSiteSummary `json:"sites"`
}
