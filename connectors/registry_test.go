package connectors

import "testing"

func TestSAPS4HANAIsGated(t *testing.T) {
	if _, ok := Registry(false)["sap_s4hana"]; ok {
		t.Fatal("sap_s4hana must be absent unless enabled")
	}
	readers := Registry(true)
	if _, ok := readers["sap_s4hana"]; !ok {
		t.Fatal("sap_s4hana missing when enabled")
	}
	for _, id := range []string{"postgres", "azure_sql", "salesforce", "sap_fieldglass"} {
		if readers[id] == nil {
			t.Fatalf("missing %s", id)
		}
	}
}
