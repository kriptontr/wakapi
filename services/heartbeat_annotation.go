package services

import (
	"errors"
	"log/slog"
	"sort"
	"time"

	"github.com/leandro-lugaresi/hub"
	"github.com/muety/wakapi/config"
	"github.com/muety/wakapi/models"
	"github.com/muety/wakapi/repositories"
)

const exportBatchSize = 500

type HeartbeatAnnotationService struct {
	config          *config.Config
	eventBus        *hub.Hub
	repository      repositories.IHeartbeatAnnotationRepository
	durationService IDurationService
	summaryService  ISummaryService
}

func NewHeartbeatAnnotationService(repository repositories.IHeartbeatAnnotationRepository, durationService IDurationService, summaryService ISummaryService) *HeartbeatAnnotationService {
	return &HeartbeatAnnotationService{
		config:          config.Get(),
		eventBus:        config.EventBus(),
		repository:      repository,
		durationService: durationService,
		summaryService:  summaryService,
	}
}

func (srv *HeartbeatAnnotationService) GetGroups(user *models.User, filter *models.LabelingFilter, limit, offset int) ([]*models.LabelingGroup, error) {
	return srv.repository.GetGroups(user, filter.Normalize(), limit, offset)
}

func (srv *HeartbeatAnnotationService) GetHeartbeats(user *models.User, filter *models.LabelingFilter, group *models.LabelingGroupKey, limit, offset int) ([]*models.LabeledHeartbeat, error) {
	heartbeats, err := srv.repository.GetHeartbeats(user, filter.Normalize(), group, limit, offset)
	if err != nil {
		return nil, err
	}

	ids := make([]uint64, len(heartbeats))
	for i, h := range heartbeats {
		ids[i] = h.ID
	}
	annotations, err := srv.repository.GetByHeartbeats(user, ids)
	if err != nil {
		return nil, err
	}

	tags := make(map[uint64][]string)
	labeled := make(map[uint64]bool)
	originals := make(map[uint64]map[string]string)
	for _, a := range annotations {
		labeled[a.HeartbeatID] = true
		if a.Field == models.AnnotationFieldTag {
			tags[a.HeartbeatID] = append(tags[a.HeartbeatID], a.Value)
		} else if a.OriginalValue != a.Value {
			if originals[a.HeartbeatID] == nil {
				originals[a.HeartbeatID] = make(map[string]string)
			}
			originals[a.HeartbeatID][a.Field] = a.OriginalValue
		}
	}

	result := make([]*models.LabeledHeartbeat, len(heartbeats))
	for i, h := range heartbeats {
		sort.Strings(tags[h.ID])
		result[i] = &models.LabeledHeartbeat{Heartbeat: h, Tags: tags[h.ID], Labeled: labeled[h.ID], Originals: originals[h.ID]}
	}
	return result, nil
}

func (srv *HeartbeatAnnotationService) Count(user *models.User, filter *models.LabelingFilter) (int64, error) {
	return srv.repository.Count(user, filter.Normalize())
}

func (srv *HeartbeatAnnotationService) CountLabeled(user *models.User) (int64, error) {
	return srv.repository.CountLabeledHeartbeats(user, models.AnnotationSourceHuman)
}

func (srv *HeartbeatAnnotationService) GetTags(user *models.User) ([]string, error) {
	return srv.repository.GetTags(user)
}

// Apply stores human-assigned values for the targeted heartbeats and invalidates derived data (durations, summaries) if projects or branches changed
func (srv *HeartbeatAnnotationService) Apply(user *models.User, req *models.LabelingRequest) (*models.LabelingResult, error) {
	if req.Filter == nil {
		req.Filter = &models.LabelingFilter{}
	}
	req.Filter.Normalize()

	if err := req.Validate(); err != nil {
		return nil, err
	}
	if !req.HasTarget() {
		return nil, errors.New("no heartbeats selected")
	}
	if !req.HasValues() {
		return nil, errors.New("neither project, branch, category nor tags given")
	}

	result, err := srv.repository.Apply(user, req, models.AnnotationSourceHuman)
	if err != nil {
		return nil, err
	}
	srv.invalidate(user, result)
	return result, nil
}

// Revert removes all annotations of the targeted heartbeats and restores their originally reported project and branch
func (srv *HeartbeatAnnotationService) Revert(user *models.User, req *models.LabelingRequest) (*models.LabelingResult, error) {
	if req.Filter == nil {
		req.Filter = &models.LabelingFilter{}
	}
	req.Filter.Normalize()

	if !req.HasTarget() {
		return nil, errors.New("no heartbeats selected")
	}

	result, err := srv.repository.Revert(user, req)
	if err != nil {
		return nil, err
	}
	srv.invalidate(user, result)
	return result, nil
}

// Export streams all human-labeled heartbeats of the user as training examples
func (srv *HeartbeatAnnotationService) Export(user *models.User, emit func(*models.LabeledHeartbeatExport) error) error {
	return srv.repository.StreamLabeled(user, exportBatchSize, func(heartbeats []*models.Heartbeat, annotations []*models.HeartbeatAnnotation) error {
		byHeartbeat := make(map[uint64][]*models.HeartbeatAnnotation)
		for _, a := range annotations {
			byHeartbeat[a.HeartbeatID] = append(byHeartbeat[a.HeartbeatID], a)
		}

		for _, h := range heartbeats {
			item := &models.LabeledHeartbeatExport{
				HeartbeatID: h.ID,
				Time:        float64(h.Time.T().UnixMilli()) / 1000,
				Type:        h.Type,
				Category:    h.Category,
				Entity:      h.Entity,
				Language:    h.Language,
				Editor:      h.Editor,
				OS:          h.OperatingSystem,
				Machine:     h.Machine,
				UserAgent:   h.UserAgent,
				AIModel:     h.AIModel,
				IsWrite:     h.IsWrite,
				Original:    map[string]string{},
				Labels:      map[string]string{},
				Tags:        []string{},
			}

			var labeledAt time.Time
			for _, a := range byHeartbeat[h.ID] {
				if a.CreatedAt.T().After(labeledAt) {
					labeledAt = a.CreatedAt.T()
				}
				item.Source = a.Source
				switch a.Field {
				case models.AnnotationFieldTag:
					item.Tags = append(item.Tags, a.Value)
				default:
					item.Labels[a.Field] = a.Value
					item.Original[a.Field] = a.OriginalValue
				}
			}
			sort.Strings(item.Tags)
			item.LabeledAt = float64(labeledAt.UnixMilli()) / 1000

			if err := emit(item); err != nil {
				return err
			}
		}
		return nil
	})
}

// invalidate drops durations and summaries from the earliest relabeled heartbeat on, so that they get regenerated (lazily on next request
// and by the regular aggregation job) from the updated heartbeats, and notifies caches (e.g. project stats) about the change
func (srv *HeartbeatAnnotationService) invalidate(user *models.User, result *models.LabelingResult) {
	if result == nil || result.MinTime.IsZero() {
		return
	}

	// durations never cross day boundaries, so clearing from the beginning of the day is sufficient
	from := result.MinTime.In(user.TZ())
	from = time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, from.Location())

	if err := srv.durationService.DeleteByUserAfter(user, from); err != nil {
		config.Log().Error("failed to delete durations after relabeling heartbeats", "user", user.ID, "error", err)
	}
	if err := srv.summaryService.DeleteByUserAfter(user.ID, from); err != nil {
		config.Log().Error("failed to delete summaries after relabeling heartbeats", "user", user.ID, "error", err)
	}

	slog.Info("relabeled heartbeats, cleared derived data", "user", user.ID, "affected", result.Affected, "from", from)

	srv.eventBus.Publish(hub.Message{
		Name:   config.EventHeartbeatRelabel,
		Fields: map[string]interface{}{config.FieldUserId: user.ID},
	})
}
