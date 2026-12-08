package ui

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/depot/depotwire"
	"github.com/coderpunch/plumbline/internal/restapi"
)

// rateRow is the GitHub rate-limit snapshot of one organization: the core
// resource (Spec 6.7, EE-139).
type rateRow struct {
	Org                           string
	Limit, Remaining, Used, Reset int64
	ResetAt, UpdatedAt            time.Time
	Stale                         bool
}

// holdRow is one dispatch hold (org.rate_hold_until, Spec 6.7).
type holdRow struct {
	Org   string
	Until time.Time
}

// depotRow is the hit ratio of the depot of one host or of the total.
type depotRow struct {
	Host                           string
	Entries, Bytes, Hit, Miss, Err int64
	Ratio                          string // hit / (hit + miss) in percent, "—" without requests
}

// depotReplica is the answer of one depot replica.
type depotReplica struct {
	Name, Error string
}

// limitsData is the data of the Rate limits and depot screen. DepotOff is
// true when depot.http.enabled is false (the depot section shows a note and
// no purge form); Partial is true when a depot-http replica did not answer
// (the table then sums the replicas that answered).
type limitsData struct {
	Rates    []rateRow
	Holds    []holdRow
	Depot    []depotRow
	Replicas []depotReplica
	Total    *depotRow
	Pager    Pager // of the snapshot table (ui.pageSize, Spec 8.6 rules)
	DepotOff bool
	Partial  bool
}

// limitsResults are the result values of the depot purge.
var limitsResults = map[string]string{"purged": "The depot entries are purged."}

const limitsPath = "/ui/admin/limits"

// depotRowOf returns the row of the counts of host.
func depotRowOf(host string, c depotwire.Counts) depotRow {
	d := depotRow{Host: host, Entries: c.Entries, Bytes: c.Bytes, Hit: c.Hit, Miss: c.Miss, Err: c.Error, Ratio: "—"}
	if n := c.Hit + c.Miss; n > 0 {
		d.Ratio = fmt.Sprintf("%.1f %%", 100*float64(c.Hit)/float64(n))
	}
	return d
}

// partialStats returns the stats of a 502 depot-partial answer (Spec 7.4:
// the list replicas, with the stats of each replica that answered and the
// error of each other one). Design choice: the total is the sum over the
// replicas that answered, as the sum of Spec 7.4 total; the screen marks
// it as partial.
func partialStats(results []depotwire.ReplicaResult) *restapi.DepotStatsResponse {
	out := &restapi.DepotStatsResponse{Total: depotwire.Stats{Hosts: map[string]depotwire.Counts{}}, Replicas: results}
	for _, rep := range results {
		if rep.Stats == nil {
			continue
		}
		for h, c := range rep.Stats.Hosts {
			sum := out.Total.Hosts[h]
			sum.Add(c)
			out.Total.Hosts[h] = sum
		}
		out.Total.Total.Add(rep.Stats.Total)
	}
	return out
}

// adminLimits is GET /ui/admin/limits: the Rate limits and depot screen
// (Spec 8.6, System; EE-139, EE-140): the GitHub snapshot of each
// organization, the dispatch holds, the depot hit ratios of each host and
// replica, and the form of the depot purge. With depot.http.enabled false
// the depot part shows a note; with a replica that did not answer it shows
// the replica errors and the sum of the other replicas.
func (u *UI) adminLimits(w http.ResponseWriter, r *http.Request, _ Params) {
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	ctx, p := r.Context(), u.principal(r)
	snaps, err := svc.RateSnapshots(ctx, p, cursorOf(r), u.pageSize())
	if err != nil {
		u.fail(w, r, err)
		return
	}
	holds, err := svc.OrgHolds(ctx, p)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	d := limitsData{Rates: []rateRow{}, Holds: []holdRow{}, Depot: []depotRow{}, Pager: pagerFor(r, snaps.Next)}
	for _, s := range snaps.Items {
		core := s.Snapshot.Resources["core"]
		d.Rates = append(d.Rates, rateRow{
			Org: s.Org, Limit: core.Limit, Remaining: core.Remaining, Used: core.Used, Reset: core.Reset,
			ResetAt: time.Unix(core.Reset, 0), UpdatedAt: time.Time(s.UpdatedAt), Stale: s.IsStale,
		})
	}
	for _, h := range holds {
		d.Holds = append(d.Holds, holdRow{Org: h.Org, Until: h.Until})
	}
	// The depot part is optional on this screen (Spec 8.6 Rate limits and
	// depot row): depot-disabled and depot-partial are answers of the depot
	// operation only (Spec 7.4), so the rates and holds stay on the page.
	stats, err := svc.DepotStats(ctx, p)
	ae, _ := errors.AsType[*apierr.Error](err)
	switch {
	case err == nil:
	case ae != nil && ae.Code == apierr.CodeDepotDisabled:
		d.DepotOff = true
	case ae != nil && ae.Code == apierr.CodeDepotPartial:
		results, _ := ae.Replicas.([]depotwire.ReplicaResult)
		stats = partialStats(results)
		d.Partial = true
	default:
		u.fail(w, r, err)
		return
	}
	if stats != nil {
		hosts := make([]string, 0, len(stats.Total.Hosts))
		for h := range stats.Total.Hosts {
			hosts = append(hosts, h)
		}
		slices.Sort(hosts)
		for _, h := range hosts {
			d.Depot = append(d.Depot, depotRowOf(h, stats.Total.Hosts[h]))
		}
		t := depotRowOf("total", stats.Total.Total)
		d.Total = &t
		for _, rep := range stats.Replicas {
			d.Replicas = append(d.Replicas, depotReplica{Name: rep.Replica, Error: rep.Error})
		}
	}
	u.render(w, r, http.StatusOK, "admin_limits", Page{Title: "Rate limits and depot", Flash: resultText(r, limitsResults), Data: d})
}

// purgeDepot is POST /ui/admin/limits/purge: purgeDepotHttp (System; Spec
// 7.4 "Depot administration") with the field url or host; the other field
// stays empty (an absent key).
func (u *UI) purgeDepot(w http.ResponseWriter, r *http.Request, _ Params) {
	form, err := postForm(r)
	if err != nil {
		u.failForm(w, r, err)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	in := restapi.DepotPurgeInput{URL: strings.TrimSpace(form.Get("url")), Host: strings.TrimSpace(form.Get("host"))}
	if _, err := svc.PurgeDepot(r.Context(), u.principal(r), in); err != nil {
		u.fail(w, r, err)
		return
	}
	seeOther(w, r, limitsPath, "purged")
}
