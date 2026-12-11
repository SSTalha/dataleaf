package velosity

import (
	"net/http"
	"strings"
)

// shape says how a response body maps to rows.
type shape int

const (
	shapePage   shape = iota // JSON array; the {page} path segment is walked until an empty page
	shapeList                // single JSON array
	shapeRecord              // single JSON object
)

type operation struct {
	method string
	path   string
	shape  shape
	fields map[string]struct{}
}

func fieldSet(names string) map[string]struct{} {
	set := map[string]struct{}{}
	for _, name := range strings.Fields(names) {
		set[name] = struct{}{}
	}
	return set
}

// operations mirrors the Python reader's allowlisted operations and fields.
// list_invoices mirrors Velosity's default scope, which is DRAFT invoices only
// (as in the Python reader); it is not every invoice.
// Strict projection is unsupported: the source returns whole records, so
// Read rejects StrictProjection with dataleaf.ErrProjection.
var operations = map[string]operation{
	"list_customers":               {method: http.MethodGet, path: "/v1/customers/pages/{page}", shape: shapePage, fields: fieldSet("customerID name customerName number customerNumber address city state postalCode country region geocodeStatus vertical source domain paymentTerms grossMarginTarget maxDaysAllowed isActive isPinned isWebShop createdByUserID createdUTC lastUpdatedByUserID lastUpdatedUTC")},
	"list_quotes":                  {method: http.MethodPost, path: "/v1/salesquotes/pages/{page}", shape: shapePage, fields: fieldSet("salesQuoteID number description additionalNotes customerID customer status phase currencyID currency discountPercent paymentTerms leadTimeWeeks validityDays validityStartUTC validUntilUTC pdfGeneratedUTC teamID instanceID organizationID ownedByUserID createdByUserID createdUTC lastUpdatedByUserID lastUpdatedUTC lineItems items history")},
	"get_quote_conversion":         {method: http.MethodPost, path: "/v1/salesquotes/analysis/conversion", shape: shapeRecord, fields: fieldSet("quoteCount convertedCount quoteValue convertedQuoteValue convertedOrderValue conversionRate medianDaysToOrder monthLabels monthlyQuotes monthlyConversions")},
	"get_quote_aging":              {method: http.MethodPost, path: "/v1/salesquotes/analysis/aging", shape: shapeRecord, fields: fieldSet("quotes bucketLabels bucketCounts bucketValues")},
	"get_quote_counts_by_customer": {method: http.MethodPost, path: "/v1/salesquotes/analysis/customers", shape: shapeRecord, fields: fieldSet("records xLabels")},
	"get_quote_status_history":     {method: http.MethodPost, path: "/v1/audit/salesquotes/status", shape: shapeList, fields: fieldSet("auditID primaryKeyID entity property oldValue newValue actorType createdByUserID createdUTC")},
	"list_products":                {method: http.MethodGet, path: "/v1/products", shape: shapeList, fields: fieldSet("productID name productName versionLabel familyID isActive allowSalesQuotes allowSalesOrders allowTroubleReports serializationRequired showSmartQuoteProdOrder showPriceSummary storeVisible storeShowPricing diagnosticTreeID warrantyDays standardLeadTimeDays maxDaysAllowed pricingComponents createdByUserID createdUTC lastUpdatedByUserID lastUpdatedUTC")},
	"list_product_families":        {method: http.MethodGet, path: "/v1/products/families", shape: shapeList, fields: fieldSet("familyID name sortOrder isActive createdByUserID createdUTC lastUpdatedByUserID lastUpdatedUTC")},
	"list_people":                  {method: http.MethodGet, path: "/v1/customers/people", shape: shapeList, fields: fieldSet("personID customerID first last emailAddress title url storeIsAuthorized createdByUserID createdUTC lastUpdatedByUserID lastUpdatedUTC")},
	"list_opportunities":           {method: http.MethodGet, path: "/v1/salesfunnel/pages/{page}", shape: shapePage, fields: fieldSet("opportunityID number title description contactName contactEmail contactMobile url industryDescription status customerID salesQuoteID probabilityOfWinning estimatedRevenue expectedBookingDateUTC createdByUserID createdUTC lastUpdatedByUserID lastUpdatedUTC")},
	"list_invoices":                {method: http.MethodGet, path: "/v1/invoices", shape: shapeList, fields: fieldSet("invoiceID number status customerID salesOrderID currencyID dueUTC paidUTC")},
	"list_sales_orders":            {method: http.MethodPost, path: "/v1/salesorders/pages/{page}", shape: shapePage, fields: fieldSet("salesOrderID salesQuoteID number description billTo status currencyID discountPercent confirmedDate requestedDate daysElapsed slaLastEvaluatedUTC teamID instanceID organizationID ownedByUserID createdByUserID createdUTC lastUpdatedByUserID lastUpdatedUTC lineItems items")},
	"list_production_orders":       {method: http.MethodGet, path: "/v1/prodorders/pages/{page}", shape: shapePage, fields: fieldSet("productionOrderID number statusText salesOrderID quantity plannedStartUTC plannedCompletionUTC")},
}
