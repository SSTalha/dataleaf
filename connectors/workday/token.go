package workday

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf/connectors/internal/enterprise"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	maxTokenBytes    = 1_000_000
	tokenCacheSize   = 64
	defaultTokenLife = 600   // seconds, when Workday omits or misreports expires_in
	maxTokenLife     = 86400 // seconds
	tokenSkew        = 60    // seconds, refresh this long before expiry
	minTokenLife     = 30    // seconds
)

type token struct {
	value   string
	expires time.Time
}

func (c credentials) cacheKey() [32]byte {
	return sha256.Sum256([]byte(strings.Join([]string{c.host, c.tenant, c.clientID, c.secret, c.refresh}, "\x00")))
}

// token returns a cached access token or signs in.
func (r *reader) token(ctx context.Context, target credentials) (string, error) {
	key := target.cacheKey()
	r.mu.Lock()
	cached := r.tokens[key]
	r.mu.Unlock()
	if time.Now().Before(cached.expires) {
		return cached.value, nil
	}
	access, err := r.signIn(ctx, target)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.tokens) >= tokenCacheSize {
		for old := range r.tokens { // bounded map; any entry may go, it only costs one sign-in
			delete(r.tokens, old)
			break
		}
	}
	r.tokens[key] = access
	return access.value, nil
}

// forget drops a token the source rejected, unless a newer one has replaced it.
func (r *reader) forget(target credentials, value string) {
	key := target.cacheKey()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tokens[key].value == value {
		delete(r.tokens, key)
	}
}

func (r *reader) signIn(ctx context.Context, target credentials) (token, error) {
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {target.refresh}}
	endpoint := "https://" + target.host + "/ccx/oauth2/" + target.tenant + "/token"
	var payload struct {
		Value string       `json:"access_token"`
		Life  *json.Number `json:"expires_in"`
	}
	err := upstream.Retry(ctx, maxAttempts, maxRetryWait, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
		if err != nil {
			return errors.New("invalid Workday sign-in endpoint")
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth(target.clientID, target.secret)
		return enterprise.JSON(r.client, req, &payload, maxTokenBytes)
	})
	if err != nil {
		return token{}, fmt.Errorf("Workday sign-in: %w", err)
	}
	if !enterprise.VisibleASCII(payload.Value) {
		return token{}, errors.New("Workday returned an invalid access token")
	}
	seconds := int64(defaultTokenLife)
	if payload.Life != nil {
		if life, err := payload.Life.Int64(); err == nil && life > 0 && life <= maxTokenLife {
			seconds = life
		}
	}
	lifetime := time.Duration(max(minTokenLife, seconds-tokenSkew)) * time.Second
	return token{payload.Value, time.Now().Add(lifetime)}, nil
}
