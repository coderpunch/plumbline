package ui

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/coderpunch/plumbline"
)

// renovateSource is the upstream source of the Renovate CLI (Spec 11.10.3
// item 5: the label org.opencontainers.image.source of the job image).
const renovateSource = "https://github.com/renovatebot/renovate"

// aboutPool is one pool of the About page.
type aboutPool struct {
	Name       string
	Image      string
	Digest     string // the @sha256: part of pools[].image (CHK-08)
	CLIVersion string // pool_state.renovate_version, or "pending"
	DocsURL    string // ui.cliDocsUrlTemplate for the version; "" while pending
	SourceURL  string // the upstream source at the version; "" while pending
}

// aboutData is the data of the About page.
type aboutData struct {
	Version, Revision string
	Pools             []aboutPool
	License           string // the file LICENSE
	Notices           string // the file THIRD_PARTY_NOTICES.md
	RenovateSource    string // the upstream repository
}

// about is GET /ui/about (Spec 8.6 About row and rules, EE-190, Spec
// 11.10.3 item 8): the Plumbline version; for each pool the CLI version
// from pool_state.renovate_version ("pending" and no documentation link
// while it is NULL), the job image digest and the link to the CLI
// documentation of the version; the MIT license of Plumbline, the
// third-party notices and the fixed notice that the job image holds the
// Renovate CLI under AGPL-3.0 with a link to the upstream source of the
// pinned version.
func (u *UI) about(w http.ResponseWriter, r *http.Request, _ Params) {
	if u.o.Services == nil {
		u.fail(w, r, errNoServices)
		return
	}
	images, err := u.o.Services.PoolImages(r.Context())
	if err != nil {
		u.fail(w, r, err)
		return
	}
	d := aboutData{
		Version:        u.o.Version,
		Revision:       u.o.Revision,
		License:        plumbline.License,
		Notices:        plumbline.ThirdPartyNotices,
		RenovateSource: renovateSource,
	}
	for _, im := range images {
		p := aboutPool{Name: im.Name, Image: im.Image, Digest: im.Digest, CLIVersion: pendingVersion}
		if im.RenovateVersion != nil && *im.RenovateVersion != "" {
			p.CLIVersion = *im.RenovateVersion
			if seg, ok := versionSegment(*im.RenovateVersion); ok {
				p.DocsURL = strings.ReplaceAll(u.o.Config.UI.CLIDocsURLTemplate, "{version}", seg)
				p.SourceURL = renovateSource + "/tree/" + seg
			}
		}
		d.Pools = append(d.Pools, p)
	}
	u.render(w, r, http.StatusOK, "about", Page{Title: "About", Data: d})
}

// versionSegment returns the CLI version escaped as one path segment (Spec
// 8.6 "CLI documentation": Plumbline "escapes it as one path segment
// before it puts it into the template"). "." and ".." give no segment (no
// link): they would change the path of the link.
//
// Design choice: M4 plan Section 1.5 item 4 ("docs link only for a valid
// version").
func versionSegment(v string) (string, bool) {
	if v == "." || v == ".." {
		return "", false
	}
	return url.PathEscape(v), true
}
