package routes

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestIsSameOriginRequest(t *testing.T) {
	cases := []struct {
		name    string
		host    string
		headers map[string]string
		want    bool
	}{
		{"same origin", "wakapi.t4mr.com", map[string]string{"Origin": "https://wakapi.t4mr.com"}, true},
		{"referer fallback", "wakapi.t4mr.com", map[string]string{"Referer": "https://wakapi.t4mr.com/labeling?missing=project"}, true},
		{"forwarded host", "localhost:3000", map[string]string{"Origin": "https://wakapi.t4mr.com", "X-Forwarded-Host": "wakapi.t4mr.com"}, true},
		{"cross origin", "wakapi.t4mr.com", map[string]string{"Origin": "https://evil.example"}, false},
		{"lookalike origin", "wakapi.t4mr.com", map[string]string{"Origin": "https://wakapi.t4mr.com.evil.example"}, false},
		{"no headers", "wakapi.t4mr.com", map[string]string{}, false},
		{"null origin without referer", "wakapi.t4mr.com", map[string]string{"Origin": "null"}, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://"+c.host+"/labeling", nil)
			r.Host = c.host
			for k, v := range c.headers {
				r.Header.Set(k, v)
			}
			assert.Equal(t, c.want, isSameOriginRequest(r))
		})
	}
}

func TestParseLabelingFilter(t *testing.T) {
	tz, _ := time.LoadLocation("Europe/Istanbul")

	f, err := parseLabelingFilter(url.Values{"missing": {"branch"}, "from": {"2026-11-01"}, "to": {"2026-11-02"}, "editor": {"Telegram"}}, tz)
	assert.NoError(t, err)
	assert.Equal(t, "branch", f.Missing)
	assert.Equal(t, "Telegram", f.Editor)
	assert.Equal(t, time.Date(2026, 11, 1, 0, 0, 0, 0, tz), f.From)
	assert.Equal(t, time.Date(2026, 11, 3, 0, 0, 0, 0, tz), f.To, "end date is inclusive")

	f, err = parseLabelingFilter(url.Values{}, tz)
	assert.NoError(t, err)
	assert.Equal(t, "project", f.Missing)
	assert.Equal(t, "no", f.Labeled)
	assert.True(t, f.From.IsZero())

	_, err = parseLabelingFilter(url.Values{"from": {"yesterday"}}, tz)
	assert.Error(t, err)
}
