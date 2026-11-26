package v1

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/duke-git/lancet/v2/datetime"
	"github.com/go-chi/chi/v5"

	conf "github.com/muety/wakapi/config"
	"github.com/muety/wakapi/helpers"
	"github.com/muety/wakapi/middlewares"
	"github.com/muety/wakapi/models"
	wakatime "github.com/muety/wakapi/models/compat/wakatime/v1"
	routeutils "github.com/muety/wakapi/routes/utils"
	"github.com/muety/wakapi/services"
)

// durationSliceKeys maps WakaTime's slice_by values (plus Wakapi-only "branch" and "ai_model") to summary types.
// WakaTime's "dependencies" is not supported, because Wakapi doesn't track dependencies.
var durationSliceKeys = map[string]uint8{
	"project":  models.SummaryProject,
	"entity":   models.SummaryEntity,
	"language": models.SummaryLanguage,
	"os":       models.SummaryOS,
	"editor":   models.SummaryEditor,
	"category": models.SummaryCategory,
	"machine":  models.SummaryMachine,
	"branch":   models.SummaryBranch,
	"ai_model": models.SummaryAiModel,
}

// contiguityTolerance is the max. gap between two durations of the same slice key to still be considered one continuous duration.
// Wakapi extends a duration up to the start of the next one whenever heartbeats are less than the timeout apart, so
// continuous activity yields exactly adjacent durations, while idle gaps (>= timeout) or filtered-out activity leave a gap.
const contiguityTolerance = time.Second

type DurationsHandler struct {
	userSrvc     services.IUserService
	durationSrvc services.IDurationService
}

func NewDurationsHandler(userService services.IUserService, durationService services.IDurationService) *DurationsHandler {
	return &DurationsHandler{
		userSrvc:     userService,
		durationSrvc: durationService,
	}
}

func (h *DurationsHandler) RegisterRoutes(router chi.Router) {
	router.Group(func(r chi.Router) {
		r.Use(middlewares.NewApiAuthenticateMiddleware(h.userSrvc).Handler)
		r.Get("/compat/wakatime/v1/users/{user}/durations", h.Get)
	})
}

// @Summary Retrieve WakaTime-compatible durations of a user for a given day
// @Description Mimics https://wakatime.com/developers#durations. Durations are heartbeats joined together when less than the keystroke timeout apart.
// @Description Not supported: slice_by=dependencies, writes_only=true and the per-duration AI aggregates (ai_additions, ai_model_costs, ...).
// @Description Additionally supports slice_by=branch and slice_by=ai_model.
// @ID get-wakatime-durations
// @Tags wakatime
// @Produce json
// @Param user path string true "User ID to fetch data for (or 'current')"
// @Param date query string true "Requested day (e.g. '2026-11-26'); durations from 12am until 11:59pm in the given timezone"
// @Param project query string false "Only show durations for this project"
// @Param branches query string false "Only show durations for these branches (comma-separated)"
// @Param timeout query int false "Keystroke timeout in minutes used to join heartbeats (1-60, defaults to the user's setting)"
// @Param writes_only query bool false "Not supported, only 'false' is accepted"
// @Param timezone query string false "IANA timezone for the given date (defaults to the user's timezone)"
// @Param slice_by query string false "Primary key to slice durations by" Enums(project, entity, language, os, editor, category, machine, branch, ai_model) default(project)
// @Security ApiKeyAuth
// @Success 200 {object} v1.DurationsViewModel
// @Failure 400 {string} string "bad request"
// @Router /compat/wakatime/v1/users/{user}/durations [get]
func (h *DurationsHandler) Get(w http.ResponseWriter, r *http.Request) {
	user, err := routeutils.CheckEffectiveUser(w, r, h.userSrvc, "current")
	if err != nil {
		return // response was already sent by util function
	}

	params := r.URL.Query()
	badRequest := func(msg string) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(msg))
	}

	// timezone
	tz := user.TZ()
	if tzParam := params.Get("timezone"); tzParam != "" {
		if tz, err = time.LoadLocation(tzParam); err != nil {
			badRequest("bad timezone")
			return
		}
	}

	// date (required), WakaTime clients commonly send relative dates (e.g. wakatime_exporter uses date=today)
	dateParam := strings.ToLower(params.Get("date"))
	if dateParam == "" {
		badRequest("missing date")
		return
	}
	var date time.Time
	switch dateParam {
	case "today":
		date = time.Now().In(tz)
	case "yesterday":
		date = time.Now().In(tz).AddDate(0, 0, -1)
	default:
		if date, err = helpers.ParseDateTimeTZ(dateParam, tz); err != nil {
			badRequest("bad date")
			return
		}
	}
	from, to := datetime.BeginOfDay(date.In(tz)), datetime.EndOfDay(date.In(tz))

	// slice_by
	sliceBy := strings.ToLower(params.Get("slice_by"))
	if sliceBy == "" {
		sliceBy = "project"
	}
	sliceType, ok := durationSliceKeys[sliceBy]
	if !ok {
		badRequest("unsupported slice_by")
		return
	}

	// timeout (minutes)
	timeout := user.HeartbeatsTimeout()
	var customTimeout *time.Duration
	if timeoutParam := params.Get("timeout"); timeoutParam != "" {
		minutes, err := strconv.Atoi(timeoutParam)
		t := time.Duration(minutes) * time.Minute
		if err != nil || t < models.MinHeartbeatsTimeout || t > models.MaxHeartbeatsTimeout {
			badRequest("bad timeout, must be an integer number of minutes between 1 and 60")
			return
		}
		timeout, customTimeout = t, &t
	}

	// writes_only
	if writesOnlyParam := params.Get("writes_only"); writesOnlyParam != "" {
		if writesOnly, err := strconv.ParseBool(writesOnlyParam); err != nil || writesOnly {
			badRequest("writes_only is not supported")
			return
		}
	}

	// project, branches
	var filters *models.Filters
	if project := params.Get("project"); project != "" {
		filters = models.NewFiltersWith(models.SummaryProject, project)
	}
	if sliceType == models.SummaryEntity {
		// by default, durations are computed regardless of entities (keeping only the most prominent file per duration), so request entity-level durations explicitly
		if filters == nil {
			filters = &models.Filters{}
		}
		filters.EntityDetails = true
	}
	branches := splitCsv(params.Get("branches"))

	durations, err := h.durationSrvc.Get(from, to, user, filters, customTimeout, false)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(conf.ErrInternalServerError))
		conf.Log().Request(r).Error("failed to retrieve durations", "error", err)
		return
	}

	if len(branches) > 0 {
		filtered := make(models.Durations, 0, len(durations))
		for _, d := range durations {
			if models.OrFilter(branches).MatchAny(d.Branch) {
				filtered = append(filtered, d)
			}
		}
		durations = filtered
	}

	vm := &wakatime.DurationsViewModel{
		Data:     sliceDurations(durations.Sorted(), sliceBy, sliceType, from, to),
		Start:    from.UTC().Format(time.RFC3339),
		End:      to.UTC().Format(time.RFC3339),
		Timezone: tz.String(),
		Timeout:  int(timeout / time.Minute),
	}
	helpers.RespondJSON(w, r, http.StatusOK, vm)
}

// sliceDurations merges time-sorted durations into continuous spans per slice key (WakaTime semantics: a new duration
// starts whenever the slice key changes or there is an idle gap) and clips them to [from, to].
func sliceDurations(durations models.Durations, sliceBy string, sliceType uint8, from, to time.Time) []*wakatime.DurationEntry {
	type span struct {
		key        string
		start, end time.Time
	}

	spans := make([]*span, 0, len(durations))
	for _, d := range durations {
		key := d.GetKey(sliceType)
		start, end := d.Time.T(), d.TimeEnd()

		if n := len(spans); n > 0 {
			last := spans[n-1]
			if last.key == key && start.Sub(last.end) < contiguityTolerance {
				if end.After(last.end) {
					last.end = end
				}
				continue
			}
		}
		spans = append(spans, &span{key: key, start: start, end: end})
	}

	entries := make([]*wakatime.DurationEntry, 0, len(spans))
	for _, s := range spans {
		start, end := s.start, s.end
		if start.Before(from) {
			start = from
		}
		if end.After(to) {
			end = to
		}
		if end.Before(start) {
			continue
		}
		entries = append(entries, wakatime.NewDurationEntry(sliceBy, s.key, start, end.Sub(start)))
	}
	return entries
}

func splitCsv(s string) []string {
	result := make([]string, 0)
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			result = append(result, part)
		}
	}
	return result
}
