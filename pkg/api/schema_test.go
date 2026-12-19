package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akshatsinha007/kubuto/pkg/types"
)

// TestScanResultSchemaCoversTypes fails when a JSON field is added to the
// result types without being documented in the published schema.
func TestScanResultSchemaCoversTypes(t *testing.T) {
	var schema map[string]any
	require.NoError(t, json.Unmarshal(ScanResultSchema, &schema))

	props := func(path ...string) map[string]any {
		cur := schema
		for _, p := range path {
			cur = cur[p].(map[string]any)
		}
		return cur["properties"].(map[string]any)
	}
	check := func(typ reflect.Type, documented map[string]any) {
		for i := 0; i < typ.NumField(); i++ {
			tag := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
			if tag == "" || tag == "-" {
				continue
			}
			assert.Contains(t, documented, tag, "%s.%s (json %q) missing from schema", typ.Name(), typ.Field(i).Name, tag)
		}
	}
	check(reflect.TypeOf(types.ScanResult{}), props())
	check(reflect.TypeOf(types.ScanMetadata{}), props("properties", "metadata"))
	check(reflect.TypeOf(types.ScanStats{}), props("properties", "statistics"))
	check(reflect.TypeOf(types.Resource{}), props("$defs", "resource"))
	check(reflect.TypeOf(types.ScanError{}), props("$defs", "error"))
}
