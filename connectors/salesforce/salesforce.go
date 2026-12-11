// Package salesforce reads projected records from the Salesforce REST API.
package salesforce

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	apiPath       = "/services/data/v62.0"
	format        = "salesforce_watermark_v1"
	maxQueryChars = 15_000 // limit on the URL-encoded query
	maxPageBytes  = 50_000_000
	maxMetaBytes  = 8_000_000
)

var (
	namePattern = regexp.MustCompile("^[A-Za-z][A-Za-z0-9_]*$")
	hostPattern = regexp.MustCompile(`^(?:[a-z0-9-]+\.)+my\.salesforce\.com$`)
	appPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,255}$`)
	nextPattern = regexp.MustCompile("^" + regexp.QuoteMeta(apiPath) + `/query(?:All)?/[A-Za-z0-9-]+$`)
)

type reader struct{ client *http.Client }

func New(client *http.Client) dataleaf.Reader {
	return &reader{client: upstream.Client(client)}
}

// instanceHost reduces an instance URL ("https://Acme.my.salesforce.com/x") to its lowercase host.
func instanceHost(instanceURL string) string {
	host, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(instanceURL), "https://"), "/")
	return strings.ToLower(host)
}

func selectRows(resource string, fields []string) string {
	return "SELECT " + strings.Join(fields, ", ") + " FROM " + resource
}

// projected adds each row, cut down to the requested fields, to the batch.
func projected(output *crm.Batch, fields []string) func(map[string]any) error {
	return func(row map[string]any) error { return output.Add(crm.Project(row, fields)) }
}

func (r *reader) Read(ctx context.Context, request dataleaf.Request, emit func(dataleaf.Page) error) error {
	if err := crm.Validate(&request, namePattern, namePattern); err != nil {
		return err
	}
	host := instanceHost(request.Credentials["instance_url"])
	id, secret := request.Credentials["client_id"], strings.TrimSpace(request.Credentials["client_secret"])
	if !hostPattern.MatchString(host) || !appPattern.MatchString(id) || secret == "" {
		return fmt.Errorf("%w: Salesforce needs a My Domain URL and valid app credentials", dataleaf.ErrInvalidRequest)
	}
	mode, err := crm.Mode(request)
	if err != nil {
		return err
	}
	s := &session{client: r.client, host: "https://" + host, id: id, secret: secret}
	output := crm.NewBatch(request.BatchSize, emit)
	if mode == "full" {
		return s.readFull(ctx, request, output)
	}
	canModify, canDelete, err := s.capabilities(ctx, request.Resource)
	if err != nil {
		return err
	}
	if !canModify {
		if len(request.Checkpoint) != 0 || mode == "incremental" {
			return fmt.Errorf("%w: Salesforce object does not support incremental reads", dataleaf.ErrInvalidRequest)
		}
		return s.readFull(ctx, request, output)
	}
	return s.readIncremental(ctx, request, output, canDelete)
}

func (s *session) readFull(ctx context.Context, request dataleaf.Request, output *crm.Batch) error {
	if err := s.query(ctx, selectRows(request.Resource, request.Fields), false, projected(output, request.Fields)); err != nil {
		return err
	}
	return output.Complete(nil)
}

// capabilities reports whether the object has SystemModstamp and IsDeleted.
func (s *session) capabilities(ctx context.Context, resource string) (canModify, canDelete bool, err error) {
	var metadata struct {
		Fields []struct {
			Name string `json:"name"`
		} `json:"fields"`
	}
	if err := s.get(ctx, apiPath+"/sobjects/"+resource+"/describe", maxMetaBytes, &metadata); err != nil {
		return false, false, err
	}
	if metadata.Fields == nil {
		return false, false, errors.New("Salesforce returned incomplete field metadata")
	}
	for _, field := range metadata.Fields {
		if field.Name == "" {
			return false, false, errors.New("Salesforce returned incomplete field metadata")
		}
		canModify = canModify || field.Name == "SystemModstamp"
		canDelete = canDelete || field.Name == "IsDeleted"
	}
	return canModify, canDelete, nil
}
