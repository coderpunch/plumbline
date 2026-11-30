package config

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
)

// cliNamesExtract holds two name lists of the pinned CLI (images/job/
// Dockerfile): the datasource names, the keys of the datasource map of
// renovate/lib/modules/datasource/api.ts, and the RENOVATE_X_* names that
// the env parser converts to configuration options
// (renovate/lib/workers/global/config/parse/env.ts,
// convertedExperimentalEnvVars). tools/renovate-schema generates it from the
// pinned CLI image, and CI generates it again and fails on a difference
// (D-11). ADR-018: the server uses the names as data and never imports
// Renovate code.
//
//go:embed renovate/cli-names-extract.json
var cliNamesExtract []byte

type cliNames struct {
	Notice            string   `json:"notice"`
	Source            string   `json:"source"`
	Version           string   `json:"version"`
	Datasources       []string `json:"datasources"`
	ConvertedEnvNames []string `json:"convertedEnvNames"`
}

var loadCLINames = sync.OnceValues(func() (*cliNames, error) {
	var n cliNames
	d := json.NewDecoder(bytes.NewReader(cliNamesExtract))
	d.DisallowUnknownFields()
	if err := d.Decode(&n); err != nil {
		return nil, fmt.Errorf("config: the embedded cli-names-extract.json: %w", err)
	}
	if len(n.Datasources) == 0 || len(n.ConvertedEnvNames) == 0 {
		return nil, fmt.Errorf("config: the embedded cli-names-extract.json has an empty list")
	}
	return &n, nil
})

// RenovateDatasources returns the datasource names of the pinned CLI: the
// only values of the datasource label (Spec 10.4.1, "A datasource label has
// only the datasource names of the pinned CLI"). It returns an error only
// for a broken embedded file, which the tests of this package catch.
func RenovateDatasources() ([]string, error) {
	n, err := loadCLINames()
	if err != nil {
		return nil, err
	}
	return slices.Clone(n.Datasources), nil
}
