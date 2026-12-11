package netsuite

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf/connectors/internal/enterprise"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	recordPath = "/services/rest/record/v1/"
	// retryAttempts is the total tries for transport failures and 429/5xx.
	retryAttempts   = 4
	retryMaxSeconds = 10
)

type pair struct{ key, value string }

func escape(value string) string {
	return strings.ReplaceAll(url.QueryEscape(value), "+", "%20")
}

// encode percent-encodes pairs and sorts them by (key, value) as OAuth 1.0
// requires; joining "k=v" strings first would mis-order keys sharing a prefix.
func encode(pairs []pair, sep string, quote bool) string {
	sorted := make([]pair, len(pairs))
	for i, p := range pairs {
		sorted[i] = pair{escape(p.key), escape(p.value)}
	}
	slices.SortFunc(sorted, func(a, b pair) int {
		if c := strings.Compare(a.key, b.key); c != 0 {
			return c
		}
		return strings.Compare(a.value, b.value)
	})
	parts := make([]string, len(sorted))
	for i, p := range sorted {
		if quote {
			parts[i] = p.key + `="` + p.value + `"`
		} else {
			parts[i] = p.key + "=" + p.value
		}
	}
	return strings.Join(parts, sep)
}

func queryPairs(values url.Values) []pair {
	var pairs []pair
	for key, list := range values {
		for _, v := range list {
			pairs = append(pairs, pair{key, v})
		}
	}
	return pairs
}

func (c credentials) authorization(endpoint string, query url.Values, timestamp int64, nonce string) string {
	oauth := []pair{
		{"oauth_consumer_key", c.consumerKey},
		{"oauth_token", c.tokenID},
		{"oauth_signature_method", "HMAC-SHA256"},
		{"oauth_timestamp", strconv.FormatInt(timestamp, 10)},
		{"oauth_nonce", nonce},
		{"oauth_version", "1.0"},
	}
	text := "GET&" + escape(endpoint) + "&" + escape(encode(append(queryPairs(query), oauth...), "&", false))
	mac := hmac.New(sha256.New, []byte(escape(c.consumerSecret)+"&"+escape(c.tokenSecret)))
	_, _ = mac.Write([]byte(text))
	oauth = append(oauth, pair{"realm", c.account}, pair{"oauth_signature", base64.StdEncoding.EncodeToString(mac.Sum(nil))})
	return "OAuth " + encode(oauth, ", ", true)
}

// get performs a signed GET. Failures are *upstream.StatusError or transport errors.
func (r *reader) get(ctx context.Context, target credentials, path string, query url.Values, accept string, maxBytes int64, payload any) error {
	endpoint := target.baseURL() + path
	address := endpoint
	if len(query) > 0 {
		address += "?" + encode(queryPairs(query), "&", false)
	}
	return upstream.Retry(ctx, retryAttempts, retryMaxSeconds, func() error {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return errors.New("could not initialize NetSuite request signing")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return errors.New("invalid NetSuite request URL")
		}
		req.Header.Set("Authorization", target.authorization(endpoint, query, time.Now().Unix(), hex.EncodeToString(nonce[:])))
		req.Header.Set("Accept", accept)
		return enterprise.JSON(r.client, req, payload, maxBytes)
	})
}

// statusOf returns the upstream HTTP status inside err, or 0.
func statusOf(err error) int {
	var status *upstream.StatusError
	if errors.As(err, &status) {
		return status.Code
	}
	return 0
}
