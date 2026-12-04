// Package api holds the contract file of the extension API,
// api/plumbline-v1.yaml (Spec 7.4). GET /plumbline/v1/openapi.yaml serves
// this file; the package embeds it so that the served file and the contract
// file are one file.
package api

import _ "embed"

// PlumblineV1 is the content of api/plumbline-v1.yaml (Spec 7.4).
//
//go:embed plumbline-v1.yaml
var PlumblineV1 string
