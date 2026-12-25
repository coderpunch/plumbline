package github

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
)

// ErrInvalidJSON is the Parse error of a body that is not JSON or whose top
// level is not an object. The inbox worker writes result ignored with the
// error invalid-json (Spec 4.5.2 step 1, ADR-029). Each other Parse error
// rolls back and retries (Spec 4.5.2).
var ErrInvalidJSON = errors.New("github: " + model.InboxErrorInvalidJSON)

// Event names of GitHub (Spec 4.5.4).
const (
	EventPing                     = "ping"
	EventInstallation             = "installation"
	EventInstallationRepositories = "installation_repositories"
	EventRepository               = "repository"
	EventPush                     = "push"
	EventPullRequest              = "pull_request"
	EventIssues                   = "issues"
	EventCheckSuite               = "check_suite"
	EventCheckRun                 = "check_run"
	EventStatus                   = "status"
	EventSecurityAdvisory         = "security_advisory"
)

// noRepoEvents are the events whose Event.Repo is nil (Spec 4.5.3 Event,
// Spec 4.5.7 second rule).
var noRepoEvents = map[string]bool{
	EventInstallation: true, EventInstallationRepositories: true,
	EventPing: true, EventSecurityAdvisory: true,
}

// The payload types hold only the fields that Map reads (Spec 4.5.3). The
// prototype type Payload is the start (prototype:internal/hook/hook.go:L242-L289).
type payload struct {
	Action       string       `json:"action"`
	Sender       *accountJSON `json:"sender"`
	Installation *struct {
		ID      int64        `json:"id"`
		Account *accountJSON `json:"account"`
	} `json:"installation"`
	Repository *struct {
		ID            int64        `json:"id"`
		FullName      string       `json:"full_name"`
		DefaultBranch string       `json:"default_branch"`
		Owner         *accountJSON `json:"owner"`
	} `json:"repository"`

	// push
	Ref     string       `json:"ref"`
	After   string       `json:"after"`
	Deleted bool         `json:"deleted"`
	Commits []commitJSON `json:"commits"`

	// pull_request
	PullRequest *struct {
		Number int          `json:"number"`
		User   *accountJSON `json:"user"`
		Head   struct {
			Ref string `json:"ref"`
		} `json:"head"`
		State          string  `json:"state"`
		Merged         bool    `json:"merged"`
		MergeCommitSHA *string `json:"merge_commit_sha"`
		Body           *string `json:"body"`
		Title          string  `json:"title"`
		HTMLURL        string  `json:"html_url"`
		CreatedAt      string  `json:"created_at"`
		UpdatedAt      string  `json:"updated_at"`
		MergedAt       *string `json:"merged_at"`
	} `json:"pull_request"`
	Label *struct {
		Name string `json:"name"`
	} `json:"label"`

	// issues
	Issue *struct {
		Number int          `json:"number"`
		User   *accountJSON `json:"user"`
		Body   *string      `json:"body"`
	} `json:"issue"`

	// pull_request, issues and repository edits
	Changes *struct {
		Body *struct {
			From string `json:"from"`
		} `json:"body"`
		Title         *json.RawMessage `json:"title"`
		DefaultBranch *json.RawMessage `json:"default_branch"`
	} `json:"changes"`

	// check_suite
	CheckSuite *struct {
		HeadBranch string `json:"head_branch"`
		Conclusion string `json:"conclusion"`
	} `json:"check_suite"`

	// status
	State    string `json:"state"`
	Branches []struct {
		Name string `json:"name"`
	} `json:"branches"`
}

// commitJSON keeps the presence of the file lists: a nil pointer is an
// absent or null list (Spec 4.5.3 Commit.HasFileLists).
type commitJSON struct {
	Added    *[]string `json:"added"`
	Modified *[]string `json:"modified"`
	Removed  *[]string `json:"removed"`
}

func deref(p *[]string) []string {
	if p == nil {
		return nil
	}
	return *p
}

func actor(a *accountJSON) platform.Actor {
	if a == nil {
		return platform.Actor{}
	}
	return platform.Actor{Login: a.Login, ID: a.ID}
}

// timestamp parses an RFC 3339 time of a payload. A value that does not
// parse gives the zero time, so that one bad field does not fail the map of
// the delivery: the pull request writes of the inbox then skip the row
// (Spec 7.6 "Pull requests").
func timestamp(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// Parse decodes the fields of one delivery that Map reads (Spec 4.5.2
// step 1, Spec 4.5.3). A body that is not a JSON object gives ErrInvalidJSON.
func (Mapper) Parse(d platform.Delivery, body []byte) (platform.Event, error) {
	trimmed := bytes.TrimLeft(body, " \t\r\n")
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(body) {
		return platform.Event{}, ErrInvalidJSON
	}
	var p payload
	if err := json.Unmarshal(body, &p); err != nil {
		return platform.Event{}, fmt.Errorf("github: decoding the %s payload: %w", d.Event, err)
	}
	e := platform.Event{
		Name:       d.Event,
		Action:     p.Action,
		DeliveryID: d.ID,
		Sender:     actor(p.Sender),
	}
	if p.Installation != nil {
		e.InstallationID = p.Installation.ID
		if p.Installation.Account != nil {
			e.Account = p.Installation.Account.Login
		}
	}
	if p.Repository != nil {
		if e.Account == "" && p.Repository.Owner != nil {
			e.Account = p.Repository.Owner.Login
		}
		if !noRepoEvents[d.Event] {
			e.Repo = &platform.RepoRef{
				PlatformID:    p.Repository.ID,
				FullName:      p.Repository.FullName,
				DefaultBranch: p.Repository.DefaultBranch,
			}
		}
	}
	switch d.Event {
	case EventPush:
		push := &platform.PushEvent{Ref: p.Ref, After: p.After, Deleted: p.Deleted}
		for _, c := range p.Commits {
			push.Commits = append(push.Commits, platform.Commit{
				Added:        deref(c.Added),
				Modified:     deref(c.Modified),
				Removed:      deref(c.Removed),
				HasFileLists: c.Added != nil || c.Modified != nil || c.Removed != nil,
			})
		}
		e.Push = push
	case EventPullRequest:
		if p.PullRequest != nil {
			pr := &platform.PullRequestEvent{
				Number:      p.PullRequest.Number,
				Author:      actor(p.PullRequest.User),
				HeadRef:     p.PullRequest.Head.Ref,
				State:       p.PullRequest.State,
				Merged:      p.PullRequest.Merged,
				MergeCommit: str(p.PullRequest.MergeCommitSHA),
				Body:        str(p.PullRequest.Body),
				Title:       p.PullRequest.Title,
				URL:         p.PullRequest.HTMLURL,
				CreatedAt:   timestamp(p.PullRequest.CreatedAt),
				UpdatedAt:   timestamp(p.PullRequest.UpdatedAt),
			}
			if !pr.Merged {
				pr.MergeCommit = "" // Spec 4.5.3: "" if not merged
			} else if t := timestamp(str(p.PullRequest.MergedAt)); !t.IsZero() {
				// Spec 7.9 row layout: mergedAt of pr.merged is merged_at of
				// the payload; nil if not merged or not a valid time.
				pr.MergedAt = &t
			}
			if p.Changes != nil {
				if p.Changes.Body != nil {
					from := p.Changes.Body.From
					pr.BodyFrom = &from
				}
				pr.TitleChanged = p.Changes.Title != nil
			}
			if p.Label != nil {
				pr.Label = p.Label.Name
			}
			e.PullRequest = pr
		}
	case EventIssues:
		if p.Issue != nil {
			is := &platform.IssueEvent{
				Number: p.Issue.Number,
				Author: actor(p.Issue.User),
				Body:   str(p.Issue.Body),
			}
			if p.Changes != nil && p.Changes.Body != nil {
				from := p.Changes.Body.From
				is.BodyFrom = &from
			}
			e.Issue = is
		}
	case EventCheckSuite:
		if p.CheckSuite != nil {
			e.CheckSuite = &platform.CheckSuiteEvent{HeadBranch: p.CheckSuite.HeadBranch, Conclusion: p.CheckSuite.Conclusion}
		}
	case EventStatus:
		st := &platform.StatusEvent{State: p.State}
		for _, b := range p.Branches {
			st.Branches = append(st.Branches, b.Name)
		}
		e.Status = st
	case EventRepository:
		e.RepoChange = &platform.RepoChangeEvent{DefaultBranchChanged: p.Changes != nil && p.Changes.DefaultBranch != nil}
	}
	return e, nil
}

// ValidRepoName reports whether name is a safe "<owner>/<name>": the rule
// ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ with no segment of only dots
// (Spec 4.5.2 step 2; prototype:internal/hook/hook.go:L193-L218).
//
// Design choice: model.ValidRepoName refuses only the segments "." and "..";
// the prototype rule of Spec 4.5.2 also refuses "...." and similar.
func ValidRepoName(name string) bool {
	if !model.ValidRepoName(name, false) {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if strings.Trim(seg, ".") == "" {
			return false
		}
	}
	return true
}
