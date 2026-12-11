// Package connectors wires every source adapter to its connector ID.
package connectors

import (
	"dataleaf"
	"dataleaf/connectors/dataverse"
	"dataleaf/connectors/fieldglass"
	"dataleaf/connectors/hubspot"
	"dataleaf/connectors/linear"
	"dataleaf/connectors/netsuite"
	"dataleaf/connectors/salesforce"
	"dataleaf/connectors/saps4hana"
	"dataleaf/connectors/sqlsource"
	"dataleaf/connectors/velosity"
	"dataleaf/connectors/workday"
)

// Registry returns the readers keyed by connector ID. sap_s4hana is registered
// only when enableSAPS4HANA is true (DATALEAF_ENABLE_SAP_S4HANA=true); when it
// is absent the service answers 404 "connector unavailable" for that ID, exactly
// as for an unknown connector.
func Registry(enableSAPS4HANA bool) map[string]dataleaf.Reader {
	readers := map[string]dataleaf.Reader{
		"postgres":       sqlsource.Postgres(),
		"azure_sql":      sqlsource.SQLServer(),
		"ms_dataverse":   dataverse.New(nil),
		"velosity":       velosity.New(nil),
		"salesforce":     salesforce.New(nil),
		"hubspot":        hubspot.New(nil),
		"linear":         linear.New(nil),
		"netsuite":       netsuite.New(nil),
		"workday_rest":   workday.New(nil),
		"sap_fieldglass": fieldglass.New(nil),
	}
	if enableSAPS4HANA {
		readers["sap_s4hana"] = saps4hana.New(nil)
	}
	return readers
}
