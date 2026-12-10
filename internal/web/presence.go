package web

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func (a *app) registerPresence(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/presence", a.route(true, a.recordPresence))
	mux.HandleFunc("GET "+adminPath+"/online", a.rootRoute(a.onlineMembers))
}

func (a *app) recordPresence(w http.ResponseWriter, r *http.Request, u store.User) {
	// A visible tab may still be showing a different member's old page if
	// someone switched accounts in another tab of the same browser.
	if r.Header.Get("X-Cave-Presence-User") != u.ID {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	session := requestSession(r)
	if err := a.store.RecordPresence(r.Context(), session.hash[:], time.Now().UTC()); err != nil {
		a.config.Log.Error("record member presence", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) onlineMembers(w http.ResponseWriter, r *http.Request, _ store.User) {
	count, err := a.store.OnlineMembers(r.Context(), time.Now().UTC())
	if err != nil {
		a.config.Log.Error("count online members", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Count int `json:"count"`
	}{count})
}
