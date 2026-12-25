// Package plumbline holds the files of the repository root that the binary
// embeds: the license of Plumbline and the third-party notices, which the
// About page of the Web UI shows (Spec 8.6 About row and rules, Spec
// 11.10.3 items 3 and 8).
package plumbline

import _ "embed"

// License is the file LICENSE: the MIT license of Plumbline (Spec 11.10.3
// item 1).
//
//go:embed LICENSE
var License string

// ThirdPartyNotices is the file THIRD_PARTY_NOTICES.md: the notices of the
// parts of Plumbline that come from other sources (Spec 11.10.3 item 3).
//
//go:embed THIRD_PARTY_NOTICES.md
var ThirdPartyNotices string
