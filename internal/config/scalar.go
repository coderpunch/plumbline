package config

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// URL is the Spec 9.2 type `url`: an absolute URL. The empty value is "not
// set". The check needs https://, except with PLUMBLINE_DEV_MODE=true
// (Spec 9.3), which also allows http://.
type URL string

func (u URL) check(devMode bool) error {
	if u == "" {
		return nil
	}
	p, err := url.Parse(string(u))
	if err == nil && p.User != nil {
		return errors.New("a URL must not hold credentials")
	}
	if err != nil || !p.IsAbs() || p.Host == "" {
		return fmt.Errorf("%s is not an absolute URL", shown(string(u)))
	}
	switch p.Scheme {
	case "https":
	case "http":
		if !devMode {
			return fmt.Errorf("%s must use https:// (http:// only with PLUMBLINE_DEV_MODE=true)", shown(string(u)))
		}
	default:
		return fmt.Errorf("%s must use https://", shown(string(u)))
	}
	return nil
}

// shown returns the value of a URL, a host or an address for a problem
// line: the quoted value, or a note when it has an '@'. The part before the
// '@' can hold a password (https://user:password@host), which no problem
// line shows (Spec 9.8 "Report"). Design choice: the '@' test also hides a
// value that does not parse, whose user information url.Parse cannot find.
func shown(s string) string {
	if strings.Contains(s, "@") {
		return "the value (not shown: it has an '@')"
	}
	return strconv.Quote(s)
}

// Path is the Spec 9.2 type `path`: an absolute file path. The empty value
// is "not set".
type Path string

func (p Path) check() error {
	if p == "" {
		return nil
	}
	if !path.IsAbs(string(p)) {
		return fmt.Errorf("%q is not an absolute path", string(p))
	}
	return nil
}

// Quantity is the Spec 9.2 type `quantity`: a Kubernetes quantity, for
// example 4Gi or 500m.
//
// Design choice: the parser takes the suffix forms of the Kubernetes
// quantity grammar (Ki to Ei, n, u, m, k, M to E) and no exponent form such
// as 1e3; the package does not import k8s.io/apimachinery.
type Quantity string

var quantitySuffixes = map[string]*big.Rat{
	"":   big.NewRat(1, 1),
	"n":  big.NewRat(1, 1_000_000_000),
	"u":  big.NewRat(1, 1_000_000),
	"m":  big.NewRat(1, 1_000),
	"k":  big.NewRat(1_000, 1),
	"M":  big.NewRat(1_000_000, 1),
	"G":  big.NewRat(1_000_000_000, 1),
	"T":  new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(12), nil)),
	"P":  new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(15), nil)),
	"E":  new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)),
	"Ki": new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), 10)),
	"Mi": new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), 20)),
	"Gi": new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), 30)),
	"Ti": new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), 40)),
	"Pi": new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), 50)),
	"Ei": new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), 60)),
}

var quantityRe = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?|\.[0-9]+)([a-zA-Z]*)$`)

// rat returns the value of the quantity, or an error.
func (q Quantity) rat() (*big.Rat, error) {
	m := quantityRe.FindStringSubmatch(string(q))
	if m == nil {
		return nil, fmt.Errorf("%q is not a Kubernetes quantity, for example 4Gi or 500m", string(q))
	}
	mult, ok := quantitySuffixes[m[2]]
	if !ok {
		return nil, fmt.Errorf("%q has an unknown suffix %q", string(q), m[2])
	}
	num, ok := new(big.Rat).SetString(m[1])
	if !ok {
		return nil, fmt.Errorf("%q is not a Kubernetes quantity", string(q))
	}
	return num.Mul(num, mult), nil
}

func parseQuantity(s string) (Quantity, error) {
	q := Quantity(s)
	if _, err := q.rat(); err != nil {
		return "", err
	}
	return q, nil
}

// ceilInt64 rounds a value up to an integer, as Kubernetes Value() does.
func ceilInt64(r *big.Rat) int64 {
	n := new(big.Int).Quo(r.Num(), r.Denom())
	if new(big.Rat).SetInt(n).Cmp(r) < 0 {
		n.Add(n, big.NewInt(1))
	}
	if !n.IsInt64() {
		return math.MaxInt64
	}
	return n.Int64()
}

// Bytes returns the value as an integer, rounded up; for a size it is the
// number of bytes, for example 33554432 for 32Mi (Spec 9.3,
// PLUMBLINE_CACHE_MAX_BYTES). The load checked the text; an invalid value
// gives 0.
func (q Quantity) Bytes() int64 {
	r, err := q.rat()
	if err != nil {
		return 0
	}
	return ceilInt64(r)
}

// MilliValue returns the value in thousandths, rounded up: the CPU form,
// where 500m is 500 and 2 is 2000.
func (q Quantity) MilliValue() int64 {
	r, err := q.rat()
	if err != nil {
		return 0
	}
	return ceilInt64(new(big.Rat).Mul(r, big.NewRat(1000, 1)))
}

// parseStrictInt is the strict integer parse of the prototype: a malformed
// number is an error, not a fallback (prototype:internal/config/config.go:
// L394-L408, Spec 2.8.3).
func parseStrictInt(s string) (int, error) {
	v := strings.TrimSpace(s)
	if v == "" {
		return 0, errors.New("must be an integer, got an empty value")
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("must be an integer, got %q", s)
	}
	return n, nil
}

// parseStrictBool accepts only true and false (Spec 9.8, r1 EE-243). The
// prototype values 1, yes and on are errors (Spec 9.1 port table).
func parseStrictBool(s string) (bool, error) {
	switch s {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, fmt.Errorf("must be true or false, got %q", s)
}

// parseList is the environment form of a list: comma-separated, with the
// spaces around each item removed; an empty value is an empty list
// (Spec 9.3 rule 5).
//
// Design choice: an empty item, as in "a,,b", is dropped, as the prototype
// did (prototype:internal/config/config.go:L197-L219).
func parseList(s string) []string {
	out := []string{}
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
