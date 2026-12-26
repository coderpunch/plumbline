// Package pullreq holds the writes of the table pull_request (Spec 7.6
// "Pull requests", EE-153, U-29) that two writers share: the ingest (the
// repository cache items and the report branches, step 5) and the inbox map
// (the pull_request webhooks of the bot user). It also holds the value
// checks of Spec 7.6 for a pull request and a branch name.
package pullreq

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Bounds of the value checks of Spec 7.6 "Ingest steps".
const (
	MaxNumber      = 2147483647
	MaxTitleChars  = 1024
	MaxBranchBytes = 255
	// StoredTitleChars is the length of a title that Plumbline keeps.
	// GitHub refuses a title above 256 characters, so the cut (CutTitle)
	// changes no genuine title (Spec 7.6 "Pull requests"; design decision,
	// ADR-040).
	StoredTitleChars = 256
)

// States of pull_request.state (Spec 3.2).
const (
	StateOpen   = "open"
	StateClosed = "closed"
	StateMerged = "merged"
)

// ValidNumber reports whether n is a pull request (or dashboard issue)
// number from 1 to 2147483647 (Spec 7.6).
func ValidNumber(n int64) bool { return n >= 1 && n <= MaxNumber }

// ValidTitle reports whether s is a pull request title of 1 to 1024
// characters (Spec 7.6) without U+0000.
//
// Design choice: Spec 7.6 does not name U+0000. PostgreSQL refuses it in a
// text column, so a title with it fails the check and the row is left out
// with a warning; the write never stops the transaction (ST-14).
func ValidTitle(s string) bool {
	n := utf8.RuneCountInString(s)
	return utf8.ValidString(s) && n >= 1 && n <= MaxTitleChars && !strings.ContainsRune(s, 0)
}

// CutTitle gives the first StoredTitleChars characters of s. A cut title is
// a copy, so the rest of s takes no memory.
func CutTitle(s string) string {
	n := 0
	for i := range s {
		if n == StoredTitleChars {
			return strings.Clone(s[:i])
		}
		n++
	}
	return s
}

// ValidState reports whether s is a value of pull_request.state.
func ValidState(s string) bool { return s == StateOpen || s == StateClosed || s == StateMerged }

// ValidBranch reports whether s is a branch name of 1 to 255 bytes without
// a control character, valid as a Git reference (Spec 7.6). The Git rules
// are those of git check-ref-format for refs/heads/<name> with --branch:
// no component starts with "." or ends with ".lock", no "..", no "@{",
// no "//", no space or one of ~ ^ : ? * [ \, no "/" or "." at the end, no
// "/" or "-" at the start, and not "@".
func ValidBranch(s string) bool {
	if len(s) < 1 || len(s) > MaxBranchBytes || !utf8.ValidString(s) || s == "@" {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == ' ' || strings.ContainsRune(`~^:?*[\`, r) {
			return false
		}
	}
	if strings.Contains(s, "..") || strings.Contains(s, "@{") || strings.Contains(s, "//") ||
		strings.HasPrefix(s, "/") || strings.HasPrefix(s, "-") || strings.HasSuffix(s, "/") || strings.HasSuffix(s, ".") {
		return false
	}
	for c := range strings.SplitSeq(s, "/") {
		if strings.HasPrefix(c, ".") || strings.HasSuffix(c, ".lock") {
			return false
		}
	}
	return true
}

// Tx is the part of a transaction that the writes use.
type Tx interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Row is one pull request of a platform input (a cache item or a webhook
// payload). The caller checks the values first.
type Row struct {
	RepoID    int64
	Number    int64
	Title     string
	Branch    string
	State     string
	CreatedAt time.Time // pull_request.pr_created_at; zero if not known
	Link      string
	// UpdatedAt is updated_at of the platform. An existing row changes only
	// when it is newer than updated_in_db (Spec 7.6); zero never changes an
	// existing row.
	UpdatedAt time.Time
	// Reopened is the webhook action reopened: it clears ignored (Spec 7.6).
	Reopened bool
}

// upsertSQL inserts a new row, or changes an existing row when updated_at of
// the input is newer than updated_in_db (Spec 7.6, design decision
// ADR-037). An update writes only when a value changes (IS DISTINCT FROM),
// so a rerun keeps updated_in_db.
//
// Design choice: a write with a platform updated_at stores that time in
// updated_in_db (the time of the change), not now(). The comparison of
// Spec 7.6 then compares two platform times: an edit that GitHub made one
// second after the open, but that the inbox maps two seconds after the
// open, still wins. A write without a platform time stores now().
const upsertSQL = `
INSERT INTO plumbline.pull_request AS p (repo_id, number, title, branch, state, pr_created_at, link, updated_in_db)
VALUES ($1, $2, $3, $4, $5, $6, $7, coalesce($8::timestamptz, now()))
ON CONFLICT (repo_id, number) DO UPDATE
   SET title         = EXCLUDED.title,
       branch        = EXCLUDED.branch,
       state         = EXCLUDED.state,
       pr_created_at = coalesce(EXCLUDED.pr_created_at, p.pr_created_at),
       link          = EXCLUDED.link,
       ignored       = p.ignored AND NOT $9::boolean,
       updated_in_db = $8::timestamptz
 WHERE $8::timestamptz > p.updated_in_db
   AND (p.title, p.branch, p.state, p.pr_created_at, p.link, p.ignored)
       IS DISTINCT FROM
       (EXCLUDED.title, EXCLUDED.branch, EXCLUDED.state, coalesce(EXCLUDED.pr_created_at, p.pr_created_at),
        EXCLUDED.link, p.ignored AND NOT $9::boolean)
RETURNING old.state IS NULL, old.state, new.state, new.updated_in_db`

// Change is the result of Upsert: the facts of the typed events pr.created
// and pr.merged (Spec 7.9).
type Change struct {
	// Changed reports an insert or an update.
	Changed bool
	// Inserted reports the first insert of the row (pr.created).
	Inserted bool
	// MergedNow reports that the row state changed to merged (pr.merged).
	// Design choice: a first insert with the state merged also counts, so
	// that a consumer of pr.created gets the merge too.
	MergedNow bool
	// UpdatedInDB is updated_in_db of the written row.
	UpdatedInDB time.Time
}

// Upsert writes r with the rules of Spec 7.6 "Pull requests" and returns
// what changed (PostgreSQL 18 RETURNING old/new). A write that changes no
// row returns the zero Change.
func Upsert(ctx context.Context, tx Tx, r Row) (Change, error) {
	var created, updated *time.Time
	if !r.CreatedAt.IsZero() {
		created = &r.CreatedAt
	}
	if !r.UpdatedAt.IsZero() {
		updated = &r.UpdatedAt
	}
	var (
		c        Change
		oldState *string
		newState string
	)
	err := tx.QueryRow(ctx, upsertSQL, r.RepoID, r.Number, r.Title, r.Branch, r.State, created, r.Link, updated, r.Reopened).
		Scan(&c.Inserted, &oldState, &newState, &c.UpdatedInDB)
	if errors.Is(err, pgx.ErrNoRows) {
		return Change{}, nil
	}
	if err != nil {
		return Change{}, err
	}
	c.Changed = true
	c.MergedNow = newState == StateMerged && (oldState == nil || *oldState != StateMerged)
	return c, nil
}

// insertOpenSQL is the rule of a report branch with prNo (Spec 7.6): a
// branch without a row inserts a row with the state open; the report never
// changes a row that exists.
const insertOpenSQL = `
INSERT INTO plumbline.pull_request (repo_id, number, title, branch, state, link)
VALUES ($1, $2, $3, $4, 'open', $5)
ON CONFLICT (repo_id, number) DO NOTHING`

// InsertOpen inserts the pull request of a report branch if the repository
// has no row with its number. inserted reports the first insert of the row
// (pr.created, Spec 7.9).
func InsertOpen(ctx context.Context, tx Tx, repoID, number int64, title, branch, link string) (inserted bool, err error) {
	ct, err := tx.Exec(ctx, insertOpenSQL, repoID, number, title, branch, link)
	if err != nil {
		return false, err
	}
	return ct.RowsAffected() > 0, nil
}

// ignoredSQL sets ignored for each row with the state closed whose branch
// has the result already-existed in the last report, and clears it for the
// other rows (Spec 7.6 "PullRequestStats" counters: ignored). $2 is the list
// of such branches.
//
// Design choice: the flag is no platform change, so updated_in_db stays (it
// holds the updated_at of the last platform change that the row took, the
// order of Spec 7.6 "Pull requests").
const ignoredSQL = `
UPDATE plumbline.pull_request
   SET ignored = (state = 'closed' AND branch = ANY ($2::text[]))
 WHERE repo_id = $1
   AND ignored IS DISTINCT FROM (state = 'closed' AND branch = ANY ($2::text[]))`

// SetIgnored applies the ignored rule of Spec 7.6 to the rows of the
// repository.
func SetIgnored(ctx context.Context, tx Tx, repoID int64, alreadyExisted []string) error {
	if alreadyExisted == nil {
		alreadyExisted = []string{}
	}
	_, err := tx.Exec(ctx, ignoredSQL, repoID, alreadyExisted)
	return err
}

// Summary is PostRunPullRequestSummary (Spec 7.6, OA copy in
// api/plumbline-v1.yaml): the counters of the rows of one repository.
type Summary struct {
	Merged int64 `json:"merged"`
	Open   int64 `json:"open"`
	Closed int64 `json:"closed"`
	Total  int64 `json:"total"`
}

const summarySQL = `
SELECT count(*) FILTER (WHERE state = 'merged'), count(*) FILTER (WHERE state = 'open'),
       count(*) FILTER (WHERE state = 'closed'), count(*)
  FROM plumbline.pull_request WHERE repo_id = $1`

// ReadSummary counts the rows of the repository (Spec 7.6: merged, open,
// closed and total, all rows of the repository).
func ReadSummary(ctx context.Context, tx Tx, repoID int64) (Summary, error) {
	var s Summary
	err := tx.QueryRow(ctx, summarySQL, repoID).Scan(&s.Merged, &s.Open, &s.Closed, &s.Total)
	return s, err
}

// WebhookState is the pull_request.state of a webhook payload: merged if
// the payload says merged, closed for the state closed, else open.
func WebhookState(state string, merged bool) string {
	switch {
	case merged:
		return StateMerged
	case state == StateClosed:
		return StateClosed
	}
	return StateOpen
}
