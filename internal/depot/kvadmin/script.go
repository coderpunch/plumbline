package kvadmin

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/valkey-io/valkey-go"
)

// The two scripts work on the keys of a prefix inside depot-kv (Spec 6.5,
// Spec 6.10 step 9). The code of a job can store keys with names of many
// MiB, so no whole name goes to the controller.

// walk is the start of both scripts. Its function calls each(name) for the
// names of one page and returns the next cursor. ARGV has the cursor, the
// pattern, and the number of names that ends a page. 1 MiB of names and 1000
// steps end a page too, so that depot-kv soon answers its other clients.
// COUNT 1 is one step: SCAN and Lua copy the names of a step, and the memory
// of depot-kv has no room for copies of many long names.
const walk = `
local function walk(each)
  local cursor, keys, size = ARGV[1], 0, 0
  for _ = 1, 1000 do
    local page = redis.call('SCAN', cursor, 'MATCH', ARGV[2], 'COUNT', 1)
    cursor = page[1]
    for _, name in ipairs(page[2]) do
      each(name)
      keys, size = keys + 1, size + #name
    end
    if cursor == '0' or keys >= tonumber(ARGV[3]) or size >= 1048576 then break end
  end
  return cursor
end
`

// purgeScript deletes the keys of one page and returns their count.
const purgeScript = walk + `
local n = 0
local cursor = walk(function(name) n = n + redis.call('UNLINK', name) end)
return {cursor, n}
`

// namesScript returns for each name of one page 16 hex digits of its hash
// and then its first nameBytes bytes.
const namesScript = walk + `
local names = {}
local cursor = walk(function(name)
  names[#names + 1] = string.sub(redis.sha1hex(name), 1, 16) .. string.sub(name, 1, 256)
end)
return {cursor, names}
`

// nameBytes is the part of a name that namesScript returns: enough for the
// prefix of a trust domain and a namespace.
const nameBytes = 256

// Name is a key name of depot-kv: its first nameBytes bytes, and a hash of
// the whole name.
type Name struct {
	Start string
	Hash  uint64
}

func (c *Client) PurgePage(ctx context.Context, cursor uint64, match string, batch int) (uint64, int64, error) {
	next, v, err := c.page(ctx, purgeScript, cursor, match, batch)
	if err != nil {
		return 0, 0, err
	}
	n, err := v.ToInt64()
	if err != nil {
		return 0, 0, fmt.Errorf("kvadmin: EVAL: %w", err)
	}
	return next, n, nil
}

func (c *Client) NamesPage(ctx context.Context, cursor uint64, match string, batch int) (uint64, []Name, error) {
	next, v, err := c.page(ctx, namesScript, cursor, match, batch)
	if err != nil {
		return 0, nil, err
	}
	texts, err := v.AsStrSlice()
	if err != nil {
		return 0, nil, fmt.Errorf("kvadmin: EVAL: %w", err)
	}
	names := make([]Name, len(texts))
	for i, s := range texts {
		h, err := strconv.ParseUint(s[:min(16, len(s))], 16, 64)
		if err != nil || len(s) < 16 {
			return 0, nil, errors.New("kvadmin: EVAL: a name has no hash")
		}
		names[i] = Name{Start: s[16:], Hash: h}
	}
	return next, names, nil
}

// page runs a script for one page. It returns the next cursor and the second
// value of the answer.
func (c *Client) page(ctx context.Context, script string, cursor uint64, match string, batch int) (uint64, valkey.ValkeyMessage, error) {
	cl, err := c.conn(ctx)
	if err != nil {
		return 0, valkey.ValkeyMessage{}, err
	}
	r, err := cl.Do(ctx, cl.B().Eval().Script(script).Numkeys(0).
		Arg(strconv.FormatUint(cursor, 10), match, strconv.Itoa(batch)).Build()).ToArray()
	if err != nil {
		return 0, valkey.ValkeyMessage{}, fmt.Errorf("kvadmin: EVAL: %w", err)
	}
	if len(r) != 2 {
		return 0, valkey.ValkeyMessage{}, fmt.Errorf("kvadmin: EVAL: %d values in the answer, want 2", len(r))
	}
	next, err := r[0].AsUint64()
	if err != nil {
		return 0, valkey.ValkeyMessage{}, fmt.Errorf("kvadmin: EVAL: the cursor: %w", err)
	}
	return next, r[1], nil
}
