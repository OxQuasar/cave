package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/OxQuasar/cave/internal/store"
)

const directPath = "/api/messages"

func (a *app) registerDirectMessages(mux *http.ServeMux) {
	mux.HandleFunc("GET "+directPath, a.directRoute(a.directInbox))
	mux.HandleFunc("GET "+directPath+"/search", a.directRoute(a.directSearch))
	mux.HandleFunc("GET "+directPath+"/{peerID}", a.directRoute(a.directConversation))
	mux.HandleFunc("POST "+directPath+"/{peerID}", a.directRoute(a.directSend))
	mux.HandleFunc("POST "+directPath+"/{peerID}/read", a.directRoute(a.directRead))
}

// A tab rendered for one member must not start sending or reading as another
// member if the browser's session cookie changes in a different tab.
func (a *app) directRoute(h userHandler) http.HandlerFunc {
	return a.withUser(func(w http.ResponseWriter, r *http.Request, u store.User) {
		if u.ID == "" || r.Header.Get("X-Cave-Message-User") != u.ID {
			http.Error(w, requestLanguage(r).T("Sign in and reload to use Messages.", "请登录并重新载入以使用私信。"), http.StatusUnauthorized)
			return
		}
		if !u.Approved {
			a.directError(w, r, store.ErrForbidden)
			return
		}
		h(w, r, u)
	})
}

func directJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(data)
}

func (a *app) directError(w http.ResponseWriter, r *http.Request, err error) {
	lang := requestLanguage(r)
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, lang.T("Member not found.", "找不到该成员。"), http.StatusNotFound)
	case errors.Is(err, store.ErrForbidden):
		http.Error(w, lang.T("Cave membership is required.", "此操作仅限 Cave 成员。"), http.StatusForbidden)
	case errors.Is(err, store.ErrDirectMessageRate):
		http.Error(w, lang.T("You’re sending messages too quickly. Wait a minute and try again.", "发送消息过快。请稍等一分钟再试。"), http.StatusTooManyRequests)
	default:
		a.config.Log.Error("direct message request failed", "route", r.Pattern, "error", err)
		http.Error(w, lang.T("Messages are unavailable right now.", "消息暂不可用。"), http.StatusInternalServerError)
	}
}

func (a *app) directInbox(w http.ResponseWriter, r *http.Request, u store.User) {
	peers, err := a.store.MessageInbox(r.Context(), u.ID)
	if err != nil {
		a.directError(w, r, err)
		return
	}
	unread, err := a.store.UnreadDirectMessages(r.Context(), u.ID)
	if err != nil {
		a.directError(w, r, err)
		return
	}
	directJSON(w, struct {
		Peers  []store.MessagePeer `json:"peers"`
		Unread int                 `json:"unread"`
	}{peers, unread})
}

func (a *app) directSearch(w http.ResponseWriter, r *http.Request, u store.User) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if !validText(q, 64) {
		directJSON(w, []store.MessagePeer{})
		return
	}
	peers, err := a.store.SearchMessagePeers(r.Context(), u.ID, q)
	if err != nil {
		a.directError(w, r, err)
		return
	}
	directJSON(w, peers)
}

func directPeerID(r *http.Request, u store.User) (string, error) {
	peer := r.PathValue("peerID")
	if !revisionID(peer) || peer == u.ID {
		return "", store.ErrNotFound
	}
	return peer, nil
}

func (a *app) directConversation(w http.ResponseWriter, r *http.Request, u store.User) {
	peerID, err := directPeerID(r, u)
	var peer store.Profile
	if err == nil {
		peer, err = a.store.PublicProfile(r.Context(), peerID)
	}
	if err != nil {
		a.directError(w, r, err)
		return
	}
	var before int64
	if cursor := r.URL.Query().Get("before"); cursor != "" {
		before, err = strconv.ParseInt(cursor, 10, 64)
		if err != nil || before <= 0 {
			http.Error(w, "Invalid message cursor", http.StatusBadRequest)
			return
		}
	}
	messages, more, err := a.store.DirectMessages(r.Context(), u.ID, peerID, before)
	if err != nil {
		a.directError(w, r, err)
		return
	}
	directJSON(w, struct {
		Peer     store.MessagePeer     `json:"peer"`
		Messages []store.DirectMessage `json:"messages"`
		More     bool                  `json:"more"`
	}{store.MessagePeer{ID: peer.ID, Alias: peer.DisplayAlias()}, messages, more})
}

func (a *app) directSend(w http.ResponseWriter, r *http.Request, u store.User) {
	peerID, err := directPeerID(r, u)
	if err != nil {
		a.directError(w, r, err)
		return
	}
	if !readForm(w, r) {
		http.Error(w, "Invalid message form", http.StatusBadRequest)
		return
	}
	body := strings.TrimSpace(r.PostForm.Get("body"))
	if !validText(body, 2000) {
		http.Error(w, requestLanguage(r).T("Enter a message of up to 2000 characters.", "请输入不超过 2000 个字符的消息。"), http.StatusBadRequest)
		return
	}
	if err := a.store.SendDirectMessage(r.Context(), u.ID, peerID, body); err != nil {
		a.directError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) directRead(w http.ResponseWriter, r *http.Request, u store.User) {
	peerID, err := directPeerID(r, u)
	if err != nil {
		a.directError(w, r, err)
		return
	}
	if !readForm(w, r) {
		http.Error(w, "Invalid message form", http.StatusBadRequest)
		return
	}
	rawIDs := r.PostForm["id"]
	if len(rawIDs) == 0 || len(rawIDs) > store.DirectMessagePageSize {
		http.Error(w, "Invalid message IDs", http.StatusBadRequest)
		return
	}
	ids := make([]int64, 0, len(rawIDs))
	for _, raw := range rawIDs {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			http.Error(w, "Invalid message IDs", http.StatusBadRequest)
			return
		}
		ids = append(ids, id)
	}
	if err := a.store.ReadDirectMessages(r.Context(), u.ID, peerID, ids); err != nil {
		a.directError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
