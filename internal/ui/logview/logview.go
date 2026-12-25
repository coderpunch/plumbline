// Package logview reads the job log for the job log page (Spec 8.6 "Job
// log viewer and live log", EE-187): pages of log lines after the level
// filter, with the level, the time, the message and the tokens of the
// extended JSON context of each line for the syntax colors. The page
// handler of the UI (internal/ui) opens the log of record of a finished job
// with the service layer, or the stored chunks of an active job, and
// renders the page; this package only reads the JSON Lines.
package logview

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
)

// The page bounds.
const (
	// PageLines is the number of shown lines of a page, after the level
	// filter (Spec 8.6: pages of 5000 lines, initial).
	PageLines = 5000
	// MaxLineBytes bounds one line of the view; a longer line is cut (the
	// controller cuts a stdout line at 1 MiB, Spec 5.11.1).
	MaxLineBytes = 1 << 20
	// PageBytes bounds the shown lines of one page (Spec 8.6: "A page also
	// ends when its shown lines hold 16 MiB"), counted with Line.Size: the
	// text and the highlighted context as the page holds and renders them.
	//
	// Design choice: 16 MiB. Spec 8.6 gives 5000 lines; a debug line can be
	// long, and 5000 lines of 1 MiB would not fit the memory of a replica.
	// The context counts with its markup, because a token-dense context
	// (an array of short numbers) renders to many times its text. A page
	// that reaches the bound ends early; its next link goes on at the next
	// line.
	PageBytes = 16 << 20
)

// tokenOverhead is the size of one context token beyond its escaped text:
// the markup <span class="tok-"></span> that the job page writes around it
// (26 bytes, plus the kind) and the Token value that the page holds (two
// string headers, 32 bytes).
const tokenOverhead = 26 + 32

// htmlLen is the length of s after the escaping of html/template in text:
// NUL, ", &, ', +, < and > become longer.
func htmlLen[T string | []byte](s T) int {
	n := len(s)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case 0:
			n += 2 // U+FFFD
		case '"', '&', '\'', '+':
			n += 4 // &#34; &amp; &#39; &#43;
		case '<', '>':
			n += 3 // &lt; &gt;
		}
	}
	return n
}

// tokenSize is the size of one context token in the page bound.
func tokenSize[T string | []byte](kind string, text T) int {
	return htmlLen(text) + len(kind) + tokenOverhead
}

// Level is a bunyan level (10 to 60).
type Level int

// The level selector of Spec 8.6: the bunyan levels.
var levels = []struct {
	name  string
	level Level
}{{"trace", 10}, {"debug", 20}, {"info", 30}, {"warn", 40}, {"error", 50}, {"fatal", 60}}

// LevelNames are the values of the level selector in order (Spec 8.6).
func LevelNames() []string {
	out := make([]string, len(levels))
	for i, l := range levels {
		out[i] = l.name
	}
	return out
}

// DefaultLevel is the default of the selector: trace, thus all lines (Spec
// 8.6).
const DefaultLevel = "trace"

// ParseLevel reads the query value level. "" is the default trace. ok is
// false for another name.
func ParseLevel(name string) (Level, bool) {
	if name == "" {
		name = DefaultLevel
	}
	for _, l := range levels {
		if l.name == name {
			return l.level, true
		}
	}
	return 0, false
}

// ParseCursor reads the query value cursor: the line number in the file of
// the first line of the page (Spec 8.6). "" is 0. ok is false for a value
// that is not a number of 0 or more.
func ParseCursor(v string) (int64, bool) {
	if v == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 || (len(v) > 1 && v[0] == '0') || v[0] == '+' {
		return 0, false
	}
	return n, true
}

// levelName is the name of the level range of n: the name of the largest
// level that is not above n ("" below trace).
func levelName(n Level) string {
	name := ""
	for _, l := range levels {
		if n >= l.level {
			name = l.name
		}
	}
	return name
}

// Token is one part of the text of the extended JSON context.
type Token struct {
	Kind string // key, string, number, literal (true, false, null) or punct (also the white space)
	Text string
}

// Line is one line of the log.
type Line struct {
	Number int64  // the line number in the file, from 0
	Text   string // the line as stored (cut at MaxLineBytes)
	Cut    bool   // the line was longer than MaxLineBytes
	JSON   bool   // the line is a JSON object
	// HasLevel reports a number value of level; Level and LevelName are
	// then set.
	HasLevel  bool
	Level     Level
	LevelName string
	Time      string // the member time, if it is a string
	Msg       string // the member msg, if it is a string
	// Context is the extended context: the members other than the fixed
	// bunyan members, indented, as tokens for the syntax colors. A context
	// whose tokens alone would pass PageBytes is one token of the kind
	// plain with the same indented text.
	Context []Token
}

// Size is the size of l in the page bound PageBytes: the escaped text,
// which the page holds and renders (the text, or the message that is a part
// of it), and each context token with its markup.
func (l Line) Size() int {
	n := htmlLen(l.Text)
	for _, t := range l.Context {
		n += tokenSize(t.Kind, t.Text)
	}
	return n
}

// Page is one page of shown lines.
type Page struct {
	Lines []Line
	// Next is the cursor of the next page; More reports that a next page
	// has a shown line.
	Next int64
	More bool
}

// bunyanMembers are the members of each CLI line that are not context
// (renovate/lib/logger, bunyan core fields).
var bunyanMembers = map[string]bool{"name": true, "hostname": true, "pid": true, "level": true, "time": true,
	"msg": true, "v": true}

// Read reads the page of the log r that starts at the line cursor, with the
// lines of level minLevel or more (Spec 8.6). A line that is not JSON, or
// has no number level, is always shown. It reads r from the start and
// holds at most one page.
func Read(r io.Reader, cursor int64, minLevel Level) (*Page, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	p := &Page{}
	size := 0
	for n := int64(0); ; n++ {
		raw, cut, err := readLine(br)
		if errors.Is(err, io.EOF) && raw == nil {
			p.Next = n
			return p, nil
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if n >= cursor {
			l := parse(n, raw, cut)
			if shown(l, minLevel) {
				ls := l.Size()
				if len(p.Lines) >= PageLines || (len(p.Lines) > 0 && size+ls > PageBytes) {
					p.Next, p.More = n, true
					return p, nil
				}
				size += ls
				p.Lines = append(p.Lines, l)
			}
		}
		if errors.Is(err, io.EOF) {
			p.Next = n + 1
			return p, nil
		}
	}
}

// shown applies the level filter of Spec 8.6.
func shown(l Line, minLevel Level) bool {
	return !l.HasLevel || l.Level >= minLevel
}

// readLine reads one line without its line feed, at most MaxLineBytes; the
// rest of a longer line is read and dropped. The line feed does not count
// against MaxLineBytes: Spec 8.6 cuts only a line longer than 1 MiB. It
// returns io.EOF with the last line when the file does not end with a line
// feed, and nil, io.EOF at the end.
func readLine(br *bufio.Reader) ([]byte, bool, error) {
	var line []byte
	cut := false
	for {
		frag, err := br.ReadSlice('\n')
		if err == nil {
			frag = frag[:len(frag)-1] // ReadSlice ends a nil-error fragment with the line feed
		}
		if len(line)+len(frag) > MaxLineBytes {
			frag = frag[:max(0, MaxLineBytes-len(line))]
			cut = true
		}
		line = append(line, frag...)
		switch {
		case err == nil:
			return line, cut, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if len(line) == 0 && !cut {
				return nil, false, io.EOF
			}
			return line, cut, io.EOF
		default:
			return nil, false, err
		}
	}
}

// parse reads the members of a JSON object line.
func parse(n int64, raw []byte, cut bool) Line {
	l := Line{Number: n, Text: string(raw), Cut: cut}
	t := bytes.TrimLeft(raw, " \t\r")
	if cut || len(t) == 0 || t[0] != '{' || !json.Valid(raw) {
		return l
	}
	l.JSON = true
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	_, _ = dec.Token() // {
	var ctx bytes.Buffer
	ctx.WriteByte('{')
	members := 0
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return l
		}
		key, _ := tok.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return l
		}
		switch key {
		case "level":
			if n, err := strconv.ParseFloat(string(v), 64); err == nil {
				l.HasLevel, l.Level = true, Level(math.Max(-1, math.Min(n, 1<<20)))
				l.LevelName = levelName(l.Level)
			}
		case "time":
			_ = json.Unmarshal(v, &l.Time)
		case "msg":
			_ = json.Unmarshal(v, &l.Msg)
		}
		if bunyanMembers[key] {
			continue
		}
		if members > 0 {
			ctx.WriteByte(',')
		}
		k, _ := json.Marshal(key)
		ctx.Write(k)
		ctx.WriteByte(':')
		ctx.Write(v)
		members++
	}
	if members == 0 {
		return l
	}
	ctx.WriteByte('}')
	var pretty bytes.Buffer
	if json.Indent(&pretty, ctx.Bytes(), "", "  ") == nil {
		var ok bool
		if l.Context, ok = tokens(pretty.Bytes(), PageBytes-htmlLen(l.Text)); !ok {
			l.Context = []Token{{Kind: "plain", Text: pretty.String()}}
		}
	}
	return l
}

// tokens cuts indented JSON into tokens; a string before a colon is a key.
// ok is false, with no tokens, when their size (tokenSize) passes limit.
func tokens(b []byte, limit int) (out []Token, ok bool) {
	size := 0
	add := func(kind string, s []byte) {
		if n := len(out); n > 0 && out[n-1].Kind == kind && kind == "punct" {
			size += htmlLen(s)
			out[n-1].Text += string(s)
			return
		}
		size += tokenSize(kind, s)
		out = append(out, Token{Kind: kind, Text: string(s)})
	}
	for i := 0; i < len(b); {
		if size > limit {
			return nil, false
		}
		switch c := b[i]; {
		case c == '"':
			j := i + 1
			for j < len(b) && b[j] != '"' {
				if b[j] == '\\' {
					j++
				}
				j++
			}
			j = min(j+1, len(b))
			kind := "string"
			if j < len(b) && b[j] == ':' {
				kind = "key"
			}
			add(kind, b[i:j])
			i = j
		case c == '-' || (c >= '0' && c <= '9'):
			j := i + 1
			for j < len(b) && bytes.IndexByte([]byte("0123456789.eE+-"), b[j]) >= 0 {
				j++
			}
			add("number", b[i:j])
			i = j
		case c == 't' || c == 'f' || c == 'n':
			j := i
			for j < len(b) && b[j] >= 'a' && b[j] <= 'z' {
				j++
			}
			add("literal", b[i:j])
			i = j
		default:
			add("punct", b[i:i+1])
			i++
		}
	}
	return out, size <= limit
}
