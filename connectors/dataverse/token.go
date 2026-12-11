package dataverse

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	tokenCacheSize = 64
	tokenSkew      = 120 // seconds kept in reserve before expiry
	maxTokenTTL    = 86_400
	defaultTTL     = "3600"
	maxTokenBody   = 1 << 20
	tokenEndpoint  = "https://login.microsoftonline.com/"
)

type cachedToken struct {
	value string
	until time.Time
}

type tokenCache struct {
	mu      sync.Mutex
	entries map[[32]byte]cachedToken
}

func (t target) cacheKey() [32]byte {
	return sha256.Sum256([]byte(t.host + "\x00" + t.tenant + "\x00" + t.clientID + "\x00" + t.secret))
}

func (c *tokenCache) get(key [32]byte) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[key]
	return entry.value, entry.until.After(time.Now())
}

// drop forgets a token the source rejected, unless it was already replaced.
func (c *tokenCache) drop(key [32]byte, token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries[key].value == token {
		delete(c.entries, key)
	}
}

func (c *tokenCache) put(key [32]byte, token string, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[[32]byte]cachedToken)
	}
	if len(c.entries) >= tokenCacheSize {
		var oldest [32]byte
		var earliest time.Time
		for candidate, entry := range c.entries {
			if earliest.IsZero() || entry.until.Before(earliest) {
				oldest, earliest = candidate, entry.until
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[key] = cachedToken{token, time.Now().Add(ttl)}
}

func (r *reader) accessToken(ctx context.Context, t target) (string, error) {
	key := t.cacheKey()
	if token, ok := r.tokens.get(key); ok {
		return token, nil
	}
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {t.clientID},
		"client_secret": {t.secret},
		"scope":         {t.origin() + "/.default"},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint+t.tenant+"/oauth2/v2.0/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	data, err := upstream.Read(r.client, request, maxTokenBody)
	if err != nil {
		return "", err
	}
	body := struct {
		Token     string      `json:"access_token"`
		ExpiresIn json.Number `json:"expires_in"`
	}{ExpiresIn: defaultTTL}
	if err := upstream.Decode(data, &body); err != nil || body.Token == "" {
		return "", errors.New("microsoft returned an invalid access token")
	}
	// Short-lived tokens are used once; vendor durations are bounded.
	if expires, err := body.ExpiresIn.Int64(); err == nil && expires > tokenSkew {
		r.tokens.put(key, body.Token, time.Duration(min(expires, maxTokenTTL)-tokenSkew)*time.Second)
	}
	return body.Token, nil
}
