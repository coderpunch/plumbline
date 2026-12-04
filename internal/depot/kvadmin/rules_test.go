package kvadmin

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/jobconfig"
)

const testHash = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" // SHA-256 of "abc"

// Spec 6.3: the user name is plb-job-<jobId>, the same for each attempt.
func TestUserName(t *testing.T) {
	id := uuid.MustParse("0F8FAD5B-D9CB-469F-A165-70867728950E")
	if got := UserName(id); got != "plb-job-0f8fad5b-d9cb-469f-a165-70867728950e" {
		t.Errorf("UserName = %q", got)
	}
	if got := KeyPrefix("coderpunch.cs0123456789ab"); got != "plb:coderpunch.cs0123456789ab:" {
		t.Errorf("KeyPrefix = %q", got)
	}
}

// Spec 6.2: each #<hash> value is 64 lowercase hex digits, the SHA-256.
func TestPasswordHash(t *testing.T) {
	if got := PasswordHash("abc"); got != testHash {
		t.Errorf("PasswordHash(abc) = %s", got)
	}
	pw, err := jobconfig.NewKVPassword()
	if err != nil {
		t.Fatal(err)
	}
	if h := PasswordHash(pw); !hashRe.MatchString(h) {
		t.Errorf("hash %q is not 64 lowercase hex digits", h)
	}
}

// Spec 6.3 "Initial commands": the golden rules of the read-and-write and
// the read-only user with the release list of depot.kv.jobCommands; the
// read-only user has the list without set and del and the %R~ pattern
// (design choice M2 Q-1: resetpass before #<hash>; M2 Q-2).
func TestUserRulesGolden(t *testing.T) {
	cmds := config.DefaultJobCommands()
	tests := []struct {
		access string
		want   string
	}{
		{jobconfig.KVReadWrite, "on resetpass #" + testHash + " resetkeys ~plb:coderpunch:* resetchannels -@all +get +set +del +ping +client|setinfo"},
		{jobconfig.KVReadOnly, "on resetpass #" + testHash + " resetkeys %R~plb:coderpunch:* resetchannels -@all +get +ping +client|setinfo"},
	}
	for _, tt := range tests {
		got, err := UserRules("coderpunch", tt.access, cmds, testHash)
		if err != nil {
			t.Fatalf("%s: %v", tt.access, err)
		}
		if s := strings.Join(got, " "); s != tt.want {
			t.Errorf("%s:\n got %s\nwant %s", tt.access, s, tt.want)
		}
	}
	// A changed list keeps its order; the read-only user drops only set and del.
	got, err := UserRules("t1.cs0123456789ab", jobconfig.KVReadOnly, []string{"get", "del", "exists", "set", "ping"}, testHash)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"+get", "+exists", "+ping"}; !slices.Equal(got[7:], want) || got[4] != "%R~plb:t1.cs0123456789ab:*" {
		t.Errorf("rules %v", got)
	}
}

// M2 Q-11: a domain ID that does not match the domain pattern never reaches
// an ACL key pattern; a bad hash, an unknown access and an empty list are
// refused.
func TestUserRulesRefuses(t *testing.T) {
	cmds := config.DefaultJobCommands()
	for _, d := range []string{"", "A", "a:b", "a*", "a?", "a[b]", "a.cs012", "a.cs0123456789AB", "a b", "plb:a"} {
		if _, err := UserRules(d, jobconfig.KVReadWrite, cmds, testHash); !errors.Is(err, ErrInvalidDomain) {
			t.Errorf("domain %q: error %v, want ErrInvalidDomain", d, err)
		}
	}
	for _, h := range []string{"", "abc", strings.ToUpper(testHash), testHash + "0"} {
		if _, err := UserRules("a", jobconfig.KVReadWrite, cmds, h); err == nil {
			t.Errorf("hash %q accepted", h)
		}
	}
	for _, a := range []string{"", jobconfig.KVOff, "RW"} {
		if _, err := UserRules("a", a, cmds, testHash); err == nil {
			t.Errorf("access %q accepted", a)
		}
	}
	if _, err := UserRules("a", jobconfig.KVReadOnly, []string{"set", "del"}, testHash); err == nil {
		t.Error("an empty read-only list is accepted")
	}
}

// Spec 10.6 rule 5: an error text never carries a password hash.
func TestRedactHash(t *testing.T) {
	err := redact(errors.New("ERR Error in ACL SETUSER modifier '#" + testHash + "': Syntax error"))
	if strings.Contains(err.Error(), testHash) || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("error text %q", err)
	}
	if redact(nil) != nil {
		t.Error("redact(nil) is not nil")
	}
}

// Spec 6.3 "Initial commands": the rules of the code are the two ACL
// SETUSER lines of the spec with the release list of depot.kv.jobCommands
// (images/test/kv_acl.sh runs the same lines with the client of the CLI).
func TestUserRulesAreSpecLines(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "specification", "06-depot.md"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for l := range strings.SplitSeq(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(l, "ACL SETUSER plb-job-<jobId> "); ok {
			lines = append(lines, strings.NewReplacer("<sha256hex>", testHash, "<domainId>", "dom").Replace(rest))
		}
	}
	if len(lines) != 2 {
		t.Fatalf("Spec 6.3 has %d ACL SETUSER lines, want 2", len(lines))
	}
	for i, access := range []string{jobconfig.KVReadWrite, jobconfig.KVReadOnly} {
		got, err := UserRules("dom", access, config.DefaultJobCommands(), testHash)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(got, " ") != lines[i] {
			t.Errorf("%s: code %q, spec %q", access, strings.Join(got, " "), lines[i])
		}
	}
}
