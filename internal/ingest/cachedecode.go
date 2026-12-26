package ingest

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/coderpunch/plumbline/internal/ingest/pullreq"
)

// Cache is what steps 5 and 6 of Spec 7.6 read of the repository cache
// payload ("Inputs": renovate/lib/util/cache/repository/types.ts:L147-L183):
// the keys of scan, the automerge branches, configFileName and the bot pull
// requests of platform.github.pullRequestsCache.items. Each field holds the
// value that the first member of its name gives, as Object.Get reads it.
//
// The payload is untrusted data of up to 256 MiB (Spec 7.6 step 1, Spec
// 11.5.3 TM-14). decodeCachePayload reads it as a stream and keeps only
// these values, each with its count limit, so the memory of the decode does
// not grow with the payload (Spec 7.5 "Upload rules": the memory budget of
// a plumbline-api replica). Every other value is checked by the strict
// decoder of step 2 (syntax, depth) and then dropped.
type Cache struct {
	// HasScan is true when scan is an object. ScanKeys are its keys in
	// document order, at most MaxBaseBranches+1 (one more key fails the
	// check of Spec 7.6, so the rest is not kept). A key that fails the
	// branch check is "", which fails it too: the text of such a key has up
	// to 64 KiB (Spec 7.6 step 2, ADR-040). ScanBase is the first key of
	// scan whose value has a packageFiles object with a member: the base
	// branch of the report (Spec 7.6 "Repository report"). ScanBaseFound is
	// true when scan has such a key, because that key can be "": then the
	// report has a base branch that fails the branch check (Spec 7.7 "Index
	// writes"). ScanValid is the first key of scan that passes the branch
	// check of Spec 7.6. They come from all keys, also after the cap of
	// ScanKeys: the package index reads them also when the list of the keys
	// fails its check (indexBaseBranch).
	HasScan       bool
	ScanKeys      []string
	ScanBase      string
	ScanBaseFound bool
	ScanValid     string

	// AutomergeOK is false when branches is not a list or when its
	// automerge branches fail their check (a branch name, at most
	// MaxAutomerge); Automerge then is nil. Else Automerge holds the
	// distinct names of the entries with automerge: true, in order.
	AutomergeOK bool
	Automerge   []string

	// HasConfigFileName is true when the payload has configFileName.
	// ConfigFileName is its value: a string (cut at MaxStringBytes), nil,
	// or a value of another JSON type (an empty Object or []any for an
	// object or a list).
	HasConfigFileName bool
	ConfigFileName    any

	// pullRequests are the items that pass their check, at most
	// MaxCachePullRequests (those with the highest numbers), one per
	// number, sorted by number. prFailed counts the items that fail their
	// check, prDropped the items above the limit.
	pullRequests []cachePR
	prFailed     int
	prDropped    int
	// prNewBytes counts the bytes of the titles and branches of the items
	// that came after the last compaction (compactPullRequests).
	prNewBytes int
}

// cachePRCompactBytes is the bytes of titles and branches of new items
// after which cacheItems compacts the kept items.
//
// Design decision, ADR-037: a kept title has up to 256 characters of 4 bytes
// (pullreq.CutTitle; ADR-040), so 10000 kept items take up to about 14 MiB
// with their strings. The compaction at 2 times MaxCachePullRequests items
// alone lets the decode hold 2 times this; with this limit it holds at most
// 4 MiB more. The limit counts decoded bytes, so a payload of 256 MiB gives
// at most 64 compactions for it.
const cachePRCompactBytes = 4 << 20

// errCacheTooLarge is the limit of 256 MiB of the decoded JSON (Spec 7.6
// step 1).
var errCacheTooLarge = errors.New("the decoded payload is above 256 MiB")

// countReader counts the bytes that the decoder reads; it allows at most
// limit+1 bytes, so the decode stops soon after the limit.
type countReader struct {
	r     io.Reader
	n     int64
	limit int64
}

func (c *countReader) Read(p []byte) (int, error) {
	if rest := c.limit + 1 - c.n; int64(len(p)) > rest {
		p = p[:rest]
	}
	if len(p) == 0 {
		return 0, io.EOF
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// errReader keeps the first error of r other than io.EOF, so that the
// caller can tell a Base64 or Brotli error from a JSON error.
type errReader struct {
	r   io.Reader
	err error
}

func (e *errReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil && err != io.EOF && e.err == nil {
		e.err = err
	}
	return n, err
}

// decodeCachePayload reads the JSON payload from r with the strict decoder
// of Spec 7.6 step 2 (depth MaxDepth, strings cut at MaxStringBytes, no data
// after the value) and at most limit bytes (step 1), and keeps the values of
// Cache. The payload must be a JSON object.
func decodeCachePayload(r io.Reader, limit int64) (*Cache, error) {
	cr := &countReader{r: r, limit: limit}
	s := &jsonScanner{r: bufio.NewReaderSize(cr, 64<<10)}
	c, err := s.cachePayload()
	if cr.n > limit {
		return nil, errCacheTooLarge
	}
	return c, err
}

// cachePayload reads the top-level object and the end of the input.
func (s *jsonScanner) cachePayload() (*Cache, error) {
	b, err := s.peek()
	if err != nil {
		return nil, err
	}
	if b != '{' {
		return nil, errors.New("the payload is not a JSON object")
	}
	c := &Cache{AutomergeOK: true, Automerge: []string{}}
	seen := map[string]bool{}
	err = s.object(0, func(key string, depth int) error {
		if seen[key] {
			return s.skip(depth)
		}
		switch key {
		case "scan":
			seen[key] = true
			return s.cacheScan(c, depth)
		case "branches":
			seen[key] = true
			return s.cacheBranches(c, depth)
		case "configFileName":
			seen[key] = true
			v, err := s.leaf(depth)
			c.HasConfigFileName, c.ConfigFileName = true, v
			return err
		case "platform":
			seen[key] = true
			return s.path(depth, []string{"github", "pullRequestsCache", "items"}, func(depth int) error {
				return s.cacheItems(c, depth)
			})
		}
		return s.skip(depth)
	})
	if err != nil {
		return nil, err
	}
	if _, err := s.peek(); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("ingest: data after the JSON value")
		}
		return nil, err
	}
	c.compactPullRequests()
	return c, nil
}

// cacheScan reads scan: its keys, the first key that passes the branch
// check, and until a key has package files, the emptiness of the first
// packageFiles member of each value (Spec 7.6 "Repository report").
func (s *jsonScanner) cacheScan(c *Cache, depth int) error {
	if b, err := s.peek(); err != nil || b != '{' {
		return s.skip(depth)
	}
	c.HasScan, c.ScanKeys = true, []string{}
	return s.object(depth, func(key string, depth int) error {
		branch := key
		if !pullreq.ValidBranch(key) {
			branch = ""
		}
		if len(c.ScanKeys) <= MaxBaseBranches {
			c.ScanKeys = append(c.ScanKeys, branch)
		}
		if c.ScanValid == "" {
			c.ScanValid = branch
		}
		if c.ScanBaseFound {
			return s.skip(depth)
		}
		filled := false
		err := s.path(depth, []string{"packageFiles"}, func(depth int) error {
			if b, err := s.peek(); err != nil || b != '{' {
				return s.skip(depth)
			}
			return s.object(depth, func(_ string, depth int) error {
				filled = true
				return s.skip(depth)
			})
		})
		if filled {
			c.ScanBase, c.ScanBaseFound = key, true
		}
		return err
	})
}

// cacheBranches reads branches: the names of the entries with automerge:
// true (repo_report.automerge_branches; renovate/lib/util/cache/repository/
// types.ts:L68-L72), with the check of Spec 7.6.
func (s *jsonScanner) cacheBranches(c *Cache, depth int) error {
	if b, err := s.peek(); err != nil || b != '[' {
		c.AutomergeOK, c.Automerge = false, nil
		return s.skip(depth)
	}
	seen := map[string]bool{}
	// One member function for all entries, so that an entry allocates
	// nothing that it does not keep.
	var automerge, name any
	var hasAutomerge, hasName bool
	member := func(key string, depth int) error {
		var err error
		switch {
		case key == "automerge" && !hasAutomerge:
			hasAutomerge = true
			automerge, err = s.leaf(depth)
		case key == "branchName" && !hasName:
			hasName = true
			name, err = s.leaf(depth)
		default:
			err = s.skip(depth)
		}
		return err
	}
	return s.array(depth, func(depth int) error {
		if b, err := s.peek(); err != nil || b != '{' || !c.AutomergeOK {
			return s.skip(depth)
		}
		automerge, name, hasAutomerge, hasName = nil, nil, false, false
		if err := s.object(depth, member); err != nil || automerge != true {
			return err
		}
		n, _ := name.(string)
		if !pullreq.ValidBranch(n) || len(c.Automerge) == MaxAutomerge && !seen[n] {
			c.AutomergeOK, c.Automerge = false, nil
			return nil
		}
		if !seen[n] {
			seen[n] = true
			c.Automerge = append(c.Automerge, n)
		}
		return nil
	})
}

// cachePRFields are the members of an item of pullRequestsCache.items that
// the ingest reads.
var cachePRFields = []string{"number", "title", "sourceBranch", "state", "createdAt", "updated_at"}

// cacheItems reads platform.github.pullRequestsCache.items (Spec 7.6 "Pull
// requests"): each item is checked as it is read and only the items that
// pass are kept.
func (s *jsonScanner) cacheItems(c *Cache, depth int) error {
	if b, err := s.peek(); err != nil || b != '{' {
		return s.skip(depth)
	}
	var vals [6]any
	var has [6]bool
	member := func(key string, depth int) error {
		if i := slices.Index(cachePRFields, key); i >= 0 && !has[i] {
			has[i] = true
			var err error
			vals[i], err = s.leaf(depth)
			return err
		}
		return s.skip(depth)
	}
	str := func(i int) string { v, _ := vals[i].(string); return v }
	return s.object(depth, func(_ string, depth int) error {
		if b, err := s.peek(); err != nil || b != '{' {
			return s.skip(depth)
		}
		vals, has = [6]any{}, [6]bool{}
		if err := s.object(depth, member); err != nil {
			return err
		}
		n, okN := number(vals[0], 1, pullreq.MaxNumber)
		title, br, state := str(1), str(2), str(3)
		if !okN || !pullreq.ValidTitle(title) || !pullreq.ValidBranch(br) || !pullreq.ValidState(state) {
			c.prFailed++
			return nil
		}
		p := cachePR{number: n, title: pullreq.CutTitle(title), branch: br, state: state}
		if v := str(4); v != "" {
			p.created, _ = time.Parse(time.RFC3339, v)
		}
		if v := str(5); v != "" {
			p.updated, _ = time.Parse(time.RFC3339, v)
		}
		c.pullRequests = append(c.pullRequests, p)
		c.prNewBytes += len(p.title) + len(br)
		if len(c.pullRequests) >= 2*MaxCachePullRequests || c.prNewBytes >= cachePRCompactBytes {
			c.compactPullRequests()
		}
		return nil
	})
}

// compactPullRequests sorts the kept items by number, keeps the first item
// of each number in document order and drops all but the
// MaxCachePullRequests items with the highest numbers.
func (c *Cache) compactPullRequests() {
	c.prNewBytes = 0
	slices.SortStableFunc(c.pullRequests, func(a, b cachePR) int { return int(a.number - b.number) })
	c.pullRequests = slices.CompactFunc(c.pullRequests, func(a, b cachePR) bool { return a.number == b.number })
	if over := len(c.pullRequests) - MaxCachePullRequests; over > 0 {
		c.prDropped += over
		c.pullRequests = slices.Delete(c.pullRequests, 0, over)
	}
}

// jsonScanner is a streaming reader of one JSON text with the rules of the
// strict decoder (Decode, Spec 7.6 step 2): the syntax of encoding/json, a
// depth of at most MaxDepth, strings cut at MaxStringBytes. It keeps a value
// only when the caller asks for it, so a large value it skips costs no
// memory.
type jsonScanner struct {
	r   *bufio.Reader
	buf []byte
	// tree is the value tree that Decode and the report decode build
	// (tree.go): it interns the kept keys and counts their memory. nil for
	// the cache decode.
	tree *tree
	// whole keeps the next number without the cut (a number of the tree,
	// as encoding/json keeps it).
	whole bool
	// memErr is the memory limit of the tree that the buffer of a whole
	// number reached (keepByte); the tree reads and clears it.
	memErr error
	// counted is the memory of buf that the tree counts: the buffer that
	// grew for a whole number, else 0.
	counted int64
}

var errSyntax = errors.New("ingest: the JSON is not valid")

func syntaxErr(b byte) error { return fmt.Errorf("%w: unexpected %q", errSyntax, b) }

// peek returns the next byte after white space without reading it.
func (s *jsonScanner) peek() (byte, error) {
	for {
		b, err := s.r.ReadByte()
		if err != nil {
			return 0, err
		}
		switch b {
		case ' ', '\t', '\n', '\r':
			continue
		}
		return b, s.r.UnreadByte()
	}
}

// next reads the next byte after white space.
func (s *jsonScanner) next() (byte, error) {
	if _, err := s.peek(); err != nil {
		return 0, unexpectedEOF(err)
	}
	return s.r.ReadByte()
}

func unexpectedEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// object reads an object at depth (the depth of the value, as in
// decodeValue); member reads the value of each member at depth+1. A nil
// member skips each value (no closure, so a skipped value allocates
// nothing).
func (s *jsonScanner) object(depth int, member func(key string, depth int) error) error {
	if depth+1 > MaxDepth {
		return errTooDeep
	}
	if b, err := s.next(); err != nil || b != '{' {
		return orSyntax(err, b)
	}
	if b, err := s.peek(); err != nil {
		return unexpectedEOF(err)
	} else if b == '}' {
		_, err := s.r.ReadByte()
		return err
	}
	for {
		if b, err := s.peek(); err != nil || b != '"' {
			return orSyntax(unexpectedEOF(err), b)
		}
		key, err := s.key(member != nil)
		if err != nil {
			return err
		}
		if b, err := s.next(); err != nil || b != ':' {
			return orSyntax(err, b)
		}
		if member == nil {
			err = s.skip(depth + 1)
		} else {
			err = member(key, depth+1)
		}
		if err != nil {
			return err
		}
		b, err := s.next()
		if err != nil {
			return err
		}
		switch b {
		case ',':
		case '}':
			return nil
		default:
			return syntaxErr(b)
		}
	}
}

// array reads a list at depth; elem reads each element at depth+1, a nil
// elem skips each element.
func (s *jsonScanner) array(depth int, elem func(depth int) error) error {
	if depth+1 > MaxDepth {
		return errTooDeep
	}
	if b, err := s.next(); err != nil || b != '[' {
		return orSyntax(err, b)
	}
	if b, err := s.peek(); err != nil {
		return unexpectedEOF(err)
	} else if b == ']' {
		_, err := s.r.ReadByte()
		return err
	}
	for {
		var err error
		if elem == nil {
			err = s.skip(depth + 1)
		} else {
			err = elem(depth + 1)
		}
		if err != nil {
			return err
		}
		b, err := s.next()
		if err != nil {
			return err
		}
		switch b {
		case ',':
		case ']':
			return nil
		default:
			return syntaxErr(b)
		}
	}
}

func orSyntax(err error, b byte) error {
	if err != nil {
		return err
	}
	return syntaxErr(b)
}

// path follows the first member of each key of keys through nested objects,
// as Object.Object does, and calls fn on the value of the last one. A value
// on the way that is not an object, and every other member, is skipped.
func (s *jsonScanner) path(depth int, keys []string, fn func(depth int) error) error {
	if b, err := s.peek(); err != nil || b != '{' {
		return s.skip(depth)
	}
	found := false
	return s.object(depth, func(key string, depth int) error {
		if key != keys[0] || found {
			return s.skip(depth)
		}
		found = true
		if len(keys) == 1 {
			return fn(depth)
		}
		return s.path(depth, keys[1:], fn)
	})
}

// skip reads one value and drops it.
func (s *jsonScanner) skip(depth int) error {
	_, err := s.value(depth, false)
	return err
}

// leaf reads one value and keeps it if it is a string (cut), a number, a
// boolean or null; an object or a list is read and kept as an empty Object
// or []any, so that its type stays visible.
func (s *jsonScanner) leaf(depth int) (any, error) {
	return s.value(depth, true)
}

func (s *jsonScanner) value(depth int, keep bool) (any, error) {
	b, err := s.peek()
	if err != nil {
		return nil, unexpectedEOF(err)
	}
	switch {
	case b == '{':
		if err := s.object(depth, nil); err != nil || !keep {
			return nil, err
		}
		return Object{}, nil
	case b == '[':
		if err := s.array(depth, nil); err != nil || !keep {
			return nil, err
		}
		return []any{}, nil
	case b == '"':
		return s.str(keep)
	case b == 't':
		return true, s.literal("true")
	case b == 'f':
		return false, s.literal("false")
	case b == 'n':
		return nil, s.literal("null")
	case b == '-' || b >= '0' && b <= '9':
		return s.number(keep)
	}
	return nil, syntaxErr(b)
}

func (s *jsonScanner) literal(word string) error {
	for i := range len(word) {
		b, err := s.r.ReadByte()
		if err != nil {
			return unexpectedEOF(err)
		}
		if b != word[i] {
			return syntaxErr(b)
		}
	}
	return nil
}

// keepByte appends b to the kept value while it is not above the cut. The
// buffer doubles when it is full, so a whole number of n bytes allocates at
// most about 2n bytes in all. A whole number has no cut: the tree counts
// the memory of its buffer, and while it grows also the old one (Spec 7.6
// step 2, ADR-040); above the memory limit keepByte sets memErr and keeps
// nothing more.
func (s *jsonScanner) keepByte(keep bool, b ...byte) {
	if !keep || s.memErr != nil || len(s.buf) > MaxStringBytes && !s.whole {
		return
	}
	if cap(s.buf)-len(s.buf) < len(b) {
		n := 2*len(s.buf) + 64
		var size int64
		if s.whole && s.tree != nil {
			size = allocSize(n)
			if err := s.tree.charge(size); err != nil {
				s.memErr = err
				return
			}
		}
		grown := make([]byte, len(s.buf), n)
		copy(grown, s.buf)
		s.buf = grown
		if s.tree != nil {
			s.tree.used -= s.counted
			s.counted = size
		}
	}
	s.buf = append(s.buf, b...)
}

// number reads a number with the grammar of RFC 8259; a kept number is a
// json.Number, cut at MaxStringBytes like a string.
func (s *jsonScanner) number(keep bool) (any, error) {
	if err := s.numberInto(keep); err != nil || !keep {
		return nil, err
	}
	return json.Number(cut(string(s.buf))), nil
}

// numberInto reads a number and, if keep, puts its text into s.buf: up to
// the cut, or whole if s.whole.
func (s *jsonScanner) numberInto(keep bool) error {
	s.buf = s.buf[:0]
	b, _ := s.r.ReadByte()
	if b == '-' {
		s.keepByte(keep, b)
		var err error
		if b, err = s.r.ReadByte(); err != nil {
			return unexpectedEOF(err)
		}
	}
	// Integer part: 0, or a digit 1-9 and more digits.
	if b < '0' || b > '9' {
		return syntaxErr(b)
	}
	s.keepByte(keep, b)
	if b != '0' {
		if err := s.digits(keep, false); err != nil {
			return err
		}
	}
	if ok, err := s.optional('.'); err != nil {
		return err
	} else if ok {
		s.keepByte(keep, '.')
		if err := s.digits(keep, true); err != nil {
			return err
		}
	}
	if b, err := s.r.ReadByte(); err == nil && (b == 'e' || b == 'E') {
		s.keepByte(keep, b)
		if b, err := s.r.ReadByte(); err == nil && (b == '+' || b == '-') {
			s.keepByte(keep, b)
		} else if err == nil {
			_ = s.r.UnreadByte()
		}
		if err := s.digits(keep, true); err != nil {
			return err
		}
	} else if err == nil {
		_ = s.r.UnreadByte()
	}
	return nil
}

// optional reads b if it is the next byte.
func (s *jsonScanner) optional(want byte) (bool, error) {
	b, err := s.r.ReadByte()
	if errors.Is(err, io.EOF) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if b == want {
		return true, nil
	}
	return false, s.r.UnreadByte()
}

// digits reads a run of digits; one is required if need.
func (s *jsonScanner) digits(keep, need bool) error {
	for n := 0; ; n++ {
		b, err := s.r.ReadByte()
		if errors.Is(err, io.EOF) && (n > 0 || !need) {
			return nil
		}
		if err != nil {
			return unexpectedEOF(err)
		}
		if b < '0' || b > '9' {
			if n == 0 && need {
				return syntaxErr(b)
			}
			return s.r.UnreadByte()
		}
		s.keepByte(keep, b)
	}
}

// str reads a string. A kept string is decoded as encoding/json decodes it
// (an invalid UTF-8 byte or a lone surrogate gives U+FFFD) and cut at
// MaxStringBytes; a string that is not kept is only checked.
func (s *jsonScanner) str(keep bool) (string, error) {
	s.buf = s.buf[:0]
	if err := s.strInto(keep); err != nil || !keep {
		return "", err
	}
	return cut(string(s.buf)), nil
}

// strInto reads a string and, if keep, appends its decoded bytes to s.buf
// up to the cut.
func (s *jsonScanner) strInto(keep bool) error {
	if b, err := s.r.ReadByte(); err != nil || b != '"' {
		return orSyntax(unexpectedEOF(err), b)
	}
	var rb [utf8.UTFMax]byte
	for {
		b, err := s.r.ReadByte()
		if err != nil {
			return unexpectedEOF(err)
		}
		switch {
		case b == '"':
			return nil
		case b < 0x20:
			return syntaxErr(b)
		case b == '\\':
			e, err := s.r.ReadByte()
			if err != nil {
				return unexpectedEOF(err)
			}
			switch e {
			case '"', '\\', '/':
				s.keepByte(keep, e)
			case 'b':
				s.keepByte(keep, '\b')
			case 'f':
				s.keepByte(keep, '\f')
			case 'n':
				s.keepByte(keep, '\n')
			case 'r':
				s.keepByte(keep, '\r')
			case 't':
				s.keepByte(keep, '\t')
			case 'u':
				r, err := s.hex4()
				if err != nil {
					return err
				}
				if utf16.IsSurrogate(r) {
					r = s.lowSurrogate(r)
				}
				s.keepByte(keep, rb[:utf8.EncodeRune(rb[:], r)]...)
			default:
				return syntaxErr(e)
			}
		case b < utf8.RuneSelf || !keep:
			s.keepByte(keep, b)
		default:
			_ = s.r.UnreadByte()
			p, _ := s.r.Peek(utf8.UTFMax)
			r, size := utf8.DecodeRune(p)
			if r == utf8.RuneError && size == 1 {
				s.keepByte(keep, rb[:utf8.EncodeRune(rb[:], r)]...)
			} else {
				s.keepByte(keep, p[:size]...)
			}
			_, _ = s.r.Discard(size)
		}
	}
}

// key reads the key of a member; a key that is not kept is only checked.
// The names that the ingest reads come back without an allocation, so a
// long list of objects costs no memory for its keys.
func (s *jsonScanner) key(keep bool) (string, error) {
	if !keep {
		return s.str(false)
	}
	s.buf = s.buf[:0]
	if err := s.strInto(true); err != nil {
		return "", err
	}
	switch string(s.buf) {
	case "automerge":
		return "automerge", nil
	case "branchName":
		return "branchName", nil
	case "number":
		return "number", nil
	case "title":
		return "title", nil
	case "sourceBranch":
		return "sourceBranch", nil
	case "state":
		return "state", nil
	case "createdAt":
		return "createdAt", nil
	case "updated_at":
		return "updated_at", nil
	case "packageFiles":
		return "packageFiles", nil
	}
	if s.tree != nil {
		return s.tree.key(s.buf)
	}
	return cut(string(s.buf)), nil
}

// hex4 reads the 4 hex digits of a \u escape.
func (s *jsonScanner) hex4() (rune, error) {
	var r rune
	for range 4 {
		b, err := s.r.ReadByte()
		if err != nil {
			return 0, unexpectedEOF(err)
		}
		d, ok := hexDigit(b)
		if !ok {
			return 0, syntaxErr(b)
		}
		r = r<<4 | d
	}
	return r, nil
}

// lowSurrogate pairs the surrogate hi with a following \u escape, as
// encoding/json does: a valid pair gives its rune and the escape is read,
// else hi gives U+FFFD and the bytes stay for the string loop.
func (s *jsonScanner) lowSurrogate(hi rune) rune {
	p, _ := s.r.Peek(6)
	if len(p) < 6 || p[0] != '\\' || p[1] != 'u' {
		return utf8.RuneError
	}
	var lo rune
	for _, b := range p[2:] {
		d, ok := hexDigit(b)
		if !ok {
			return utf8.RuneError
		}
		lo = lo<<4 | d
	}
	if dec := utf16.DecodeRune(hi, lo); dec != utf8.RuneError {
		_, _ = s.r.Discard(6)
		return dec
	}
	return utf8.RuneError
}

func hexDigit(b byte) (rune, bool) {
	switch {
	case b >= '0' && b <= '9':
		return rune(b - '0'), true
	case b >= 'a' && b <= 'f':
		return rune(b - 'a' + 10), true
	case b >= 'A' && b <= 'F':
		return rune(b - 'A' + 10), true
	}
	return 0, false
}
