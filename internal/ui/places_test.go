package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/places"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// blockedRoute is a page route whose handler tells entered and then waits
// for free.
func blockedRoute(entered chan<- struct{}, free <-chan struct{}) *route {
	return &route{method: http.MethodGet, template: "/ui/blocked", grant: GrantSession,
		serve: func(_ *UI, w http.ResponseWriter, _ *http.Request, _ Params) {
			entered <- struct{}{}
			<-free
			w.WriteHeader(http.StatusNoContent)
		}}
}

// dispatchOnce runs steps 8 and 9 of Spec 8.7 "Order of the UI checks" for
// rt, as serve does after it found the route.
func dispatchOnce(ctx context.Context, u *UI, rt *route) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(rt.method, "/ui/account", nil)
	u.dispatch(w, r.WithContext(withRoute(ctx, &routeCtx{rt: rt})), rt, nil)
	return w
}

// Spec 8.6 "Memory of the pages": each GET route takes a place, except the
// log download and the live log stream, which write while they read. An
// action (POST) builds no page from the index.
func TestPageRoutes(t *testing.T) {
	pages := 0
	for i := range routes {
		rt := &routes[i]
		want := rt.method == http.MethodGet && !slices.Contains(perWriteRoutes, rt.template)
		if isPage(rt) != want {
			t.Errorf("%s %s: takes a place %v, want %v", rt.method, rt.template, isPage(rt), want)
		}
		if want {
			pages++
		}
	}
	if pages < 15 || len(perWriteRoutes) != 2 {
		t.Errorf("%d page routes, %d per-write routes", pages, len(perWriteRoutes))
	}
}

// Spec 8.6 "Memory of the pages": a replica builds at most 4 pages at the
// same time. A request takes its place after the authorization (Spec 8.7
// step 8) and keeps it until its page is written. The next request waits
// for a place at most 10 s, then gets the 503 page with Retry-After: 5; a
// place that is free again serves a waiting request. A refused request, an
// action, the log download and the live log stream need no place.
func TestPagePlaces(t *testing.T) {
	_, u, _ := newUI(t, Options{Auth: &fakeAuth{p: uiPrincipal(auth.RoleViewer)}, Services: &fakeServices{}})
	if u.places.Len() != 4 || u.places.Wait() != 10*time.Second || pageRetryAfter != 5 {
		t.Fatalf("%d places, wait %v, Retry-After %d; want 4, 10s and 5 (Spec 8.6)", u.places.Len(), u.places.Wait(), pageRetryAfter)
	}
	u.places = places.New(4, 50*time.Millisecond)
	entered, free := make(chan struct{}), make(chan struct{})
	rt := blockedRoute(entered, free)
	done := make(chan int, 4)
	for range 4 {
		go func() { done <- dispatchOnce(t.Context(), u, rt).Code }()
		<-entered
	}
	start := time.Now()
	w := dispatchOnce(t.Context(), u, rt)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "5" || !strings.Contains(w.Body.String(), "too many pages") ||
		w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("no free place: %d, Retry-After %q, Cache-Control %q, body %.200q", w.Code, w.Header().Get("Retry-After"),
			w.Header().Get("Cache-Control"), w.Body.String())
	}
	if waited := time.Since(start); waited < u.places.Wait() {
		t.Errorf("the request waited %v for a place, want %v", waited, u.places.Wait())
	}
	// The real chain (serve) takes the place too.
	r := httptest.NewRequest(http.MethodGet, "/ui/account", nil)
	sw := httptest.NewRecorder()
	u.serve(sw, r)
	if sw.Code != http.StatusServiceUnavailable {
		t.Errorf("GET /ui/account without a free place: %d", sw.Code)
	}
	// The authorization comes first: its refusal needs no place.
	system := &route{method: http.MethodGet, template: "/ui/admin/x", grant: GrantSystem,
		serve: func(_ *UI, w http.ResponseWriter, _ *http.Request, _ Params) { w.WriteHeader(http.StatusNoContent) }}
	if w := dispatchOnce(t.Context(), u, system); w.Code != http.StatusForbidden {
		t.Errorf("a viewer on a System page: %d, want the 403 page without a wait", w.Code)
	}
	for _, tmpl := range perWriteRoutes {
		open := &route{method: http.MethodGet, template: tmpl, grant: GrantSession,
			serve: func(_ *UI, w http.ResponseWriter, _ *http.Request, _ Params) { w.WriteHeader(http.StatusNoContent) }}
		if w := dispatchOnce(t.Context(), u, open); w.Code != http.StatusNoContent {
			t.Errorf("%s waits for a place: %d", tmpl, w.Code)
		}
	}
	action := &route{method: http.MethodPost, template: "/ui/action", grant: GrantSession,
		serve: func(_ *UI, w http.ResponseWriter, _ *http.Request, _ Params) { w.WriteHeader(http.StatusNoContent) }}
	if w := dispatchOnce(t.Context(), u, action); w.Code != http.StatusNoContent {
		t.Errorf("an action waits for a place: %d", w.Code)
	}
	close(free)
	for range 4 {
		if c := <-done; c != http.StatusNoContent {
			t.Errorf("a request with a place: %d", c)
		}
	}
	if n := u.places.Taken(); n != 0 {
		t.Errorf("%d places are still taken", n)
	}
}

// Spec 8.6 "Memory of the pages": a client that leaves ends its wait for a
// place, and a waiting request gets the place of a finished one.
func TestPagePlaceWait(t *testing.T) {
	_, u, _ := newUI(t, Options{Auth: &fakeAuth{p: uiPrincipal(auth.RoleViewer)}})
	u.places = places.New(4, time.Minute)
	entered, free := make(chan struct{}), make(chan struct{})
	rt := blockedRoute(entered, free)
	done := make(chan int, 4)
	for range 4 {
		go func() { done <- dispatchOnce(t.Context(), u, rt).Code }()
		<-entered
	}
	ctx, cancel := context.WithCancel(t.Context())
	left := make(chan struct{})
	go func() { dispatchOnce(ctx, u, rt); close(left) }()
	cancel()
	select {
	case <-left:
	case <-time.After(5 * time.Second):
		t.Fatal("the request of a client that left still waits for a place")
	}
	next := make(chan int, 1)
	go func() { next <- dispatchOnce(t.Context(), u, rt).Code }()
	free <- struct{}{}
	<-entered
	close(free)
	if c := <-next; c != http.StatusNoContent {
		t.Errorf("the waiting request: %d", c)
	}
	for range 4 {
		if c := <-done; c != http.StatusNoContent {
			t.Errorf("a request with a place: %d", c)
		}
	}
	if n := u.places.Taken(); n != 0 {
		t.Errorf("%d places are still taken", n)
	}
}

// Spec 8.5 and Spec 8.6 "Memory of the pages": a route runs once more after
// GitHub refused a linked token. This run is inside the first one, so it
// uses the place of the first one: with all other places taken, a second
// place would never come.
func TestPagePlaceOfRetry(t *testing.T) {
	a := &refusingAuth{fakeAuth: &fakeAuth{p: uiPrincipal(auth.RoleViewer)}}
	_, u, _ := newUI(t, Options{Auth: a})
	u.places = places.New(4, 20*time.Millisecond)
	for range 3 {
		u.places.Take(t.Context())
	}
	runs := 0
	rt := &route{method: http.MethodGet, template: "/ui/retry", grant: GrantSession, serve: func(u *UI, w http.ResponseWriter, r *http.Request, _ Params) {
		if runs++; runs == 1 {
			u.fail(w, r, auth.ErrUnauthenticated)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}}
	if w := dispatchOnce(t.Context(), u, rt); w.Code != http.StatusNoContent || runs != 2 || a.calls != 1 {
		t.Errorf("%d after %d runs and %d token refusals, want 204 after 2 runs and 1 refusal", w.Code, runs, a.calls)
	}
	if n := u.places.Taken(); n != 3 {
		t.Errorf("%d places are taken after the request, want 3", n)
	}
}

// Spec 8.6 "Memory of the pages": a value of the package index shows at most
// 256 characters, with "…" after a cut value. The cut value is a copy, so
// the page does not keep the long value.
func TestShort(t *testing.T) {
	if maxShown != 256 || maxShownTargets != 10 {
		t.Fatalf("%d characters and %d update targets, want 256 and 10 (Spec 8.6)", maxShown, maxShownTargets)
	}
	long := strings.Repeat("é", 256)
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"abc", "abc"},
		{long, long},
		{long + "x", long + "…"},
		{strings.Repeat("a", 257), strings.Repeat("a", 256) + "…"},
		{strings.Repeat("🙂", 300), strings.Repeat("🙂", 256) + "…"},
	} {
		got := short(tc.in)
		if got != tc.want {
			t.Errorf("short of %d characters: %d characters, want %d", utf8.RuneCountInString(tc.in), utf8.RuneCountInString(got), utf8.RuneCountInString(tc.want))
		}
		if got != tc.in && shares(got, tc.in) {
			t.Errorf("the cut value of %d characters shares the memory of the long value", utf8.RuneCountInString(tc.in))
		}
	}
	if shortOf(nil) != "" || shortOf(&long) != long {
		t.Error("shortOf")
	}
}

// shares reports whether a uses memory of b.
func shares(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	pa, pb := uintptr(unsafe.Pointer(unsafe.StringData(a))), uintptr(unsafe.Pointer(unsafe.StringData(b)))
	return pa < pb+uintptr(len(b)) && pb < pa+uintptr(len(a))
}

// Spec 8.6 "Memory of the pages": the view of a usage holds cut copies, not
// the rows of the index: no field of the view is a type of pkgindex or a
// pointer, no text of the view has more than 256 characters and "…", and
// no cut text shares the memory of a value of the index.
func TestUsageViewHoldsCopies(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[usageRow](), reflect.TypeFor[targetView](), reflect.TypeFor[packageRow]()} {
		for f := range typ.Fields() {
			ft := f.Type
			if ft.Kind() == reflect.Slice {
				ft = ft.Elem()
			}
			if ft.PkgPath() == reflect.TypeFor[pkgindex.Usage]().PkgPath() || ft.Kind() == reflect.Pointer {
				t.Errorf("%s.%s has the type %s", typ.Name(), f.Name, f.Type)
			}
		}
	}
	_, u, _ := newUI(t, Options{Links: testLinks{}})
	in := hostileUsage(85)
	row := u.usageRowOf(in)
	if len(row.Targets) != 10 || row.MoreTargets != 75 {
		t.Fatalf("%d update targets and %d more, want 10 and 75", len(row.Targets), row.MoreTargets)
	}
	values := []string{in.BaseBranch, in.PackageFilePath, *in.CurrentValue}
	texts := []string{row.BaseBranch, row.PackageFilePath, row.Manager, row.CurrentValue, row.LockedVersion}
	for _, tv := range row.Targets {
		texts = append(texts, tv.UpdateType, tv.To, tv.State, tv.PRLink)
	}
	for i, s := range texts {
		if n := utf8.RuneCountInString(s); n > 257 || n == 257 && !strings.HasSuffix(s, "…") {
			t.Errorf("text %d has %d characters", i, n)
		}
		for _, v := range values {
			if len(s) > 256 && shares(s, v) {
				t.Errorf("text %d shares the memory of a value of the index", i)
			}
		}
	}
}
