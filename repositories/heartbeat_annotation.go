package repositories

import (
	"strings"
	"time"

	"github.com/duke-git/lancet/v2/slice"
	"github.com/muety/wakapi/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const annotationChunkSize = 500

type HeartbeatAnnotationRepository struct {
	BaseRepository
}

func NewHeartbeatAnnotationRepository(db *gorm.DB) *HeartbeatAnnotationRepository {
	return &HeartbeatAnnotationRepository{BaseRepository: NewBaseRepository(db)}
}

// labelingRow is a lightweight projection of a heartbeat, used while applying or reverting labels
type labelingRow struct {
	ID       uint64
	Time     models.CustomTime
	Project  string
	Branch   string
	Category string
}

func (row *labelingRow) get(field string) string {
	switch field {
	case models.AnnotationFieldProject:
		return row.Project
	case models.AnnotationFieldBranch:
		return row.Branch
	case models.AnnotationFieldCategory:
		return row.Category
	}
	return ""
}

// GetGroups returns heartbeats matching the filter, grouped by type, editor and entity, ordered by number of heartbeats
func (r *HeartbeatAnnotationRepository) GetGroups(user *models.User, filter *models.LabelingFilter, limit, offset int) ([]*models.LabelingGroup, error) {
	var groups []*models.LabelingGroup
	q := r.filteredQuery(r.db, user, filter).
		Select("COALESCE(heartbeats.type, '') as type, COALESCE(heartbeats.editor, '') as editor, heartbeats.entity as entity, " +
			"count(*) as count, min(heartbeats.time) as first, max(heartbeats.time) as last, " +
			"COALESCE(max(heartbeats.project), '') as project, COALESCE(max(heartbeats.branch), '') as branch, COALESCE(max(heartbeats.category), '') as category, " +
			"sum(CASE WHEN EXISTS (SELECT 1 FROM heartbeat_annotations a WHERE a.heartbeat_id = heartbeats.id) THEN 1 ELSE 0 END) as labeled").
		Group("COALESCE(heartbeats.type, ''), COALESCE(heartbeats.editor, ''), heartbeats.entity").
		Order("count desc, last desc").
		Limit(limit).
		Offset(offset)
	if err := q.Scan(&groups).Error; err != nil {
		return nil, err
	}
	return groups, nil
}

// GetHeartbeats returns individual heartbeats matching the filter (and optionally belonging to the given group), most recent first
func (r *HeartbeatAnnotationRepository) GetHeartbeats(user *models.User, filter *models.LabelingFilter, group *models.LabelingGroupKey, limit, offset int) ([]*models.Heartbeat, error) {
	var heartbeats []*models.Heartbeat
	q := r.filteredQuery(r.db, user, filter)
	if group != nil {
		q = r.whereGroups(q, []models.LabelingGroupKey{*group})
	}
	if err := q.Order("heartbeats.time desc").Limit(limit).Offset(offset).Find(&heartbeats).Error; err != nil {
		return nil, err
	}
	return heartbeats, nil
}

// Count returns the number of heartbeats matching the filter
func (r *HeartbeatAnnotationRepository) Count(user *models.User, filter *models.LabelingFilter) (int64, error) {
	var count int64
	err := r.filteredQuery(r.db, user, filter).Count(&count).Error
	return count, err
}

func (r *HeartbeatAnnotationRepository) GetByHeartbeats(user *models.User, heartbeatIds []uint64) ([]*models.HeartbeatAnnotation, error) {
	return r.getByHeartbeats(r.db, user, heartbeatIds)
}

// getByHeartbeats takes the db handle explicitly, so it can be used inside transactions (with sqlite, only a single connection is used, so querying via r.db while a transaction is open would deadlock)
func (r *HeartbeatAnnotationRepository) getByHeartbeats(db *gorm.DB, user *models.User, heartbeatIds []uint64) ([]*models.HeartbeatAnnotation, error) {
	annotations := make([]*models.HeartbeatAnnotation, 0)
	for _, chunk := range slice.Chunk(heartbeatIds, annotationChunkSize) {
		var result []*models.HeartbeatAnnotation
		if err := db.
			Where("user_id = ?", user.ID).
			Where("heartbeat_id in ?", chunk).
			Order("id asc").
			Find(&result).Error; err != nil {
			return nil, err
		}
		annotations = append(annotations, result...)
	}
	return annotations, nil
}

// GetTags returns all distinct tags of the user
func (r *HeartbeatAnnotationRepository) GetTags(user *models.User) ([]string, error) {
	var tags []string
	err := r.db.Model(&models.HeartbeatAnnotation{}).
		Where("user_id = ? and field = ?", user.ID, models.AnnotationFieldTag).
		Distinct("value").
		Order("value asc").
		Pluck("value", &tags).Error
	return tags, err
}

// CountLabeledHeartbeats returns the number of distinct heartbeats with at least one annotation of the given source
func (r *HeartbeatAnnotationRepository) CountLabeledHeartbeats(user *models.User, source string) (int64, error) {
	var count int64
	err := r.db.Model(&models.HeartbeatAnnotation{}).
		Where("user_id = ? and source = ?", user.ID, source).
		Distinct("heartbeat_id").
		Count(&count).Error
	return count, err
}

// StreamLabeled yields annotated heartbeats along with all their annotations in batches, ordered by heartbeat id
func (r *HeartbeatAnnotationRepository) StreamLabeled(user *models.User, batchSize int, cb func(heartbeats []*models.Heartbeat, annotations []*models.HeartbeatAnnotation) error) error {
	var lastId uint64
	for {
		var ids []uint64
		if err := r.db.Model(&models.HeartbeatAnnotation{}).
			Where("user_id = ? and heartbeat_id > ?", user.ID, lastId).
			Distinct("heartbeat_id").
			Order("heartbeat_id asc").
			Limit(batchSize).
			Pluck("heartbeat_id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		lastId = ids[len(ids)-1]

		var heartbeats []*models.Heartbeat
		if err := r.db.Where("user_id = ? and id in ?", user.ID, ids).Order("id asc").Find(&heartbeats).Error; err != nil {
			return err
		}
		annotations, err := r.GetByHeartbeats(user, ids)
		if err != nil {
			return err
		}
		if err := cb(heartbeats, annotations); err != nil {
			return err
		}
	}
}

// Apply sets project, branch and / or category and adds or removes tags for all heartbeats targeted by the request.
// Every targeted heartbeat gets an annotation per given value (marked with the given source), even if its value already matched,
// because a human confirming a value is a valuable training label as well. The heartbeats' columns are updated accordingly.
// Applying to already labeled heartbeats replaces their previous label for that field, while the value originally sent by the plugin is retained.
func (r *HeartbeatAnnotationRepository) Apply(user *models.User, req *models.LabelingRequest, source string) (*models.LabelingResult, error) {
	result := &models.LabelingResult{}

	err := r.db.Transaction(func(tx *gorm.DB) error {
		rows, err := r.targetRows(tx, user, req)
		if err != nil {
			return err
		}
		result.Affected = len(rows)
		if len(rows) == 0 {
			return nil
		}

		ids := slice.Map(rows, func(_ int, row *labelingRow) uint64 { return row.ID })
		now := models.CustomTime(time.Now())

		for _, field := range models.RelabelFields {
			value := req.Value(field)
			if value == "" {
				continue
			}

			// keep the plugin-sent value in case the field had been relabeled before
			originals, err := r.originalValues(tx, user, ids, field)
			if err != nil {
				return err
			}

			for _, chunk := range slice.Chunk(ids, annotationChunkSize) {
				if err := tx.Where("user_id = ? and field = ? and heartbeat_id in ?", user.ID, field, chunk).Delete(&models.HeartbeatAnnotation{}).Error; err != nil {
					return err
				}
			}

			annotations := make([]*models.HeartbeatAnnotation, 0, len(rows))
			changedIds := make([]uint64, 0, len(rows))
			for _, row := range rows {
				original, ok := originals[row.ID]
				if !ok {
					original = row.get(field)
				}
				annotations = append(annotations, &models.HeartbeatAnnotation{
					UserID:        user.ID,
					HeartbeatID:   row.ID,
					Field:         field,
					Value:         value,
					OriginalValue: original,
					Source:        source,
					CreatedAt:     now,
				})
				if row.get(field) != value {
					changedIds = append(changedIds, row.ID)
					result.MinTime = earliestTime(result.MinTime, row.Time.T())
				}
			}

			if err := r.insertAnnotations(tx, annotations); err != nil {
				return err
			}
			for _, chunk := range slice.Chunk(changedIds, annotationChunkSize) {
				if err := tx.Model(&models.Heartbeat{}).Where("user_id = ? and id in ?", user.ID, chunk).Update(field, value).Error; err != nil {
					return err
				}
			}
		}

		if len(req.Tags) > 0 {
			annotations := make([]*models.HeartbeatAnnotation, 0, len(rows)*len(req.Tags))
			for _, row := range rows {
				for _, tag := range req.Tags {
					annotations = append(annotations, &models.HeartbeatAnnotation{
						UserID:      user.ID,
						HeartbeatID: row.ID,
						Field:       models.AnnotationFieldTag,
						Value:       tag,
						Source:      source,
						CreatedAt:   now,
					})
				}
			}
			if err := r.insertAnnotations(tx, annotations); err != nil {
				return err
			}
		}

		if len(req.RemoveTags) > 0 {
			for _, chunk := range slice.Chunk(ids, annotationChunkSize) {
				if err := tx.Where("user_id = ? and field = ? and value in ? and heartbeat_id in ?", user.ID, models.AnnotationFieldTag, req.RemoveTags, chunk).Delete(&models.HeartbeatAnnotation{}).Error; err != nil {
					return err
				}
			}
		}

		return nil
	})

	return result, err
}

// Revert removes all annotations from the targeted heartbeats and restores their original project, branch and category values
func (r *HeartbeatAnnotationRepository) Revert(user *models.User, req *models.LabelingRequest) (*models.LabelingResult, error) {
	result := &models.LabelingResult{}

	err := r.db.Transaction(func(tx *gorm.DB) error {
		rows, err := r.targetRows(tx, user, req)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}

		rowsById := make(map[uint64]*labelingRow, len(rows))
		ids := make([]uint64, 0, len(rows))
		for _, row := range rows {
			rowsById[row.ID] = row
			ids = append(ids, row.ID)
		}

		annotations, err := r.getByHeartbeats(tx, user, ids)
		if err != nil {
			return err
		}

		affected := make(map[uint64]bool)
		restore := make(map[string]map[string][]uint64) // field -> original value -> heartbeat ids
		for _, a := range annotations {
			affected[a.HeartbeatID] = true
			if a.Field == models.AnnotationFieldTag {
				continue
			}
			row := rowsById[a.HeartbeatID]
			if row.get(a.Field) == a.OriginalValue {
				continue
			}
			if restore[a.Field] == nil {
				restore[a.Field] = make(map[string][]uint64)
			}
			restore[a.Field][a.OriginalValue] = append(restore[a.Field][a.OriginalValue], a.HeartbeatID)
			result.MinTime = earliestTime(result.MinTime, row.Time.T())
		}
		result.Affected = len(affected)

		for field, byValue := range restore {
			for value, hbIds := range byValue {
				for _, chunk := range slice.Chunk(hbIds, annotationChunkSize) {
					if err := tx.Model(&models.Heartbeat{}).Where("user_id = ? and id in ?", user.ID, chunk).Update(field, value).Error; err != nil {
						return err
					}
				}
			}
		}

		for _, chunk := range slice.Chunk(ids, annotationChunkSize) {
			if err := tx.Where("user_id = ? and heartbeat_id in ?", user.ID, chunk).Delete(&models.HeartbeatAnnotation{}).Error; err != nil {
				return err
			}
		}

		return nil
	})

	return result, err
}

func (r *HeartbeatAnnotationRepository) targetRows(tx *gorm.DB, user *models.User, req *models.LabelingRequest) ([]*labelingRow, error) {
	q := r.filteredQuery(tx, user, req.Filter)

	if !req.All {
		var conds []*gorm.DB
		if len(req.Ids) > 0 {
			conds = append(conds, tx.Where("heartbeats.id in ?", req.Ids))
		}
		if len(req.Groups) > 0 {
			conds = append(conds, r.groupsCondition(tx, req.Groups))
		}
		if len(conds) == 0 {
			return []*labelingRow{}, nil
		}
		cond := conds[0]
		for _, c := range conds[1:] {
			cond = cond.Or(c)
		}
		q = q.Where(cond)
	}

	var rows []*labelingRow
	err := q.
		Select("heartbeats.id as id, heartbeats.time as time, COALESCE(heartbeats.project, '') as project, COALESCE(heartbeats.branch, '') as branch, COALESCE(heartbeats.category, '') as category").
		Order("heartbeats.id asc").
		Scan(&rows).Error
	return rows, err
}

func (r *HeartbeatAnnotationRepository) originalValues(tx *gorm.DB, user *models.User, ids []uint64, field string) (map[uint64]string, error) {
	originals := make(map[uint64]string)
	for _, chunk := range slice.Chunk(ids, annotationChunkSize) {
		var existing []*models.HeartbeatAnnotation
		if err := tx.Where("user_id = ? and field = ? and heartbeat_id in ?", user.ID, field, chunk).Find(&existing).Error; err != nil {
			return nil, err
		}
		for _, a := range existing {
			originals[a.HeartbeatID] = a.OriginalValue
		}
	}
	return originals, nil
}

func (r *HeartbeatAnnotationRepository) insertAnnotations(tx *gorm.DB, annotations []*models.HeartbeatAnnotation) error {
	if len(annotations) == 0 {
		return nil
	}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(annotations, annotationChunkSize).Error
}

func (r *HeartbeatAnnotationRepository) filteredQuery(db *gorm.DB, user *models.User, f *models.LabelingFilter) *gorm.DB {
	q := db.Model(&models.Heartbeat{}).Where("heartbeats.user_id = ?", user.ID)
	if f == nil {
		return q
	}

	isEmpty := func(col string) string {
		return "(heartbeats." + col + " = '' OR heartbeats." + col + " IS NULL)"
	}

	switch f.Missing {
	case models.LabelingMissingProject:
		q = q.Where(isEmpty("project"))
	case models.LabelingMissingBranch:
		q = q.Where(isEmpty("branch"))
	case models.LabelingMissingCategory:
		q = q.Where(isEmpty("category"))
	case models.LabelingMissingLanguage:
		q = q.Where(isEmpty("language"))
	case models.LabelingMissingAny:
		q = q.Where(isEmpty("project") + " OR " + isEmpty("branch") + " OR " + isEmpty("category"))
	}

	if f.Type == "-" {
		q = q.Where(isEmpty("type"))
	} else if f.Type != "" {
		q = q.Where("heartbeats.type = ?", f.Type)
	}

	if f.Editor == "-" {
		q = q.Where(isEmpty("editor"))
	} else if f.Editor != "" {
		q = q.Where("heartbeats.editor = ?", f.Editor)
	}

	if f.Project == "-" {
		q = q.Where(isEmpty("project"))
	} else if f.Project != "" {
		q = q.Where("heartbeats.project = ?", f.Project)
	}

	if f.Category == "-" {
		q = q.Where(isEmpty("category"))
	} else if f.Category != "" {
		q = q.Where("heartbeats.category = ?", f.Category)
	}

	if f.Tag != "" {
		q = q.Where("EXISTS (SELECT 1 FROM heartbeat_annotations t WHERE t.heartbeat_id = heartbeats.id AND t.field = ? AND t.value = ?)", models.AnnotationFieldTag, f.Tag)
	}

	if f.Query != "" {
		q = q.Where("LOWER(heartbeats.entity) LIKE ? ESCAPE '!'", "%"+escapeLike(strings.ToLower(f.Query))+"%")
	}

	if !f.From.IsZero() {
		q = q.Where("heartbeats.time >= ?", models.CustomTime(f.From.Local()))
	}
	if !f.To.IsZero() {
		q = q.Where("heartbeats.time < ?", models.CustomTime(f.To.Local()))
	}

	annotated := "SELECT 1 FROM heartbeat_annotations a WHERE a.heartbeat_id = heartbeats.id"
	switch f.Labeled {
	case models.LabelingLabeledNo:
		q = q.Where("NOT EXISTS (" + annotated + ")")
	case models.LabelingLabeledYes:
		q = q.Where("EXISTS (" + annotated + ")")
	}

	return q
}

func (r *HeartbeatAnnotationRepository) whereGroups(q *gorm.DB, groups []models.LabelingGroupKey) *gorm.DB {
	return q.Where(r.groupsCondition(r.db, groups))
}

func (r *HeartbeatAnnotationRepository) groupsCondition(db *gorm.DB, groups []models.LabelingGroupKey) *gorm.DB {
	var cond *gorm.DB
	for _, g := range groups {
		c := db.Where("COALESCE(heartbeats.type, '') = ? AND COALESCE(heartbeats.editor, '') = ? AND heartbeats.entity = ?", g.Type, g.Editor, g.Entity)
		if cond == nil {
			cond = c
		} else {
			cond = cond.Or(c)
		}
	}
	return cond
}

func escapeLike(s string) string {
	return strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(s)
}

func earliestTime(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}
