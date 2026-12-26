package kvadmin

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"slices"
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
		if after, ok := strings.CutPrefix(rest, n); ok && strings.HasPrefix(after, "-") {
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

// maxSeen bounds the hashes that CountNamespaces keeps at a time (Spec 6.10
// step 9): 16 MB. The command runs in the container of the controller, and
// the code of a job can store more than 10 million small keys.
const maxSeen = 2_000_000

// errManyKeys is the end of a pass with more names than the list can hold.
var errManyKeys = errors.New("kvadmin: too many keys for one pass")

// CountNamespaces counts the keys of the domain by namespace (Spec 6.10 step
// 9). It reads no value. With many keys it reads the names in more passes,
// and each pass counts another part of them.
func CountNamespaces(ctx context.Context, admin Admin, domainID string) (KeyCount, error) {
	if !jobconfig.ValidDomainID(domainID) {
		return KeyCount{}, ErrInvalidDomain
	}
	namespaces, err := Namespaces()
	if err != nil {
		return KeyCount{}, err
	}
	seen := make([]uint64, 0, maxSeen)
	for passes := uint64(1); ; passes *= 2 {
		out := KeyCount{Domain: domainID, Namespaces: map[string]int64{}}
		err := error(nil)
		for pass := uint64(0); pass < passes && err == nil; pass++ {
			err = out.add(ctx, admin, namespaces, seen, pass, passes)
		}
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, errManyKeys) {
			return KeyCount{}, err
		}
	}
}

// add counts the names whose hash has the remainder pass by passes. SCAN may
// return a key more than once (for example while the table rehashes). So add
// first keeps the hash of each name in seen, with the number of the namespace
// in the low bits, and then counts the different ones.
func (k *KeyCount) add(ctx context.Context, admin Admin, namespaces []string, seen []uint64, pass, passes uint64) error {
	numbers := map[string]uint64{OtherNamespace: uint64(len(namespaces))}
	for i, n := range namespaces {
		numbers[n] = uint64(i)
	}
	low := bits.Len(uint(len(namespaces)))
	for cursor := uint64(0); ; {
		next, names, err := admin.NamesPage(ctx, cursor, KeyPrefix(k.Domain)+"*", PurgeBatch)
		if err != nil {
			return err
		}
		for _, n := range names {
			if n.Hash%passes != pass {
				continue
			}
			if len(seen) == cap(seen) {
				return errManyKeys
			}
			seen = append(seen, n.Hash<<low|numbers[SplitNamespace(n.Start, k.Domain, namespaces)])
		}
		if next == 0 {
			break
		}
		cursor = next
	}
	slices.Sort(seen)
	for _, h := range slices.Compact(seen) {
		name := OtherNamespace
		if i := int(h & (1<<low - 1)); i < len(namespaces) {
			name = namespaces[i]
		}
		k.Total++
		k.Namespaces[name]++
	}
	return nil
}
