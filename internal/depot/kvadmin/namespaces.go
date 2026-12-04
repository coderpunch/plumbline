package kvadmin

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/coderpunch/plumbline/internal/jobconfig"
)

// namespacesExtract is the generated extract of the package cache
// namespaces of the pinned CLI (tools/renovate-schema, D-11; Spec 6.10 step
// 9). CI makes it again from the pinned image and fails on a difference.
//
//go:embed namespaces-extract.json
var namespacesExtract []byte

// OtherNamespace is the count of the keys that start with no namespace of
// the list (Spec 6.10 step 9).
const OtherNamespace = "other"

var (
	nsOnce sync.Once
	nsList []string
	nsErr  error
)

// Namespaces returns the namespaces of the embedded extract, longest first.
func Namespaces() ([]string, error) {
	nsOnce.Do(func() {
		var doc struct {
			Namespaces []string `json:"namespaces"`
		}
		if err := json.Unmarshal(namespacesExtract, &doc); err != nil {
			nsErr = fmt.Errorf("kvadmin: the embedded namespaces-extract.json: %w", err)
			return
		}
		if len(doc.Namespaces) == 0 {
			nsErr = errors.New("kvadmin: the embedded namespaces-extract.json has no namespace")
			return
		}
		nsList = doc.Namespaces
		sort.SliceStable(nsList, func(i, j int) bool { return len(nsList[i]) > len(nsList[j]) })
	})
	return nsList, nsErr
}

// SplitNamespace returns the namespace of a key name of the domain (Spec
// 6.10 step 9): remove the prefix plb:<domainId>:, then take the longest
// namespace n of the list for which the rest starts with "n-". A key
// without such a namespace is OtherNamespace. namespaces must be sorted
// longest first (Namespaces). Design choice of the spec: a namespace and a
// key can both contain '-', so a split at the first '-' is wrong.
func SplitNamespace(key, domainID string, namespaces []string) string {
	rest, ok := strings.CutPrefix(key, KeyPrefix(domainID))
	if !ok {
		return OtherNamespace
	}
	for _, n := range namespaces {
		if strings.HasPrefix(rest, n+"-") {
			return n
		}
	}
	return OtherNamespace
}

// KeyCount is the output of `plumbline depot kv-keys` (Spec 6.10 step 9).
type KeyCount struct {
	Domain     string           `json:"domain"`
	Total      int64            `json:"total"`
	Namespaces map[string]int64 `json:"namespaces"`
}

// CountNamespaces counts the keys of the domain by namespace with SCAN
// MATCH plb:<domainId>:* only (Spec 6.10 step 9). It reads no value. SCAN
// may return a key more than once (for example while the table rehashes),
// so the key names are collected in a set and counted after the iteration.
func CountNamespaces(ctx context.Context, admin Admin, domainID string) (KeyCount, error) {
	if !jobconfig.ValidDomainID(domainID) {
		return KeyCount{}, ErrInvalidDomain
	}
	namespaces, err := Namespaces()
	if err != nil {
		return KeyCount{}, err
	}
	seen := map[string]struct{}{}
	var cursor uint64
	for {
		next, keys, err := admin.Scan(ctx, cursor, KeyPrefix(domainID)+"*", PurgeBatch)
		if err != nil {
			return KeyCount{}, err
		}
		for _, k := range keys {
			seen[k] = struct{}{}
		}
		if next == 0 {
			break
		}
		cursor = next
	}
	out := KeyCount{Domain: domainID, Total: int64(len(seen)), Namespaces: map[string]int64{}}
	for k := range seen {
		out.Namespaces[SplitNamespace(k, domainID, namespaces)]++
	}
	return out, nil
}
