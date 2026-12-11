package dataverse

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/SSTalha/dataleaf/internal/upstream"
)

// expiredCode is Dataverse's error for a delta token it no longer retains.
const expiredCode = "0x80044352"

func sourceLink(raw, host, path string) *url.URL {
	link, err := url.Parse(raw)
	if err != nil || link.Scheme != "https" || link.Host != host || link.User != nil || link.EscapedPath() != path ||
		link.Fragment != "" || link.RawQuery == "" {
		return nil
	}
	return link
}

// validCheckpointLink is an allowlist: the link must be on this host and
// collection, carry exactly one $select equal to the requested projection and
// one $deltatoken, and no other query key.
func validCheckpointLink(raw, host, path string, fields []string) bool {
	link := sourceLink(raw, host, path)
	if link == nil {
		return false
	}
	query, err := url.ParseQuery(link.RawQuery)
	if err != nil || len(query) != 2 || len(query["$select"]) != 1 || len(query["$deltatoken"]) != 1 ||
		strings.TrimSpace(query.Get("$deltatoken")) == "" {
		return false
	}
	selected := strings.Split(query.Get("$select"), ",")
	slices.Sort(selected)
	return slices.Equal(selected, fields)
}

// expired reports a rejected resume token. Only meaningful when a checkpoint was supplied.
func expired(err error) bool {
	var status *upstream.StatusError
	if !errors.As(err, &status) {
		return false
	}
	if status.Code == http.StatusGone {
		return true
	}
	var body struct{ Error struct{ Code string } }
	return upstream.Decode(status.Body, &body) == nil && strings.EqualFold(body.Error.Code, expiredCode)
}
