package github

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/platform"
)

// LinkBuilder builds the web URL of a pull request from the endpoint
// (Spec 4.1.2, platform.LinkBuilder): https://api.github.com/ gives
// https://github.com/<org>/<repo>/pull/<number>, a GitHub Enterprise Server
// endpoint https://<host>/api/v3/ gives https://<host>/<org>/<repo>/pull/<number>.
// The ingest and the inbox map write the link into pull_request.link
// (Spec 7.6 "Pull requests").
type LinkBuilder struct {
	base string // scheme://host/ of the web interface
}

var _ platform.LinkBuilder = LinkBuilder{}

// NewLinkBuilder returns the link builder of the endpoint. The endpoint
// must be an http(s) URL that ends with "/" (Spec 4.1.2).
//
// Design choice: the web host is the git host of Spec 4.1.3
// (config.DeriveGitHost: api.github.com gives github.com, api.<x>.ghe.com
// gives <x>.ghe.com). For any other host, the host of the endpoint stays
// with its port, and the path of the endpoint (for example /api/v3/) is
// dropped.
func NewLinkBuilder(endpoint string) (LinkBuilder, error) {
	u, _, err := parseEndpoint(endpoint)
	if err != nil {
		return LinkBuilder{}, err
	}
	gitHost, err := config.DeriveGitHost(endpoint)
	if err != nil {
		return LinkBuilder{}, fmt.Errorf("github: endpoint: %w", err)
	}
	host := u.Host
	if gitHost != u.Hostname() {
		host = gitHost
	}
	return LinkBuilder{base: (&url.URL{Scheme: u.Scheme, Host: host, Path: "/"}).String()}, nil
}

// PullRequestLink implements platform.LinkBuilder.
func (b LinkBuilder) PullRequestLink(repoFullName string, number int) string {
	segs := strings.Split(repoFullName, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return b.base + strings.Join(segs, "/") + "/pull/" + strconv.Itoa(number)
}
