package api

import _ "embed"

// ScanResultSchema is the JSON Schema of a scan result (types.ScanResult
// as JSON). It is published as the MCP resource kubuto://schema/scan-result
// and used as the scan_cluster tool's output schema. A test keeps it in
// step with the Go types.
//
//go:embed schema/scan-result.schema.json
var ScanResultSchema []byte

// ScanResultSchemaURI is the MCP resource URI of ScanResultSchema.
const ScanResultSchemaURI = "kubuto://schema/scan-result"
