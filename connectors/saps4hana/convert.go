package saps4hana

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	datePattern   = regexp.MustCompile(`^/Date\((-?[0-9]+)(?:[+-][0-9]{4})?\)/$`)
	numberPattern = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)
)

func record(raw map[string]any, fields []string, spec entity) map[string]any {
	row := make(map[string]any, len(fields))
	for _, field := range fields {
		if field != recordKey {
			row[field] = value(raw[field], spec.properties[field])
			continue
		}
		key := make([]string, 0, len(spec.keys))
		for _, part := range spec.keys {
			switch item, exists := raw[part]; {
			case !exists:
				key = append(key, "")
			case item == nil:
				key = append(key, "None")
			default:
				key = append(key, fmt.Sprint(item))
			}
		}
		row[field] = strings.Join(key, "|")
	}
	return row
}

func value(raw any, prop property) any {
	s, ok := raw.(string)
	if !ok {
		return raw
	}
	if s == "" {
		return nil
	}
	switch prop.Kind {
	case "Edm.DateTime", "Edm.DateTimeOffset":
		match := datePattern.FindStringSubmatch(s)
		if match == nil {
			break
		}
		ms, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil {
			break
		}
		date := time.UnixMilli(ms).UTC()
		if date.Year() < 1 || date.Year() > 9999 {
			break
		}
		if prop.Kind == "Edm.DateTime" && prop.Display == "Date" {
			return date.Format(time.DateOnly)
		}
		return date.Format("2006-01-02T15:04:05.000Z")
	case "Edm.Byte", "Edm.SByte", "Edm.Int16", "Edm.Int32", "Edm.Int64":
		if integer, err := strconv.ParseInt(s, 10, 64); err == nil {
			return integer
		}
	case "Edm.Decimal", "Edm.Double", "Edm.Single":
		if numberPattern.MatchString(s) {
			return json.Number(s)
		}
	}
	return raw
}
