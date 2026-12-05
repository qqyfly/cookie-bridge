package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/cookie-bridge/server/internal/model"
)

var (
	// ErrValidation indicates malformed or missing request fields.
	ErrValidation = errors.New("validation error")
	// ErrSiteForbidden indicates the token's allowed_sites does not permit the requested site.
	ErrSiteForbidden = errors.New("site not permitted for this token")
)

// SyncStore defines persistence operations needed by SyncService.
type SyncStore interface {
	SyncSiteCookies(ctx context.Context, snap model.SyncSnapshot) (*model.SyncCookiesResponse, error)
}

// SyncService validates, normalizes, hashes, and persists cookie snapshots.
type SyncService struct {
	store SyncStore
}

// NewSyncService constructs a SyncService.
func NewSyncService(store SyncStore) *SyncService {
	return &SyncService{store: store}
}

// Sync validates the request against authCtx and persists the cookie snapshot.
func (s *SyncService) Sync(
	ctx context.Context,
	authCtx *model.AuthContext,
	userAgent string,
	req model.SyncCookiesRequest,
) (*model.SyncCookiesResponse, error) {
	if authCtx == nil || strings.TrimSpace(authCtx.UserID) == "" {
		return nil, fmt.Errorf("%w: missing authenticated user", ErrValidation)
	}

	parsedClientID, err := uuid.Parse(strings.TrimSpace(req.ClientID))
	if err != nil {
		return nil, fmt.Errorf("%w: client_id must be a valid UUID", ErrValidation)
	}

	siteDomain, err := NormalizeSiteDomain(req.SiteDomain)
	if err != nil {
		return nil, err
	}

	if !authCtx.AllowsSite(siteDomain) {
		return nil, fmt.Errorf("%w: %s", ErrSiteForbidden, siteDomain)
	}

	normalized, err := NormalizeCookies(req.Cookies)
	if err != nil {
		return nil, err
	}

	contentHash, err := ComputeSnapshotHash(normalized)
	if err != nil {
		return nil, fmt.Errorf("compute snapshot hash: %w", err)
	}

	snap := model.SyncSnapshot{
		UserID:         authCtx.UserID,
		ClientID:       parsedClientID.String(),
		ClientName:     truncateRunes(strings.TrimSpace(req.ClientName), 128),
		UserAgent:      truncateRunes(strings.TrimSpace(userAgent), 512),
		SiteDomain:     siteDomain,
		ClientSyncedAt: req.SyncedAt,
		ContentHash:    contentHash,
		Cookies:        normalized,
	}

	return s.store.SyncSiteCookies(ctx, snap)
}

// NormalizeSiteDomain normalizes a domain string and rejects schemes, paths, or empty values.
func NormalizeSiteDomain(raw string) (string, error) {
	d := strings.ToLower(strings.TrimSpace(raw))
	d = strings.Trim(d, ".")
	if d == "" {
		return "", fmt.Errorf("%w: site_domain is required", ErrValidation)
	}
	if strings.ContainsAny(d, " /\\:@?&#\t\r\n") {
		return "", fmt.Errorf("%w: site_domain must be a hostname without scheme or path", ErrValidation)
	}
	return d, nil
}

// NormalizeCookies validates, deduplicates, and sorts incoming Chrome cookies.
func NormalizeCookies(inputs []model.CookieInput) ([]model.NormalizedCookie, error) {
	if len(inputs) == 0 {
		return []model.NormalizedCookie{}, nil
	}

	dedup := make(map[string]model.NormalizedCookie, len(inputs))
	for i, c := range inputs {
		if c.Name == "" {
			return nil, fmt.Errorf("%w: cookies[%d].name is required", ErrValidation, i)
		}
		domain := strings.ToLower(strings.TrimSpace(c.Domain))
		if domain == "" {
			return nil, fmt.Errorf("%w: cookies[%d].domain is required", ErrValidation, i)
		}
		path := strings.TrimSpace(c.Path)
		if path == "" {
			path = "/"
		}
		sameSite, err := normalizeSameSite(c.SameSite)
		if err != nil {
			return nil, fmt.Errorf("%w: cookies[%d].same_site: %v", ErrValidation, i, err)
		}

		var expiresAt *time.Time
		isSession := c.Session || c.ExpirationDate == nil
		if c.ExpirationDate != nil {
			val := *c.ExpirationDate
			if math.IsNaN(val) || math.IsInf(val, 0) {
				return nil, fmt.Errorf("%w: cookies[%d].expiration_date is not a finite number", ErrValidation, i)
			}
			if val > 0 {
				sec, frac := math.Modf(val)
				nsec := int64(math.Round(frac * 1e9))
				t := time.Unix(int64(sec), nsec).UTC()
				expiresAt = &t
				isSession = c.Session
			}
		}

		pk := normalizePartitionKey(c.PartitionKey)

		nc := model.NormalizedCookie{
			Name:         c.Name,
			Value:        c.Value,
			Domain:       domain,
			Path:         path,
			ExpiresAt:    expiresAt,
			HTTPOnly:     c.HTTPOnly,
			Secure:       c.Secure,
			SameSite:     sameSite,
			HostOnly:     c.HostOnly,
			IsSession:    isSession,
			PartitionKey: pk,
		}
		key := domain + "\x00" + path + "\x00" + c.Name + "\x00" + partitionKeySortString(pk)
		dedup[key] = nc
	}

	out := make([]model.NormalizedCookie, 0, len(dedup))
	for _, nc := range dedup {
		out = append(out, nc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Domain != out[j].Domain {
			return out[i].Domain < out[j].Domain
		}
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return partitionKeySortString(out[i].PartitionKey) < partitionKeySortString(out[j].PartitionKey)
	})
	return out, nil
}

// ComputeSnapshotHash calculates a deterministic SHA-256 hex digest over sorted cookies.
func ComputeSnapshotHash(cookies []model.NormalizedCookie) (string, error) {
	type hashItem struct {
		Name         string                    `json:"n"`
		Value        string                    `json:"v"`
		Domain       string                    `json:"d"`
		Path         string                    `json:"p"`
		ExpiresUnix  *int64                    `json:"e,omitempty"`
		HTTPOnly     bool                      `json:"h"`
		Secure       bool                      `json:"s"`
		SameSite     string                    `json:"ss"`
		HostOnly     bool                      `json:"ho"`
		IsSession    bool                      `json:"se"`
		PartitionKey *model.CookiePartitionKey `json:"pk,omitempty"`
	}

	items := make([]hashItem, len(cookies))
	for i, c := range cookies {
		var exp *int64
		if c.ExpiresAt != nil {
			ms := c.ExpiresAt.UnixMilli()
			exp = &ms
		}
		items[i] = hashItem{
			Name:         c.Name,
			Value:        c.Value,
			Domain:       c.Domain,
			Path:         c.Path,
			ExpiresUnix:  exp,
			HTTPOnly:     c.HTTPOnly,
			Secure:       c.Secure,
			SameSite:     c.SameSite,
			HostOnly:     c.HostOnly,
			IsSession:    c.IsSession,
			PartitionKey: c.PartitionKey,
		}
	}

	raw, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func normalizePartitionKey(pk *model.CookiePartitionKey) *model.CookiePartitionKey {
	if pk == nil {
		return nil
	}
	topLevel := strings.ToLower(strings.TrimSpace(pk.TopLevelSite))
	if topLevel == "" && pk.HasCrossSiteAncestor == nil {
		return nil
	}
	var cross *bool
	if pk.HasCrossSiteAncestor != nil {
		v := *pk.HasCrossSiteAncestor
		cross = &v
	}
	return &model.CookiePartitionKey{
		TopLevelSite:         topLevel,
		HasCrossSiteAncestor: cross,
	}
}

func partitionKeySortString(pk *model.CookiePartitionKey) string {
	if pk == nil {
		return ""
	}
	cross := ""
	if pk.HasCrossSiteAncestor != nil {
		cross = strconv.FormatBool(*pk.HasCrossSiteAncestor)
	}
	return pk.TopLevelSite + "|" + cross
}

func normalizeSameSite(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "unspecified":
		return "unspecified", nil
	case "no_restriction", "none":
		return "no_restriction", nil
	case "lax":
		return "lax", nil
	case "strict":
		return "strict", nil
	default:
		return "", fmt.Errorf("unsupported value %q", raw)
	}
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen])
}
