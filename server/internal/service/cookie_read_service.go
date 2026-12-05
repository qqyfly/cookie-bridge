package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/cookie-bridge/server/internal/model"
)

// ErrCookiesNotFound indicates no matching cookie snapshot exists for the requested site/client.
var ErrCookiesNotFound = errors.New("cookie snapshot not found")

// CookieReadStore defines read operations needed by CookieReadService.
type CookieReadStore interface {
	GetLatestSiteCookies(ctx context.Context, userID, siteDomain, clientID string) (*model.StoredSiteSnapshot, error)
	ListUserSyncedSites(ctx context.Context, userID string) ([]model.SyncedSiteSummary, error)
}

// CookieReadService enforces authorization, expiration filtering, and header formatting for cookie reads.
type CookieReadService struct {
	store CookieReadStore
	now   func() time.Time
}

// NewCookieReadService constructs a CookieReadService.
func NewCookieReadService(store CookieReadStore) *CookieReadService {
	return &CookieReadService{
		store: store,
		now:   time.Now,
	}
}

// GetCookies returns the latest active (or specified client's) cookie snapshot for a site.
func (s *CookieReadService) GetCookies(
	ctx context.Context,
	authCtx *model.AuthContext,
	req model.GetCookiesRequest,
) (*model.GetCookiesResponse, error) {
	if authCtx == nil || strings.TrimSpace(authCtx.UserID) == "" {
		return nil, fmt.Errorf("%w: missing authenticated user", ErrValidation)
	}

	siteDomain, err := NormalizeSiteDomain(req.SiteDomain)
	if err != nil {
		return nil, err
	}

	if !authCtx.AllowsSite(siteDomain) {
		return nil, fmt.Errorf("%w: %s", ErrSiteForbidden, siteDomain)
	}

	clientID := strings.TrimSpace(req.ClientID)
	if clientID != "" {
		parsedClientID, parseErr := uuid.Parse(clientID)
		if parseErr != nil {
			return nil, fmt.Errorf("%w: client_id must be a valid UUID", ErrValidation)
		}
		clientID = parsedClientID.String()
	}

	snap, err := s.store.GetLatestSiteCookies(ctx, authCtx.UserID, siteDomain, clientID)
	if err != nil {
		if errors.Is(err, model.ErrSnapshotNotFound) {
			return nil, fmt.Errorf("%w: %s", ErrCookiesNotFound, siteDomain)
		}
		return nil, err
	}

	now := s.now().UTC()
	cookies := make([]model.NormalizedCookie, 0, len(snap.Cookies))
	for _, c := range snap.Cookies {
		if !req.IncludeExpired && c.ExpiresAt != nil && !c.ExpiresAt.After(now) {
			continue
		}
		cookies = append(cookies, c)
	}

	return &model.GetCookiesResponse{
		UserID:         snap.UserID,
		SiteDomain:     snap.SiteDomain,
		ClientID:       snap.ClientID,
		ClientName:     snap.ClientName,
		CookieCount:    len(cookies),
		CookieHeader:   BuildCookieHeader(cookies),
		Cookies:        cookies,
		ClientSyncedAt: snap.ClientSyncedAt,
		ServerSyncedAt: snap.ServerSyncedAt,
	}, nil
}

// ListSites returns synced site summaries visible to the authenticated token's allowed_sites.
func (s *CookieReadService) ListSites(
	ctx context.Context,
	authCtx *model.AuthContext,
) (*model.ListSyncedSitesResponse, error) {
	if authCtx == nil || strings.TrimSpace(authCtx.UserID) == "" {
		return nil, fmt.Errorf("%w: missing authenticated user", ErrValidation)
	}

	allSites, err := s.store.ListUserSyncedSites(ctx, authCtx.UserID)
	if err != nil {
		return nil, err
	}

	allowed := make([]model.SyncedSiteSummary, 0, len(allSites))
	for _, site := range allSites {
		if authCtx.AllowsSite(site.SiteDomain) {
			allowed = append(allowed, site)
		}
	}

	return &model.ListSyncedSitesResponse{
		UserID: authCtx.UserID,
		Sites:  allowed,
	}, nil
}

// BuildCookieHeader formats cookies as an HTTP Cookie request header ordered by
// most-specific path first, then cookie name ascending (matching v_latest_site_cookie_headers).
func BuildCookieHeader(cookies []model.NormalizedCookie) string {
	if len(cookies) == 0 {
		return ""
	}

	ordered := make([]model.NormalizedCookie, len(cookies))
	copy(ordered, cookies)

	sort.Slice(ordered, func(i, j int) bool {
		lenI := utf8.RuneCountInString(ordered[i].Path)
		lenJ := utf8.RuneCountInString(ordered[j].Path)
		if lenI != lenJ {
			return lenI > lenJ
		}
		if ordered[i].Name != ordered[j].Name {
			return ordered[i].Name < ordered[j].Name
		}
		if ordered[i].Domain != ordered[j].Domain {
			return ordered[i].Domain < ordered[j].Domain
		}
		return partitionKeySortString(ordered[i].PartitionKey) < partitionKeySortString(ordered[j].PartitionKey)
	})

	parts := make([]string, len(ordered))
	for i, c := range ordered {
		parts[i] = c.Name + "=" + c.Value
	}
	return strings.Join(parts, "; ")
}
