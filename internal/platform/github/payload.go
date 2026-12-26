package github

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"reflect"

	"github.com/coderpunch/plumbline/internal/platform"
)

// Limits of the values that Parse copies from a payload (Spec 4.5.3 "Limits
// of a payload", ADR-040). A payload has up to 25 MiB (Spec 4.5.1), and the
// users of GitHub choose its texts and the number of its files.
const (
	// maxPushNames and maxPushNameBytes bound the file names of one push,
	// all commits together: their number and their JSON text.
	maxPushNames     = 100_000
	maxPushNameBytes = 4 << 20
	// maxMemberBytes bounds the JSON text of all other members that payload
	// has. The largest are the two bodies of an edited pull request. GitHub
	// allows 65,536 characters in each, and JSON needs at most 12 bytes for
	// one character: 1.5 MiB.
	maxMemberBytes = 2 << 20
	// maxStatusBranches bounds the branches of a status. GitHub sends at
	// most 10.
	maxStatusBranches = 100
)

// payloadFields holds the index of each field of payload by the name of its
// member.
var payloadFields = func() map[string]int {
	fields := map[string]int{}
	t := reflect.TypeFor[payload]()
	for i := range t.NumField() {
		fields[t.Field(i).Tag.Get("json")] = i
	}
	return fields
}()

// readPayload reads the members of body that payload has. body is a valid
// JSON object. A field json.RawMessage gets a part of body without a copy.
// An error names the member, never its value.
//
// Design choice (ADR-040): encoding/json has no limit for a value, and it
// keeps each element of a list. A push of 25 MiB with 5 million file names
// needed 95 MiB more than its body. Thus, encoding/json gets only values
// with a known size.
func readPayload(body []byte) (p payload, err error) {
	size := 0
	for name, value := range items(body) {
		i, ok := payloadFields[string(name)]
		if !ok {
			continue
		}
		field := reflect.ValueOf(&p).Elem().Field(i).Addr().Interface()
		if raw, ok := field.(*json.RawMessage); ok {
			*raw = value
			continue
		}
		if size += len(value); size > maxMemberBytes {
			return p, fmt.Errorf("its values have more than %d bytes", maxMemberBytes)
		}
		var wrong *json.UnmarshalTypeError
		if errors.As(decodeValue(value, field), &wrong) {
			return p, fmt.Errorf("the member %s has a wrong type (%s)", name, wrong.Field)
		}
	}
	return p, nil
}

// decodeValue sets v from value. The texts in v are never longer than value:
// encoding/json alone writes 3 bytes for each byte that is not UTF-8.
func decodeValue(value []byte, v any) error {
	return json.Unmarshal(bytes.ToValidUTF8(value, []byte("?")), v)
}

// pushCommits reads the file lists of a push. ok is false if they are above
// a limit or have a wrong type. The push then counts as a push without file
// lists, so that the map starts a run (Spec 4.5.4 row 19).
func pushCommits(list []byte) (commits []platform.Commit, ok bool) {
	noLists := []platform.Commit{{}}
	names, size := 0, 0
	for _, commit := range items(list) {
		if len(commits) == maxPushCommits {
			return noLists, false
		}
		var c platform.Commit
		for name, files := range items(commit) {
			var to *[]string
			switch string(name) {
			case "added":
				to = &c.Added
			case "modified":
				to = &c.Modified
			case "removed":
				to = &c.Removed
			default:
				continue
			}
			if *to = nil; files[0] != '[' {
				continue // null is an absent list
			}
			*to = []string{}
			for _, file := range items(files) {
				names++
				size += len(file)
				var f string
				if names > maxPushNames || size > maxPushNameBytes || decodeValue(file, &f) != nil {
					return noLists, false
				}
				*to = append(*to, f)
			}
		}
		c.HasFileLists = c.Added != nil || c.Modified != nil || c.Removed != nil
		commits = append(commits, c)
	}
	return commits, true
}

// branchNames reads the branches of a status.
func branchNames(list []byte) (names []string, err error) {
	for _, value := range items(list) {
		var branch struct {
			Name string `json:"name"`
		}
		if len(names) == maxStatusBranches || len(list) > maxMemberBytes || decodeValue(value, &branch) != nil {
			return nil, errors.New("the list of the branches is too long or has a wrong type")
		}
		names = append(names, branch.Name)
	}
	return names, nil
}

// items gives the members of a JSON object, or the elements of a JSON list
// with a nil name. Another value has no items. text is valid JSON. name is
// the text between the quotes. name and value are parts of text.
func items(text []byte) iter.Seq2[[]byte, []byte] {
	const space = " \t\r\n"
	return func(yield func(name, value []byte) bool) {
		if len(text) == 0 || text[0] != '{' && text[0] != '[' {
			return
		}
		rest := bytes.TrimLeft(text[1:], space)
		for rest[0] != '}' && rest[0] != ']' {
			var name []byte
			if text[0] == '{' {
				n := valueLen(rest)
				name = rest[1 : n-1]
				rest = bytes.TrimLeft(rest[n:], space)
				rest = bytes.TrimLeft(rest[1:], space) // after ":"
			}
			n := valueLen(rest)
			if !yield(name, rest[:n]) {
				return
			}
			rest = bytes.TrimLeft(rest[n:], space)
			if rest[0] == ',' {
				rest = bytes.TrimLeft(rest[1:], space)
			}
		}
	}
}

// valueLen is the length of the JSON value at the start of text. The value is
// a part of a list or of an object, so a character follows it.
func valueLen(text []byte) int {
	depth := 0
	for i := 0; ; i++ {
		switch text[i] {
		case '"':
			for i++; text[i] != '"'; i++ {
				if text[i] == '\\' {
					i++
				}
			}
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		default:
			if depth == 0 { // a number, true, false or null
				return i + bytes.IndexAny(text[i:], ",]} \t\r\n")
			}
		}
		if depth == 0 {
			return i + 1
		}
	}
}
