package repositories

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/muety/wakapi/config"
	"github.com/muety/wakapi/models"
	"github.com/stretchr/testify/suite"
	"gorm.io/gorm"
)

type HeartbeatAnnotationRepositoryTestSuite struct {
	suite.Suite
	TestUser      *models.User
	OtherUser     *models.User
	TestStartTime time.Time
	TestDb        *gorm.DB
	Sut           *HeartbeatAnnotationRepository
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) SetupTest() {
	cfg := config.Empty()
	cfg.Db.Dialect = config.SQLDialectSqlite
	config.Set(cfg)

	db, err := gorm.Open(sqlite.Open(filepath.Join(suite.T().TempDir(), "wakapi_test.db")), &gorm.Config{})
	suite.Require().NoError(err)
	// like in production, sqlite is limited to a single connection, so using the non-transactional db handle within a transaction would deadlock
	sqlDb, err := db.DB()
	suite.Require().NoError(err)
	sqlDb.SetMaxOpenConns(1)
	suite.Require().NoError(db.AutoMigrate(&models.User{}, &models.Heartbeat{}, &models.HeartbeatAnnotation{}))

	suite.TestDb = db
	suite.TestUser = &models.User{ID: "alice"}
	suite.OtherUser = &models.User{ID: "bob"}
	suite.TestStartTime = time.Date(2026, 9, 1, 12, 0, 0, 0, time.Local)
	suite.Require().NoError(db.Create(suite.TestUser).Error)
	suite.Require().NoError(db.Create(suite.OtherUser).Error)

	heartbeats := []*models.Heartbeat{
		suite.hb(suite.TestUser, 0, "url", "Chrome", "https://kick.com/videoyun", "", ""),
		suite.hb(suite.TestUser, 1, "url", "Chrome", "https://kick.com/videoyun", "", ""),
		suite.hb(suite.TestUser, 2, "url", "Chrome", "https://kick.com/videoyun", "", ""),
		suite.hb(suite.TestUser, 3, "app", "Telegram", "Cem Dinçer", "", ""),
		suite.hb(suite.TestUser, 4, "app", "Telegram", "Cem Dinçer", "orca", ""),                 // carried-over project
		suite.hb(suite.TestUser, 5, "file", "Vscode", "/src/wakapi/main.go", "wakapi", "master"), // fully known
		suite.hb(suite.TestUser, 6, "app", "Slack", "100%_done (DM)", "", ""),                    // contains like wildcards
		suite.hb(suite.OtherUser, 7, "url", "Chrome", "https://kick.com/videoyun", "", ""),
	}
	heartbeats[6].Category = "communicating"
	for _, h := range heartbeats {
		h.Hashed()
	}
	suite.Require().NoError(db.Create(heartbeats).Error)

	suite.Sut = NewHeartbeatAnnotationRepository(db)
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) TearDownTest() {
	if sqlDb, err := suite.TestDb.DB(); err == nil {
		sqlDb.Close()
	}
}

func TestHeartbeatAnnotationRepositoryTestSuite(t *testing.T) {
	suite.Run(t, new(HeartbeatAnnotationRepositoryTestSuite))
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) hb(user *models.User, minute int, typ, editor, entity, project, branch string) *models.Heartbeat {
	return &models.Heartbeat{
		UserID:    user.ID,
		Type:      typ,
		Editor:    editor,
		Entity:    entity,
		Project:   project,
		Branch:    branch,
		Time:      models.CustomTime(suite.TestStartTime.Add(time.Duration(minute) * time.Minute)),
		CreatedAt: models.CustomTime(suite.TestStartTime),
	}
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) heartbeatsOf(user *models.User) map[string][]*models.Heartbeat {
	var all []*models.Heartbeat
	suite.Require().NoError(suite.TestDb.Where("user_id = ?", user.ID).Order("time asc").Find(&all).Error)
	result := make(map[string][]*models.Heartbeat)
	for _, h := range all {
		result[h.Entity] = append(result[h.Entity], h)
	}
	return result
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) annotationsOf(user *models.User) []*models.HeartbeatAnnotation {
	var all []*models.HeartbeatAnnotation
	suite.Require().NoError(suite.TestDb.Where("user_id = ?", user.ID).Order("heartbeat_id asc, field asc, value asc").Find(&all).Error)
	return all
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) filter(missing string) *models.LabelingFilter {
	return (&models.LabelingFilter{Missing: missing}).Normalize()
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) TestGetGroups() {
	groups, err := suite.Sut.GetGroups(suite.TestUser, suite.filter(models.LabelingMissingProject), 10, 0)
	suite.Require().NoError(err)
	suite.Require().Len(groups, 3) // kick.com (3), Telegram chat (1 of 2 without project), slack dm (1), but not the other user's or known ones

	suite.Equal("https://kick.com/videoyun", groups[0].Entity)
	suite.Equal("Chrome", groups[0].Editor)
	suite.Equal("url", groups[0].Type)
	suite.EqualValues(3, groups[0].Count)

	all, err := suite.Sut.GetGroups(suite.TestUser, suite.filter(models.LabelingMissingAll), 10, 0)
	suite.Require().NoError(err)
	suite.Len(all, 4)

	count, err := suite.Sut.Count(suite.TestUser, suite.filter(models.LabelingMissingProject))
	suite.Require().NoError(err)
	suite.EqualValues(5, count)
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) TestFilters() {
	f := suite.filter(models.LabelingMissingAll)
	f.Query = "100%_"
	groups, err := suite.Sut.GetGroups(suite.TestUser, f, 10, 0)
	suite.Require().NoError(err)
	suite.Require().Len(groups, 1, "like wildcards in query must be escaped")
	suite.Equal("100%_done (DM)", groups[0].Entity)

	f = suite.filter(models.LabelingMissingAll)
	f.Query = "%"
	groups, err = suite.Sut.GetGroups(suite.TestUser, f, 10, 0)
	suite.Require().NoError(err)
	suite.Len(groups, 1)

	f = suite.filter(models.LabelingMissingAll)
	f.Editor = "Telegram"
	f.Type = "app"
	count, err := suite.Sut.Count(suite.TestUser, f)
	suite.Require().NoError(err)
	suite.EqualValues(2, count)

	f = suite.filter(models.LabelingMissingAll)
	f.From = suite.TestStartTime.Add(2 * time.Minute)
	f.To = suite.TestStartTime.Add(4 * time.Minute)
	count, err = suite.Sut.Count(suite.TestUser, f)
	suite.Require().NoError(err)
	suite.EqualValues(2, count)
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) TestApply_Groups() {
	req := &models.LabelingRequest{
		Filter:  suite.filter(models.LabelingMissingProject),
		Groups:  []models.LabelingGroupKey{{Type: "url", Editor: "Chrome", Entity: "https://kick.com/videoyun"}},
		Project: "streaming",
		Tags:    []string{"leisure", "video"},
	}
	result, err := suite.Sut.Apply(suite.TestUser, req, models.AnnotationSourceHuman)
	suite.Require().NoError(err)
	suite.Equal(3, result.Affected)
	suite.True(result.MinTime.Equal(suite.TestStartTime))

	hbs := suite.heartbeatsOf(suite.TestUser)
	for _, h := range hbs["https://kick.com/videoyun"] {
		suite.Equal("streaming", h.Project)
	}
	suite.Equal("", hbs["Cem Dinçer"][0].Project, "other groups must be untouched")

	other := suite.heartbeatsOf(suite.OtherUser)
	suite.Equal("", other["https://kick.com/videoyun"][0].Project, "other user's heartbeats must be untouched")

	annotations := suite.annotationsOf(suite.TestUser)
	suite.Len(annotations, 9) // 3 heartbeats x (project + 2 tags)
	for _, a := range annotations {
		suite.Equal(models.AnnotationSourceHuman, a.Source)
		if a.Field == models.AnnotationFieldProject {
			suite.Equal("streaming", a.Value)
			suite.Equal("", a.OriginalValue)
		}
	}
	suite.Empty(suite.annotationsOf(suite.OtherUser))

	tags, err := suite.Sut.GetTags(suite.TestUser)
	suite.Require().NoError(err)
	suite.Equal([]string{"leisure", "video"}, tags)

	labeled, err := suite.Sut.CountLabeledHeartbeats(suite.TestUser, models.AnnotationSourceHuman)
	suite.Require().NoError(err)
	suite.EqualValues(3, labeled)

	// labeled heartbeats are hidden by default ("not yet labeled") and visible with labeled=yes
	remaining, err := suite.Sut.Count(suite.TestUser, suite.filter(models.LabelingMissingAll))
	suite.Require().NoError(err)
	suite.EqualValues(4, remaining)

	f := suite.filter(models.LabelingMissingAll)
	f.Labeled = models.LabelingLabeledYes
	done, err := suite.Sut.Count(suite.TestUser, f)
	suite.Require().NoError(err)
	suite.EqualValues(3, done)
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) TestApply_Relabel_KeepsOriginal() {
	hbs := suite.heartbeatsOf(suite.TestUser)
	telegramWithProject := hbs["Cem Dinçer"][1]
	suite.Require().Equal("orca", telegramWithProject.Project)

	f := suite.filter(models.LabelingMissingAll)
	f.Labeled = models.LabelingLabeledAny

	_, err := suite.Sut.Apply(suite.TestUser, &models.LabelingRequest{Filter: f, Ids: []uint64{telegramWithProject.ID}, Project: "chat"}, models.AnnotationSourceHuman)
	suite.Require().NoError(err)
	_, err = suite.Sut.Apply(suite.TestUser, &models.LabelingRequest{Filter: f, Ids: []uint64{telegramWithProject.ID}, Project: "private", Branch: "family"}, models.AnnotationSourceHuman)
	suite.Require().NoError(err)

	hbs = suite.heartbeatsOf(suite.TestUser)
	suite.Equal("private", hbs["Cem Dinçer"][1].Project)
	suite.Equal("family", hbs["Cem Dinçer"][1].Branch)

	annotations := suite.annotationsOf(suite.TestUser)
	suite.Require().Len(annotations, 2, "relabeling must replace, not accumulate, project annotations")
	byField := map[string]*models.HeartbeatAnnotation{}
	for _, a := range annotations {
		byField[a.Field] = a
	}
	suite.Equal("private", byField["project"].Value)
	suite.Equal("orca", byField["project"].OriginalValue, "original plugin value must survive repeated relabeling")
	suite.Equal("family", byField["branch"].Value)
	suite.Equal("", byField["branch"].OriginalValue)

	// revert restores the plugin values and drops all annotations
	result, err := suite.Sut.Revert(suite.TestUser, &models.LabelingRequest{Filter: f, Ids: []uint64{telegramWithProject.ID}})
	suite.Require().NoError(err)
	suite.Equal(1, result.Affected)
	suite.False(result.MinTime.IsZero())

	hbs = suite.heartbeatsOf(suite.TestUser)
	suite.Equal("orca", hbs["Cem Dinçer"][1].Project)
	suite.Equal("", hbs["Cem Dinçer"][1].Branch)
	suite.Empty(suite.annotationsOf(suite.TestUser))
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) TestApply_ConfirmingValueStillLabels() {
	hbs := suite.heartbeatsOf(suite.TestUser)
	known := hbs["/src/wakapi/main.go"][0]

	f := suite.filter(models.LabelingMissingAll)
	result, err := suite.Sut.Apply(suite.TestUser, &models.LabelingRequest{Filter: f, Ids: []uint64{known.ID}, Project: "wakapi"}, models.AnnotationSourceHuman)
	suite.Require().NoError(err)
	suite.Equal(1, result.Affected)
	suite.True(result.MinTime.IsZero(), "no data changed, so no recomputation required")
	suite.Len(suite.annotationsOf(suite.TestUser), 1)
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) TestApply_TagsOnly_Idempotent() {
	f := suite.filter(models.LabelingMissingProject)
	f.Labeled = models.LabelingLabeledAny
	req := &models.LabelingRequest{Filter: f, All: true, Tags: []string{"todo"}}

	result, err := suite.Sut.Apply(suite.TestUser, req, models.AnnotationSourceHuman)
	suite.Require().NoError(err)
	suite.Equal(5, result.Affected)
	suite.True(result.MinTime.IsZero())

	_, err = suite.Sut.Apply(suite.TestUser, req, models.AnnotationSourceHuman)
	suite.Require().NoError(err)
	suite.Len(suite.annotationsOf(suite.TestUser), 5, "applying the same tag twice must not duplicate it")
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) TestApply_TargetsMustMatchFilterAndUser() {
	otherHb := suite.heartbeatsOf(suite.OtherUser)["https://kick.com/videoyun"][0]
	knownHb := suite.heartbeatsOf(suite.TestUser)["/src/wakapi/main.go"][0]

	// foreign heartbeat id and an id not matching the filter (project is known) -> nothing happens
	result, err := suite.Sut.Apply(suite.TestUser, &models.LabelingRequest{
		Filter:  suite.filter(models.LabelingMissingProject),
		Ids:     []uint64{otherHb.ID, knownHb.ID},
		Project: "hijack",
	}, models.AnnotationSourceHuman)
	suite.Require().NoError(err)
	suite.Equal(0, result.Affected)
	suite.Equal("", suite.heartbeatsOf(suite.OtherUser)["https://kick.com/videoyun"][0].Project)
	suite.Equal("wakapi", suite.heartbeatsOf(suite.TestUser)["/src/wakapi/main.go"][0].Project)

	// no target at all -> nothing happens
	result, err = suite.Sut.Apply(suite.TestUser, &models.LabelingRequest{Filter: suite.filter(models.LabelingMissingProject), Project: "x"}, models.AnnotationSourceHuman)
	suite.Require().NoError(err)
	suite.Equal(0, result.Affected)
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) TestStreamLabeled() {
	f := suite.filter(models.LabelingMissingAll)
	hbs := suite.heartbeatsOf(suite.TestUser)
	_, err := suite.Sut.Apply(suite.TestUser, &models.LabelingRequest{Filter: f, Ids: []uint64{hbs["Cem Dinçer"][0].ID, hbs["100%_done (DM)"][0].ID}, Project: "chat", Tags: []string{"b", "a"}}, models.AnnotationSourceHuman)
	suite.Require().NoError(err)

	var gotHeartbeats, gotAnnotations int
	suite.Require().NoError(suite.Sut.StreamLabeled(suite.TestUser, 1, func(heartbeats []*models.Heartbeat, annotations []*models.HeartbeatAnnotation) error {
		suite.Len(heartbeats, 1)
		gotHeartbeats += len(heartbeats)
		gotAnnotations += len(annotations)
		return nil
	}))
	suite.Equal(2, gotHeartbeats)
	suite.Equal(6, gotAnnotations)
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) TestDeletingHeartbeatRemovesAnnotations() {
	suite.Require().NoError(suite.TestDb.Exec("PRAGMA foreign_keys = ON").Error)
	hb := suite.heartbeatsOf(suite.TestUser)["Cem Dinçer"][0]
	_, err := suite.Sut.Apply(suite.TestUser, &models.LabelingRequest{Filter: suite.filter(models.LabelingMissingAll), Ids: []uint64{hb.ID}, Tags: []string{"x"}}, models.AnnotationSourceHuman)
	suite.Require().NoError(err)
	suite.Require().Len(suite.annotationsOf(suite.TestUser), 1)

	suite.Require().NoError(suite.TestDb.Delete(&models.Heartbeat{}, hb.ID).Error)
	suite.Empty(suite.annotationsOf(suite.TestUser))
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) TestApply_Category() {
	hbs := suite.heartbeatsOf(suite.TestUser)
	slack := hbs["100%_done (DM)"][0]
	telegram := hbs["Cem Dinçer"][0]

	f := suite.filter(models.LabelingMissingAll)
	result, err := suite.Sut.Apply(suite.TestUser, &models.LabelingRequest{Filter: f, Ids: []uint64{slack.ID, telegram.ID}, Category: "meeting"}, models.AnnotationSourceHuman)
	suite.Require().NoError(err)
	suite.Equal(2, result.Affected)
	suite.False(result.MinTime.IsZero(), "category change must trigger recomputation")

	hbs = suite.heartbeatsOf(suite.TestUser)
	suite.Equal("meeting", hbs["100%_done (DM)"][0].Category)
	suite.Equal("meeting", hbs["Cem Dinçer"][0].Category)
	suite.Equal("", hbs["Cem Dinçer"][1].Category, "unselected heartbeat of the same group must be untouched")

	originals := map[uint64]string{}
	for _, a := range suite.annotationsOf(suite.TestUser) {
		suite.Equal(models.AnnotationFieldCategory, a.Field)
		originals[a.HeartbeatID] = a.OriginalValue
	}
	suite.Equal("communicating", originals[slack.ID])
	suite.Equal("", originals[telegram.ID])

	// revert restores the reported categories (labeled heartbeats are only matched by a filter including labeled ones)
	_, err = suite.Sut.Revert(suite.TestUser, &models.LabelingRequest{Filter: f, Ids: []uint64{slack.ID, telegram.ID}})
	suite.Require().NoError(err)
	suite.Len(suite.annotationsOf(suite.TestUser), 2, "default filter excludes labeled heartbeats, so nothing is reverted")

	review := (&models.LabelingFilter{Labeled: models.LabelingLabeledYes}).Normalize()
	_, err = suite.Sut.Revert(suite.TestUser, &models.LabelingRequest{Filter: review, Ids: []uint64{slack.ID, telegram.ID}})
	suite.Require().NoError(err)
	hbs = suite.heartbeatsOf(suite.TestUser)
	suite.Equal("communicating", hbs["100%_done (DM)"][0].Category)
	suite.Equal("", hbs["Cem Dinçer"][0].Category)
}

// labels can be changed afterwards: filter for labeled heartbeats and apply new values, which replace the previous ones
func (suite *HeartbeatAnnotationRepositoryTestSuite) TestApply_EditLabeled() {
	group := models.LabelingGroupKey{Type: "url", Editor: "Chrome", Entity: "https://kick.com/videoyun"}
	_, err := suite.Sut.Apply(suite.TestUser, &models.LabelingRequest{
		Filter: suite.filter(models.LabelingMissingProject), Groups: []models.LabelingGroupKey{group},
		Project: "streaming", Category: "learning", Tags: []string{"video", "todo"},
	}, models.AnnotationSourceHuman)
	suite.Require().NoError(err)

	// the default filter (not yet labeled, unknown project) doesn't show them anymore ...
	count, err := suite.Sut.Count(suite.TestUser, suite.filter(""))
	suite.Require().NoError(err)
	suite.EqualValues(2, count)

	// ... but the review filter does (missing defaults to "all" when reviewing labeled heartbeats)
	review := (&models.LabelingFilter{Labeled: models.LabelingLabeledYes}).Normalize()
	suite.Equal(models.LabelingMissingAll, review.Missing)
	groups, err := suite.Sut.GetGroups(suite.TestUser, review, 10, 0)
	suite.Require().NoError(err)
	suite.Require().Len(groups, 1)
	suite.EqualValues(3, groups[0].Labeled)
	suite.Equal("streaming", groups[0].Project)

	// change project and category, swap a tag
	result, err := suite.Sut.Apply(suite.TestUser, &models.LabelingRequest{
		Filter: review, Groups: []models.LabelingGroupKey{group},
		Project: "leisure", Category: "browsing", Tags: []string{"entertainment"}, RemoveTags: []string{"todo"},
	}, models.AnnotationSourceHuman)
	suite.Require().NoError(err)
	suite.Equal(3, result.Affected)

	for _, h := range suite.heartbeatsOf(suite.TestUser)["https://kick.com/videoyun"] {
		suite.Equal("leisure", h.Project)
		suite.Equal("browsing", h.Category)
	}

	byField := map[string][]string{}
	for _, a := range suite.annotationsOf(suite.TestUser) {
		byField[a.Field] = append(byField[a.Field], a.Value)
		if a.Field != models.AnnotationFieldTag {
			suite.Equal("", a.OriginalValue, "original plugin value must survive editing")
		}
	}
	suite.ElementsMatch([]string{"leisure", "leisure", "leisure"}, byField["project"])
	suite.ElementsMatch([]string{"browsing", "browsing", "browsing"}, byField["category"])
	suite.ElementsMatch([]string{"entertainment", "entertainment", "entertainment", "video", "video", "video"}, byField["tag"])

	// tags-only edit is allowed (no project / branch / category)
	result, err = suite.Sut.Apply(suite.TestUser, &models.LabelingRequest{Filter: review, Groups: []models.LabelingGroupKey{group}, RemoveTags: []string{"video"}}, models.AnnotationSourceHuman)
	suite.Require().NoError(err)
	suite.Equal(3, result.Affected)
	suite.True(result.MinTime.IsZero())
	suite.Len(suite.annotationsOf(suite.TestUser), 9)
}

func (suite *HeartbeatAnnotationRepositoryTestSuite) TestFilters_ProjectCategoryTag() {
	f := suite.filter(models.LabelingMissingAll)
	f.Project = "orca"
	count, err := suite.Sut.Count(suite.TestUser, f)
	suite.Require().NoError(err)
	suite.EqualValues(1, count)

	f = suite.filter(models.LabelingMissingAll)
	f.Category = "communicating"
	count, err = suite.Sut.Count(suite.TestUser, f)
	suite.Require().NoError(err)
	suite.EqualValues(1, count)

	f = suite.filter(models.LabelingMissingAll)
	f.Category = "-"
	count, err = suite.Sut.Count(suite.TestUser, f)
	suite.Require().NoError(err)
	suite.EqualValues(6, count)

	hbs := suite.heartbeatsOf(suite.TestUser)
	_, err = suite.Sut.Apply(suite.TestUser, &models.LabelingRequest{Filter: suite.filter(models.LabelingMissingAll), Ids: []uint64{hbs["Cem Dinçer"][0].ID}, Tags: []string{"chat"}}, models.AnnotationSourceHuman)
	suite.Require().NoError(err)

	f = suite.filter(models.LabelingMissingAll)
	f.Labeled = models.LabelingLabeledAny
	f.Tag = "Chat"
	f.Normalize()
	count, err = suite.Sut.Count(suite.TestUser, f)
	suite.Require().NoError(err)
	suite.EqualValues(1, count)
}
