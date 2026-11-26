package view

import (
	"net/url"
	"strconv"

	"github.com/muety/wakapi/models"
)

type LabelingViewModel struct {
	SharedLoggedInViewModel
	Filter       *models.LabelingFilter
	FromParam    string
	ToParam      string
	Groups       []*models.LabelingGroup
	Group        *models.LabelingGroup // set when drilled down into a single group
	GroupKey     string
	Heartbeats   []*models.LabeledHeartbeat
	MatchCount   int64
	LabeledCount int64
	Projects     []string // suggestions
	Branches     []string // suggestions
	Tags         []string // suggestions
	Editors      []string
	Page         int
	PageSize     int
}

func (s *LabelingViewModel) WithSuccess(m string) *LabelingViewModel {
	s.SetSuccess(m)
	return s
}

func (s *LabelingViewModel) WithError(m string) *LabelingViewModel {
	s.SetError(m)
	return s
}

// Query returns the url-encoded filter state (without page), to be preserved across links and forms
func (s *LabelingViewModel) Query() string {
	q := url.Values{}
	if s.Filter != nil {
		q.Set("missing", s.Filter.Missing)
		q.Set("labeled", s.Filter.Labeled)
		if s.Filter.Type != "" {
			q.Set("type", s.Filter.Type)
		}
		if s.Filter.Editor != "" {
			q.Set("editor", s.Filter.Editor)
		}
		if s.Filter.Query != "" {
			q.Set("q", s.Filter.Query)
		}
	}
	if s.FromParam != "" {
		q.Set("from", s.FromParam)
	}
	if s.ToParam != "" {
		q.Set("to", s.ToParam)
	}
	return q.Encode()
}

// PageUrl returns the url of the given page, keeping filters and group drill-down
func (s *LabelingViewModel) PageUrl(page int) string {
	q, _ := url.ParseQuery(s.Query())
	if s.GroupKey != "" {
		q.Set("group", s.GroupKey)
	}
	q.Set("page", strconv.Itoa(page))
	return "labeling?" + q.Encode()
}

func (s *LabelingViewModel) GroupUrl(g *models.LabelingGroup) string {
	q, _ := url.ParseQuery(s.Query())
	q.Set("group", g.Key().Encode())
	return "labeling?" + q.Encode()
}

func (s *LabelingViewModel) HasNextPage() bool {
	if s.Group != nil {
		return len(s.Heartbeats) >= s.PageSize
	}
	return len(s.Groups) >= s.PageSize
}

func (s *LabelingViewModel) GroupKeyOf(g *models.LabelingGroup) string {
	return g.Key().Encode()
}

func (s *LabelingViewModel) Shorten(str string, n int) string {
	runes := []rune(str)
	if len(runes) <= n {
		return str
	}
	return string(runes[:n-1]) + "…"
}

func (s *LabelingViewModel) OrUnknown(str string) string {
	if str == "" {
		return "unknown"
	}
	return str
}
