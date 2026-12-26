package github

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"reflect"
	"strings"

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
	// maxMemberBytes bounds the JSON text of all other values that Event
	// needs. The largest are the two bodies of an edited pull request. GitHub
	// allows 65,536 characters in each, and JSON needs at most 12 bytes for
	// one character: 1.5 MiB.
	maxMemberBytes = 2 << 20
	// maxStatusBranches bounds the branches of a status. GitHub sends at
	// most 10.
	maxStatusBranches = 100
)

// readPayload reads the members of body that payload has. body is a valid
// JSON object. An error names the member, never its value.
//
// Design choice (ADR-040): encoding/json has no limit for a value, and it
// keeps each element of a list. A push of 25 MiB with 5 million file names
// needed 95 MiB more than its body. Thus, encoding/json gets only values
// with a known size.
func readPayload(body []byte) (p payload, err error) {
	var r reader
	return p, r.members(body, reflect.ValueOf(&p).Elem(), nil)
}

// reader reads values with at most maxMemberBytes of JSON text together.
type reader struct{ size int }

// members sets the fields of the struct v from the members of object, the
// value at path. The last one of two members with the same name counts.
//
// Design choice: a member that v does not have costs nothing and does not
// count for the limit, at each depth. The users of GitHub choose many of these
// texts, and some have no limit: a check suite has the message of its commit.
func (r *reader) members(object []byte, v reflect.Value, path []string) error {
	fields := map[string]int{}
	for i := range v.NumField() {
		fields[v.Type().Field(i).Tag.Get("json")] = i
	}
	values := make([][]byte, v.NumField())
	for name, value := range items(object) {
		if i, ok := fields[string(name)]; ok {
			values[i] = value
		}
	}
	for i, value := range values {
		if value == nil {
			continue
		}
		if err := r.value(value, v.Field(i), append(path, v.Type().Field(i).Tag.Get("json"))); err != nil {
			return err
		}
	}
	return nil
}

// value sets v from text, the value at path. A json.RawMessage gets a part of
// the body without a copy.
func (r *reader) value(text []byte, v reflect.Value, path []string) error {
	if string(text) == "null" {
		return nil // an absent member
	}
	if v.Kind() == reflect.Pointer {
		v.Set(reflect.New(v.Type().Elem()))
		v = v.Elem()
	}
	if v.Type() == reflect.TypeFor[json.RawMessage]() {
		v.SetBytes(text)
		return nil
	}
	if v.Kind() == reflect.Struct && text[0] == '{' {
		return r.members(text, v, path)
	}
	if r.size += len(text); r.size > maxMemberBytes {
		return fmt.Errorf("its values have more than %d bytes", maxMemberBytes)
	}
	if decodeValue(text, v.Addr().Interface()) != nil {
		return fmt.Errorf("the member %s has a wrong type (%s)", path[0], strings.Join(path[1:], "."))
	}
	return nil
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
	var r reader
	for _, value := range items(list) {
		var branch struct {
			Name string `json:"name"`
		}
		if len(names) == maxStatusBranches || r.value(value, reflect.ValueOf(&branch).Elem(), []string{"branches"}) != nil {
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
