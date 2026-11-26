package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseTags(t *testing.T) {
	assert.Equal(t, []string{"research", "chat"}, ParseTags(" Research, chat ,, RESEARCH,"))
	assert.Equal(t, []string{}, ParseTags(""))
	assert.Equal(t, []string{}, ParseTags(" , "))
}

func TestLabelingGroupKey_RoundTrip(t *testing.T) {
	k := LabelingGroupKey{Type: "app", Editor: "Telegram", Entity: "‎⁨Cem Dinçer⁩ & co / ?x=1"}
	decoded, err := DecodeLabelingGroupKey(k.Encode())
	assert.NoError(t, err)
	assert.Equal(t, k, decoded)

	_, err = DecodeLabelingGroupKey("not base64!")
	assert.Error(t, err)
	_, err = DecodeLabelingGroupKey(LabelingGroupKey{Type: "app"}.Encode())
	assert.Error(t, err, "entity is required")
}

func TestLabelingFilter_Normalize(t *testing.T) {
	f := (&LabelingFilter{Missing: "bogus", Labeled: "", Type: " url ", Query: "  x "}).Normalize()
	assert.Equal(t, LabelingMissingProject, f.Missing)
	assert.Equal(t, LabelingLabeledNo, f.Labeled)
	assert.Equal(t, "url", f.Type)
	assert.Equal(t, "x", f.Query)
}

func TestLabelingRequest_Validate(t *testing.T) {
	req := &LabelingRequest{Project: "  wakapi  ", Branch: " main"}
	assert.NoError(t, req.Validate())
	assert.Equal(t, "wakapi", req.Project)
	assert.Equal(t, "main", req.Branch)
	assert.True(t, req.HasValues())
	assert.False(t, req.HasTarget())

	long := make([]rune, MaxAnnotationValueLength+1)
	for i := range long {
		long[i] = 'ü'
	}
	assert.Error(t, (&LabelingRequest{Project: string(long)}).Validate())
	assert.Error(t, (&LabelingRequest{Tags: []string{string(long[:MaxTagLength+1])}}).Validate())

	tooMany := make([]string, MaxTagsPerRequest+1)
	assert.Error(t, (&LabelingRequest{Tags: tooMany}).Validate())
}
