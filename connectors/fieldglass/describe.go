package fieldglass

import (
	"context"
	"slices"
	"strings"

	"github.com/SSTalha/dataleaf/core"
)

const (
	workersResource = "active_workers"
	identifierField = "worker_id"
)

// fieldDescriptions is Fieldglass's own wording for the download columns, keyed like workerFields.
var fieldDescriptions = map[string]string{
	"bill_rate":                            "Worker's Bill Rate that is associated to the Rate Category/UOM listed in the previous field.",
	"business_unit_code":                   "Business Unit Code.",
	"business_unit_name":                   "Business Unit Name.",
	"buyer_code":                           "Buyer Company Code.",
	"cost_center_code":                     "Cost Center Code in SAP Fieldglass.",
	"cost_center_name":                     "Cost Center Name in SAP Fieldglass.",
	"currency":                             "ISO currency designation (ex. USD).",
	"end_date":                             "Work order end date.",
	"first_name":                           "First name of the Worker as defined in SAP Fieldglass.",
	"job_posting_title":                    "Job Posting's Title or SOW Name for SOW Workers.",
	"job_seeker_id":                        "14-character alphanumeric SAP Fieldglass Job Seeker ID.",
	"last_name":                            "Last name of the Worker as defined in SAP Fieldglass.",
	"pay_rate":                             "Worker's Pay Rate that is associated to the Rate Category/UOM listed in the previous field.  If Supplier did not enter a Pay Rate, 0.00 will be displayed.",
	"person_id":                            "Unique identifier for the worker as a person.",
	"rate_category_uom":                    "Worker's Rate Category/Unit Of Measure for which the corresponding rate will be displayed.  More than one Rate Category/UOM may exist for a single Worker. If this is the case a new line will appear for each associated Rate Category/UOM in this file.",
	"remit_to_address_code":                "Code as assigned to the Remit To Address by supplier.",
	"security_id":                          "This column will only appear in the file if the security ID field functionality is activated in SAP Fieldglass for the buyer. If the functionality is not activated, this column will not be in the file.",
	"segmented_object_detail":              "Segmented Object Detail string. Segments will be separated by delimiter on the Segmented Object. Valid delimiters are colon (:), semi-colon (;), pipe (|), and dash (-). Required if ?Enable Segmented Object Detail? configuration is set. This field is mutually exclusive with GL Account fields. More than one string can appear for a cost center.",
	"sequence":                             "Work Order Revision Number.",
	"site_code":                            "Site Code.",
	"site_name":                            "Site Name.",
	"start_date":                           "Work order start date.",
	"status":                               "Status of the worker.",
	"vendor_name":                          "Supplier name.",
	"vendor_number":                        "SAP Fieldglass Supplier code for buyer.",
	"work_order_id":                        "Work Order ID.",
	"work_order_work_order_revision_owner": "Work Order Owner's name.",
	"work_order_work_order_revision_owner_employee_id": "Work Order Owner's Employee ID.",
	"worker_email": "Worker's e-mail address.",
	"worker_id":    "14-character alphanumeric SAP Fieldglass Worker ID.",
}

// Describe offers the one download file. Its columns come from workerFields, ordered by header; the file has one
// row per worker and rate category, so no column is unique on its own and every sync is a full read. Revision is
// left empty: the caller hashes the fields, as it always has for this static list.
func (r *reader) Describe(_ context.Context, _ core.DescribeRequest) (core.Catalog, error) {
	keys := make([]string, 0, len(workerFields))
	for key := range workerFields {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int { return strings.Compare(workerFields[a], workerFields[b]) })
	fields := make([]core.Field, len(keys))
	for i, key := range keys {
		fields[i] = core.Field{
			Name: key, Label: workerFields[key], Type: core.TypeText,
			Description: fieldDescriptions[key], Identifier: key == identifierField, Recommended: true,
		}
	}
	return core.Catalog{
		Resources: []core.Resource{{
			Name:        workersResource,
			Label:       "Active worker",
			Description: "Workers currently active in SAP Fieldglass, one row per worker and rate category.",
			Described:   true,
			Fields:      fields,
			Sync:        &core.Sync{Mode: core.SyncFull},
		}},
		Recommended: []string{workersResource},
	}, nil
}
