// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Cilium

package utils

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFillTagAndGet_RoundTrip(t *testing.T) {
	tags := map[string]string{}
	tags = FillTagWithSubENIIndex(tags, 5)
	idx, ok := GetSubENIIndexFromTags(tags)
	assert.True(t, ok)
	assert.Equal(t, 5, idx)
}

func TestGetSubENIIndexFromTags_Missing(t *testing.T) {
	tags := map[string]string{"some": "tag"}
	_, ok := GetSubENIIndexFromTags(tags)
	assert.False(t, ok)
}

func TestGetSubENIIndexFromTags_NilMap(t *testing.T) {
	_, ok := GetSubENIIndexFromTags(nil)
	assert.False(t, ok)
}

func TestFillTagWithSubENIIndex_NilInput(t *testing.T) {
	tags := FillTagWithSubENIIndex(nil, 3)
	assert.NotNil(t, tags)
	idx, ok := GetSubENIIndexFromTags(tags)
	assert.True(t, ok)
	assert.Equal(t, 3, idx)
}
