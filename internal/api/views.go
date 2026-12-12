package api

// Team views (docs/views.md): a named list page with its filters, sort and
// columns (the page path plus its URL query), saved for the whole team. Any
// signed-in user can save one; its owner or an admin can delete it. They are
// kept like saved change plans: one small JSON document in a ConfigMap
// (<release>-views), a file next to the Settings overlay, or memory in the
// browser demo. The personal "My lists" pins stay in the browser.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// SavedView is one team view.
type SavedView struct {
	ID    string
	Name  string
	Path  string // the UI page, "/vms"
	Query string // its URL query without "?", "sort=-lat&vc=vc01"
	By    string
	Saved time.Time
	// Watch: SANset counts the list every 15 minutes and keeps what joined
	// or left (docs/ai-duty.md); Seen is the last count.
	Watch bool       `json:",omitempty"`
	Seen  *WatchSeen `json:",omitempty"`
}

// ViewBook keeps team views in one JSON document shared by every api replica.
type ViewBook struct {
	Store SettingsStore
	// Seed fills an empty book once (the demo's sample views).
	Seed func() []SavedView
	mu   sync.Mutex
	seed sync.Once
}

const (
	maxViews        = 500
	maxViewName     = 80
	maxViewPath     = 200
	maxViewQuery    = 2000
	maxViewDocBytes = 900 << 10 // a ConfigMap holds 1 MB
)

// viewPath is a SANset page: one leading slash, plain segments, no scheme or "//".
var viewPath = regexp.MustCompile(`^/[a-z0-9-]+(/[A-Za-z0-9._~:-]+)*$`)

type viewDoc struct {
	Views []SavedView `json:"views"`
}

func (b *ViewBook) load(ctx context.Context) ([]SavedView, string, error) {
	b.seed.Do(func() {
		if b.Seed == nil {
			return
		}
		if data, ver, err := b.Store.Read(ctx); err == nil && len(strings.TrimSpace(string(data))) == 0 {
			doc, _ := json.Marshal(viewDoc{Views: b.Seed()})
			_, _ = b.Store.Write(ctx, doc, ver)
		}
	})
	data, ver, err := b.Store.Read(ctx)
	if err != nil {
		return nil, "", err
	}
	var doc viewDoc
	if len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, "", fmt.Errorf("team views (%s): %w", b.Store.Where(), err)
		}
	}
	return doc.Views, ver, nil
}

// update changes the views, retrying when another replica saved in between.
// Newest first; past maxViews the oldest go.
func (b *ViewBook) update(ctx context.Context, fn func([]SavedView) ([]SavedView, error)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for try := 0; ; try++ {
		views, ver, err := b.load(ctx)
		if err != nil {
			return err
		}
		views, err = fn(views)
		if err != nil {
			return err
		}
		sort.SliceStable(views, func(i, j int) bool { return views[i].Saved.After(views[j].Saved) })
		if len(views) > maxViews {
			views = views[:maxViews]
		}
		doc, _ := json.Marshal(viewDoc{Views: views})
		for len(doc) > maxViewDocBytes && len(views) > 1 {
			views = views[:len(views)-1]
			doc, _ = json.Marshal(viewDoc{Views: views})
		}
		if _, err = b.Store.Write(ctx, doc, ver); err == nil || !errors.Is(err, ErrSettingsConflict) || try == 3 {
			return err
		}
	}
}

// ViewRow is a team view as the list shows it.
type ViewRow struct {
	SavedView
	Open      string // Path?Query: the link
	CanDelete bool
}

// viewInput checks a view to save; the error is for the screen.
func viewInput(name, path, query string) (SavedView, error) {
	name = strings.Join(strings.Fields(name), " ")
	query = strings.TrimPrefix(strings.TrimSpace(query), "?")
	switch {
	case name == "":
		return SavedView{}, errors.New("give the view a name")
	case len([]rune(name)) > maxViewName:
		return SavedView{}, fmt.Errorf("a name is at most %d characters", maxViewName)
	case strings.IndexFunc(name, unicode.IsControl) >= 0:
		return SavedView{}, errors.New("the name has a control character")
	case len(path) > maxViewPath || !viewPath.MatchString(path) || strings.Contains(path, "/.") || strings.Contains(path, "%"):
		return SavedView{}, errors.New("the page must be a SANset page such as /vms")
	case len(query) > maxViewQuery:
		return SavedView{}, fmt.Errorf("the filters are too long (at most %d characters)", maxViewQuery)
	}
	if _, err := url.ParseQuery(query); err != nil {
		return SavedView{}, errors.New("the filters do not parse as a URL query")
	}
	return SavedView{Name: name, Path: path, Query: query}, nil
}

// viewUser is who saves or deletes a view, and whether they may delete
// anyone's view (admins, and everyone in the demo or without sign-in).
func (s *Server) viewUser(r *http.Request) (user string, admin, signedIn bool) {
	if s.Auth != nil && s.Auth.On() {
		if ses, ok := s.Auth.Session(r); ok {
			return ses.User, ses.Admin || (s.Settings != nil && s.Settings.Demo), true
		}
		return "", false, false
	}
	// Sign-in is always wired but may be off: then everyone saves, as the comment above says.
	return s.requestUser(r), true, true
}

func viewRows(views []SavedView, path, user string, admin bool) []ViewRow {
	rows := make([]ViewRow, 0, len(views))
	for _, v := range views {
		if path != "" && v.Path != path {
			continue
		}
		open := v.Path
		if v.Query != "" {
			open += "?" + v.Query
		}
		rows = append(rows, ViewRow{SavedView: v, Open: open, CanDelete: admin || (user != "" && v.By == user)})
	}
	slices.SortStableFunc(rows, func(a, b ViewRow) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return rows
}

func (s *Server) viewRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/views", func(w http.ResponseWriter, r *http.Request) {
		if s.Views == nil {
			writeJSON(w, map[string]any{"Views": []ViewRow{}, "Off": "Team views are off here (no Settings store)."})
			return
		}
		views, _, err := s.Views.load(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		user, admin, _ := s.viewUser(r)
		path := r.URL.Query().Get("path")
		writeJSON(w, map[string]any{"Views": viewRows(views, path, user, admin), "Total": len(views), "Max": maxViews, "Where": s.Views.Store.Where()})
	})
	mux.HandleFunc("POST /api/views", func(w http.ResponseWriter, r *http.Request) {
		if s.Views == nil {
			writeErr(w, http.StatusNotFound, errors.New("team views are off here"))
			return
		}
		user, _, ok := s.viewUser(r)
		if !ok {
			writeErr(w, http.StatusUnauthorized, errors.New("sign in to save a team view"))
			return
		}
		var in struct {
			Name, Path, Query string
			Watch             bool
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, errors.New("send {Name, Path, Query}"))
			return
		}
		v, err := viewInput(in.Name, in.Path, in.Query)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if in.Watch {
			if _, _, ok := watchAPI(v); !ok {
				writeErr(w, http.StatusBadRequest, errWatchable)
				return
			}
			v.Watch = true
		}
		v.ID, v.By, v.Saved = newPlanID(), user, time.Now().UTC()
		// The same name on the same page by the same person replaces it.
		err = s.Views.update(r.Context(), func(vs []SavedView) ([]SavedView, error) {
			vs = slices.DeleteFunc(vs, func(o SavedView) bool {
				return o.By == user && o.Path == v.Path && strings.EqualFold(o.Name, v.Name)
			})
			return append(vs, v), nil
		})
		if err != nil {
			slog.Error("save team view", "err", err)
			writeErr(w, http.StatusInternalServerError, fmt.Errorf("could not save: %v", err))
			return
		}
		slog.Info("team view saved", "name", v.Name, "path", v.Path, "user", user)
		writeJSON(w, map[string]any{"View": v})
	})
	mux.HandleFunc("DELETE /api/views/{id}", func(w http.ResponseWriter, r *http.Request) {
		if s.Views == nil {
			writeErr(w, http.StatusNotFound, errors.New("team views are off here"))
			return
		}
		user, admin, ok := s.viewUser(r)
		if !ok {
			writeErr(w, http.StatusUnauthorized, errors.New("sign in to delete a team view"))
			return
		}
		id := r.PathValue("id")
		var found, denied bool
		err := s.Views.update(r.Context(), func(vs []SavedView) ([]SavedView, error) {
			i := slices.IndexFunc(vs, func(v SavedView) bool { return v.ID == id })
			if i < 0 {
				return vs, nil
			}
			found = true
			if !admin && vs[i].By != user {
				denied = true
				return vs, errViewDenied
			}
			return slices.Delete(vs, i, i+1), nil
		})
		switch {
		case denied:
			writeErr(w, http.StatusForbidden, errViewDenied)
		case err != nil:
			writeErr(w, http.StatusInternalServerError, err)
		case !found:
			writeErr(w, http.StatusNotFound, errors.New("no such view"))
		default:
			slog.Info("team view deleted", "id", id, "user", user)
			writeJSON(w, map[string]bool{"OK": true})
		}
	})
}

var errViewDenied = errors.New("only the person who saved this view or an admin can delete it")
