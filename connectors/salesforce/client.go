package salesforce

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	tokenTTL      = 30 * time.Minute
	maxTokens     = 256
	maxTokenBytes = 1_000_000
)

type cachedToken struct {
	value   string
	expires time.Time
}

// tokens caches access tokens so repeated reads do not sign in every time.
// Keys are hashes, so secrets are never held as map keys.
var tokens = struct {
	sync.Mutex
	m map[[sha256.Size]byte]cachedToken
}{m: map[[sha256.Size]byte]cachedToken{}}

type session struct {
	client *http.Client
	host   string
	id     string
	secret string
}

func (s *session) cacheKey() [sha256.Size]byte {
	return sha256.Sum256([]byte(s.host + "\x00" + s.id + "\x00" + s.secret))
}

func (s *session) cached() string {
	tokens.Lock()
	defer tokens.Unlock()
	entry, ok := tokens.m[s.cacheKey()]
	if !ok || time.Now().After(entry.expires) {
		return ""
	}
	return entry.value
}

func (s *session) forget() {
	tokens.Lock()
	defer tokens.Unlock()
	delete(tokens.m, s.cacheKey())
}

func (s *session) remember(token string) {
	tokens.Lock()
	defer tokens.Unlock()
	now := time.Now()
	if len(tokens.m) >= maxTokens {
		for key, entry := range tokens.m {
			if now.After(entry.expires) {
				delete(tokens.m, key)
			}
		}
	}
	for key := range tokens.m {
		if len(tokens.m) < maxTokens {
			break
		}
		delete(tokens.m, key) // still full of live tokens: evict arbitrary entries
	}
	tokens.m[s.cacheKey()] = cachedToken{value: token, expires: now.Add(tokenTTL)}
}

func (s *session) signIn(ctx context.Context) (string, error) {
	values := url.Values{"grant_type": {"client_credentials"}, "client_id": {s.id}, "client_secret": {s.secret}}
	var response struct {
		Token string `json:"access_token"`
	}
	err := crm.JSON(ctx, s.client, http.MethodPost, s.host+"/services/oauth2/token",
		http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, []byte(values.Encode()), maxTokenBytes, &response)
	var status *upstream.StatusError
	if errors.As(err, &status) && status.Code >= 400 && status.Code < 500 && status.Code != http.StatusTooManyRequests {
		return "", &upstream.StatusError{Code: http.StatusUnauthorized} // any refusal at sign-in means the app credentials are wrong
	}
	if err != nil {
		return "", err
	}
	if !crm.ValidToken(response.Token) {
		return "", errors.New("Salesforce sign-in did not return a valid access token")
	}
	s.remember(response.Token)
	return response.Token, nil
}

// get signs in when needed and re-authenticates once if the token was rejected.
func (s *session) get(ctx context.Context, path string, maxBytes int64, response any) error {
	token := s.cached()
	for attempt := 0; ; attempt++ {
		if token == "" {
			var err error
			if token, err = s.signIn(ctx); err != nil {
				return err
			}
		}
		err := crm.JSON(ctx, s.client, http.MethodGet, s.host+path, crm.Bearer(token), nil, maxBytes, response)
		var status *upstream.StatusError
		if attempt == 0 && errors.As(err, &status) && status.Code == http.StatusUnauthorized {
			s.forget()
			token = ""
			continue
		}
		return err
	}
}

func (s *session) query(ctx context.Context, query string, deleted bool, visit func(map[string]any) error) error {
	encoded := url.Values{"q": {query}}.Encode()
	if len(encoded) > maxQueryChars {
		return errors.Join(core.ErrInvalidRequest, errors.New("too many fields for one Salesforce query"))
	}
	path := apiPath + "/query"
	if deleted {
		path += "All"
	}
	path += "?" + encoded
	seen := make(map[string]struct{})
	for {
		var payload struct {
			Rows []map[string]any `json:"records"`
			Next string           `json:"nextRecordsUrl"`
			Done *bool            `json:"done"`
		}
		if err := s.get(ctx, path, maxPageBytes, &payload); err != nil {
			return err
		}
		if payload.Rows == nil {
			return errors.New("Salesforce returned an invalid record response")
		}
		for _, row := range payload.Rows {
			if row == nil {
				return errors.New("Salesforce returned an invalid record")
			}
			if err := visit(row); err != nil {
				return err
			}
		}
		if payload.Next == "" && (payload.Done == nil || *payload.Done) {
			return nil
		}
		if !nextPattern.MatchString(payload.Next) || crm.Seen(seen, payload.Next) {
			return errors.New("Salesforce returned an invalid or repeated continuation")
		}
		path = payload.Next
	}
}
