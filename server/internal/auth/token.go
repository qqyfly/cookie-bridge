package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

const (
	// TokenHeaderPrefix is the expected Authorization scheme.
	TokenHeaderPrefix = "Bearer "
	// TokenValuePrefix helps users identify Cookie Bridge tokens in logs/configs.
	TokenValuePrefix = "cb_live_"
	// TokenPrefixLen is the number of non-secret leading characters stored in api_tokens.token_prefix.
	TokenPrefixLen = 12
	tokenByteLen   = 32
)

// GenerateToken creates a cryptographically random Bearer token along with its
// non-secret display prefix and SHA-256 hex digest for storage.
func GenerateToken() (rawToken, tokenPrefix, tokenHash string, err error) {
	buf := make([]byte, tokenByteLen)
	if _, err = rand.Read(buf); err != nil {
		return "", "", "", fmt.Errorf("generate random token bytes: %w", err)
	}

	rawToken = TokenValuePrefix + base64.RawURLEncoding.EncodeToString(buf)
	if len(rawToken) >= TokenPrefixLen {
		tokenPrefix = rawToken[:TokenPrefixLen]
	} else {
		tokenPrefix = rawToken
	}
	tokenHash = HashToken(rawToken)
	return rawToken, tokenPrefix, tokenHash, nil
}

// HashToken returns the lowercase 64-character SHA-256 hex digest of a raw token.
func HashToken(rawToken string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawToken)))
	return hex.EncodeToString(sum[:])
}

// ExtractBearerToken parses the "Authorization: Bearer <token>" header.
func ExtractBearerToken(headerValue string) (string, bool) {
	trimmed := strings.TrimSpace(headerValue)
	if len(trimmed) <= len(TokenHeaderPrefix) {
		return "", false
	}
	if !strings.EqualFold(trimmed[:len(TokenHeaderPrefix)], TokenHeaderPrefix) {
		return "", false
	}
	token := strings.TrimSpace(trimmed[len(TokenHeaderPrefix):])
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", false
	}
	return token, true
}
