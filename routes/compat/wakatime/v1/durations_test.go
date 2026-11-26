package v1

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"github.com/muety/wakapi/config"
	"github.com/muety/wakapi/middlewares"
	"github.com/muety/wakapi/mocks"
	"github.com/muety/wakapi/models"
)

func durationAt(start time.Time, length time.Duration, project, language, branch string) *models.Duration {
	return &models.Duration{
		UserID:   "AdminUser",
		Time:     models.CustomTime(start),
		Duration: length,
		Project:  project,
		Language: language,
		Branch:   branch,
	}
}

func setupDurationsRouter(t *testing.T) (*chi.Mux, *mocks.DurationServiceMock) {
	config.Set(config.Empty())

	router := chi.NewRouter()
	apiRouter := chi.NewRouter()
	apiRouter.Use(middlewares.NewSharedDataMiddleware())
	router.Mount("/api", apiRouter)

	userServiceMock := new(mocks.UserServiceMock)
	userServiceMock.On("GetUserById", "AdminUser").Return(adminUser, nil)
	userServiceMock.On("GetUserByKey", "admin-user-api-key", false).Return(adminUser, nil)
	userServiceMock.On("GetUserById", "BasicUser").Return(basicUser, nil)
	userServiceMock.On("GetUserByKey", "basic-user-api-key", false).Return(basicUser, nil)

	durationServiceMock := new(mocks.DurationServiceMock)
	NewDurationsHandler(userServiceMock, durationServiceMock).RegisterRoutes(apiRouter)

	return router, durationServiceMock
}

func doDurationsRequest(router http.Handler, user *models.User, userParam, query string) *http.Response {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/compat/wakatime/v1/users/{user}/durations?"+query, nil)
	req = withUrlParam(req, "user", userParam)
	req.Header.Add("Authorization", fmt.Sprintf("Bearer %s", base64.StdEncoding.EncodeToString([]byte(user.ApiKey))))
	router.ServeHTTP(rec, req)
	return rec.Result()
}

type durationsResponse struct {
	Data     []map[string]interface{} `json:"data"`
	Start    string                   `json:"start"`
	End      string                   `json:"end"`
	Timezone string                   `json:"timezone"`
	Timeout  int                      `json:"timeout"`
}

func decodeDurations(t *testing.T, res *http.Response) durationsResponse {
	defer res.Body.Close()
	var body durationsResponse
	data, _ := io.ReadAll(res.Body)
	assert.NoError(t, json.Unmarshal(data, &body), string(data))
	return body
}

func TestDurationsHandler_Get(t *testing.T) {
	adminUser.Location = "UTC"
	day := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	from, to := day, time.Date(2026, 11, 26, 23, 59, 59, 999999999, time.UTC)
	t0 := day.Add(10 * time.Hour)

	durations := models.Durations{
		durationAt(t0, 2*time.Minute, "wakapi", "Go", "master"),                   // 10:00 - 10:02
		durationAt(t0.Add(2*time.Minute), 3*time.Minute, "wakapi", "HTML", "dev"), // 10:02 - 10:05, adjacent, same project
		durationAt(t0.Add(5*time.Minute), 1*time.Minute, "other", "Go", "master"), // 10:05 - 10:06, project switch
		durationAt(t0.Add(30*time.Minute), 0, "other", "Go", "master"),            // 10:30, after idle gap
	}

	t.Run("should merge adjacent durations by project (default slice_by)", func(t *testing.T) {
		router, durationSrvc := setupDurationsRouter(t)
		durationSrvc.On("Get", from, to, adminUser, (*models.Filters)(nil), (*time.Duration)(nil), false).Return(durations, nil)

		res := doDurationsRequest(router, adminUser, "current", "date=2026-11-26")
		assert.Equal(t, http.StatusOK, res.StatusCode)
		body := decodeDurations(t, res)

		assert.Equal(t, "2026-11-26T00:00:00Z", body.Start)
		assert.Equal(t, "2026-11-26T23:59:59Z", body.End)
		assert.Equal(t, "UTC", body.Timezone)
		assert.Equal(t, 10, body.Timeout)
		assert.Len(t, body.Data, 3)

		assert.Equal(t, "wakapi", body.Data[0]["project"])
		assert.Equal(t, float64(t0.Unix()), body.Data[0]["time"])
		assert.Equal(t, 300.0, body.Data[0]["duration"])
		assert.Equal(t, "other", body.Data[1]["project"])
		assert.Equal(t, 60.0, body.Data[1]["duration"])
		assert.Equal(t, "other", body.Data[2]["project"])
		assert.Equal(t, 0.0, body.Data[2]["duration"])
		assert.NotContains(t, body.Data[0], "language")
	})

	t.Run("should slice by language", func(t *testing.T) {
		router, durationSrvc := setupDurationsRouter(t)
		durationSrvc.On("Get", from, to, adminUser, (*models.Filters)(nil), (*time.Duration)(nil), false).Return(durations, nil)

		body := decodeDurations(t, doDurationsRequest(router, adminUser, "current", "date=2026-11-26&slice_by=language"))
		assert.Len(t, body.Data, 4)
		assert.Equal(t, "Go", body.Data[0]["language"])
		assert.Equal(t, 120.0, body.Data[0]["duration"])
		assert.Equal(t, "HTML", body.Data[1]["language"])
		assert.Equal(t, "Go", body.Data[2]["language"])
		assert.NotContains(t, body.Data[0], "project")
	})

	t.Run("should pass project filter and custom timeout to duration service", func(t *testing.T) {
		router, durationSrvc := setupDurationsRouter(t)
		timeout := 15 * time.Minute
		durationSrvc.On("Get", from, to, adminUser, models.NewFiltersWith(models.SummaryProject, "wakapi"), &timeout, false).Return(durations[:2], nil)

		body := decodeDurations(t, doDurationsRequest(router, adminUser, "current", "date=2026-11-26&project=wakapi&timeout=15"))
		assert.Equal(t, 15, body.Timeout)
		assert.Len(t, body.Data, 1)
		durationSrvc.AssertExpectations(t)
	})

	t.Run("should request entity-level durations when slicing by entity", func(t *testing.T) {
		router, durationSrvc := setupDurationsRouter(t)
		durationSrvc.On("Get", from, to, adminUser, &models.Filters{EntityDetails: true}, (*time.Duration)(nil), false).Return(models.Durations{}, nil)

		res := doDurationsRequest(router, adminUser, "current", "date=2026-11-26&slice_by=entity")
		res.Body.Close()
		assert.Equal(t, http.StatusOK, res.StatusCode)
		durationSrvc.AssertExpectations(t)
	})

	t.Run("should filter by branches", func(t *testing.T) {
		router, durationSrvc := setupDurationsRouter(t)
		durationSrvc.On("Get", from, to, adminUser, (*models.Filters)(nil), (*time.Duration)(nil), false).Return(durations, nil)

		body := decodeDurations(t, doDurationsRequest(router, adminUser, "current", "date=2026-11-26&branches=dev,%20feature"))
		assert.Len(t, body.Data, 1)
		assert.Equal(t, "wakapi", body.Data[0]["project"])
		assert.Equal(t, 180.0, body.Data[0]["duration"])
	})

	t.Run("should use timezone param for day boundaries and clip durations", func(t *testing.T) {
		router, durationSrvc := setupDurationsRouter(t)
		berlin, _ := time.LoadLocation("Europe/Berlin")
		bFrom := time.Date(2026, 11, 26, 0, 0, 0, 0, berlin)
		bTo := time.Date(2026, 11, 26, 23, 59, 59, 999999999, berlin)
		straddling := models.Durations{durationAt(bFrom.Add(-time.Minute), 3*time.Minute, "wakapi", "Go", "master")}
		durationSrvc.On("Get", mock.MatchedBy(func(t time.Time) bool { return t.Equal(bFrom) }), mock.MatchedBy(func(t time.Time) bool { return t.Equal(bTo) }), adminUser, (*models.Filters)(nil), (*time.Duration)(nil), false).Return(straddling, nil)

		body := decodeDurations(t, doDurationsRequest(router, adminUser, "current", "date=2026-11-26&timezone=Europe/Berlin"))
		assert.Equal(t, "Europe/Berlin", body.Timezone)
		assert.Equal(t, "2026-11-25T23:00:00Z", body.Start)
		assert.Len(t, body.Data, 1)
		assert.Equal(t, float64(bFrom.Unix()), body.Data[0]["time"])
		assert.Equal(t, 120.0, body.Data[0]["duration"])
	})

	t.Run("should return empty data array when there are no durations", func(t *testing.T) {
		router, durationSrvc := setupDurationsRouter(t)
		durationSrvc.On("Get", from, to, adminUser, (*models.Filters)(nil), (*time.Duration)(nil), false).Return(models.Durations{}, nil)

		res := doDurationsRequest(router, adminUser, "current", "date=2026-11-26")
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		assert.Equal(t, http.StatusOK, res.StatusCode)
		assert.Contains(t, string(data), `"data":[]`)
	})

	t.Run("should accept relative dates", func(t *testing.T) {
		router, durationSrvc := setupDurationsRouter(t)
		durationSrvc.On("Get", mock.Anything, mock.Anything, adminUser, (*models.Filters)(nil), (*time.Duration)(nil), false).Return(models.Durations{}, nil)

		for q, day := range map[string]time.Time{"date=today": time.Now().UTC(), "date=Yesterday": time.Now().UTC().AddDate(0, 0, -1)} {
			body := decodeDurations(t, doDurationsRequest(router, adminUser, "current", q))
			assert.Equal(t, day.Format("2006-01-02")+"T00:00:00Z", body.Start, q)
		}
	})

	t.Run("should reject bad requests", func(t *testing.T) {
		router, _ := setupDurationsRouter(t)
		for _, q := range []string{
			"",
			"date=tomorrow",
			"date=2026-11-26&slice_by=dependencies",
			"date=2026-11-26&timeout=0",
			"date=2026-11-26&timeout=61",
			"date=2026-11-26&timeout=abc",
			"date=2026-11-26&writes_only=true",
			"date=2026-11-26&timezone=Mars/Olympus",
		} {
			res := doDurationsRequest(router, adminUser, "current", q)
			assert.Equal(t, http.StatusBadRequest, res.StatusCode, q)
			res.Body.Close()
		}
	})

	t.Run("should not allow reading other users' durations", func(t *testing.T) {
		router, _ := setupDurationsRouter(t)
		res := doDurationsRequest(router, basicUser, "AdminUser", "date=2026-11-26")
		defer res.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, res.StatusCode)
	})
}
