package config

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// The disk filter of Spec 9.2 limits.diskUsage.filter (EE-068): an entry
// that starts with ^ is a regular expression, another entry is a glob. The
// wrapper of the job image tests each entry in bash (Spec 5.3.5): a regular
// expression with [[ "$src" =~ $f ]] (POSIX ERE), a glob with
// [[ "$src" == $f ]]. plumbline-api applies the same rule with RE2 and
// DiskFilterExpr.
//
// Design choice: the load (CheckDiskFilter) refuses each entry that the two
// sides would read differently or that one side cannot read, so that the
// wrapper warning and the API rule agree and a bad entry stops the start
// (Spec 9.8, FR-CFG-002) and not plumbline-api later:
//   - an empty entry, or one with white space: the job gets the entries
//     separated by spaces, and the wrapper splits them with read -ra;
//   - a regular expression that RE2 cannot compile, or one with RE2-only
//     syntax: an escape other than \ before a punctuation character (\d, \w,
//     \pL ...), a backslash or [= [. inside a bracket expression, (? groups
//     and flags, lazy quantifiers, and a { that does not start an interval
//     {n}, {n,} or {n,m};
//   - a glob with a backslash or an extended pattern ?( *( +( @( !( (bash
//     reads [[ == ]] as if extglob were on), or whose translation RE2 cannot
//     compile (for example the class [z-a]).

// DiskFilterExpr returns the RE2 expression of one disk filter entry: the
// entry itself for a regular expression, else the translation of the glob.
// A glob has the meaning of the bash pattern of the wrapper: * (and so **)
// matches any text, / too; ? matches one character; [...] is a class, and
// [!...] a negated class.
func DiskFilterExpr(entry string) string {
	if strings.HasPrefix(entry, "^") {
		return entry
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(entry); i++ {
		switch c := entry[i]; c {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			if j := strings.IndexByte(entry[i+1:], ']'); j >= 0 {
				class := entry[i+1 : i+1+j]
				if strings.HasPrefix(class, "!") {
					class = "^" + class[1:]
				}
				b.WriteString("[" + class + "]")
				i += j + 1
				continue
			}
			b.WriteString(`\[`)
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return b.String()
}

// CheckDiskFilter checks one entry of limits.diskUsage.filter (see the
// design choice above). The error text holds the entry; it is not secret.
func CheckDiskFilter(entry string) error {
	if entry == "" {
		return fmt.Errorf("empty entry")
	}
	if strings.ContainsFunc(entry, unicode.IsSpace) {
		return fmt.Errorf("%q holds white space; the job gets the entries separated by spaces (Spec 9.2)", entry)
	}
	if _, err := regexp.Compile(DiskFilterExpr(entry)); err != nil {
		return fmt.Errorf("%q is not a valid filter: %v", entry, err)
	}
	if strings.HasPrefix(entry, "^") {
		return checkERESubset(entry)
	}
	if strings.Contains(entry, `\`) {
		return fmt.Errorf("%q: a glob cannot hold a backslash; bash and plumbline-api read it differently (Spec 5.3.5)", entry)
	}
	for _, x := range []string{"?(", "*(", "+(", "@(", "!("} {
		if strings.Contains(entry, x) {
			return fmt.Errorf("%q: %s starts an extended bash pattern, which the filter does not support (Spec 5.3.5)", entry, x)
		}
	}
	return nil
}

// checkERESubset refuses the RE2 syntax that POSIX ERE of the wrapper reads
// differently or not at all. The entry compiles in RE2.
func checkERESubset(e string) error {
	refuse := func(what string) error {
		return fmt.Errorf("%q: %s is RE2 syntax that the POSIX ERE of the wrapper reads differently (Spec 5.3.5)", e, what)
	}
	lazy := func(i int) bool { return i < len(e) && e[i] == '?' }
	for i := 0; i < len(e); i++ {
		switch e[i] {
		case '\\':
			if i+1 >= len(e) || !strings.ContainsRune(`\.[](){}*+?|^$/`, rune(e[i+1])) {
				return refuse(`an escape other than \ before a punctuation character`)
			}
			i++
		case '[':
			j := i + 1
			if j < len(e) && e[j] == '^' {
				j++
			}
			if j < len(e) && e[j] == ']' {
				j++
			}
			for ; j < len(e) && e[j] != ']'; j++ {
				switch {
				case e[j] == '\\':
					return refuse("a backslash inside [...]")
				case e[j] == '[' && j+1 < len(e) && (e[j+1] == '=' || e[j+1] == '.'):
					return refuse("[= or [. inside [...]")
				case e[j] == '[' && j+1 < len(e) && e[j+1] == ':':
					if k := strings.Index(e[j+2:], ":]"); k >= 0 {
						j += k + 3
					}
				}
			}
			i = j
		case '(':
			if lazy(i + 1) {
				return refuse("(?")
			}
		case '*', '+', '?':
			if lazy(i + 1) {
				return refuse("a lazy quantifier")
			}
		case '{':
			k := strings.IndexByte(e[i:], '}')
			if k < 0 || !intervalRe.MatchString(e[i:i+k+1]) {
				return refuse(`a { that does not start an interval {n}, {n,} or {n,m} (write \{)`)
			}
			i += k
			if lazy(i + 1) {
				return refuse("a lazy quantifier")
			}
		}
	}
	return nil
}

var intervalRe = regexp.MustCompile(`^\{[0-9]+(,[0-9]*)?\}$`)
