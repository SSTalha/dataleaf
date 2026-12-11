package netsuite

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/SSTalha/dataleaf/core"
)

const maxAccountLen = 40

var (
	accountName = regexp.MustCompile(`^[0-9A-Z]+(?:_[0-9A-Z]+)?$`)
	tokenName   = regexp.MustCompile(`^[A-Za-z0-9]{1,255}$`)
	secretName  = regexp.MustCompile(`^[A-Za-z0-9]+$`)
	sourceName  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)
)

type credentials struct {
	account, consumerKey, consumerSecret, tokenID, tokenSecret string
}

func parseCredentials(values map[string]string) (credentials, error) {
	target := credentials{
		account:        strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(values["account_id"])), "-", "_"),
		consumerKey:    values["consumer_key"],
		consumerSecret: strings.TrimSpace(values["consumer_secret"]),
		tokenID:        values["token_id"],
		tokenSecret:    strings.TrimSpace(values["token_secret"]),
	}
	if len(target.account) > maxAccountLen || !accountName.MatchString(target.account) ||
		!tokenName.MatchString(target.consumerKey) || !tokenName.MatchString(target.tokenID) ||
		!secretName.MatchString(target.consumerSecret) || !secretName.MatchString(target.tokenSecret) {
		return credentials{}, fmt.Errorf("%w: invalid NetSuite account or token credentials", core.ErrInvalidRequest)
	}
	return target, nil
}

func (c credentials) baseURL() string {
	return "https://" + strings.ReplaceAll(strings.ToLower(c.account), "_", "-") + ".suitetalk.api.netsuite.com"
}
