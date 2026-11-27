package routes

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	conf "github.com/muety/wakapi/config"
	"github.com/muety/wakapi/helpers"
	"github.com/muety/wakapi/middlewares"
	"github.com/muety/wakapi/models"
	"github.com/muety/wakapi/models/view"
	"github.com/muety/wakapi/services"
)

const (
	labelingGroupsPageSize     = 50
	labelingHeartbeatsPageSize = 100
	labelingMaxSuggestions     = 500
)

// LabelingHandler serves a ui to manually assign projects, branches and tags to heartbeats (e.g. ones with unknown project).
// Values set here are recorded as human annotations, so they can later serve as training data for an automated classifier.
type LabelingHandler struct {
	config        *conf.Config
	userSrvc      services.IUserService
	heartbeatSrvc services.IHeartbeatService
	labelingSrvc  services.IHeartbeatAnnotationService
}

func NewLabelingHandler(userService services.IUserService, heartbeatService services.IHeartbeatService, labelingService services.IHeartbeatAnnotationService) *LabelingHandler {
	return &LabelingHandler{
		config:        conf.Get(),
		userSrvc:      userService,
		heartbeatSrvc: heartbeatService,
		labelingSrvc:  labelingService,
	}
}

func (h *LabelingHandler) RegisterRoutes(router chi.Router) {
	r := chi.NewRouter()
	r.Use(
		middlewares.NewWebAuthenticateMiddleware(h.userSrvc).
			WithRedirectTarget(defaultErrorRedirectTarget()).
			WithRedirectErrorMessage("unauthorized").Handler,
	)
	r.Get("/", h.GetIndex)
	r.Post("/", h.PostIndex)
	r.Get("/export", h.GetExport)

	router.Mount("/labeling", r)
}

func (h *LabelingHandler) GetIndex(w http.ResponseWriter, r *http.Request) {
	if h.config.IsDev() {
		loadTemplates()
	}
	vm, status := h.buildViewModel(r)
	w.WriteHeader(status)
	h.render(w, r, vm)
}

func (h *LabelingHandler) PostIndex(w http.ResponseWriter, r *http.Request) {
	if h.config.IsDev() {
		loadTemplates()
	}

	if !isSameOriginRequest(r) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte("cross-origin request denied"))
		return
	}

	if err := r.ParseForm(); err != nil {
		vm, _ := h.buildViewModel(r)
		w.WriteHeader(http.StatusBadRequest)
		h.render(w, r, vm.WithError("missing form values"))
		return
	}

	user := middlewares.GetPrincipal(r)
	filter, err := parseLabelingFilter(r.PostForm, user.TZ())
	if err != nil {
		vm, _ := h.buildViewModel(r)
		w.WriteHeader(http.StatusBadRequest)
		h.render(w, r, vm.WithError(err.Error()))
		return
	}

	req := &models.LabelingRequest{
		Filter:     filter,
		All:        r.PostForm.Get("scope") == "all",
		Project:    r.PostForm.Get("set_project"),
		Branch:     r.PostForm.Get("set_branch"),
		Category:   r.PostForm.Get("set_category"),
		Tags:       models.ParseTags(r.PostForm.Get("add_tags")),
		RemoveTags: models.ParseTags(r.PostForm.Get("remove_tags")),
	}
	for _, id := range r.PostForm["ids"] {
		if v, err := strconv.ParseUint(id, 10, 64); err == nil {
			req.Ids = append(req.Ids, v)
		}
	}
	for _, g := range r.PostForm["groups"] {
		if k, err := models.DecodeLabelingGroupKey(g); err == nil {
			req.Groups = append(req.Groups, k)
		}
	}

	var (
		result *models.LabelingResult
		msg    string
	)
	switch r.PostForm.Get("action") {
	case "apply":
		result, err = h.labelingSrvc.Apply(user, req)
		if err == nil {
			msg = fmt.Sprintf("labeled %d heartbeat(s)", result.Affected)
		}
	case "revert":
		result, err = h.labelingSrvc.Revert(user, req)
		if err == nil {
			msg = fmt.Sprintf("removed labels from %d heartbeat(s)", result.Affected)
		}
	default:
		err = errors.New("unknown action")
	}

	vm, status := h.buildViewModel(r)
	if err != nil {
		conf.Log().Request(r).Warn("failed to label heartbeats", "user", user.ID, "error", err)
		w.WriteHeader(http.StatusBadRequest)
		h.render(w, r, vm.WithError(err.Error()))
		return
	}
	if result.Affected == 0 {
		msg = "no matching heartbeats, nothing changed"
	} else if !result.MinTime.IsZero() {
		msg += ", statistics will be recomputed"
	}
	w.WriteHeader(status)
	h.render(w, r, vm.WithSuccess(msg))
}

// GetExport streams all human-labeled heartbeats as JSON lines (one training example per line)
func (h *LabelingHandler) GetExport(w http.ResponseWriter, r *http.Request) {
	user := middlewares.GetPrincipal(r)

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"wakapi_labels_%s_%s.jsonl\"", user.ID, time.Now().Format("20060102")))

	enc := json.NewEncoder(w)
	if err := h.labelingSrvc.Export(user, func(item *models.LabeledHeartbeatExport) error {
		return enc.Encode(item)
	}); err != nil {
		conf.Log().Request(r).Error("failed to export labeled heartbeats", "user", user.ID, "error", err)
	}
}

func (h *LabelingHandler) render(w http.ResponseWriter, r *http.Request, vm *view.LabelingViewModel) {
	if err := templates[conf.LabelingTemplate].Execute(w, vm); err != nil {
		conf.Log().Request(r).Error("failed to render labeling page", "error", err)
	}
}

func (h *LabelingHandler) buildViewModel(r *http.Request) (*view.LabelingViewModel, int) {
	user := middlewares.GetPrincipal(r)

	vm := &view.LabelingViewModel{
		SharedLoggedInViewModel: view.SharedLoggedInViewModel{
			SharedViewModel: view.NewSharedViewModel(h.config, nil),
			User:            user,
		},
	}

	// GET: filter from query, POST: filter from form (so the page reflects what was just acted upon)
	values := r.URL.Query()
	if r.Method == http.MethodPost && r.PostForm != nil {
		values = r.PostForm
	}

	filter, err := parseLabelingFilter(values, user.TZ())
	if err != nil {
		filter = (&models.LabelingFilter{}).Normalize()
		vm.SetError(err.Error())
	}
	vm.Filter = filter
	vm.FromParam, vm.ToParam = values.Get("from"), values.Get("to")

	vm.Page = 1
	if p, err := strconv.Atoi(values.Get("page")); err == nil && p > 0 {
		vm.Page = p
	}

	criticalErr := func(err error) (*view.LabelingViewModel, int) {
		conf.Log().Request(r).Error("failed to build labeling view", "user", user.ID, "error", err)
		vm.SetError(criticalError)
		return vm, http.StatusInternalServerError
	}

	if g := values.Get("group"); g != "" {
		key, err := models.DecodeLabelingGroupKey(g)
		if err != nil {
			vm.SetError("invalid group")
			return vm, http.StatusBadRequest
		}
		vm.GroupKey = g
		vm.Group = &models.LabelingGroup{Type: key.Type, Editor: key.Editor, Entity: key.Entity}
		vm.PageSize = labelingHeartbeatsPageSize
		if vm.Heartbeats, err = h.labelingSrvc.GetHeartbeats(user, filter, &key, vm.PageSize, (vm.Page-1)*vm.PageSize); err != nil {
			return criticalErr(err)
		}
	} else {
		vm.PageSize = labelingGroupsPageSize
		if vm.Groups, err = h.labelingSrvc.GetGroups(user, filter, vm.PageSize, (vm.Page-1)*vm.PageSize); err != nil {
			return criticalErr(err)
		}
	}

	if vm.MatchCount, err = h.labelingSrvc.Count(user, filter); err != nil {
		return criticalErr(err)
	}
	if vm.LabeledCount, err = h.labelingSrvc.CountLabeled(user); err != nil {
		return criticalErr(err)
	}
	if vm.Tags, err = h.labelingSrvc.GetTags(user); err != nil {
		return criticalErr(err)
	}

	vm.Projects = h.suggestions(models.SummaryProject, user)
	vm.Branches = h.suggestions(models.SummaryBranch, user)
	vm.Editors = h.suggestions(models.SummaryEditor, user)
	vm.Categories = mergeSorted(models.WakatimeCategories, h.suggestions(models.SummaryCategory, user))

	return vm, http.StatusOK
}

func (h *LabelingHandler) suggestions(entityType uint8, user *models.User) []string {
	values, err := h.heartbeatSrvc.GetEntitySetByUser(entityType, user.ID)
	if err != nil {
		return []string{}
	}
	result := make([]string, 0, len(values))
	for _, v := range values {
		if v != "" {
			result = append(result, v)
		}
	}
	sort.Slice(result, func(i, j int) bool { return strings.ToLower(result[i]) < strings.ToLower(result[j]) })
	if len(result) > labelingMaxSuggestions {
		result = result[:labelingMaxSuggestions]
	}
	return result
}

func parseLabelingFilter(values url.Values, tz *time.Location) (*models.LabelingFilter, error) {
	f := &models.LabelingFilter{
		Missing:  values.Get("missing"),
		Labeled:  values.Get("labeled"),
		Type:     values.Get("type"),
		Editor:   values.Get("editor"),
		Project:  values.Get("project"),
		Category: values.Get("category"),
		Tag:      values.Get("tag"),
		Query:    values.Get("q"),
	}
	if from := values.Get("from"); from != "" {
		t, err := helpers.ParseDateTimeTZ(from, tz)
		if err != nil {
			return nil, errors.New("invalid 'from' date")
		}
		f.From = t
	}
	if to := values.Get("to"); to != "" {
		t, err := helpers.ParseDateTimeTZ(to, tz)
		if err != nil {
			return nil, errors.New("invalid 'to' date")
		}
		f.To = t.AddDate(0, 0, 1) // inclusive end date
	}
	return f.Normalize(), nil
}

func mergeSorted(a, b []string) []string {
	seen := make(map[string]bool)
	result := make([]string, 0, len(a)+len(b))
	for _, v := range append(append([]string{}, a...), b...) {
		if v != "" && !seen[v] {
			seen[v] = true
			result = append(result, v)
		}
	}
	sort.Strings(result)
	return result
}

// isSameOriginRequest is a lightweight csrf mitigation for state-changing form posts: browsers send an Origin (or at least a Referer) header
// with POST requests, which must point to the host serving the request
func isSameOriginRequest(r *http.Request) bool {
	source := r.Header.Get("Origin")
	if source == "" || source == "null" {
		source = r.Header.Get("Referer")
	}
	if source == "" {
		return false
	}
	u, err := url.Parse(source)
	if err != nil {
		return false
	}
	host := r.Host
	if fwd := r.Header.Get("X-Forwarded-Host"); fwd != "" {
		host = fwd
	}
	return strings.EqualFold(u.Host, host)
}
