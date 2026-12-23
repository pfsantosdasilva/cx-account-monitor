package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/incidents"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/readmodel"
)

// ReadModel gives the snapshot behind the public read endpoints.
type ReadModel interface {
	Snapshot(ctx context.Context) (*readmodel.Snapshot, error)
}

type snapshotHead struct {
	GeneratedAt time.Time `json:"generated_at"`
	Truncated   bool      `json:"truncated"`
}

// getAccounts needs no token: the data is synthetic and public.
func (a *api) getAccounts(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "This endpoint takes no parameters")
		return
	}
	if s := a.snapshot(w, r); s != nil {
		writeJSON(w, http.StatusOK, struct {
			snapshotHead
			Accounts []readmodel.Account `json:"accounts"`
		}{snapshotHead{s.GeneratedAt, s.Truncated}, s.Accounts})
	}
}

// getIncidents needs no token either.
func (a *api) getIncidents(w http.ResponseWriter, r *http.Request) {
	status, ok := statusFilter(r.URL.RawQuery)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "The only parameter is status, which is open or resolved")
		return
	}
	s := a.snapshot(w, r)
	if s == nil {
		return
	}
	list := []readmodel.Incident{}
	for _, i := range s.Incidents {
		if status == "" || i.Status == status {
			list = append(list, i)
		}
	}
	writeJSON(w, http.StatusOK, struct {
		snapshotHead
		Incidents []readmodel.Incident `json:"incidents"`
	}{snapshotHead{s.GeneratedAt, s.Truncated}, list})
}

// statusFilter reads the query of /v1/incidents; empty means every status.
func statusFilter(raw string) (status string, ok bool) {
	query, err := url.ParseQuery(raw)
	if err != nil {
		return "", false
	}
	for name, values := range query {
		if name != "status" || len(values) != 1 ||
			(values[0] != string(incidents.Open) && values[0] != string(incidents.Resolved)) {
			return "", false
		}
		status = values[0]
	}
	return status, true
}

// snapshot writes the 503 itself and returns nil when there is none. The cause
// is logged by the read model, never sent.
func (a *api) snapshot(w http.ResponseWriter, r *http.Request) *readmodel.Snapshot {
	s, err := a.opts.ReadModel.Snapshot(r.Context())
	if err != nil {
		w.Header().Set("Retry-After", retryAfterSeconds)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "retry later")
		return nil
	}
	return s
}
