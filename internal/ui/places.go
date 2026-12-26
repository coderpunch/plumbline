package ui

import (
	"context"
	"net/http"
	"slices"
	"time"
)

// The limits of the memory of the pages (Spec 8.6 "Memory of the pages",
// ADR-038; Spec 10.2.3, Spec 11.5.2 TM-11). A page shows values that the
// code of a job wrote into the package index, so a hostile repository
// chooses their length and their number. The limits on the values bound
// one page; the places bound the number of pages in memory at the same
// time. The values are the initial values of the specification.
const (
	// pagePlaces is the largest number of pages that one replica builds at
	// the same time.
	pagePlaces = 4
	// pageWait is the longest wait of a request for a place.
	pageWait = 10 * time.Second
	// pageRetryAfter is the Retry-After, in seconds, of the 503 page after
	// that wait.
	pageRetryAfter = 5
	// maxShown is the largest number of characters of one value of the
	// package index that a page shows.
	maxShown = 256
	// maxShownTargets is the largest number of update targets that the
	// Packages screen shows for one usage.
	maxShownTargets = 10
)

// tooManyPages is the fixed text of the 503 page of a request without a
// place.
const tooManyPages = "Plumbline builds too many pages at this moment. Try again in some seconds."

// isPage tells whether rt builds a page in memory and thus takes a place:
// each GET route except the log download and the live log stream, which
// write while they read (perWriteRoutes).
func isPage(rt *route) bool {
	return rt.method == http.MethodGet && !slices.Contains(perWriteRoutes, rt.template)
}

// takePlace waits for a place of the pages, at most u.pageWait, and ends
// its wait when the client leaves (ctx). The caller gives a taken place
// back with leavePlace after the page is written: the page is in memory
// until then, and the write deadline of guard ends the write to a slow
// client.
func (u *UI) takePlace(ctx context.Context) bool {
	select {
	case u.places <- struct{}{}:
		return true
	default:
	}
	t := time.NewTimer(u.pageWait)
	defer t.Stop()
	select {
	case u.places <- struct{}{}:
		return true
	case <-t.C:
	case <-ctx.Done():
	}
	return false
}

// leavePlace gives back a place that takePlace took.
func (u *UI) leavePlace() { <-u.places }

// short returns s with at most maxShown characters (Unicode code points;
// the index holds valid UTF-8, Spec 7.7 "Index writes"); "…" follows a cut
// value. A cut value is a new string, so the page does not keep the long
// value in memory.
func short(s string) string {
	if len(s) <= maxShown {
		return s
	}
	n := 0
	for i := range s {
		if n == maxShown {
			return s[:i] + "…"
		}
		n++
	}
	return s
}

// shortOf is short of an optional value, "" for none.
func shortOf(s *string) string {
	if s == nil {
		return ""
	}
	return short(*s)
}
