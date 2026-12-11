package dataverse

import (
	_ "embed"
	"encoding/json"
)

// defaults.json names the recommended starting tables, in picker order, with the
// fields each selects by default.
//
//go:embed defaults.json
var defaultsJSON []byte

// curatedTable is a recommended table. Its resource name is a stable operation
// id (list_accounts) that existing ontologies already use; every other table is
// named by its logical name.
type curatedTable struct {
	Name        string   `json:"name"`
	Table       string   `json:"table"`
	Resource    string   `json:"resource"`
	Description string   `json:"description"`
	Fields      []string `json:"fields"`
}

var (
	curatedTables  []curatedTable
	curatedByTable = map[string]curatedTable{}
	curatedByName  = map[string]curatedTable{}
)

func init() {
	var defaults struct{ Tables []curatedTable }
	if err := json.Unmarshal(defaultsJSON, &defaults); err != nil {
		panic("dataverse: invalid defaults.json: " + err.Error())
	}
	curatedTables = defaults.Tables
	for _, t := range curatedTables {
		curatedByTable[t.Table] = t
		curatedByName[t.Resource] = t
	}
}

// logicalName is the table's logical name for a resource name.
func logicalName(resource string) string {
	if t, ok := curatedByName[resource]; ok {
		return t.Table
	}
	return resource
}
