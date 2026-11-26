package models

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	AnnotationFieldProject = "project"
	AnnotationFieldBranch  = "branch"
	AnnotationFieldTag     = "tag"

	// AnnotationSourceHuman marks values that were set manually by a human through the labeling ui.
	// Intended to distinguish ground-truth labels from machine-generated ones (e.g. a future classifier) when building training data.
	AnnotationSourceHuman = "human"

	MaxAnnotationValueLength = 255
	MaxTagLength             = 64
	MaxTagsPerRequest        = 20
)

// HeartbeatAnnotation is a manually assigned value for a heartbeat.
// For project and branch annotations, the heartbeat's column is overwritten as well (so that stats reflect the change),
// while OriginalValue retains whatever the plugin sent originally. Tags are only stored as annotations.
type HeartbeatAnnotation struct {
	ID            uint64     `json:"-" gorm:"primary_key"`
	User          *User      `json:"-" gorm:"not null; constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	UserID        string     `json:"-" gorm:"not null; index:idx_heartbeat_annotation_user"`
	Heartbeat     *Heartbeat `json:"-" gorm:"not null; constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	HeartbeatID   uint64     `json:"heartbeat_id" gorm:"not null; uniqueIndex:idx_heartbeat_annotation_unique,priority:1"`
	Field         string     `json:"field" gorm:"type:varchar(32); not null; uniqueIndex:idx_heartbeat_annotation_unique,priority:2"`
	Value         string     `json:"value" gorm:"type:varchar(255); not null; uniqueIndex:idx_heartbeat_annotation_unique,priority:3"`
	OriginalValue string     `json:"original_value"`
	Source        string     `json:"source" gorm:"type:varchar(32); not null; default:human"`
	CreatedAt     CustomTime `json:"created_at" gorm:"timeScale:3" swaggertype:"primitive,number"`
}

// LabelingFilter selects the heartbeats shown on (and affected by actions of) the labeling page
type LabelingFilter struct {
	Missing string    // which value must be unknown (empty): project, branch, category, language, any (project, branch or category) or all (no restriction)
	Type    string    // heartbeat type (file, app, url, domain, ...), "-" for empty, "" for any
	Editor  string    // "-" for empty, "" for any
	Query   string    // case-insensitive substring of the entity
	From    time.Time // inclusive, zero for unbounded
	To      time.Time // exclusive, zero for unbounded
	Labeled string    // "no" (default): only heartbeats without any human annotation, "yes": only annotated ones, "any"
}

const (
	LabelingMissingProject  = "project"
	LabelingMissingBranch   = "branch"
	LabelingMissingCategory = "category"
	LabelingMissingLanguage = "language"
	LabelingMissingAny      = "any"
	LabelingMissingAll      = "all"

	LabelingLabeledNo  = "no"
	LabelingLabeledYes = "yes"
	LabelingLabeledAny = "any"
)

func (f *LabelingFilter) Normalize() *LabelingFilter {
	switch f.Missing {
	case LabelingMissingProject, LabelingMissingBranch, LabelingMissingCategory, LabelingMissingLanguage, LabelingMissingAny, LabelingMissingAll:
	default:
		f.Missing = LabelingMissingProject
	}
	switch f.Labeled {
	case LabelingLabeledNo, LabelingLabeledYes, LabelingLabeledAny:
	default:
		f.Labeled = LabelingLabeledNo
	}
	f.Type = strings.TrimSpace(f.Type)
	f.Editor = strings.TrimSpace(f.Editor)
	f.Query = strings.TrimSpace(f.Query)
	return f
}

// LabelingGroupKey identifies all heartbeats of the same entity reported by the same editor / app, e.g. a chat in Telegram, a web page in Chrome or a file in VSCode
type LabelingGroupKey struct {
	Type   string `json:"t"`
	Editor string `json:"e"`
	Entity string `json:"n"`
}

func (k LabelingGroupKey) Encode() string {
	data, _ := json.Marshal(k)
	return base64.RawURLEncoding.EncodeToString(data)
}

func DecodeLabelingGroupKey(s string) (LabelingGroupKey, error) {
	var k LabelingGroupKey
	data, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return k, err
	}
	if err := json.Unmarshal(data, &k); err != nil {
		return k, err
	}
	if k.Entity == "" {
		return k, errors.New("missing entity")
	}
	return k, nil
}

type LabelingGroup struct {
	Type     string
	Editor   string
	Entity   string
	Count    int64
	First    CustomTime
	Last     CustomTime
	Project  string // max() over the group, i.e. some value if any of the group's heartbeats has one
	Branch   string
	Category string
}

func (g *LabelingGroup) Key() LabelingGroupKey {
	return LabelingGroupKey{Type: g.Type, Editor: g.Editor, Entity: g.Entity}
}

type LabeledHeartbeat struct {
	*Heartbeat
	Tags    []string
	Labeled bool // has at least one human annotation
}

// LabelingRequest describes which heartbeats to act upon and what values to set
type LabelingRequest struct {
	Filter  *LabelingFilter
	Ids     []uint64           // individual heartbeats (intersected with filter)
	Groups  []LabelingGroupKey // entity groups (intersected with filter)
	All     bool               // every heartbeat matching the filter
	Project string             // empty for no change
	Branch  string             // empty for no change
	Tags    []string           // tags to add
}

func (r *LabelingRequest) HasTarget() bool {
	return r.All || len(r.Ids) > 0 || len(r.Groups) > 0
}

func (r *LabelingRequest) HasValues() bool {
	return r.Project != "" || r.Branch != "" || len(r.Tags) > 0
}

func (r *LabelingRequest) Validate() error {
	r.Project = strings.TrimSpace(r.Project)
	r.Branch = strings.TrimSpace(r.Branch)
	if utf8.RuneCountInString(r.Project) > MaxAnnotationValueLength || utf8.RuneCountInString(r.Branch) > MaxAnnotationValueLength {
		return errors.New("project and branch must not be longer than 255 characters")
	}
	if len(r.Tags) > MaxTagsPerRequest {
		return errors.New("too many tags")
	}
	for _, t := range r.Tags {
		if utf8.RuneCountInString(t) > MaxTagLength {
			return errors.New("tags must not be longer than 64 characters")
		}
	}
	return nil
}

// ParseTags splits a comma-separated list of tags, trims and lower-cases them and drops empty and duplicate ones
func ParseTags(s string) []string {
	seen := make(map[string]bool)
	tags := make([]string, 0)
	for _, t := range strings.Split(s, ",") {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		tags = append(tags, t)
	}
	return tags
}

type LabelingResult struct {
	Affected int       // number of heartbeats acted upon
	MinTime  time.Time // earliest time of heartbeats whose project or branch changed (zero if none), used to invalidate durations and summaries
}

// LabeledHeartbeatExport is one line of the training data export (JSON lines), combining the heartbeat's features with its human-assigned labels
type LabeledHeartbeatExport struct {
	HeartbeatID uint64            `json:"heartbeat_id"`
	Time        float64           `json:"time"`
	Type        string            `json:"type"`
	Category    string            `json:"category"`
	Entity      string            `json:"entity"`
	Language    string            `json:"language"`
	Editor      string            `json:"editor"`
	OS          string            `json:"operating_system"`
	Machine     string            `json:"machine"`
	UserAgent   string            `json:"user_agent"`
	AIModel     string            `json:"ai_model,omitempty"`
	IsWrite     bool              `json:"is_write"`
	Original    map[string]string `json:"original"` // values as sent by the plugin, for fields that were relabeled
	Labels      map[string]string `json:"labels"`   // human-assigned project / branch
	Tags        []string          `json:"tags"`
	Source      string            `json:"source"`
	LabeledAt   float64           `json:"labeled_at"`
}
